package coverage

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
	"go.escoza.com/mangosim/trace"
)

// The step-10 differential guard: Analyze reads every line through
// trace.Parse (the strict reader of the shapes host/sim.go tracef prints);
// analyzeFields below is the previous reader, which split lines with
// strings.Fields, took any third field "|" as the guest separator and read
// the who with its own loose parseWhoFields. The two must agree on every
// real recorded trace (they do: the host prints every line either in the
// exact shape trace.Parse accepts, or as the output of a spawned child,
// "<node>/p<pid> | message" (host/proc.go:420), which Parse refuses and
// which the old reader also ignored — its who is no node name, so the line
// was skipped), and they differ by design on malformed prefixes, which the
// hand rows in TestAnalyzeLineShapes pin: a malformed line counts for
// nothing under the new reader. A host message Parse accepts is normalised
// (strings.Join(strings.Fields(...), " ")) to the form the old reader
// compared, so spacing quirks a real writer could leave behind — a double
// space, a tab, a trailing space, a trailing \r — read exactly as the old
// reader read them; the hand rows pin those too.

// parseWhoFields is the old parseWho, Analyze's previous who parse: an "n",
// then anything strconv.Atoi takes before the dot, then anything it takes
// after — signs, leading zeros, values past an int32.
func parseWhoFields(who string) (string, int, bool) {
	if len(who) < 4 || who[0] != 'n' {
		return "", 0, false
	}
	a, b, ok := strings.Cut(who, ".")
	if !ok {
		return "", 0, false
	}
	if _, err := strconv.Atoi(a[1:]); err != nil {
		return "", 0, false
	}
	inc, err := strconv.Atoi(b)
	if err != nil {
		return "", 0, false
	}
	return a, inc, true
}

// analyzeFields is Analyze as it was before it read through trace.Parse:
// the strings.Fields reader, kept only for the differential tests below. It
// shares guestLine, field, isWord and hostKind with the new reader, so the
// comparison is only how a line is read and who is parsed.
func analyzeFields(tr []byte) Set {
	s := Set{}
	nodes := map[string]*node{}
	get := func(name string, inc int) *node {
		n := nodes[name]
		if n == nil {
			n = &node{inc: inc, role: "init"}
			nodes[name] = n
		}
		return n
	}
	state := func(name string, n *node) {
		s["st:"+name+":"+n.role+":"+strconv.Itoa(n.term)] = struct{}{}
	}
	prev := ""
	fault := func(name, kind string, n *node) {
		role := "-"
		if n != nil {
			role = n.role
		}
		s["ft:"+name+":"+kind+":"+role] = struct{}{}
		if prev != "" {
			s["sq:"+prev+">"+kind] = struct{}{}
		}
		prev = kind
	}
	for _, l := range bytes.Split(tr, []byte("\n")) {
		f := strings.Fields(string(l))
		if len(f) < 3 || !strings.Contains(f[0], ".") {
			continue
		}
		who := f[1]
		name, inc, isNode := parseWhoFields(who)
		if f[2] == "|" {
			if !isNode {
				continue
			}
			n := get(name, inc)
			if inc > n.inc { // a restarted node: a new process, role unknown
				n.inc, n.role = inc, "init"
				state(name, n)
			}
			// The same stale test as Analyze, so the two readers differ only
			// in how they read a line and parse a who, as this guard states.
			stale := inc < n.inc
			guestLine(s, name, n, f[3:], stale, state)
			continue
		}
		msg := strings.Join(f[2:], " ")
		if isNode {
			n := get(name, inc)
			if msg == "KILL (after fsync)" { // a deferred kill's death: counted at its "KILL (deferred: ...)" line
				n.role = "down"
				state(name, n)
				continue
			}
			kind := hostKind(msg)
			if kind == "" {
				continue
			}
			fault(name, kind, n)
			if kind == "power-loss" || kind == "kill" && msg != "KILL (deferred: fsync in progress)" { // deferred: up until its death line
				n.role = "down"
				state(name, n)
			}
			continue
		}
		if who == "net" {
			switch {
			case strings.HasPrefix(msg, "held ") && strings.Contains(msg, " by partition") && len(f) > 4:
				src, _, _ := strings.Cut(f[4], "->")
				fault(src, "partition-held", nodes[src])
			case strings.HasPrefix(msg, "conn=") && strings.HasSuffix(msg, "(partition)") && strings.Contains(msg, " DROP "):
				fault("net", "partition-drop", nil)
			case strings.HasPrefix(msg, "conn=") && strings.Contains(msg, " LOST "):
				fault("net", "msg-lost", nil)
			case strings.HasPrefix(msg, "conn=") && strings.HasSuffix(msg, " RESET fault"):
				fault("net", "reset", nil)
			}
		}
	}
	return s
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
	exporttree.Floor(t, len(out), 80, 45, "trace files under testdata")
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

// parsesAnyLine reports whether any line of tr parses as a Guest or Host
// line: the vacuous-run guard of TestAnalyzeMatchesFieldsReaderOnTestdata
// (a trace that decodes to nothing — a .gz read raw — agrees with itself).
func parsesAnyLine(tr []byte) bool {
	for _, l := range bytes.Split(tr, []byte("\n")) {
		switch trace.Parse(string(l)).Kind {
		case trace.Guest, trace.Host:
			return true
		}
	}
	return false
}

// The new Analyze (trace.Parse per line) and the old fields-based reader
// agree on every recorded trace in the repo's testdata: the same key set.
// A difference here means a real host line shape the strict reader refuses:
// report the file and the line, do not adjust either reader to hide it.
// Every file must also decode to a real trace — at least one Guest or Host
// line — so a trace read as raw bytes (a .gz that was not decompressed)
// cannot pass vacuously.
func TestAnalyzeMatchesFieldsReaderOnTestdata(t *testing.T) {
	files := traceFiles(t)
	decoded := 0
	for _, p := range files {
		tr := readTraceFile(t, p)
		old, newc := analyzeFields(tr), Analyze(tr)
		if !parsesAnyLine(tr) {
			t.Errorf("%s: no Guest or Host line in %d bytes of trace; the file did not decode", p, len(tr))
			return
		}
		decoded++
		if !slices.Equal(old.Keys(), newc.Keys()) {
			t.Errorf("%s: fields reader %v, trace.Parse %v", p, old.Keys(), newc.Keys())
			return
		}
	}
	t.Logf("%d trace files, all equal; %d decoded to a real trace", len(files), decoded)
}

// The line shapes where the strict reader and the fields reader differ by
// design, and the shapes that must not differ: a line whose prefix is not
// exactly as tracef prints it (" | " one byte off, a time of another
// fraction width, a who that is not a node name, a first word that is no
// host word) is refused, so it claims nothing; a message-side spacing
// quirk the strict reader accepts (a double space, a tab, a trailing space
// or \r inside an exact-match or suffix-match message) is normalised to
// the single-spaced form, so it reads exactly as the old reader read it.
// diff names the designed difference; an empty diff means the row must read
// the same both ways.
func TestAnalyzeLineShapes(t *testing.T) {
	for _, c := range []struct {
		name  string   // the row's name
		lines []string // the trace's lines
		want  []string // Analyze(tr).Keys(), sorted
		diff  string   // "" = the fields reader returns the same; else the designed difference
	}{
		{"empty line", []string{""}, []string{}, ""},
		{"two words", []string{"seed 7"}, []string{}, ""},
		{"guest, empty message", []string{"1.000000000 n1.0  | "}, []string{}, ""},
		{"guest, message holds a bar", []string{"1.000000000 n1.0  | | x"}, []string{}, ""},
		{"guest mark", []string{"1.000000000 n1.0  | put k0"}, []string{"mk:put"}, ""},
		{"guest non-word first word", []string{"1.000000000 n1.0  | 3x y"}, []string{}, ""},
		{"event", []string{"1.000000000 n3.0  | EV effect id=x"}, []string{"ev:effect"}, ""},
		{"restart emits the init state", []string{
			"1.000000000 n1.0  | put k0", "1.500000000 n1.1  | put k0",
		}, []string{"mk:put", "st:n1:init:0"}, ""},
		{"same incarnation twice (no restart)", []string{
			"1.000000000 n1.0  | put k0", "2.000000000 n1.0  | put k0",
		}, []string{"mk:put"}, ""},
		{"older incarnation after a newer one (no restart)", []string{
			"1.000000000 n1.1  | put k0", "2.000000000 n1.0  | put k0",
		}, []string{"mk:put"}, ""},
		{"raft candidate state with a double space", []string{
			`0.400000000 n0.0  | raft: [INFO]  raft: entering candidate state: node="Node at n0:7000 [Candidate]" term=2`,
		}, []string{"mk:raft:entering candidate state", "st:n0:candidate:2"}, ""},
		{"LEADER", []string{"0.461955178 n0.0  | LEADER 2"}, []string{"mk:LEADER", "st:n0:leader:2"}, ""},
		{"host kill", []string{"2.000000000 n0.0  KILL"}, []string{"ft:n0:kill:init", "st:n0:down:0"}, ""},
		{"host power loss", []string{"2.000000000 n1.0  KILL (power loss)"},
			[]string{"ft:n1:power-loss:init", "st:n1:down:0"}, ""},
		{"deferred kill ends at KILL (after fsync)", []string{
			"1.000000000 n0.0  KILL (deferred: fsync in progress)", "2.000000000 n0.0  KILL (after fsync)",
		}, []string{"ft:n0:kill:init", "st:n0:down:0"}, ""},
		{"disk error", []string{"3.000000000 n0.0  disk: EIO read ino=7"}, []string{"ft:n0:disk-error:init"}, ""},
		{"host pause", []string{"2.100000000 n1.0  PAUSE until 3.1s"}, []string{"ft:n1:pause:init"}, ""},
		{"net held, source node known", []string{
			"0.500000000 n0.0  | put k0", "1.000000000 net   held seg n0->n2 by partition until 2.5s",
		}, []string{"ft:n0:partition-held:init", "mk:put"}, ""},
		{"net partition drop", []string{"1.000000000 net   conn=3 DROP seg (partition)"},
			[]string{"ft:net:partition-drop:-"}, ""},
		{"net message lost", []string{"1.000000000 net   conn=4 LOST seg (in flight)"},
			[]string{"ft:net:msg-lost:-"}, ""},
		{"net reset", []string{"1.000000000 net   conn=5 RESET fault"}, []string{"ft:net:reset:-"}, ""},
		{"child process line counts for nothing", []string{
			"0.100000000 n0.0  | put k0", "0.200000000 n0.0/p4 | FINAL from-a-child",
		}, []string{"mk:put"}, ""},
		{"child who but no bar (not traced output)", []string{"1.000000000 n0.0/p4 xyz"}, []string{}, ""},
		{"who with a slash but not a node", []string{"1.000000000 x/p4 | m"}, []string{}, ""},
		{"child line, time fraction of 8 digits", []string{"1.20000000 n0.0/p4 | x"}, []string{}, ""},
		{"who not a node name", []string{"1.000000000 sim   | x"}, []string{}, ""},
		{"separator one byte off (pad short)", []string{"17.000000000 n3.0 | CLIENT DONE ops=40"},
			[]string{}, "the fields reader takes the line: mk:CLIENT"},
		{"separator one byte off (pad long)", []string{"17.000000000 n3.0   | CLIENT DONE ops=40"},
			[]string{}, "the fields reader takes the line: mk:CLIENT"},
		{"time fraction of 8 digits", []string{"1.20000000 n3.0  | x"},
			[]string{}, "the fields reader takes the loose time: mk:x"},
		{"garbage time with a dot", []string{"x.y n1.0 | put k0"},
			[]string{}, "the fields reader takes the loose time: mk:put"},
		{"first word that is no host word", []string{"1.000000000 n0.0  KIL"},
			[]string{}, "the fields reader guesses a fault kind: ft:n0:kil:init"},
		{"two-byte host word with a bar in the message", []string{"1.000000000 n0.0  FS READ-ONLY until 5 | note"},
			[]string{}, "the fields reader counts the fault: ft:n0:fs-read-only:init"},
		{"trailing space on the death line", []string{"2.000000000 n0.0  KILL (after fsync) "},
			[]string{"st:n0:down:0"}, ""},
		{"CRLF guest line", []string{"1.000000000 n1.0  | put k0\r"}, []string{"mk:put"}, ""},
		{"CRLF on a suffix-match net line", []string{"1.000000000 net   conn=3 DROP seg (partition)\r"},
			[]string{"ft:net:partition-drop:-"}, ""},
		{"double space inside an exact-match message", []string{"2.000000000 n0.0  KILL  (power loss)"},
			[]string{"ft:n0:power-loss:init", "st:n0:down:0"}, ""},
		{"double space in the deferred-kill message", []string{"1.000000000 n0.0  KILL (deferred:  fsync in progress)"},
			[]string{"ft:n0:kill:init"}, ""},
		{"CRLF on the death line", []string{"2.000000000 n0.0  KILL (after fsync)\r"},
			[]string{"st:n0:down:0"}, ""},
		{"double space in a suffix-match net message", []string{"1.000000000 net   conn=3 RESET  fault"},
			[]string{"ft:net:reset:-"}, ""},
		{"tab in a suffix-match net message", []string{"1.000000000 net   conn=4 LOST\tseg"},
			[]string{"ft:net:msg-lost:-"}, ""},
		{"fault between a deferred kill and its death line", []string{
			"1.000000000 n0.0  KILL (deferred: fsync in progress)",
			"2.000000000 n0.0  PAUSE until 2.000000000s",
			"3.000000000 n0.0  KILL (after fsync)",
		}, []string{"ft:n0:kill:init", "ft:n0:pause:init", "sq:kill>pause", "st:n0:down:0"}, ""},
	} {
		tr := []byte(strings.Join(c.lines, "\n") + "\n")
		got := Analyze(tr).Keys()
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
		old := analyzeFields(tr).Keys()
		if (c.diff == "") != slices.Equal(got, old) {
			if c.diff == "" {
				t.Errorf("%s: the fields reader disagrees (%v) where the two agree by design", c.name, old)
			} else {
				t.Errorf("%s: the fields reader agrees (%v) where the row says the readers differ: %s", c.name, old, c.diff)
			}
		}
	}
}

// A child process's output line ("<node>/p<pid> | message", host/proc.go:420
// and the fixture in host/hostbughunt_test.go) counts for nothing: ParseWho
// refuses the child's name, and the old fields reader also skipped the line
// (its who is no node name). The child's FINAL must neither replace its
// node's keys nor add its own — the bug host/hostbughunt_test.go pins for
// finals, read here off Analyze.
func TestAnalyzeChildProcessOutput(t *testing.T) {
	tr := []byte("0.100000000 n0.0  | FINAL a\n" +
		"0.200000000 n0.0/p4 | FINAL from-a-child\n" +
		"0.300000000 n1.0  | FINAL a\n")
	want := []string{"mk:FINAL"}
	if got := Analyze(tr).Keys(); !slices.Equal(got, want) {
		t.Fatalf("Analyze = %v, want %v", got, want)
	}
	if got := analyzeFields(tr).Keys(); !slices.Equal(got, want) {
		t.Fatalf("the old fields reader = %v, want the same %v (the child line must count for nothing as it did)", got, want)
	}
}
