package coverage

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/trace"
)

// lines builds a trace body in the shapes trace.Parse reads (the shapes of
// traceText above): a guest line as the host prints a guest's output, a host
// line as the host prints its own. The time grows by a second per line.
type lines []string

func (l *lines) guest(who, msg string) {
	*l = append(*l, fmt.Sprintf("%d.000000000 %-5s | %s", len(*l)+1, who, msg))
}
func (l *lines) host(who, msg string) {
	*l = append(*l, fmt.Sprintf("%d.000000000 %-5s %s", len(*l)+1, who, msg))
}

// body is the trace body of l.
func body(l lines) []byte { return []byte(strings.Join(l, "\n")) }

// pairs is the pr: keys of the trace body l, sorted.
func pairs(l lines) []string {
	var ks []string
	for _, k := range Analyze(body(l)).Keys() {
		if strings.HasPrefix(k, "pr:") {
			ks = append(ks, k)
		}
	}
	return ks
}

// wantPairs fails unless the pr: keys of l are exactly want.
func wantPairs(t *testing.T, l lines, want ...string) {
	t.Helper()
	if got := pairs(l); !slices.Equal(got, want) {
		t.Fatalf("pairs of\n%s\ngot %q, want %q", strings.Join(l, "\n"), got, want)
	}
}

// An operation that starts while a background activity runs on the node
// pairs with it, and the two lines keep their ev: key.
func TestPairsOpBeginsWhileActivityRuns(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", "EV op.begin name=Put")
	wantPairs(t, l, "pr:Put@flush")
	s := Analyze(body(l))
	for _, k := range []string{"ev:bg.begin", "ev:op.begin"} {
		if _, ok := s[k]; !ok {
			t.Errorf("no %s key: %q", k, s.Keys())
		}
	}
}

// A background activity that starts while an operation runs on the node
// pairs with it: either order of the two beginnings is a pair.
func TestPairsActivityBeginsWhileOpRuns(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV op.begin name=Put")
	l.guest("n1.0", "EV bg.begin name=flush")
	wantPairs(t, l, "pr:Put@flush")
}

// An activity that ended before the operation started never overlapped it.
func TestPairsActivityEndedBeforeOpBegan(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", "EV bg.end name=flush")
	l.guest("n1.0", "EV op.begin name=Put")
	wantPairs(t, l)
}

// An operation that ended before the activity started never overlapped it.
func TestPairsOpEndedBeforeActivityBegan(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV op.begin name=Put")
	l.guest("n1.0", "EV op.end name=Put")
	l.guest("n1.0", "EV bg.begin name=flush")
	wantPairs(t, l)
}

// The counts are counts: with two Puts open and one of them ended, the other
// still pairs with an activity that starts then, in both directions. A flag
// (open or not) would have cleared the name at the first end.
func TestPairsCountNotFlag(t *testing.T) {
	var opFirst lines
	opFirst.guest("n1.0", "EV op.begin name=Put")
	opFirst.guest("n1.0", "EV op.begin name=Put")
	opFirst.guest("n1.0", "EV op.end name=Put")
	opFirst.guest("n1.0", "EV bg.begin name=flush")
	wantPairs(t, opFirst, "pr:Put@flush")

	var bgFirst lines
	bgFirst.guest("n1.0", "EV bg.begin name=flush")
	bgFirst.guest("n1.0", "EV bg.begin name=flush")
	bgFirst.guest("n1.0", "EV bg.end name=flush")
	bgFirst.guest("n1.0", "EV op.begin name=Put")
	wantPairs(t, bgFirst, "pr:Put@flush")
}

// An end with no begin before it counts for nothing: it cannot take a later
// begin off the count.
func TestPairsEndWithNoBegin(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", "EV op.end name=Put")
	l.guest("n1.0", "EV op.begin name=Put")
	wantPairs(t, l, "pr:Put@flush")
}

// A restarted node is a new process: an activity that ran on the last
// incarnation did not run on this one, whether the operation is the new
// incarnation's first line or follows another.
func TestPairsNewIncarnationResets(t *testing.T) {
	for _, first := range []string{"", "APPEND 1 2"} {
		var l lines
		l.guest("n1.0", "EV bg.begin name=flush")
		if first != "" {
			l.guest("n1.1", first)
		}
		l.guest("n1.1", "EV op.begin name=Put")
		wantPairs(t, l)
	}
	var same lines // control: the same lines with no restart pair
	same.guest("n1.0", "EV bg.begin name=flush")
	same.guest("n1.0", "APPEND 1 2")
	same.guest("n1.0", "EV op.begin name=Put")
	wantPairs(t, same, "pr:Put@flush")
}

// A guest line from an older incarnation is the old process's: an old begin
// does not pair with what the current process runs.
func TestPairsStaleIncarnationDoesNotPair(t *testing.T) {
	var l lines
	l.guest("n1.1", "EV bg.begin name=flush")
	l.guest("n1.0", "EV op.begin name=Put")
	wantPairs(t, l)
}

// An old end does not take the current process's operation or activity off
// its count, so the pair the current process makes still appears. The control
// is the same three lines on one incarnation: there the end is the current
// process's, it cancels its begin, and no pair forms, so the pair above comes
// from ignoring the stale end and not from ends never cancelling.
func TestPairsStaleEndDoesNotCancel(t *testing.T) {
	for _, r := range []struct {
		name  string
		beg   string // the current process's begin, before the stale end
		end   string // the stale end, of the begin's kind
		later string // the current process's begin after it, of the other kind
	}{
		{"stale op.end", "EV op.begin name=Put", "EV op.end name=Put", "EV bg.begin name=flush"},
		{"stale bg.end", "EV bg.begin name=flush", "EV bg.end name=flush", "EV op.begin name=Put"},
	} {
		t.Run(r.name, func(t *testing.T) {
			var l lines
			l.guest("n1.1", r.beg)
			l.guest("n1.0", r.end)
			l.guest("n1.1", r.later)
			wantPairs(t, l, "pr:Put@flush")
			var ctl lines
			ctl.guest("n1.1", r.beg)
			ctl.guest("n1.1", r.end)
			ctl.guest("n1.1", r.later)
			wantPairs(t, ctl)
			var both lines // control: the two beginnings with no end pair, so the row above is not passing because nothing pairs
			both.guest("n1.1", r.beg)
			both.guest("n1.1", r.later)
			wantPairs(t, both, "pr:Put@flush")
		})
	}
}

// A stale line is a real event and a real mark, so its ev: and mk: keys stay;
// it pairs nothing. The whole key set is checked, not a substring.
func TestPairsStaleLineKeepsEventKeys(t *testing.T) {
	var l lines
	l.guest("n1.1", "EV op.begin name=Put")
	l.guest("n1.0", "APPEND 1 2")
	l.guest("n1.0", "EV knob name=a value=1 from=draw")
	want := []string{"ev:knob", "ev:op.begin", "mk:APPEND"}
	if got := Analyze(body(l)).Keys(); !slices.Equal(got, want) {
		t.Fatalf("keys %q, want %q", got, want)
	}
}

// A stale raft role line does not move the current process's role or term:
// the follower state its own line set stays, and the old leader line adds
// only its mark. Both role forms are checked. The term rows do the same for
// a candidate line's term: the older incarnation's term=9 leaves the term
// the current process set, its later leader line still reading 2, while the
// same line from the current process does move it (so the stale row does not
// pass because terms are never read). A follower line carries no term the
// reader takes (only the candidate case reads term=), so it has no term row.
func TestPairsStaleRoleDoesNotMove(t *testing.T) {
	const cand = `raft: [INFO]  raft: entering candidate state: node="Node at n0:7000 [Candidate]" term=`
	for _, r := range []struct {
		name string
		node string   // the row's node: its .1 is the current process, its .0 the older incarnation
		pre  string   // the current process's role line first; "" = none
		mid  string   // the middle role line
		cur  bool     // the middle line is the current process's (the control row); false = stale
		post string   // the current process's role line last; "" = none
		want []string // the whole key set
	}{
		{
			name: "raft leader",
			node: "n1",
			pre:  "raft: [INFO]  raft: entering follower state: follower=x",
			mid:  "raft: [INFO]  raft: entering leader state: leader=x",
			want: []string{"mk:raft:entering follower state", "mk:raft:entering leader state", "st:n1:follower:0"},
		},
		{
			name: "LEADER",
			node: "n1",
			pre:  "raft: [INFO]  raft: entering follower state: follower=x",
			mid:  "LEADER 3",
			want: []string{"mk:LEADER", "mk:raft:entering follower state", "st:n1:follower:0"},
		},
		{
			name: "stale candidate term",
			node: "n0",
			pre:  cand + "2",
			mid:  cand + "9",
			post: "raft: [INFO]  raft: entering leader state: leader=x",
			want: []string{"mk:raft:entering candidate state", "mk:raft:entering leader state", "st:n0:candidate:2", "st:n0:leader:2"},
		},
		{
			name: "current candidate term",
			node: "n0",
			pre:  cand + "2",
			mid:  cand + "9",
			cur:  true,
			post: "raft: [INFO]  raft: entering leader state: leader=x",
			want: []string{"mk:raft:entering candidate state", "mk:raft:entering leader state", "st:n0:candidate:2", "st:n0:candidate:9", "st:n0:leader:9"},
		},
	} {
		t.Run(r.name, func(t *testing.T) {
			var l lines
			who := r.node + ".1" // the current process's incarnation
			if r.pre != "" {
				l.guest(who, r.pre)
			}
			mid := who
			if !r.cur {
				mid = r.node + ".0" // the older incarnation's line
			}
			l.guest(mid, r.mid)
			if r.post != "" {
				l.guest(who, r.post)
			}
			if got := Analyze(body(l)).Keys(); !slices.Equal(got, r.want) {
				t.Fatalf("keys %q, want %q", got, r.want)
			}
		})
	}
}

// What runs is per node: an activity on one node and an operation on another
// never overlapped.
func TestPairsArePerNode(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n2.0", "EV op.begin name=Put")
	wantPairs(t, l)
	var same lines // control: the operation on the activity's node pairs
	same.guest("n1.0", "EV bg.begin name=flush")
	same.guest("n2.0", "EV bg.begin name=flush")
	same.guest("n2.0", "EV op.begin name=Put")
	wantPairs(t, same, "pr:Put@flush")
}

// A node that goes down runs nothing afterwards: at a power loss, a plain
// kill and a deferred kill's death line, what the node was running is
// forgotten. A deferred kill's instant line leaves it up until its death
// line, and a pause is no end at all, so there the pair stays.
func TestPairsNodeDownResets(t *testing.T) {
	downs := []string{"KILL (power loss)", "KILL"}
	downs = append(downs, trace.KillAfter...)
	for _, d := range downs {
		var l lines
		l.guest("n1.0", "EV bg.begin name=flush")
		l.host("n1.0", d)
		l.guest("n1.0", "EV op.begin name=Put")
		wantPairs(t, l)
	}
	ups := []string{"PAUSE until 3.1s"}
	ups = append(ups, trace.KillDeferred...)
	for _, u := range ups {
		var l lines
		l.guest("n1.0", "EV bg.begin name=flush")
		l.host("n1.0", u)
		l.guest("n1.0", "EV op.begin name=Put")
		wantPairs(t, l, "pr:Put@flush")
	}
}

// A reset forgets both sides, the operation and the activity, and an end with
// no begin before it counts for nothing for both kinds (mangosim.End). Each
// row of the table is one event between two beginnings, or an unmatched end
// before them, and runs once with the operation opened first and once with
// the activity opened first. Beside it, its control (the same two beginnings
// with no event) pairs, so a row that expects no pair cannot pass because
// nothing pairs at all. A restart (the second begin on the next incarnation),
// a power loss, a kill and a deferred kill's death line are resets; a pause,
// a deferred kill's instant line, a partition line and a spawned child's line
// leave the node up, so there the two beginnings pair.
func TestPairsResetsAndEndGuardsBothSides(t *testing.T) {
	type row struct {
		name    string // the event
		who     string // the node of the host line: a spawned child's name, or net; "" = n1.0
		host    string // the host line between the two begins; "" = none
		restart bool   // the second begin is on the next incarnation (n1.1); false = on n1.0
		end     bool   // an end of the first begin's kind, with no begin before it, comes first; false = none
		want    bool   // the two beginnings pair; false = they do not
	}
	sides := []struct {
		name   string // the order of the two beginnings
		first  string // the begin that opens first
		second string // the begin that comes second
		end    string // an end of the first begin's kind, for the end row
	}{
		{"op opened first", "EV op.begin name=Put", "EV bg.begin name=flush", "EV op.end name=Put"},
		{"activity opened first", "EV bg.begin name=flush", "EV op.begin name=Put", "EV bg.end name=flush"},
	}
	signaled := fmt.Sprintf(trace.FmtKillSignal, 9)
	rows := []row{
		{name: "incarnation restart", restart: true},
		{name: trace.FmtKillPowerLoss, host: trace.FmtKillPowerLoss},
		{name: trace.FmtKillPowerLossDown, host: trace.FmtKillPowerLossDown},
		{name: trace.FmtKill, host: trace.FmtKill},
		{name: "partition", who: "net", host: "held seg n1->n2 by partition until 2.5s", want: true},
		{name: "a child's " + signaled, who: "n1.0/p7", host: signaled, want: true},
		{name: "PAUSE until 3.1s", host: "PAUSE until 3.1s", want: true},
		{name: "end with no begin", end: true, want: true},
	}
	for _, k := range trace.KillAfter { // a deferred kill's death line: a reset
		rows = append(rows, row{name: k, host: k})
	}
	for _, k := range trace.KillDeferred { // its instant line: the node is up until the death line
		rows = append(rows, row{name: k, host: k, want: true})
	}
	for _, s := range sides {
		for _, r := range rows {
			t.Run(s.name+"/"+r.name, func(t *testing.T) {
				want := []string(nil) // the pr: keys wanted; nil = none
				if r.want {
					want = []string{"pr:Put@flush"}
				}
				var l lines
				if r.end {
					l.guest("n1.0", s.end)
				}
				l.guest("n1.0", s.first)
				if r.host != "" {
					who := "n1.0" // the line's node; a child's line or a net line names another
					if r.who != "" {
						who = r.who
					}
					l.host(who, r.host)
				}
				second := "n1.0" // the node of the second begin
				if r.restart {
					second = "n1.1"
				}
				l.guest(second, s.second)
				wantPairs(t, l, want...)
				var ctl lines // control: the same two beginnings with no event pair
				ctl.guest("n1.0", s.first)
				ctl.guest("n1.0", s.second)
				wantPairs(t, ctl, "pr:Put@flush")
			})
		}
	}
}

// Counts: Pairs is the number of pr: keys; a count with no pair prints and
// encodes as it did before the class existed.
func TestPairsCounts(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", "EV op.begin name=Put")
	l.guest("n1.0", "EV op.begin name=Get")
	l.guest("n1.0", "EV bg.begin name=compaction")
	wantPairs(t, l, "pr:Get@compaction", "pr:Get@flush", "pr:Put@compaction", "pr:Put@flush")
	c := Analyze(body(l)).Counts()
	if n := len(pairs(l)); c.Pairs != n || n != 4 {
		t.Errorf("Pairs %d, want the %d pr: keys", c.Pairs, n)
	}
	if c != (Counts{Events: 2, Pairs: 4, Total: 6}) {
		t.Errorf("counts %+v, want Events 2, Pairs 4, Total 6", c)
	}
	if got, want := c.String(), "events=2 marks=0 states=0 faults=0 seqs=0 total=6 pairs 4"; got != want {
		t.Errorf("String() %q, want %q", got, want)
	}
	b, err := json.Marshal(c)
	if err != nil || string(b) != `{"events":2,"marks":0,"states":0,"faults":0,"seqs":0,"pairs":4,"total":6}` {
		t.Errorf("JSON %s (%v), want the pairs field after seqs", b, err)
	}

	// The trace with no pair: the whole line is the one printed before.
	c = Analyze([]byte(traceText)).Counts()
	if c.Pairs != 0 {
		t.Errorf("traceText pairs %d, want 0", c.Pairs)
	}
	if got, want := c.String(), "events=1 marks=8 states=6 faults=5 seqs=4 total=24"; got != want {
		t.Errorf("String() %q, want %q", got, want)
	}
	if c != (Counts{Events: 1, Marks: 8, States: 6, Faults: 5, Seqs: 4, Total: 24}) {
		t.Errorf("counts %+v: a zero pair count must not change them", c)
	}
	b, err = json.Marshal(Counts{})
	if err != nil || string(b) != `{"events":0,"marks":0,"states":0,"faults":0,"seqs":0,"total":0}` {
		t.Errorf("JSON of a zero Counts %s (%v): no pairs field wanted", b, err)
	}
}

// The name is the name= word. A line without it, or with an empty name, adds
// no pair; the word is found among the other fields; and a name Event quotes
// across words (one with a space) cannot be read, so it pairs nothing. The
// last four traces are built with Event's own Format, so the reader is
// checked against the writer.
func TestPairsNameWord(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", "EV op.begin")
	wantPairs(t, l)

	l = nil
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", `EV op.begin name=""`)
	wantPairs(t, l)

	l = nil
	l.guest("n1.0", "EV bg.begin name=flush extra=1")
	l.guest("n1.0", "EV op.begin id=7 name=Put")
	wantPairs(t, l, "pr:Put@flush")

	for _, c := range []struct {
		op   string   // the name handed to Format; "" = the empty name
		want []string // the keys wanted; nil = none
	}{
		{"Put", []string{"pr:Put@flush"}},
		{`a"b`, []string{`pr:a"b@flush`}},
		{"", nil},    // quoted empty: no name
		{"a b", nil}, // quoted across words: no single word holds it
	} {
		l = nil
		l.guest("n1.0", mangosim.Format(mangosim.KindBgBegin, "name", "flush"))
		l.guest("n1.0", mangosim.Format(mangosim.KindOpBegin, "name", c.op))
		wantPairs(t, l, c.want...)
	}
}

// Wants: the declared pairs, sorted and each once, whatever their order and
// repeats in the trace; a line that is not a guest line, lacks op= or bg=,
// or is another event kind, declares nothing.
func TestWants(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV pair.want op=Put bg=flush")
	l.guest("n1.0", "EV pair.want op=Put bg=flush")
	l.guest("n1.0", "EV pair.want op=Get bg=compaction")
	if got, want := Wants(body(l)), []string{"Get@compaction", "Put@flush"}; !slices.Equal(got, want) {
		t.Fatalf("Wants %q, want %q", got, want)
	}

	l = nil
	l.guest("n1.0", "EV pair.want op=Get bg=compaction")
	l.guest("n1.0", "EV pair.want op=Put bg=flush")
	l.guest("n1.0", "EV op.begin name=Put")
	l.guest("n1.0", "EV pair.want")               // no fields
	l.guest("n1.0", "EV pair.want op=Delete")     // no bg
	l.guest("n1.0", "EV pair.want bg=compaction") // no op
	l.guest("n1.0", `EV pair.want op="" bg=x`)    // empty op
	l.guest("n1.0", "EV other.kind op=X bg=Y")    // another kind with the two fields: no declaration
	l.host("n1.0", "PAUSE until 3.1s")            // a host line, not an event
	// a malformed time: no line kind at all
	l = append(l, "0.00000000 n1.0  | EV pair.want op=Bad bg=Time")
	l.guest("n1.0", "EV pair.want op=Delete bg=compaction")
	if got, want := Wants(body(l)), []string{"Delete@compaction", "Get@compaction", "Put@flush"}; !slices.Equal(got, want) {
		t.Fatalf("Wants %q, want %q", got, want)
	}
	l = nil
	l.guest("n1.0", "EV op.begin name=Put")
	if got := Wants(body(l)); len(got) != 0 {
		t.Fatalf("Wants %q, want none", got)
	}
}

// Each marker kind keeps its ev: key, the count of event kinds a trace shows.
func TestPairKindEvents(t *testing.T) {
	var l lines
	l.guest("n1.0", "EV pair.want op=Put bg=flush")
	l.guest("n1.0", "EV bg.begin name=flush")
	l.guest("n1.0", "EV op.begin name=Put")
	l.guest("n1.0", "EV op.end name=Put")
	l.guest("n1.0", "EV bg.end name=flush")
	s := Analyze(body(l))
	for _, k := range []string{"ev:" + mangosim.KindPairWant, "ev:" + mangosim.KindBgBegin, "ev:" + mangosim.KindOpBegin, "ev:" + mangosim.KindOpEnd, "ev:" + mangosim.KindBgEnd} {
		if _, ok := s[k]; !ok {
			t.Errorf("no %s key: %q", k, s.Keys())
		}
	}
}

// Same trace, same keys: the two maps pairLine walks add to a set only, so
// their order reaches nothing.
func TestPairsDeterministic(t *testing.T) {
	var l lines
	for _, op := range []string{"Put", "Get", "Delete", "Scan"} {
		l.guest("n1.0", "EV op.begin name="+op)
	}
	for _, bg := range []string{"flush", "compaction", "wal-split"} {
		l.guest("n1.0", "EV bg.begin name="+bg)
	}
	if n := len(pairs(l)); n != 12 {
		t.Fatalf("fixture: %d pairs, want 12 (4 operations x 3 activities)", n)
	}
	a := Analyze(body(l)).Keys()
	for i := 0; i < 50; i++ {
		if b := Analyze(body(l)).Keys(); !slices.Equal(a, b) {
			t.Fatalf("run %d: %v != %v", i, b, a)
		}
	}
}

// captureStdout runs f with os.Stdout redirected to a pipe and returns the
// written lines (without trailing newlines).
func captureStdout(t *testing.T, f func()) []string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	type readRes struct {
		b   []byte // bytes read from the pipe
		err error  // read error, if any
	}
	ch := make(chan readRes, 1)
	go func() {
		b, err := io.ReadAll(r)
		ch <- readRes{b, err}
	}()
	f()
	w.Close()
	os.Stdout = old
	res := <-ch
	r.Close()
	if res.err != nil {
		t.Fatal(res.err)
	}
	s := strings.TrimSuffix(string(res.b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// TestPairsLogMarksSplitWrite verifies natively (without the wasm host) that a
// marker lying wholly in the second write of a split line on LogMarks(os.Stdout)
// is matched and its EV line reaches coverage.Analyze cleanly. Each row runs
// twice and gives the same result both times.
func TestPairsLogMarksSplitWrite(t *testing.T) {
	mk := mangosim.Mark{Name: "flush", Begin: "flush start", End: "flush done"}
	rows := []struct {
		name      string   // case name
		run       func()   // emits log writes and op markers to os.Stdout
		wantEv    []string // ev: keys that must appear in Analyze
		wantPairs []string // exact pr: keys expected; nil = none
	}{
		{
			name: "split end",
			run: func() {
				w := mangosim.LogMarks(os.Stdout, mk)
				io.WriteString(w, "[db] flush start\n")
				io.WriteString(w, "[db] ")
				io.WriteString(w, "flush done\n")
				end := mangosim.Op("Get")
				end()
			},
			wantEv:    []string{"ev:bg.begin", "ev:bg.end", "ev:op.begin", "ev:op.end"},
			wantPairs: nil,
		},
		{
			name: "split begin",
			run: func() {
				w := mangosim.LogMarks(os.Stdout, mk)
				io.WriteString(w, "[db] ")
				io.WriteString(w, "flush start\n")
				end := mangosim.Op("Put")
				end()
				io.WriteString(w, "[db] flush done\n")
			},
			wantEv:    []string{"ev:bg.begin", "ev:bg.end", "ev:op.begin", "ev:op.end"},
			wantPairs: []string{"pr:Put@flush"},
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			var first []string
			for rep := 0; rep < 2; rep++ {
				var l lines
				for _, line := range captureStdout(t, r.run) {
					l.guest("n1.0", line)
				}
				set := Analyze(body(l))
				if strings.Contains(string(body(l)), "\x1e") {
					t.Errorf("rep %d: marker byte leaked into coverage input:\n%q", rep, body(l))
				}
				for _, ev := range r.wantEv {
					if _, ok := set[ev]; !ok {
						t.Errorf("rep %d: missing %s in keys %q (trace:\n%s)", rep, ev, set.Keys(), body(l))
					}
				}
				wantPairs(t, l, r.wantPairs...)
				keys := set.Keys()
				if rep == 0 {
					first = keys
				} else if !slices.Equal(keys, first) {
					t.Errorf("rep %d keys %q != rep 0 keys %q", rep, keys, first)
				}
			}
		})
	}
}
