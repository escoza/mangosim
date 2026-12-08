package viewer

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/internal/exporttree"
	"go.escoza.com/mangosim/trace"
)

// The step-10 differential guard: Parse reads every line through
// trace.Parse (the strict reader of the shapes host/sim.go tracef prints);
// parseFields below is the previous reader, which split each line with the
// reLine regex and took the who apart with reWho. The two must agree on
// every real recorded trace — every line the host prints is either in the
// exact shape trace.Parse accepts, or the output of a spawned child,
// "<node>/p<pid> | message" (host/proc.go:420), which Parse refuses and
// which both readers count only for the end time. They differ by design on
// malformed lines, which the rows in TestParseLineShapes pin: a line whose
// prefix is not exactly as tracef prints it draws nothing under the new
// reader beyond the end time and the lane map (timedPrefix), where the old
// regex reader's loose \s* and prefix matches still drew faults, bands and
// ops. The guest marks (event, assert, out: guestMark) came after the regex
// reader was frozen, so every comparison below strips them from the new
// model (withoutGuestMarks); they have their own oracle, checkGuestMarks.

// parseFields is Parse as it was before it read through trace.Parse: the
// regex reader, kept only for the differential tests below.
var (
	oldReLine = regexp.MustCompile(`^(\d+)\.(\d{9}) (\S+)\s*(.*)$`)
	oldReWho  = regexp.MustCompile(`^n(\d+)\.(\d+)$`)
)

func parseFields(tr []byte, title string) *Model {
	m := &Model{Title: title}
	text := strings.TrimRight(string(tr), "\n")
	if text != "" {
		m.Lines = strings.Split(text, "\n")
	}
	if len(m.Lines) > 0 && strings.HasPrefix(m.Lines[0], headerPrefix) {
		var h Header
		if json.Unmarshal([]byte(m.Lines[0][len(headerPrefix):]), &h) == nil {
			m.Header = &h
		}
	}

	// Where each raft event sits in the trace, to localize checker output.
	type key [2]uint64
	leaderLines := map[uint64][]int{}      // term -> LEADER lines
	appendLines := map[key][]int{}         // (index, term) -> APPEND lines
	appendAt := map[uint64][]int{}         // index -> APPEND lines of every term
	applyLines := map[uint64][]int{}       // index -> APPLY lines
	chainLines := map[uint64][]int{}       // index -> CHAIN lines
	ackLines := map[uint64][]int{}         // index -> "H ok" lines of puts acknowledged at it
	isPut := map[string]bool{}             // client/id -> the op is a put
	logLines := map[int]map[uint64][]int{} // node -> index -> LOG lines of its latest dump
	var nLeader, nAppend, nApply, nDump int

	maxLane := -1
	clients := map[int]bool{}
	incIdx := map[string]int{}
	openDown := map[int]int{} // lane -> index in m.Bands of its open "down" band
	conns := map[int][2]int{} // conn -> dialer, listener
	opIdx := map[string]int{} // "lane/id" -> index in m.Ops
	needLane := func(n int) {
		if n > maxLane {
			maxLane = n
		}
	}
	dur := func(s string) int64 {
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0
		}
		return int64(d)
	}
	u := func(s string) uint64 { v, _ := strconv.ParseUint(s, 10, 64); return v }

	var last int64
	for li, ln := range m.Lines {
		g := oldReLine.FindStringSubmatch(ln)
		if g == nil {
			continue
		}
		sec, _ := strconv.ParseInt(g[1], 10, 64)
		ns, _ := strconv.ParseInt(g[2], 10, 64)
		t := sec*1e9 + ns
		last = t
		who, msg := g[3], g[4]
		wm := oldReWho.FindStringSubmatch(who)
		lane := -1
		if wm != nil {
			lane, _ = strconv.Atoi(wm[1])
			needLane(lane)
		}
		mark := func(k string) *Mark {
			m.Marks = append(m.Marks, Mark{T: t, Lane: lane, Kind: k, Line: li})
			return &m.Marks[len(m.Marks)-1]
		}

		switch {
		case who == "sim":
			if p := rePart.FindStringSubmatch(msg); p != nil {
				from, to := dur(p[2]), dur(p[3])
				for _, f := range strings.Fields(p[1]) {
					n, _ := strconv.Atoi(f)
					needLane(n)
					m.Bands = append(m.Bands, Band{Lane: n, Kind: "partition", From: from, To: to, Label: "partitioned", Line: li})
				}
			} else if p := reOneWay.FindStringSubmatch(msg); p != nil {
				n, _ := strconv.Atoi(p[1])
				needLane(n)
				m.Bands = append(m.Bands, Band{Lane: n, Kind: "oneway", From: dur(p[2]), To: dur(p[3]), Label: "one-way cut", Line: li})
			} else if p := reIso.FindStringSubmatch(msg); p != nil {
				n, _ := strconv.Atoi(p[1])
				needLane(n)
				label := "leader isolated"
				if p[2] == "true" {
					label = "leader isolated (one-way)"
				}
				m.Bands = append(m.Bands, Band{Lane: n, Kind: "isolate", From: t, To: dur(p[3]), Label: label, Line: li})
			}
		case wm != nil && msg == "spawn":
			incIdx[who] = len(m.Incs)
			m.Incs = append(m.Incs, Inc{Lane: lane, Name: who, From: t, To: -1, Line: li})
			if bi, ok := openDown[lane]; ok {
				m.Bands[bi].To = t
				delete(openDown, lane)
			}
		case wm != nil && strings.HasPrefix(msg, "exit "):
			if i, ok := incIdx[who]; ok {
				m.Incs[i].To = t
			}
		case wm != nil && strings.HasPrefix(msg, "KILL"):
			mark("fault")
			if msg == "KILL (power loss, process down)" || msg == "KILL (deferred: fsync in progress)" {
				continue
			}
			label := "killed"
			if strings.Contains(msg, "power loss") {
				label = "power loss"
			}
			openDown[lane] = len(m.Bands)
			m.Bands = append(m.Bands, Band{Lane: lane, Kind: "down", From: t, To: -1, Label: label, Line: li})
		case wm != nil && rePause.MatchString(msg):
			p := rePause.FindStringSubmatch(msg)
			mark("fault")
			m.Bands = append(m.Bands, Band{Lane: lane, Kind: "pause", From: t, To: dur(p[1]), Label: "paused", Line: li})
		case wm != nil && (strings.HasPrefix(msg, "CLOCK STEP") || strings.HasPrefix(msg, "disk crash") ||
			strings.HasPrefix(msg, "disk: fsync") || strings.HasSuffix(msg, "refused")):
			mark("fault")
		case who == "net":
			if d := reDeliv.FindStringSubmatch(msg); d != nil {
				c, _ := strconv.Atoi(d[1])
				to, _ := strconv.Atoi(d[2])
				if ends, ok := conns[c]; ok {
					from := ends[0]
					if from == to {
						from = ends[1]
					}
					m.Segs = append(m.Segs, Seg{T: t, From: from, To: to, Line: li})
				}
			} else if strings.HasPrefix(msg, "drop ") || strings.HasPrefix(msg, "held ") ||
				strings.Contains(msg, "RESET fault") || strings.HasSuffix(msg, "refused at arrival") {
				mark("fault")
			}
		case wm != nil && strings.HasPrefix(msg, "dial "):
			if d := reDial.FindStringSubmatch(msg); d != nil {
				l, _ := strconv.Atoi(d[1])
				c, _ := strconv.Atoi(d[2])
				conns[c] = [2]int{lane, l}
				needLane(l)
			}
		case wm != nil && strings.HasPrefix(msg, "| "):
			f := strings.Fields(msg[2:])
			if len(f) == 0 {
				continue
			}
			switch f[0] {
			case "H":
				if len(f) < 3 {
					continue
				}
				clients[lane] = true
				k := fmt.Sprintf("%d/%s", lane, f[2])
				switch f[1] {
				case "inv":
					label := ""
					if len(f) > 4 {
						label = strings.Join(f[4:min(len(f), 7)], " ")
					}
					opIdx[k] = len(m.Ops)
					isPut[k] = len(f) > 4 && f[4] == "put"
					m.Ops = append(m.Ops, Op{Lane: lane, From: t, To: -1, Line: li, Status: "pending", Label: label})
				case "ok", "fail", "info":
					if f[1] == "ok" && isPut[k] && len(f) > 3 {
						if idx := u(f[3]); idx > 0 {
							ackLines[idx] = append(ackLines[idx], li)
						}
					}
					if i, ok := opIdx[k]; ok {
						m.Ops[i].To, m.Ops[i].Status = t, f[1]
					}
				}
			case "LEADER":
				if len(f) < 2 {
					continue
				}
				term := u(f[1])
				mark("leader").Term = term
				leaderLines[term] = append(leaderLines[term], li)
				nLeader++
			case "APPEND":
				if len(f) < 5 {
					continue
				}
				k := key{u(f[1]), u(f[2])}
				mk := mark("append")
				mk.Idx, mk.Term = k[0], k[1]
				appendLines[k] = append(appendLines[k], li)
				appendAt[k[0]] = append(appendAt[k[0]], li)
				nAppend++
			case "APPLY":
				if len(f) < 4 {
					continue
				}
				idx, term := u(f[1]), u(f[2])
				mk := mark("apply")
				mk.Idx, mk.Term = idx, term
				applyLines[idx] = append(applyLines[idx], li)
				nApply++
			case "CHAIN":
				if len(f) >= 3 {
					chainLines[u(f[1])] = append(chainLines[u(f[1])], li)
				}
			case "DUMP":
				logLines[lane] = map[uint64][]int{}
				nDump++
			case "LOG":
				if len(f) >= 5 && logLines[lane] != nil {
					logLines[lane][u(f[1])] = append(logLines[lane][u(f[1])], li)
				}
			default:
				if strings.Contains(msg, "[WARN]") || strings.Contains(msg, "[ERROR]") {
					mark("warn")
				}
			}
		}
	}
	m.End = last
	for i := range m.Incs {
		if m.Incs[i].To < 0 {
			m.Incs[i].To = last
		}
	}
	for i := range m.Bands {
		if m.Bands[i].To < 0 {
			m.Bands[i].To = last
		}
	}
	for i := range m.Ops {
		if m.Ops[i].To < 0 {
			m.Ops[i].To = last
		}
	}

	// The client is the node that wrote "H" lines. checker.Check expects its
	// id to equal the number of raft servers.
	servers := maxLane + 1
	for l := range clients {
		servers = l
	}
	body := []byte(text)
	if m.Header != nil {
		_, body, _ = bytes.Cut(body, []byte("\n"))
	}
	rep := checker.Check(body, servers)
	loc := localizer{leader: leaderLines, appends: func(i, t uint64) []int { return appendLines[key{i, t}] },
		appendsAt: func(i uint64) []int { return appendAt[i] },
		applies:   applyLines, chains: chainLines, acks: ackLines, logs: logLines}
	for _, v := range rep.Violations {
		h := loc.hit(v.Text())
		if len(h.Lines) > 0 {
			h.Line = h.Lines[0]
			h.T = m.lineTime(h.Line)
		} else {
			h.Line = -1
		}
		m.Hits = append(m.Hits, h)
	}
	sum := rep.Summary()
	if i := strings.Index(sum, " VIOLATIONS="); i >= 0 {
		sum = sum[:i]
	}
	m.Checks = Checks{
		Ran:     ranChecks(),
		Servers: servers, Summary: sum, Warnings: rep.Warnings,
		Events:   fmt.Sprintf("%d LEADER, %d APPEND, %d APPLY, %d log dumps, %d client ops", nLeader, nAppend, nApply, nDump, len(m.Ops)),
		Verified: nLeader+nAppend+nApply+nDump+len(m.Ops) > 0,
	}
	if rep.Kit != nil && rep.Kit.Events > 0 {
		// The invariant kit ran on the guest's EV lines (checker/KIT.md).
		m.Checks.Ran = append(m.Checks.Ran, "invariant kit (at-most-once, ack, lease, fencing, convergence, kv)")
		m.Checks.Events += fmt.Sprintf(", %d EV events", rep.Kit.Events)
		m.Checks.Verified = true
		m.Checks.Inconclusive = len(rep.Kit.Warnings) > 0
	}
	hot := map[int]bool{}
	for _, h := range m.Hits {
		for _, l := range h.Lines {
			hot[l] = true
		}
	}
	for i := range m.Marks {
		m.Marks[i].Hit = hot[m.Marks[i].Line]
	}

	m.Groups = group(m.Hits)
	for gi := range m.Groups {
		g := &m.Groups[gi]
		if len(g.Lines) > 0 {
			g.T0, g.T1 = m.lineTime(g.Lines[0]), m.lineTime(g.Lines[len(g.Lines)-1])
		}
	}

	for l := 0; l <= maxLane; l++ {
		m.Lanes = append(m.Lanes, Lane{Name: fmt.Sprintf("n%d", l), Client: clients[l]})
	}
	if m.Lines == nil {
		m.Lines = []string{}
	}
	if m.Lanes == nil {
		m.Lanes = []Lane{}
	}
	if m.Incs == nil {
		m.Incs = []Inc{}
	}
	if m.Bands == nil {
		m.Bands = []Band{}
	}
	if m.Segs == nil {
		m.Segs = []Seg{}
	}
	if m.Marks == nil {
		m.Marks = []Mark{}
	}
	if m.Ops == nil {
		m.Ops = []Op{}
	}
	if m.Hits == nil {
		m.Hits = []Hit{}
	}
	if m.Groups == nil {
		m.Groups = []Group{}
	}
	if m.Checks.Warnings == nil {
		m.Checks.Warnings = []string{}
	}
	// the reference reader knows no run record: what Parse says for none
	m.Run = RunRecord{State: "none", Inconclusive: []string{}}
	return m
}

// traceFiles is every recorded trace under the repo's testdata: the corpus
// traces and every *.trace, *.trace.gz and *.txt.gz under a testdata
// directory (the adapters' and targets' recorded runs).
func traceFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		dir, base := filepath.Split(p)
		if !strings.Contains(filepath.ToSlash(dir), "/testdata/") {
			return nil
		}
		for _, suf := range []string{".trace", ".trace.gz", ".txt.gz"} {
			if strings.HasSuffix(base, suf) {
				out = append(out, p)
				return nil
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The export (scripts/export.sh) ships 51 of the traces (it denies the
	// held findings' traces), so it has its own floor.
	exporttree.Floor(t, len(out), 87, 45, "trace files under testdata")
	return out
}

// readTraceFile decompresses .gz trace files and reads the rest as-is.
func readTraceFile(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p, ".gz") {
		return raw
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// parsesAnyLine reports whether any line of tr is one the reader reads: a
// Guest or Host line, or a refused line that still counts for the end time
// and the lane map. The vacuous-run guard of the differential test (a trace
// that decodes to nothing — a .gz read raw — agrees with itself).
func parsesAnyLine(tr []byte) bool {
	for _, l := range strings.Split(string(tr), "\n") {
		switch trace.Parse(l).Kind {
		case trace.Guest, trace.Host:
			return true
		case trace.Refused:
			if _, _, ok := timedPrefix(l); ok {
				return true
			}
		}
	}
	return false
}

// withoutGuestMarks returns a copy of m without the marks the regex reader
// never drew — the guest marks event, assert and out (guestMark) — and with
// no event kinds. The differential tests compare the two readers on what
// both draw: parseFields predates the guest marks and stays frozen, so the
// guest marks have their own oracle (checkGuestMarks) and are stripped here,
// from both sides.
func withoutGuestMarks(m *Model) *Model {
	c := *m
	c.Marks = make([]Mark, 0, len(m.Marks))
	for _, k := range m.Marks {
		if !isGuestMark(k.Kind) {
			c.Marks = append(c.Marks, k)
		}
	}
	c.Kinds = []EventKind{}
	// the frozen reader knows neither where a hit came from nor the fault
	// lines before it; the run record has its own oracles (recorded_test.go)
	c.Hits = make([]Hit, len(m.Hits))
	for i, h := range m.Hits {
		h.Src, h.Before = "", nil
		c.Hits[i] = h
	}
	return &c
}

// modelJSON is the full model as JSON: what the page embeds.
func modelJSON(t *testing.T, m *Model) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// firstJSONDiff is the byte offset where a and b first differ, or -1.
func firstJSONDiff(a, b []byte) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return n
	}
	return -1
}

// The new Parse (trace.Parse per line) and the old regex reader agree on
// every recorded trace in the repo's testdata: the same model, byte for
// byte, checker output included (the checker gets the same body and server
// count from both), minus the guest marks the old reader never drew
// (withoutGuestMarks), which the same walk checks against their own oracle
// (checkGuestMarks). A difference here means a real host line shape the
// strict reader refuses: report the file, do not adjust either reader to
// hide it. Every file must also decode to a line the reader reads, so a
// trace read as raw bytes (a .gz that was not decompressed) cannot pass
// vacuously.
func TestParseMatchesFieldsReaderOnTestdata(t *testing.T) {
	files := traceFiles(t)
	for _, p := range files {
		tr := readTraceFile(t, p)
		if !parsesAnyLine(tr) {
			t.Fatalf("%s: no line the reader reads in %d bytes of trace; the file did not decode", p, len(tr))
		}
		title := filepath.Base(p)
		m := Parse(tr, title)
		checkGuestMarks(t, p, m)
		old, new := modelJSON(t, withoutGuestMarks(parseFields(tr, title))), modelJSON(t, withoutGuestMarks(m))
		if !bytes.Equal(old, new) {
			i := firstJSONDiff(old, new)
			t.Fatalf("%s: the readers disagree at JSON byte %d\nold: %s\nnew: %s", p, i, old[max(0, i-80):min(len(old), i+160)], new[max(0, i-80):min(len(new), i+160)])
		}
	}
	t.Logf("%d trace files, all equal", len(files))
}

// renderModel writes the page for a model the way Render writes it for
// Parse's model, so the old reader's page can be compared with the new one's.
func renderModel(t *testing.T, m *Model, title string) string {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("</"), []byte(`<\/`))
	const slot = "/*MANGOSIM_DATA*/null"
	pre, post, _ := strings.Cut(tmpl, slot)
	fill := strings.NewReplacer("{{TITLE}}", htmlEscape(title))
	return fill.Replace(pre) + string(data) + fill.Replace(post)
}

// Render is a pure function of the model: the page it writes is byte for
// byte the page renderModel writes for the same model, and the two readers'
// models give the same page once the guest marks are stripped from both.
func TestRenderMatchesFieldsReaderOnFixture(t *testing.T) {
	tr := fixture(t)
	if page, want := render(t, tr), renderModel(t, Parse(tr, "fixture.txt"), "fixture.txt"); page != want {
		t.Error("Render disagrees with renderModel on the new reader's model")
	}
	if page, want := renderModel(t, withoutGuestMarks(Parse(tr, "fixture.txt")), "fixture.txt"), renderModel(t, withoutGuestMarks(parseFields(tr, "fixture.txt")), "fixture.txt"); page != want {
		t.Error("Render disagrees with the old reader's page")
	}
}

// The line shapes where the strict reader and the regex reader differ by
// design: a line whose prefix is not exactly as tracef prints it draws
// nothing under the new reader beyond the end time and the lane map
// (timedPrefix), where the old reader's loose \s* and prefix matches still
// drew faults, bands and ops. agree names the rows where the two readers
// return the same model; the diff rows must differ, and diff says how.
// spawnBase is the probe rows' base: two spawns, so a lost lane, Inc or
// mark is visible in the counts, with the probe lines appended.
func spawnBase(probes ...string) []string {
	return append([]string{"1.000000000 n0.0  spawn", "1.000000000 n1.0  spawn"}, probes...)
}

func TestParseLineShapes(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		check func(t *testing.T, m *Model)
		agree bool
		diff  string
	}{
		{"child process line counts for the end time, no lane", []string{
			"1.000000000 n1.0  | put k0", "2.000000000 n0.0/p4 | FINAL from-a-child",
		}, func(t *testing.T, m *Model) {
			// The guest line is an out mark (guestMark); the child line draws nothing.
			if m.End != 2e9 || len(m.Lanes) != 2 || fmt.Sprint(guestMarks(m)) != "[out@0]" || m.Checks.Servers != 2 {
				t.Fatalf("model: end %d, lanes %d, marks %+v, servers %d", m.End, len(m.Lanes), m.Marks, m.Checks.Servers)
			}
		}, true, ""},
		{"child line alone", []string{"0.200000000 n0.0/p4 | FINAL from-a-child"},
			func(t *testing.T, m *Model) {
				if m.End != 2e8 || len(m.Lanes) != 0 || m.Checks.Servers != 0 {
					t.Fatalf("model: end %d, lanes %d, servers %d", m.End, len(m.Lanes), m.Checks.Servers)
				}
			}, true, ""},
		{"refused line keeps the end time and the lane", []string{"1.000000000 n7.0  gibberish | x"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 8 || m.Checks.Servers != 8 || len(m.Marks) != 0 {
					t.Fatalf("model: end %d, lanes %d, servers %d, marks %d", m.End, len(m.Lanes), m.Checks.Servers, len(m.Marks))
				}
			}, true, ""},
		{"time and who but no message", []string{"1.000000000 n2.0"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 3 || m.Checks.Servers != 3 {
					t.Fatalf("model: end %d, lanes %d, servers %d", m.End, len(m.Lanes), m.Checks.Servers)
				}
			}, true, ""},
		{"empty line and comment line", []string{"", "# note"},
			func(t *testing.T, m *Model) {
				if m.End != 0 || len(m.Lanes) != 0 {
					t.Fatalf("model: end %d, lanes %d", m.End, len(m.Lanes))
				}
			}, true, ""},
		{"time fraction of 8 digits", []string{"1.20000000 n0.0  | x"},
			func(t *testing.T, m *Model) {
				if m.End != 0 || len(m.Lanes) != 0 {
					t.Fatalf("model: end %d, lanes %d", m.End, len(m.Lanes))
				}
			}, true, ""},
		{"tab after the time", []string{"0.000000000\tn0.0 | x"},
			func(t *testing.T, m *Model) {
				if m.End != 0 || len(m.Lanes) != 0 {
					t.Fatalf("model: end %d, lanes %d", m.End, len(m.Lanes))
				}
			}, true, ""},
		{"double space after the time", []string{"1.000000000  n0.0  KILL"},
			func(t *testing.T, m *Model) {
				if m.End != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, bands %d", m.End, len(m.Bands))
				}
			}, true, ""},
		{"tab between the who and the message", []string{"1.000000000 n0.0\t| x"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 1 || len(m.Marks) != 0 {
					t.Fatalf("model: end %d, lanes %d, marks %d", m.End, len(m.Lanes), len(m.Marks))
				}
			}, true, ""},
		{"trailing space after a host message", []string{"1.000000000 n0.0  KILL "},
			func(t *testing.T, m *Model) {
				if len(m.Bands) != 1 || m.Bands[0].Kind != "down" || m.Bands[0].From != 1e9 {
					t.Fatalf("bands: %+v", m.Bands)
				}
			}, true, ""},
		{"prefix of a host word", []string{"1.000000000 n0.0  KIL"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, marks %d, bands %d", m.End, len(m.Marks), len(m.Bands))
				}
			}, true, ""},
		{"two words where one host word was expected", []string{"1.000000000 n0.0  spawn extra"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Incs) != 0 {
					t.Fatalf("model: end %d, incs %d", m.End, len(m.Incs))
				}
			}, true, ""},
		{"host line quotes a bar", []string{"1.300000000 n1.0  spawn by n0.0: sh -c a | b"},
			func(t *testing.T, m *Model) {
				if m.End != 13e8 || len(m.Incs) != 0 {
					t.Fatalf("model: end %d, incs %d", m.End, len(m.Incs))
				}
			}, true, ""},
		{"guest message holds a bar", []string{"1.000000000 n1.0  | a | b"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || fmt.Sprint(guestMarks(m)) != "[out@0]" {
					t.Fatalf("model: end %d, marks %+v", m.End, m.Marks)
				}
			}, true, ""},
		{"guest op line ending in refused marks a fault, not an op", []string{
			"1.000000000 n3.0  | H inv 1 0 put k0 0.1 n0", "2.000000000 n3.0  | H ok 1 0 refused",
		}, func(t *testing.T, m *Model) {
			if len(m.Marks) != 1 || m.Marks[0].Kind != "fault" || len(m.Ops) != 1 || m.Ops[0].Status != "pending" {
				t.Fatalf("marks %+v, ops %+v", m.Marks, m.Ops)
			}
		}, true, ""},
		// An EV line is an event first (SPEC invariant 5, eventKind): the regex
		// reader, frozen, drew these two as a fault and a warning, so they are
		// diff rows. The event mark is a guest mark, stripped from the new
		// model here; checkGuestMarks reads it.
		{"guest EV line ending in refused is an event, not a fault", []string{"1.000000000 n0.0  | EV conn result=refused"},
			func(t *testing.T, m *Model) {
				if fmt.Sprint(guestMarks(m)) != "[event:conn@0]" || len(m.Marks) != 1 || fmt.Sprint(m.Kinds) != "[{conn 1}]" {
					t.Fatalf("marks %+v, kinds %+v", m.Marks, m.Kinds)
				}
			}, false, "the old reader's fault case stood before its guest case and took any message ending in \"refused\", so it marked a fault; the strict reader draws the line's event mark of kind conn (a guest mark, stripped here)"},
		{"guest EV line holding [ERROR] is an event, not a warning", []string{"1.000000000 n0.0  | EV io err=[ERROR]"},
			func(t *testing.T, m *Model) {
				if fmt.Sprint(guestMarks(m)) != "[event:io@0]" || len(m.Marks) != 1 || fmt.Sprint(m.Kinds) != "[{io 1}]" {
					t.Fatalf("marks %+v, kinds %+v", m.Marks, m.Kinds)
				}
			}, false, "the old reader's guest case drew a warn mark for any message holding \"[ERROR]\"; the strict reader draws the line's event mark of kind io (a guest mark, stripped here)"},
		{"child line, time fraction of 8 digits", []string{"1.20000000 n0.0/p4 | x"},
			func(t *testing.T, m *Model) {
				if m.End != 0 || len(m.Lanes) != 0 {
					t.Fatalf("model: end %d, lanes %d", m.End, len(m.Lanes))
				}
			}, true, ""},
		{"extension of a host word (KILLx)", []string{"1.000000000 n0.0  KILLx"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, marks %d, bands %d", m.End, len(m.Marks), len(m.Bands))
				}
			}, false, "the old reader's KILL check was a prefix match, so KILLx marked a fault and opened a down band; the strict reader refuses the line and the fallback draws nothing"},
		{"CRLF line ending", []string{"1.000000000 n0.0  KILL\r"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, marks %d, bands %d", m.End, len(m.Marks), len(m.Bands))
				}
			}, false, "the old reader's \\s* ate the \\r and read KILL, so it marked a fault and opened a down band; the strict reader refuses \"KILL\\r\" and the fallback draws nothing"},
		{"over-padded who", []string{"1.000000000 n0.0     | H inv 1 0 put k0 0.1 n0"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Ops) != 0 {
					t.Fatalf("model: end %d, ops %d", m.End, len(m.Ops))
				}
			}, false, "the old reader's \\s* ate the extra spaces and read the op; the strict reader refuses the over-padded prefix, so the fallback only sets the end time and the lane"},
		{"unpadded who draws in the old reader", []string{"1.000000000 sim plan partition [0] 1s..2s"},
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Bands) != 0 || len(m.Lanes) != 0 {
					t.Fatalf("model: end %d, bands %d, lanes %d", m.End, len(m.Bands), len(m.Lanes))
				}
			}, false, "the old reader read the message despite the missing %-5s pad and drew the partition band; the strict reader refuses the line, and a refused line draws nothing (its who is not a node, so not even the lane map moves)"},
		{"seconds past the int64 nanosecond range", []string{"99999999999999999999.000000000 n0.0  KILL"},
			func(t *testing.T, m *Model) {
				if m.End != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, bands %d", m.End, len(m.Bands))
				}
			}, false, "the old reader wrapped the seconds through ParseInt and opened the down band at the wrapped time; the strict reader refuses the time, so the line is untimed and draws nothing"},
		// The reviews' probe lines, each on a base of two spawns: a who or a
		// message holding \t, \v or \r, where trace.Parse's Pre.Who (cut at
		// the first space only) and the regex reader's \S+ token disagree.
		// Most rows are agree rows; the three where the old reader still
		// drew through its loose \s* (a \r or \t directly after the who,
		// with the message right behind the pad) are diff rows: the
		// who-disagreement gate leaves the strict reader drawing nothing
		// (invariant 5).
		{"who holds a vtab: it stays inside the who token", spawnBase("1.000000000 n2.0\vfoo"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %d, bands %d", m.End, len(m.Lanes), len(m.Incs), len(m.Marks), len(m.Bands))
				}
			}, true, ""},
		{"vtab before the who: the line still counts for the end time", spawnBase("9.000000000 \vn2.0 x"),
			func(t *testing.T, m *Model) {
				if m.End != 9e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %d, bands %d", m.End, len(m.Lanes), len(m.Incs), len(m.Marks), len(m.Bands))
				}
			}, true, ""},
		{"tab between who and spawn: the gate leaves the Inc undrawn", spawnBase("1.000000000 n2.0\t spawn"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 3 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %d, bands %d", m.End, len(m.Lanes), len(m.Incs), len(m.Marks), len(m.Bands))
				}
			}, false, "the old reader's \\S+ stopped at the \\t and its \\s* ate the pad, so it read spawn on the who n2.0 and drew the Inc; the strict reader reads the who as n2.0\\t (trace.Parse) and the prefix as n2.0 (timedPrefix), the two disagree, and the line draws nothing (invariant 5's deliberate class)"},
		{"tab before the who: the regex reader skipped it, so does the strict one", spawnBase("9.000000000 \tn2.0 spawn"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %d, bands %d", m.End, len(m.Lanes), len(m.Incs), len(m.Marks), len(m.Bands))
				}
			}, true, ""},
		{"carriage return then a byte after the who: nothing draws", spawnBase("1.000000000 n0.0\r KILL"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %+v, bands %+v", m.End, len(m.Lanes), len(m.Incs), m.Marks, m.Bands)
				}
			}, false, "the old reader's \\S+ stopped at the \\r and its \\s* ate it, so it read KILL on the who n0.0 and marked a fault and opened a down band; the strict reader reads the who as n0.0\\r (trace.Parse) and the prefix as n0.0 (timedPrefix), the two disagree, and the line draws nothing (invariant 5's deliberate class)"},
		{"tab then a byte after the net who: nothing draws", spawnBase("1.000000000 net\t  drop x"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %+v, bands %+v", m.End, len(m.Lanes), len(m.Incs), m.Marks, m.Bands)
				}
			}, false, "the old reader's \\S+ stopped at the \\t and its \\s* ate the pad, so it read drop x on the who net and marked a fault; the strict reader reads the who as net\\t (trace.Parse) and the prefix as net (timedPrefix), the two disagree, and the line draws nothing (invariant 5's deliberate class)"},
		// The round-2 review's probe lines: a who holding \\t, \\f or \\r
		// followed by a non-space byte, so timedPrefix's token (n0.0, net,
		// n2.0) is a proper prefix of trace.Parse's Pre.Who (n0.0\\tz, ...).
		// The gate on ln.Pre.Who == who leaves every one of them drawing
		// nothing; the end time and the lanes still follow the prefix, so
		// the rows agree with the old reader.
		{"tab, formfeed or carriage return then z after the who: a KILL draws nothing", spawnBase("1.000000000 n0.0\tz KILL", "1.000000000 n0.0\fz KILL", "1.000000000 n0.0\rz KILL"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %+v, bands %+v", m.End, len(m.Lanes), len(m.Incs), m.Marks, m.Bands)
				}
			}, true, ""},
		{"tab then a byte after the net who: a drop draws nothing", spawnBase("1.000000000 net\tq drop x"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %+v, bands %+v", m.End, len(m.Lanes), len(m.Incs), m.Marks, m.Bands)
				}
			}, true, ""},
		{"tab then a byte after the who: a spawn draws no Inc", spawnBase("1.000000000 n2.0\tz spawn"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 3 || len(m.Incs) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, incs %d, marks %+v, bands %+v", m.End, len(m.Lanes), len(m.Incs), m.Marks, m.Bands)
				}
			}, true, ""},
		{"a bar after the who refuses the line: nothing draws, as the regex reader", spawnBase("1.000000000 n0.0 | KILL", "1.000000000 net | drop x"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Marks) != 0 || len(m.Bands) != 0 {
					t.Fatalf("model: end %d, lanes %d, marks %d, bands %d", m.End, len(m.Lanes), len(m.Marks), len(m.Bands))
				}
			}, true, ""},
		{"an untimed last line keeps the last timed line's end time", spawnBase("# end"),
			func(t *testing.T, m *Model) {
				if m.End != 1e9 || len(m.Lanes) != 2 || len(m.Incs) != 2 {
					t.Fatalf("model: end %d, lanes %d, incs %d", m.End, len(m.Lanes), len(m.Incs))
				}
			}, true, ""},
	} {
		tr := []byte(strings.Join(c.lines, "\n") + "\n")
		m := Parse(tr, "shapes")
		c.check(t, m)
		checkGuestMarks(t, c.name, m)
		old, new := modelJSON(t, withoutGuestMarks(parseFields(tr, "shapes"))), modelJSON(t, withoutGuestMarks(m))
		if c.agree && !bytes.Equal(old, new) {
			i := firstJSONDiff(old, new)
			t.Errorf("%s: the readers disagree where the row says they agree, at JSON byte %d\nold: %s\nnew: %s", c.name, i, old[max(0, i-80):min(len(old), i+160)], new[max(0, i-80):min(len(new), i+160)])
		}
		if !c.agree {
			if c.diff == "" {
				t.Errorf("%s: row names a difference but sets no diff text", c.name)
			}
			if bytes.Equal(old, new) {
				t.Errorf("%s: the readers agree where the row says they differ: %s", c.name, c.diff)
			}
		}
	}
}

// A child process's output line ("<node>/p<pid> | message", host/proc.go:420
// and the fixture in host/hostbughunt_test.go) counts for the end time and
// nothing else under both readers: trace.Parse refuses it (ParseWho reads
// node names), the old reWho did not match it either, and neither reader
// gave it a lane. The KILL inside the guest lines keeps its down band.
func TestParseChildProcessOutput(t *testing.T) {
	tr := []byte("1.000000000 n1.0  | put k0\n" +
		"2.000000000 n0.0  KILL\n" +
		"3.000000000 n0.0/p4 | FINAL from-a-child\n")
	m := Parse(tr, "child")
	if m.End != 3e9 || len(m.Lanes) != 2 || len(m.Bands) != 1 || m.Bands[0].To != 3e9 {
		t.Fatalf("model: end %d, lanes %d, bands %+v", m.End, len(m.Lanes), m.Bands)
	}
	if old := parseFields(tr, "child"); old.End != m.End || len(old.Lanes) != len(m.Lanes) || len(old.Bands) != len(m.Bands) {
		t.Fatalf("the old reader = end %d, lanes %d, bands %d, want the new reader's reading", old.End, len(old.Lanes), len(old.Bands))
	}
}

// drawMultiset returns the multiset of one model's draws, keyed by
// (kind, lane, t, line text) — the identity a draw keeps whatever arm drew
// it. t is the draw's start time (Mark.T, Band.From, Inc.From, Op.From,
// Seg.T) and the line text is the model's trace line at the draw's Line.
func drawMultiset(m *Model) map[string]int {
	out := map[string]int{}
	add := func(kind string, lane int, t int64, line int) {
		text := ""
		if line >= 0 && line < len(m.Lines) {
			text = m.Lines[line]
		}
		out[fmt.Sprintf("%s lane=%d t=%d line=%q", kind, lane, t, text)]++
	}
	for _, x := range m.Marks {
		add("mark "+x.Kind, x.Lane, x.T, x.Line)
	}
	for _, x := range m.Bands {
		add("band "+x.Kind, x.Lane, x.From, x.Line)
	}
	for _, x := range m.Incs {
		add("inc", x.Lane, x.From, x.Line)
	}
	for _, x := range m.Ops {
		add("op "+x.Status, x.Lane, x.From, x.Line)
	}
	for _, x := range m.Segs {
		add("seg", x.From, x.T, x.Line)
	}
	return out
}

// drawExtra returns the keys of a that the multiset b does not cover (a
// minus b, clamped at 0): empty exactly when a is a sub-multiset of b.
func drawExtra(a, b map[string]int) []string {
	var out []string
	for k, n := range a {
		for i := 0; i < n-b[k]; i++ {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// TestParsePrefixMutationsMatchFieldsReader mutates the prefix the regex
// reader matched — the time, the one space, the who and the pad — of real
// corpus lines: at every prefix position it inserts, or replaces, one byte
// of the whitespace alphabet the two readers could disagree on (\t \v \f
// \r), plus a space and an x as controls, and — the round-2 review's
// two-byte class — the two-byte sequence <ws>x for each of \t \v \f \r,
// inserted, or replacing one or two bytes, at every position and across
// the pad (replacing a pad space with <ws>x is the class's shape: the who
// grows past the %-5s width, one delimiter space stays, and the two
// readings of the who disagree).
// Whatever trace.Parse makes of the mutated line, the readers must agree on
// the end time; the new reader's draws must be a sub-multiset of the old
// reader's, keyed by (kind, lane, t, line text) — it never draws where the
// old one did not, and never draws a draw the old one did not draw — and
// they must agree on the lane map and the server count, except when the
// mutated line is invariant 5's deliberate class — the strict reader
// refuses it, or its two readings of the who disagree, and it draws nothing
// where the old reader's loose \s* or prefix match still drew — and there
// the test still pins that the strict reader drew nothing. Fixed iteration
// order over files, lines, positions and bytes; no randomness. At most six
// matching lines per file keeps the walk inside its budget.
func TestParsePrefixMutationsMatchFieldsReader(t *testing.T) {
	const mut = "\t\v\f\r x"
	const mut2 = "\t\v\f\r"
	drew := func(m *Model) bool {
		return len(m.Marks)+len(m.Bands)+len(m.Ops)+len(m.Segs)+len(m.Incs) > 0
	}
	files, lines, checked, two, gate := 0, 0, 0, 0, 0
	for _, p := range traceFiles(t) {
		text := strings.TrimRight(string(readTraceFile(t, p)), "\n")
		if text == "" {
			continue
		}
		files++
		per := 0
		for _, line := range strings.Split(text, "\n") {
			if per >= 6 {
				break
			}
			g := oldReLine.FindStringSubmatchIndex(line)
			if g == nil {
				continue // not a line the regex reader matched: no prefix to mutate
			}
			per, lines = per+1, lines+1
			prefix := line[:g[8]] // time, one space, who, pad: the pad is where the two-byte class lives
			rest := line[g[8]:]
			mutate := func(head string, twoB bool) {
				mutated := head + rest
				tr := []byte(mutated + "\n")
				// The new model without its guest marks: the old reader never
				// drew them, so "a sub-multiset of the old draws" is stated on
				// what both draw.
				mo, mn := parseFields(tr, "mut"), withoutGuestMarks(Parse(tr, "mut"))
				checked++
				if twoB {
					if ln := trace.Parse(mutated); ln.Kind == trace.Host || ln.Kind == trace.Guest {
						if _, w, ok := timedPrefix(mutated); ok && ln.Pre.Who != w {
							gate++ // the two-byte mutation reaches the who-disagreement gate
						}
					}
				}
				if mo.End != mn.End {
					t.Fatalf("%s: %q: end %d, want the old reader's %d", filepath.Base(p), mutated, mn.End, mo.End)
				}
				if extra := drawExtra(drawMultiset(mn), drawMultiset(mo)); len(extra) > 0 {
					t.Fatalf("%s: %q: the strict reader drew where the old one did not: %v", filepath.Base(p), mutated, extra)
				}
				if drew(mo) && !drew(mn) {
					// invariant 5's class: a refused or gated line draws
					// nothing; the lanes may differ (the old reader's loose
					// match gave one), so only the draws were compared.
				} else if len(mo.Lanes) != len(mn.Lanes) || mo.Checks.Servers != mn.Checks.Servers {
					t.Fatalf("%s: %q: lanes %d vs %d, servers %d vs %d", filepath.Base(p), mutated, len(mn.Lanes), len(mo.Lanes), mn.Checks.Servers, mo.Checks.Servers)
				} else {
					for i := range mo.Lanes {
						if mo.Lanes[i] != mn.Lanes[i] {
							t.Fatalf("%s: %q: lane %d %+v vs %+v", filepath.Base(p), mutated, i, mn.Lanes[i], mo.Lanes[i])
						}
					}
				}
			}
			for pos := 0; pos <= len(prefix); pos++ {
				for _, c := range mut {
					mutate(prefix[:pos]+string(c)+prefix[pos:], false)
					if pos < len(prefix) {
						mutate(prefix[:pos]+string(c)+prefix[pos+1:], false)
					}
				}
				for _, c := range mut2 {
					tok := string(c) + "x"
					mutate(prefix[:pos]+tok+prefix[pos:], true) // inserted
					two++
					if pos < len(prefix) {
						mutate(prefix[:pos]+tok+prefix[pos+1:], true) // replacing one byte: a pad space to <ws>x is the class's shape
						two++
					}
					if pos+1 < len(prefix) {
						mutate(prefix[:pos]+tok+prefix[pos+2:], true) // replacing two bytes
						two++
					}
				}
			}
		}
	}
	if lines == 0 {
		t.Fatal("the corpus walk matched no line the regex reader reads")
	}
	if two == 0 {
		t.Fatal("the walk ran no two-byte mutation")
	}
	if gate == 0 {
		t.Fatal("no two-byte mutation reached the who-disagreement class")
	}
	t.Logf("%d trace files, %d matching lines, %d mutated lines all compared (%d two-byte, %d at the who gate)", files, lines, checked, two, gate)
}
