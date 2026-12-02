// Package viewer turns a mangosim trace (the text written by host.Result.Trace)
// into one self-contained HTML file: node lanes, network segments, faults and
// invariant hits, with click-through to the trace line. The file has inline
// CSS and JS and makes no network requests.
//
// The viewer reads only the trace. It has no invariant logic of its own: it
// runs checker.Check (the same call raftsim makes) on the trace and renders
// every violation it reports. Each violation is mapped to the trace lines it
// is about (the LEADER, APPEND, APPLY or LOG lines involved) where the trace
// says which; a violation that names no line, such as "history is not
// linearizable", is listed without highlights. The page always says which
// checks ran and what their warnings were; it never shows a bare "clean".
//
// What must stay true of this package: SPEC.md in this directory.
package viewer

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/trace"
)

//go:embed template.html
var tmpl string

// Model is everything the page needs. It is embedded as JSON.
type Model struct {
	Title  string   `json:"title"`  // page title, e.g. the trace file name
	Lines  []string `json:"lines"`  // raw trace lines; index = 0-based line number used by every Line field
	Lanes  []Lane   `json:"lanes"`  // one per node id, index = node id
	End    int64    `json:"end"`    // ns
	Incs   []Inc    `json:"incs"`   // node incarnations, in spawn order
	Bands  []Band   `json:"bands"`  // fault intervals, in trace order
	Segs   []Seg    `json:"segs"`   // delivered network segments, in trace order
	Marks  []Mark   `json:"marks"`  // point events, in trace order
	Ops    []Op     `json:"ops"`    // client ops, in invocation order
	Hits   []Hit    `json:"hits"`   // checker violations, in checker order; empty = none found
	Groups []Group  `json:"groups"` // Hits merged by kind, term and consecutive index
	// Header is the "# mangosim-trace-header" line that host.Header writes in
	// front of a trace file, if there is one. The line stays in Lines, so
	// line numbers match the file.
	Header *Header `json:"header,omitempty"`
	// Checks says what checker.Check did, so that an empty Hits list is
	// never mistaken for "everything was verified".
	Checks Checks `json:"checks"`
}

// Checks is the outcome of the checker run behind the hits.
type Checks struct {
	Ran      []string `json:"ran"`      // the classes checker.Check covers
	Servers  int      `json:"servers"`  // raft servers assumed (the client is the next node)
	Summary  string   `json:"summary"`  // checker.Report.Summary without the violations
	Warnings []string `json:"warnings"` // checker.Report.Warnings: checks that could not run fully
	Events   string   `json:"events"`   // what raft events the trace had
	Verified bool     `json:"verified"` // true only when the trace had raft events to check
	// Inconclusive: the invariant kit could not read or decide part of the
	// trace (its warnings say what). The verdict is then not "clean".
	Inconclusive bool `json:"inconclusive,omitempty"`
}

// Header mirrors the fields of host.Header that the page shows.
type Header struct {
	GuestSHA256 string   `json:"guest_sha256"`           // sha256 of the guest wasm, hex
	Host        string   `json:"host"`                   // vcs revision of the host binary, "+dirty" if modified
	Go          string   `json:"go"`                     // Go toolchain that built the host
	Seed        uint64   `json:"seed"`                   // run seed
	Args        []string `json:"args"`                   // CLI args that produced the run
	TraceSHA256 string   `json:"trace_sha256,omitempty"` // sha256 of the body after the header line; "" = not recorded
}

const headerPrefix = "# mangosim-trace-header "

// Lane is one node. Client lanes carry the porcupine history ("H" lines).
type Lane struct {
	Name   string `json:"name"`             // "n<N>", N = node id
	Client bool   `json:"client,omitempty"` // true: the lane has H (client history) lines
}

// Inc is one incarnation of a node (n2.0, n2.1, ...), from spawn to exit.
type Inc struct {
	Lane int    `json:"lane"` // lane index
	Name string `json:"name"` // "n<N>.<incarnation>"
	From int64  `json:"from"` // virtual ns of the spawn line
	To   int64  `json:"to"`   // virtual ns of the exit line; -1 = no exit seen
	Line int    `json:"line"` // 0-based trace line of the spawn
}

// Band is a time interval on a lane: a partition, an isolated leader, a
// paused or killed node.
type Band struct {
	Lane  int    `json:"lane"`  // lane index
	Kind  string `json:"kind"`  // partition, oneway, isolate, pause, down
	From  int64  `json:"from"`  // virtual ns, start
	To    int64  `json:"to"`    // virtual ns, end; -1 = until the node respawns
	Label string `json:"label"` // text shown on the band
	Line  int    `json:"line"`  // 0-based trace line that planned or caused it
}

// Seg is one delivered TCP segment: Line is the trace line of the delivery.
type Seg struct {
	T    int64 `json:"t"` // virtual ns of the delivery
	From int   `json:"f"` // sender lane
	To   int   `json:"o"` // receiver lane
	Line int   `json:"l"` // 0-based trace line of the delivery
}

// Mark is a point event on a lane (Lane -1: the network).
type Mark struct {
	T    int64  `json:"t"`             // virtual ns
	Lane int    `json:"lane"`          // lane index; -1 = the network
	Kind string `json:"k"`             // leader, append, apply, fault, warn
	Line int    `json:"l"`             // 0-based trace line
	Idx  uint64 `json:"i,omitempty"`   // raft log index (append, apply); 0 = none
	Term uint64 `json:"m,omitempty"`   // raft term (leader, append, apply); 0 = none
	Hit  bool   `json:"hit,omitempty"` // true: on a line a checker hit points to
}

// Op is a client operation, from invocation to its outcome.
type Op struct {
	Lane   int    `json:"lane"`  // client lane index
	From   int64  `json:"from"`  // virtual ns of the H inv line
	To     int64  `json:"to"`    // virtual ns of the outcome line; -1 = pending
	Line   int    `json:"l"`     // 0-based trace line of the H inv
	Status string `json:"s"`     // ok, fail, info, pending
	Label  string `json:"label"` // op text: "put <key> <val>" or "get <key> <mode>"
}

// Hit is one invariant violation found in the trace. Lines are the 0-based
// trace lines involved: every APPEND of the offending (index, term), or both
// LEADER lines.
type Hit struct {
	Kind  string `json:"kind"`            // violation class, the text before the first ":"
	Msg   string `json:"msg"`             // the checker violation line, verbatim
	T     int64  `json:"t"`               // virtual ns of Line; 0 = no line
	Line  int    `json:"line"`            // first of Lines; -1 = the violation names no trace line
	Lines []int  `json:"lines"`           // 0-based trace lines involved; empty = none
	Index uint64 `json:"index,omitempty"` // raft log index it is about; 0 = none
	Term  uint64 `json:"term"`            // raft term it is about; 0 = none
}

// Group merges hits of one kind and term at consecutive indexes, such as
// log matching at (131-133, t4).
type Group struct {
	Kind  string `json:"kind"`           // violation class
	From  uint64 `json:"from,omitempty"` // first log index of the run; 0 = no index
	To    uint64 `json:"to,omitempty"`   // last log index of the run; 0 = no index
	Term  uint64 `json:"term"`           // raft term; 0 = none
	Label string `json:"label"`          // display text, e.g. "log matching (131-133, t4)"
	T0    int64  `json:"t0"`             // virtual ns of the first line; 0 = no lines
	T1    int64  `json:"t1"`             // virtual ns of the last line; 0 = no lines
	Lines []int  `json:"lines"`          // sorted, deduplicated 0-based trace lines of all merged hits
}

var (
	reDial   = regexp.MustCompile(`^dial n(\d+):\d+ conn=(\d+)`)
	reDeliv  = regexp.MustCompile(`^conn=(\d+) deliver \d+B \w+ to n(\d+)\.\d+`)
	rePart   = regexp.MustCompile(`^plan partition \[([0-9 ]*)\] (\S+)\.\.(\S+)$`)
	reOneWay = regexp.MustCompile(`^plan one-way partition n(\d+)->\* (\S+)\.\.(\S+)$`)
	reIso    = regexp.MustCompile(`^isolate-leader n(\d+) oneway=(\w+) until (\S+)$`)
	rePause  = regexp.MustCompile(`^PAUSE until (\S+)$`)
)

// Parse builds the model from a trace. Every line is read through
// trace.Parse; the message-level shapes (dial, deliver, plan, the guest's
// ops) stay this package's regexes. A line that is not in tracef's exact
// shape — or whose two readings of the who disagree (timedPrefix's token is
// a proper prefix of trace.Parse's Pre.Who) — draws nothing, but every
// timed line — whatever Kind trace.Parse made of it — counts for the end
// time and the lane map with the regex reader's prefix semantics
// (timedPrefix).
func Parse(tr []byte, title string) *Model {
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
	dumpLines := map[int]int{}             // node -> its latest DUMP line; absent = the node did not dump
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

	var last int64
	for li, line := range m.Lines {
		ln := trace.Parse(line)
		// Every timed line — whatever Kind trace.Parse made of it — counts
		// for the end time and, when its who is a node name, for the lane
		// map, with the regex reader's prefix semantics (timedPrefix);
		// drawing is left to the Host and Guest cases below.
		t, who, ok := timedPrefix(line)
		if !ok {
			continue
		}
		last = t
		lane := -1
		if node, _, ok := trace.ParseWho(who); ok {
			lane = node
			needLane(lane)
		}
		mark := func(k string) *Mark {
			m.Marks = append(m.Marks, Mark{T: t, Lane: lane, Kind: k, Line: li})
			return &m.Marks[len(m.Marks)-1]
		}
		if ln.Kind != trace.Host && ln.Kind != trace.Guest {
			continue // refused or untimed: the end time and the lane map only
		}
		if ln.Pre.Who != who {
			// The two readings of the who disagree: the who holds a \t, \f
			// or \r before a non-space byte, so timedPrefix's token (the run
			// outside \s) is a proper prefix of trace.Parse's (cut at the
			// first space), e.g. "n0.0" of "n0.0\tz". The message belongs to
			// a who the regex reader never saw, so the line draws nothing —
			// invariant 5's deliberate class; it already counted for the end
			// time and the lanes above.
			continue
		}
		msg, host, guest := ln.Msg, ln.Kind == trace.Host, ln.Kind == trace.Guest

		switch {
		case guest && strings.HasSuffix(msg, "refused"):
			// The old fault case sat in front of the op switch and its
			// message still held "| ", so it caught guest lines too.
			mark("fault")
		case guest:
			f := strings.Fields(msg)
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
						if idx := num(f[3]); idx > 0 {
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
				term := num(f[1])
				mark("leader").Term = term
				leaderLines[term] = append(leaderLines[term], li)
				nLeader++
			case "APPEND":
				if len(f) < 5 {
					continue
				}
				k := key{num(f[1]), num(f[2])}
				mk := mark("append")
				mk.Idx, mk.Term = k[0], k[1]
				appendLines[k] = append(appendLines[k], li)
				appendAt[k[0]] = append(appendAt[k[0]], li)
				nAppend++
			case "APPLY":
				if len(f) < 4 {
					continue
				}
				idx, term := num(f[1]), num(f[2])
				mk := mark("apply")
				mk.Idx, mk.Term = idx, term
				applyLines[idx] = append(applyLines[idx], li)
				nApply++
			case "CHAIN":
				if len(f) >= 3 {
					chainLines[num(f[1])] = append(chainLines[num(f[1])], li)
				}
			case "DUMP":
				logLines[lane] = map[uint64][]int{}
				dumpLines[lane] = li
				nDump++
			case "LOG":
				if len(f) >= 5 && logLines[lane] != nil {
					logLines[lane][num(f[1])] = append(logLines[lane][num(f[1])], li)
				}
			default:
				if strings.Contains(msg, "[WARN]") || strings.Contains(msg, "[ERROR]") {
					mark("warn")
				}
			}
		case host && who == "sim":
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
		case host && who == "net":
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
		case host && lane >= 0 && msg == "spawn":
			incIdx[who] = len(m.Incs)
			m.Incs = append(m.Incs, Inc{Lane: lane, Name: who, From: t, To: -1, Line: li})
			if bi, ok := openDown[lane]; ok {
				m.Bands[bi].To = t
				delete(openDown, lane)
			}
		case host && lane >= 0 && strings.HasPrefix(msg, "exit "):
			if i, ok := incIdx[who]; ok {
				m.Incs[i].To = t
			}
		case host && lane >= 0 && strings.HasPrefix(msg, "KILL"):
			mark("fault")
			if msg == "KILL (power loss, process down)" || trace.IsKillDeferred(msg) {
				// Deferred kill (host/sim.go kill): the band opens at the later
				// trace.KillAfter line; a power loss on an already-down
				// process adds only the mark above (SPEC appendix, faults).
				continue
			}
			label := "killed"
			if strings.Contains(msg, "power loss") {
				label = "power loss"
			}
			openDown[lane] = len(m.Bands)
			m.Bands = append(m.Bands, Band{Lane: lane, Kind: "down", From: t, To: -1, Label: label, Line: li})
		case host && lane >= 0 && rePause.MatchString(msg):
			p := rePause.FindStringSubmatch(msg)
			mark("fault")
			m.Bands = append(m.Bands, Band{Lane: lane, Kind: "pause", From: t, To: dur(p[1]), Label: "paused", Line: li})
		case host && lane >= 0 && (strings.HasPrefix(msg, "CLOCK STEP") || strings.HasPrefix(msg, "disk crash") ||
			strings.HasPrefix(msg, "disk: fsync") || strings.HasSuffix(msg, "refused")):
			mark("fault")
		case host && lane >= 0 && strings.HasPrefix(msg, "dial "):
			if d := reDial.FindStringSubmatch(msg); d != nil {
				l, _ := strconv.Atoi(d[1])
				c, _ := strconv.Atoi(d[2])
				conns[c] = [2]int{lane, l}
				needLane(l)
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
		applies:   applyLines, chains: chainLines, acks: ackLines, logs: logLines, dumps: dumpLines}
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
	// The page iterates every list; JSON null would break it.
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
	return m
}

// timedPrefix reads the prefix every timed line shares, whatever trace.Parse
// made of the rest of it: a "%d.%09d" time (ParseTime), exactly one space,
// then the who — the run of bytes outside the regex reader's \s. That set is
// exactly " \t\n\f\r": Go regexp's \s is [\t\n\f\r ] (a \v is NOT whitespace
// there, so it stays inside the who, as the old \S+ took it), which is why
// this function re-reads the prefix instead of taking trace.Parse's Pre.Who —
// that one is cut at the first space only, so a who holding \t, \r, \f or \v
// would give a different lane or end time. A line with this prefix counts for
// the end time and, when ParseWho accepts the who, for the lane map, exactly
// as the regex reader counted it; ok is false for every line the old reader
// skipped too (including a who past int32, which it clamped, and seconds
// past the int64 ns range, which it wrapped; no recorded trace holds either).
func timedPrefix(line string) (t int64, who string, ok bool) {
	const ws = " \t\n\f\r" // Go regexp \s; \v is not in it
	ts, rest, _ := strings.Cut(line, " ")
	if t, ok = trace.ParseTime(ts); !ok || rest == "" || strings.IndexByte(ws, rest[0]) >= 0 {
		return 0, "", false
	}
	if i := strings.IndexAny(rest, ws); i >= 0 {
		rest = rest[:i]
	}
	return t, rest, true
}

// ranChecks lists the check classes of rules, in order.
func ranChecks() []string {
	var out []string
	for _, r := range rules {
		if r.ran != "" {
			out = append(out, r.ran)
		}
	}
	return out
}

// lineTime is the timed prefix's time (timedPrefix); it is only called on
// lines the loop matched, so ok is always true in practice.
func (m *Model) lineTime(i int) int64 {
	if t, _, ok := timedPrefix(m.Lines[i]); ok {
		return t
	}
	return 0
}

// locRule localizes one violation format of the checker. rules is the single
// table the viewer uses for both the hits and the list of checks it says it
// ran; TestEveryViolationFormatLocalized derives the checker's formats from
// checker/checker.go and fails when one has no rule here.
type locRule struct {
	class string         // checker.Class of the violations the rule matches
	ran   string         // label in Checks.Ran; "" = the class is already listed by an earlier rule
	re    *regexp.Regexp // matches the violation text
	// find fills h (Index, Term, Kind) from the match g and returns the trace
	// lines the violation is about. nil: the class cannot be localized.
	find func(l localizer, g []string, h *Hit) []int
}

func num(s string) uint64 { v, _ := strconv.ParseUint(s, 10, 64); return v }
func nodeID(s string) int { v, _ := strconv.Atoi(s); return v }

func cat(a ...[]int) []int {
	var out []int
	for _, x := range a {
		out = append(out, x...)
	}
	return out
}

var rules = []locRule{
	{class: "linearizability", ran: "linearizability (porcupine)", re: regexp.MustCompile(`^linearizability:`)},
	{class: "election safety", ran: "election safety", re: regexp.MustCompile(`^election safety: term (\d+) won`),
		find: func(l localizer, g []string, h *Hit) []int { h.Term = num(g[1]); return l.leader[h.Term] }},
	{class: "state machine safety", ran: "state machine safety", re: regexp.MustCompile(`^state machine safety: index (\d+) applied`),
		find: func(l localizer, g []string, h *Hit) []int { h.Index = num(g[1]); return l.applies[h.Index] }},
	{class: "state machine chain", ran: "state machine chain", re: regexp.MustCompile(`^state machine chain: head after index (\d+) is`),
		find: func(l localizer, g []string, h *Hit) []int { h.Index = num(g[1]); return l.chains[h.Index] }},
	// The ACK line, plus whatever sits at that index instead: the APPEND
	// lines of any term and the entry in every node's final log, if any.
	{class: "acked write never applied", ran: "acked write never applied",
		re: regexp.MustCompile(`^acked write never applied: .* acknowledged at index (\d+), but`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Index = num(g[1])
			lines := cat(l.acks[h.Index], l.appendsAt(h.Index))
			for _, m := range l.logs {
				lines = append(lines, m[h.Index]...)
			}
			return lines
		}},
	{class: "acked write lost", ran: "acked write lost", re: regexp.MustCompile(`^acked write lost: .* acknowledged at index (\d+), but`),
		find: func(l localizer, g []string, h *Hit) []int { h.Index = num(g[1]); return l.applies[h.Index] }},
	{class: "acked write lost", re: regexp.MustCompile(`^acked write lost: .* at index (\d+)(?: was never logged)?, final log of n(\d+) has`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Index = num(g[1])
			return cat(l.logs[nodeID(g[2])][h.Index], l.applies[h.Index])
		}},
	{class: "log matching (stored entries)", ran: "log matching on every stored entry", re: regexp.MustCompile(`^log matching: entry \(index (\d+), term (\d+)\)`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Index, h.Term = num(g[1]), num(g[2])
			return l.appends(h.Index, h.Term)
		}},
	{class: "log matching (final logs)", ran: "log matching on final log dumps",
		re: regexp.MustCompile(`^log matching: n(\d+) and n(\d+) agree at index (\d+) \(t(\d+)\) but differ at (\d+)`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Kind = "log matching (final logs)"
			h.Index, h.Term = num(g[5]), 0
			var lines []int
			for _, nd := range []int{nodeID(g[1]), nodeID(g[2])} {
				lines = append(lines, l.logs[nd][num(g[5])]...)
				lines = append(lines, l.logs[nd][num(g[3])]...)
			}
			return lines
		}},
	{class: "committed entry lost", ran: "committed entry lost", re: regexp.MustCompile(`^committed entry lost: n(\d+) log has .* at committed index (\d+),`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Index = num(g[2])
			return cat(l.logs[nodeID(g[1])][h.Index], l.applies[h.Index])
		}},
	// The ACK line and each final dump the text names (a dump with no LOG
	// line has no other line to point at).
	{class: "acked write lost everywhere", ran: "acked write lost everywhere",
		re: regexp.MustCompile(`^acked write lost everywhere: .* acknowledged at index (\d+), but none of \d+ final logs holds index \d+ and no snapshot covers it \(([^)\[]*)\)`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Index = num(g[1])
			lines := append([]int(nil), l.acks[h.Index]...)
			for _, m := range reFinalDump.FindAllStringSubmatch(g[2], -1) {
				if d, ok := l.dumps[nodeID(m[1])]; ok {
					lines = append(lines, d)
				}
			}
			return lines
		}},
	// The APPLY lines at the index and the APPEND lines at it, of every
	// term (the one the text names and the ones before it, the bound).
	{class: "leader completeness", ran: "leader completeness",
		re: regexp.MustCompile(`^leader completeness: index (\d+) applied as \(t\d+,[^),]+\) by \S+, then stored as \(t(\d+),`),
		find: func(l localizer, g []string, h *Hit) []int {
			h.Index, h.Term = num(g[1]), num(g[2])
			return cat(l.applies[h.Index], l.appendsAt(h.Index))
		}},
}

// reFinalDump matches one dump of an "acked write lost everywhere" text: "n0 last=0 snap=0".
var reFinalDump = regexp.MustCompile(`\bn(\d+) last=\d+ snap=\d+`)

// localizer maps the text of a checker violation to the trace lines it is
// about. The checker reports strings, so this is where the viewer depends on
// their format; rules is the table and the tests pin it to the checker.
type localizer struct {
	leader    map[uint64][]int               // term -> LEADER lines
	appends   func(index, term uint64) []int // (index, term) -> APPEND lines
	appendsAt func(index uint64) []int       // index -> APPEND lines of every term
	applies   map[uint64][]int               // log index -> APPLY lines
	chains    map[uint64][]int               // log index -> CHAIN lines
	acks      map[uint64][]int               // log index -> "H ok" lines of puts acknowledged at it
	logs      map[int]map[uint64][]int       // node -> log index -> LOG lines of that node's latest dump
	dumps     map[int]int                    // node -> its latest DUMP line; absent = the node did not dump
}

// match returns the rule for msg and its submatches; nil if none matches.
func match(msg string) (*locRule, []string) {
	for i := range rules {
		if g := rules[i].re.FindStringSubmatch(msg); g != nil {
			return &rules[i], g
		}
	}
	return nil, nil
}

func (l localizer) hit(msg string) Hit {
	h := Hit{Msg: msg, Kind: msg}
	if i := strings.Index(msg, ":"); i > 0 {
		h.Kind = msg[:i]
	}
	var lines []int
	if r, g := match(msg); r != nil && r.find != nil {
		lines = r.find(l, g, &h)
	}
	sort.Ints(lines)
	h.Lines = append([]int{}, dedup(lines)...)
	return h
}

// group merges hits of one kind and term at consecutive indexes, such as
// log matching at (131-133, t4). Hits with no lines get a group of their own
// each, listed after the localized ones.
func group(hits []Hit) []Group {
	var gs []Group
	sorted := append([]Hit(nil), hits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Term != b.Term {
			return a.Term < b.Term
		}
		return a.Index < b.Index
	})
	for _, h := range sorted {
		if n := len(gs); n > 0 && len(h.Lines) > 0 {
			g := &gs[n-1]
			if g.Kind == h.Kind && g.Term == h.Term && h.Index != 0 && g.To != 0 && h.Index <= g.To+1 && len(g.Lines) > 0 {
				g.To = h.Index
				g.Lines = append(g.Lines, h.Lines...)
				continue
			}
		}
		gs = append(gs, Group{Kind: h.Kind, From: h.Index, To: h.Index, Term: h.Term, Lines: append([]int{}, h.Lines...)})
	}
	for i := range gs {
		g := &gs[i]
		sort.Ints(g.Lines)
		g.Lines = dedup(g.Lines)
		term := ""
		if g.Term != 0 {
			term = fmt.Sprintf(", t%d", g.Term)
		}
		switch {
		case g.From == 0 && g.Term == 0:
			g.Label = g.Kind
		case g.From == 0:
			g.Label = fmt.Sprintf("%s (term %d)", g.Kind, g.Term)
		case g.From == g.To:
			g.Label = fmt.Sprintf("%s (%d%s)", g.Kind, g.From, term)
		default:
			g.Label = fmt.Sprintf("%s (%d-%d%s)", g.Kind, g.From, g.To, term)
		}
		if len(g.Lines) == 0 {
			g.Label += " [not localized]"
		}
	}
	sort.SliceStable(gs, func(i, j int) bool {
		a, b := gs[i], gs[j]
		if (len(a.Lines) == 0) != (len(b.Lines) == 0) {
			return len(a.Lines) > 0
		}
		if len(a.Lines) == 0 {
			return false
		}
		return a.Lines[0] < b.Lines[0]
	})
	return gs
}

func dedup(a []int) []int {
	out := a[:0]
	for i, v := range a {
		if i == 0 || v != a[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// Render writes the self-contained HTML page for trace to w.
func Render(w io.Writer, trace []byte, title string) error {
	data, err := json.Marshal(Parse(trace, title))
	if err != nil {
		return err
	}
	// json.Marshal already escapes <, > and &; this keeps a literal
	// "</script" impossible even if that ever changes.
	data = bytes.ReplaceAll(data, []byte("</"), []byte(`<\/`))
	const slot = "/*MANGOSIM_DATA*/null"
	if strings.Count(tmpl, slot) != 1 {
		return fmt.Errorf("viewer: template has no data slot")
	}
	// Split at the slot, then fill the title in the template halves only, so
	// neither the title nor the trace text can be mistaken for a placeholder.
	pre, post, _ := strings.Cut(tmpl, slot)
	fill := strings.NewReplacer("{{TITLE}}", htmlEscape(title))
	for _, part := range []string{fill.Replace(pre), string(data), fill.Replace(post)} {
		if _, err := io.WriteString(w, part); err != nil {
			return err
		}
	}
	return nil
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
