package checker

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const phaseLine = "14.000000000 sim   LIVENESS core=n0,n1 client=n3 at 14s bound 6s"

// lvTrace is a 3-server run: n0 leads from 0.4 s, one put is applied at index
// 5 by 1.04 s (the baseline), the phase line (default phaseLine) comes at
// 14 s, then the extra lines, then a line at 25 s so the trace covers the
// bound (20 s). before are extra lines ahead of the phase line.
func lvTrace(phase string, before []string, extra ...string) []byte {
	return lvTraceClient(true, phase, before, extra...)
}

// lvTraceClient is lvTrace with the client's activity optional. An active
// client invokes a put at 14.5 s that never completes (so it acks nothing):
// the client is asking, which is the precondition of a liveness verdict. The
// base lines' puts end at 1 s.
func lvTraceClient(active bool, phase string, before []string, extra ...string) []byte {
	if phase == "" {
		phase = phaseLine
	}
	ls := append([]string{}, base()[:7]...)
	ls = append(ls, before...)
	ls = append(ls, phase)
	if active {
		ls = append(ls, line(14.5, "n3.0", "H inv 90 9 put k0 0.9 n0"), line(14.6, "n3.0", "H info 90 0 timeout"))
	}
	ls = append(ls, extra...)
	ls = append(ls, line(25, "n2.0", "raft: [DEBUG] raft: tick"))
	return []byte(strings.Join(ls, "\n") + "\n")
}

func lvAck(t float64, id, idx string) []string {
	return []string{line(t-0.01, "n3.0", "H inv "+id+" 9 put k0 0.2 n0"), line(t, "n3.0", "H ok "+id+" "+idx)}
}

func liveViolations(r *Report) []string {
	var out []string
	for _, v := range r.Violations {
		if v.Class() == "liveness" {
			out = append(out, v.Text())
		}
	}
	return out
}

func TestLivenessClean(t *testing.T) {
	// n0 stays leader (no LEADER line in the window); a put acks at 15 s at a
	// new index.
	r := Check(lvTrace("", nil, append(lvAck(15, "7", "6"), line(15, "n0.0", "APPLY 6 2 aa"))...), 3)
	if v := liveViolations(r); len(v) != 0 {
		t.Fatalf("clean run flagged: %q", v)
	}
	lv := r.Liveness
	if lv == nil || lv.TimeToProgress != time.Second || lv.Kind != "" || len(lv.Inconclusive) != 0 {
		t.Fatalf("Liveness = %+v", lv)
	}
	if lv.At != 14*time.Second || lv.Bound != 6*time.Second || len(lv.Core) != 2 || lv.Client != 3 {
		t.Fatalf("phase parsed as %+v", lv)
	}
	if len(r.Inconclusive()) != 0 {
		t.Fatalf("clean run is inconclusive: %q", r.Warnings)
	}
}

func TestLivenessAckAtBoundIsInTime(t *testing.T) {
	r := Check(lvTrace("", nil, lvAck(20, "7", "6")...), 3)
	if v := liveViolations(r); len(v) != 0 || r.Liveness.TimeToProgress != 6*time.Second {
		t.Fatalf("ack at exactly the bound: %q, ttp %v", v, r.Liveness.TimeToProgress)
	}
}

func TestLivenessLateAck(t *testing.T) {
	r := Check(lvTrace("", nil, append(lvAck(21, "7", "6"), line(15, "n0.0", "APPLY 6 2 aa"))...), 3)
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: client stuck") || r.Liveness.TimeToProgress != 7*time.Second {
		t.Fatalf("late ack: %q ttp %v", v, r.Liveness.TimeToProgress)
	}
}

func TestLivenessNoCoreLeader(t *testing.T) {
	// n0 steps down before At; only n2, outside the core, leads in the window.
	r := Check(lvTrace("", []string{line(13, "n0.0", "raft: [INFO] raft: entering follower state")},
		line(15, "n2.0", "LEADER 3")), 3)
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: no core leader") || r.Liveness.Kind != "no core leader" {
		t.Fatalf("got %q", v)
	}
	if lv := NewViolation(v[0]); lv.Class() != "liveness" || !ClassMatches(lv, "liveness") {
		t.Fatal("class")
	}
	// A core node elected in the window is a leader: no "no core leader".
	r = Check(lvTrace("", []string{line(13, "n0.0", "raft: [INFO] raft: entering follower state")},
		line(15, "n1.0", "LEADER 3")), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: leader without commit") {
		t.Fatalf("core leader elected in the window: %q", v)
	}
}

func TestLivenessLeaderWithoutCommit(t *testing.T) {
	// n0 is leader throughout; nothing is applied and nothing acked.
	r := Check(lvTrace("", nil), 3)
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: leader without commit") || r.Liveness.TimeToProgress != -1 {
		t.Fatalf("got %q", v)
	}
	// An apply of an old index by a core node is not progress.
	r = Check(lvTrace("", nil, line(15, "n1.0", "APPLY 5 2 aa")), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: leader without commit") {
		t.Fatalf("old index: %q", v)
	}
}

// A liveness violation needs a client that was still asking. A client with
// no put in [At, At+Bound], or one that printed CLIENT DONE before the bound,
// acks nothing from a healthy core: the run is inconclusive, not a violation
// (the -client-stop repro: bad=5/5 on zero-fault seeds before this check).
func TestLivenessClientIdle(t *testing.T) {
	done := func(t float64) string { return line(t, "n3.0", "CLIENT DONE ops=40") }
	for name, tc := range map[string]struct {
		trace []byte
		want  string // "" = a violation is expected
	}{
		"no put at all after At": {lvTraceClient(false, "", nil), "no put in"},
		"put only before At":     {lvTraceClient(false, "", []string{line(13.9, "n3.0", "H inv 90 9 put k0 0.9 n0")}), "no put in"},
		"gets only": {lvTraceClient(false, "", nil,
			line(14.9, "n3.0", "H inv 7 9 get k0 log n0"), line(15, "n3.0", "H ok 7 9 0.1")), "no put in"},
		"put after the bound only": {lvTraceClient(false, "", nil, line(20.5, "n3.0", "H inv 90 9 put k0 0.9 n0")), "no put in"},
		"done mid-window":          {lvTrace("", nil, done(17)), "CLIENT DONE"},
		"done just before bound":   {lvTrace("", nil, done(19.99)), "CLIENT DONE"},
		"done at the bound":        {lvTrace("", nil, done(20)), ""},
		"done after the bound":     {lvTrace("", nil, done(20.4)), ""},
		"active, never done":       {lvTrace("", nil), ""},
	} {
		r := Check(tc.trace, 3)
		v := liveViolations(r)
		if tc.want == "" {
			if len(v) != 1 || len(r.Liveness.Inconclusive) != 0 {
				t.Errorf("%s: want a violation, got %q / %q", name, v, r.Liveness.Inconclusive)
			}
			continue
		}
		if len(v) != 0 {
			t.Errorf("%s: idle client yet a violation %q", name, v)
		}
		if got := strings.Join(r.Liveness.Inconclusive, "|"); !strings.Contains(got, tc.want) || len(r.Inconclusive()) == 0 {
			t.Errorf("%s: reasons %q lack %q", name, got, tc.want)
		}
	}
	// An ack in time is progress even when the client then finishes.
	r := Check(lvTraceClient(false, "", nil, append(lvAck(15, "7", "6"), line(16, "n3.0", "CLIENT DONE ops=40"))...), 3)
	if v := liveViolations(r); len(v) != 0 || r.Liveness.TimeToProgress != time.Second || len(r.Liveness.Inconclusive) != 0 {
		t.Fatalf("acked put with CLIENT DONE at 16s: %q %+v", v, r.Liveness)
	}
}

// A put counts as the client asking only when it went to a core server
// (seed 80479: puts only to the paused n2 timed out, the core was healthy).
// A put to a server out of range counts as the core. A put line with no
// server named, or a name that is no node, is refused: it taints the
// history, so "client stuck" is undecided (SPEC.md invariant 22, plan A5:
// the refused line is a hole in the table the check reads).
func TestLivenessPutsOutsideCore(t *testing.T) {
	put := func(at float64, id, to string) []string {
		return []string{line(at, "n3.0", "H inv "+id+" 9 put k0 0.9"+to), line(at+1.5, "n3.0", "H info "+id+" 0 timeout")}
	}
	apply := line(15, "n0.0", "APPLY 6 2 aa")
	for name, tc := range map[string]struct {
		puts []string
		want string // "" = client stuck is expected; else the inconclusive reason's part
	}{
		"only to n2":              {append(put(14.5, "91", " n2"), put(16.5, "92", " n2")...), "only to servers outside the core (n2)"},
		"to n2 and n1":            {append(put(14.5, "91", " n2"), put(16.5, "92", " n1")...), ""},
		"to n0 only":              {put(14.5, "91", " n0"), ""},
		"no server named":         {put(14.5, "91", ""), "client stuck not decided"},
		"server out of range":     {put(14.5, "91", " n7"), ""},
		"not a node":              {put(14.5, "91", " x2"), "client stuck not decided"},
		"core put before At only": {append([]string{line(13.9, "n3.0", "H inv 90 9 put k0 0.9 n0")}, put(14.5, "91", " n2")...), "outside the core (n2)"},
		"core put after the bound": {append(put(14.5, "91", " n2"), line(20.5, "n3.0", "H inv 93 9 put k0 0.9 n0")),
			"outside the core (n2)"},
	} {
		r := Check(lvTraceClient(false, "", nil, append(tc.puts, apply)...), 3)
		v := liveViolations(r)
		if tc.want == "" {
			if len(v) != 1 || r.Liveness.Kind != "client stuck" || len(r.Liveness.Inconclusive) != 0 {
				t.Errorf("%s: want client stuck, got %q / %q", name, v, r.Liveness.Inconclusive)
			}
			continue
		}
		if len(v) != 0 {
			t.Errorf("%s: client never asked the core, yet %q", name, v)
		}
		if got := strings.Join(r.Liveness.Inconclusive, "|"); !strings.Contains(got, tc.want) || len(r.Inconclusive()) == 0 {
			t.Errorf("%s: reasons %q lack %q", name, got, tc.want)
		}
	}
	// A leader with nothing new to commit needs the client's puts too: leader
	// without commit, puts only to n2, is inconclusive.
	r := Check(lvTraceClient(false, "", nil, put(14.5, "91", " n2")...), 3)
	if v := liveViolations(r); len(v) != 0 || !strings.Contains(strings.Join(r.Liveness.Inconclusive, "|"), "outside the core") {
		t.Fatalf("leader without commit, puts only to n2: %q / %q", v, r.Liveness.Inconclusive)
	}
	// Electing a leader needs no client (review 605 N1): a core with no
	// leader is a violation even when every put went to n2.
	r = Check(lvTraceClient(false, "", []string{line(13, "n0.0", "raft: [INFO] raft: entering follower state")}, put(14.5, "91", " n2")...), 3)
	if v := liveViolations(r); len(v) != 1 || r.Liveness.Kind != "no core leader" || len(r.Liveness.Inconclusive) != 0 {
		t.Fatalf("no core leader, puts only to n2: %q / %q", v, r.Liveness.Inconclusive)
	}
}

// A leader whose node has a newer incarnation is dead, not leading: n0.0 led,
// n0.1 started at 12 s and nobody was elected since.
func TestLivenessStaleLeader(t *testing.T) {
	restart := line(12, "n0.1", "raft: [INFO] raft: initial configuration")
	r := Check(lvTrace("", []string{restart}), 3)
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: no core leader") || r.Liveness.Kind != "no core leader" {
		t.Fatalf("restarted leader: %q", v)
	}
	// The new incarnation winning the election is a leader.
	r = Check(lvTrace("", []string{restart}, line(15, "n0.1", "LEADER 3")), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.Contains(v[0], "had leader n0.1 (term 3)") {
		t.Fatalf("new incarnation elected: %q", v)
	}
	// A different node's newer incarnation does not clear n0.0.
	r = Check(lvTrace("", []string{line(12, "n1.1", "raft: [INFO] raft: initial configuration")}), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.Contains(v[0], "had leader n0.0") {
		t.Fatalf("other node restarted: %q", v)
	}
}

func TestLivenessClientStuck(t *testing.T) {
	r := Check(lvTrace("", nil, line(15, "n0.0", "APPLY 6 2 aa")), 3)
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: client stuck") || r.Liveness.Kind != "client stuck" {
		t.Fatalf("got %q", v)
	}
	// Applies by a node outside the core do not count: n2 applying index 6
	// leaves the core without commit.
	r = Check(lvTrace("", nil, line(15, "n2.0", "APPLY 6 2 aa")), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: leader without commit") {
		t.Fatalf("non-core apply: %q", v)
	}
}

func TestLivenessAckThatIsNotProgress(t *testing.T) {
	for name, extra := range map[string][]string{
		"old index":    lvAck(15, "7", "5"),
		"a get":        {line(14.9, "n3.0", "H inv 7 9 get k0 log n0"), line(15, "n3.0", "H ok 7 9 0.1")},
		"an info only": {line(14.9, "n3.0", "H inv 7 9 put k0 0.2 n0"), line(15, "n3.0", "H info 7 0 timeout")},
	} {
		r := Check(lvTrace("", nil, extra...), 3)
		if v := liveViolations(r); len(v) != 1 {
			t.Errorf("%s: want one liveness violation, got %q", name, v)
		}
	}
	// An ack before At, even at a new index, is not progress after At.
	r := Check(lvTrace("", lvAck(13.5, "7", "6")), 3)
	if v := liveViolations(r); len(v) != 1 {
		t.Errorf("ack before At: want one liveness violation, got %q", v)
	}
}

// A put ack whose line carries no index field (fewer fields than "H ok <id>
// <idx>"): the guest reported none, so the checker cannot tell an old ack
// from a new one and takes the ack as progress (the base trace's baseline
// index is 5).
func TestLivenessAckWithoutIndexIsProgress(t *testing.T) {
	r := Check(lvTrace("", nil,
		line(14.9, "n3.0", "H inv 7 9 put k0 0.2 n0"),
		line(15, "n3.0", "H ok 7")), 3)
	if v := liveViolations(r); len(v) != 0 {
		t.Fatalf("index-less put ack flagged: %q", v)
	}
	if r.Liveness == nil || r.Liveness.TimeToProgress != time.Second {
		t.Fatalf("TimeToProgress = %+v, want 1s", r.Liveness)
	}
}

func TestLivenessInconclusive(t *testing.T) {
	ok := lvAck(15, "7", "6")
	ph := func(s string) []byte { return lvTrace("14.000000000 sim   LIVENESS "+s, nil) }
	for name, tc := range map[string]struct {
		trace []byte
		want  string
	}{
		"minority core":     {ph("core=n0 client=n3 at 14s bound 6s"), "partitioned minority"},
		"client outside":    {ph("core=n0,n1 client=n2 at 14s bound 6s"), "client outside the core"},
		"no client":         {ph("core=n0,n1 at 14s bound 6s"), "client outside the core"},
		"malformed bound":   {ph("core=n0,n1 client=n3 at 14s bound soon"), "malformed phase line"},
		"zero bound":        {ph("core=n0,n1 client=n3 at 14s bound 0s"), "malformed phase line"},
		"core out of range": {ph("core=n0,n7 client=n3 at 14s bound 6s"), "malformed core"},
		"duplicate core":    {ph("core=n0,n0 client=n3 at 14s bound 6s"), "malformed core"},
		"empty core":        {ph("core= client=n3 at 14s bound 6s"), "malformed core"},
		"two phase lines": {lvTrace("", nil, append(ok, "15.000000000 sim   LIVENESS core=n0,n1 client=n3 at 14s bound 6s")...),
			"2 LIVENESS phase lines"},
		"trace ends early": {[]byte(strings.Join(append(base(), phaseLine, line(18, "n0.0", "APPLY 6 2 aa")), "\n") + "\n"), "before the bound"},
		"nothing after":    {[]byte(strings.Join(append(base(), phaseLine), "\n") + "\n"), "before the bound"},
	} {
		r := Check(tc.trace, 3)
		if v := liveViolations(r); len(v) != 0 {
			t.Errorf("%s: inconclusive run has a violation %q", name, v)
		}
		if r.Liveness == nil || len(r.Liveness.Inconclusive) == 0 || len(r.Inconclusive()) == 0 {
			t.Errorf("%s: not inconclusive: %+v", name, r.Liveness)
			continue
		}
		if got := strings.Join(r.Liveness.Inconclusive, "|"); !strings.Contains(got, tc.want) {
			t.Errorf("%s: reasons %q lack %q", name, got, tc.want)
		}
	}
}

func TestLivenessAbsentIsNoOp(t *testing.T) {
	r := check(t, base()...)
	if r.Liveness != nil || len(liveViolations(r)) != 0 || len(r.Inconclusive()) != 0 {
		t.Fatalf("a run without a LIVENESS line got a verdict: %+v", r.Liveness)
	}
}

func TestLivenessDeterministic(t *testing.T) {
	tr := lvTrace("", nil, line(15, "n0.0", "APPLY 6 2 aa"))
	a, b := Check(tr, 3), Check(tr, 3)
	if strings.Join(Texts(a.Violations), "\n") != strings.Join(Texts(b.Violations), "\n") {
		t.Fatal("verdict differs between runs of the same trace")
	}
}

// A liveness violation says whether a core node was damaged before At. The
// shape is seed 32 of `raftsim -liveness -eio 0.01`: both core nodes take an
// injected fsync EIO before At and one fail-stops, and the store rules stay
// silent for it, so the tag is the only hint.
func TestLivenessCoreDamaged(t *testing.T) {
	const tagged = "[core-damaged-before-at: "
	eio := func(t float64, who string) string { return hostLine(t, who, "disk: EIO fsync ino=4") }
	stop := line(13.2, "n1.0", "panic: failed to save current term: store: fail-stop after a failed write or fsync")
	for name, tc := range map[string]struct {
		before []string
		extra  []string
		want   string // text after the tag; "" = no tag
	}{
		"seed 32 shape":      {before: []string{eio(2.8, "n1.0"), stop, eio(13.4, "n0.1")}, want: "n0 disk: EIO fsync ino=4 at 13.4s; n1 disk: EIO fsync ino=4 at 2.8s, fail-stop at 13.2s]"},
		"fault only":         {before: []string{eio(5, "n0.0")}, want: "n0 disk: EIO fsync ino=4 at 5s]"},
		"fail-stop only":     {before: []string{stop}, want: "n1 fail-stop at 13.2s]"},
		"clean core":         {},
		"fault after At":     {extra: []string{eio(15, "n0.0")}},
		"outside the core":   {before: []string{eio(5, "n2.0")}},
		"not a fault":        {before: []string{hostLine(5, "n0.0", "disk: fsync ino=4 ok")}},
		"fail-stop after At": {extra: []string{line(15, "n1.0", "panic: store: fail-stop")}},
	} {
		r := Check(lvTrace("", tc.before, tc.extra...), 3)
		v := liveViolations(r)
		if len(v) != 1 {
			t.Fatalf("%s: want one liveness violation, got %q", name, v)
		}
		if tc.want == "" {
			if strings.Contains(v[0], "core-damaged") || len(r.Liveness.Damaged) != 0 {
				t.Errorf("%s: tagged although the core was undamaged: %q %q", name, v[0], r.Liveness.Damaged)
			}
			continue
		}
		if !strings.HasSuffix(v[0], tagged+tc.want) || Class(v[0]) != "liveness" {
			t.Errorf("%s: violation %q does not end with %q", name, v[0], tagged+tc.want)
		}
		if len(r.Liveness.Damaged) == 0 {
			t.Errorf("%s: Damaged empty", name)
		}
	}
	// The tag is on every kind, and a damaged core that progresses is clean.
	for _, tc := range []struct{ kind, apply string }{{"no core leader", ""}, {"client stuck", "APPLY 6 2 aa"}} {
		before := []string{eio(5, "n0.0")}
		if tc.kind == "no core leader" {
			before = append(before, line(13, "n0.0", "raft: [INFO] raft: entering follower state"))
		}
		var extra []string
		if tc.apply != "" {
			extra = []string{line(15, "n0.0", tc.apply)}
		}
		r := Check(lvTrace("", before, extra...), 3)
		if v := liveViolations(r); len(v) != 1 || r.Liveness.Kind != tc.kind || !strings.Contains(v[0], "[core-damaged-before-at: n0 ") {
			t.Errorf("%s: %q (kind %q)", tc.kind, v, r.Liveness.Kind)
		}
	}
	r := Check(lvTrace("", []string{eio(5, "n0.0")}, lvAck(15, "7", "6")...), 3)
	if v := liveViolations(r); len(v) != 0 {
		t.Fatalf("damaged core that progressed is flagged: %q", v)
	}
}

// clearLine is the clear line (host.LivenessClearLine) at t seconds. The
// duration is rounded: t seconds as a float64 truncates (16.65*1e9 is
// 16649999999.999998), and the host prints whole-nanosecond durations.
func clearLine(t float64) string {
	return hostLine(t, "sim", fmt.Sprintf("LIVENESS clear at %v (core links clear)", time.Duration(math.Round(t*float64(time.Second)))))
}

// A clear line shifts the window to [clear, clear+Bound]; without it the
// window is [At, At+Bound] as before. A duplicate, malformed or pre-At clear
// line, and one past the trace's end, are inconclusive; damage between At
// and the clear is still measured from At (no core-damaged-before-at tag).
func TestLivenessClearShiftsWindow(t *testing.T) {
	// Without the line: today's verdict, naming At.
	r := Check(lvTrace("", nil), 3)
	if v := liveViolations(r); len(v) != 1 || !strings.HasPrefix(v[0], "liveness: leader without commit within 6s of 14s") {
		t.Fatalf("without a clear line: %q", liveViolations(r))
	}
	// With it: the same shape (a put acked at 22s at index 6, past the old
	// bound of 20s) is progress inside [16.65s, 22.65s] and the run is clean.
	extra := []string{clearLine(16.65),
		line(17, "n3.0", "H inv 91 9 put k0 0.9 n0"),
		line(22, "n3.0", "H ok 91 6"),
		line(22, "n0.0", "APPLY 6 2 aa")}
	r = Check(lvTrace("", nil, extra...), 3)
	if v := liveViolations(r); len(v) != 0 || len(r.Inconclusive()) != 0 {
		t.Fatalf("the shifted window is still flagged: %q %q", v, r.Inconclusive())
	}
	if r.Liveness.Clear != 16650*time.Millisecond || r.Liveness.TimeToProgress != 5350*time.Millisecond {
		t.Fatalf("Clear %v, TimeToProgress %v", r.Liveness.Clear, r.Liveness.TimeToProgress)
	}
	// Damage between At and the clear: from At, so no tag, and the verdict
	// names the shifted window.
	r = Check(lvTrace("", nil, clearLine(16.65),
		line(17, "n3.0", "H inv 91 9 put k0 0.9 n0"),
		hostLine(15, "n0.0", "disk: EIO fsync ino=4")), 3)
	v := liveViolations(r)
	if len(v) != 1 || !strings.HasPrefix(v[0], "liveness: leader without commit within 6s of 16.65s") {
		t.Fatalf("damage between At and the clear: %q", v)
	}
	if strings.Contains(v[0], damagedTag) {
		t.Fatalf("damage after At tagged %q: %q", damagedTag, v[0])
	}
	// The malformed shapes are inconclusive, never a verdict.
	for name, tc := range map[string]struct {
		extra []string
		want  string
	}{
		"duplicate line": {[]string{clearLine(16.65), clearLine(17)}, "2 LIVENESS clear lines, want at most 1"},
		"before At":      {[]string{clearLine(13)}, "clear at 13s is before the phase at 14s"},
		"zero clear":     {[]string{clearLine(0)}, "clear at 0s is before the phase at 14s"},
		"just before At": {[]string{clearLine(13.999999999)}, "clear at 13.999999999s is before the phase at 14s"},
		"malformed time": {[]string{hostLine(16, "sim", "LIVENESS clear at soon (core links clear)")}, "malformed clear line"},
		"past the end":   {[]string{clearLine(20)}, "before the bound"},
	} {
		r := Check(lvTrace("", nil, tc.extra...), 3)
		if v := liveViolations(r); len(v) != 0 {
			t.Errorf("%s: inconclusive shape has a violation %q", name, v)
		}
		if got := strings.Join(r.Liveness.Inconclusive, "|"); !strings.Contains(got, tc.want) {
			t.Errorf("%s: reasons %q lack %q", name, got, tc.want)
		}
	}
}

// Every line kind the window reads, moved into [At, clear) — the partition's
// own tail — counts for nothing in the shifted window [clear, clear+Bound]:
// not progress (an ack), not client activity (an inv), not leadership (a
// LEADER line; a follower-state line cannot demote a leader that was captured
// at start). An APPLY there is before the window, so it is baseline, exactly
// as one before At. Each row pins the verdict, Kind, TimeToProgress and the
// baseline the violation names. The base trace has n0.0 leading from 0.4s
// (term 2) and index 5 applied by 1.04s. Lines are time-ordered as the host
// writes them (the clear line is traced at At).
func TestLivenessClearLinesBeforeStart(t *testing.T) {
	const clearAt = 16.65
	// demote n0 before At, so a row can elect n1 between At and the clear
	demote := line(13, "n0.0", "raft: [INFO] raft: entering follower state")
	// the client asks inside the window, so the verdict path is reachable
	ask := line(16.7, "n3.0", "H inv 90 9 put k0 0.9 n0")
	for name, tc := range map[string]struct {
		before []string
		extra  []string
		kind   string // "" with wantI set = an inconclusive run
		wantV  string // the violation, verbatim; "" = none
		wantI  string // the inconclusive reason, verbatim; "" = none
	}{
		"ack before start": {nil,
			[]string{clearLine(clearAt), line(16, "n3.0", "H inv 89 9 put k0 0.9 n0"), line(16, "n3.0", "H ok 89 7"), ask},
			"leader without commit",
			"liveness: leader without commit within 6s of 16.65s: core n0,n1 had leader n0.0 (term 2) but applied nothing past index 5", ""},
		"apply before start": {nil,
			[]string{clearLine(clearAt), line(15, "n0.0", "APPLY 9 2 aa"), ask, line(18, "n0.0", "APPLY 9 2 aa")},
			"leader without commit",
			"liveness: leader without commit within 6s of 16.65s: core n0,n1 had leader n0.0 (term 2) but applied nothing past index 9", ""},
		"inv before start": {nil,
			[]string{clearLine(clearAt), line(15, "n3.0", "H inv 90 9 put k0 0.9 n0"), line(18, "n0.0", "APPLY 9 2 aa")},
			"",
			"",
			"liveness: client issued no put in [16.65s, 22.65s]: no progress to expect"},
		"leader before start": {[]string{demote},
			[]string{clearLine(clearAt), line(15, "n1.0", "LEADER 3"), ask},
			"leader without commit",
			"liveness: leader without commit within 6s of 16.65s: core n0,n1 had leader n1.0 (term 3) but applied nothing past index 5", ""},
		"follower before start": {[]string{demote},
			[]string{clearLine(clearAt), line(15, "n1.0", "LEADER 3"), line(16, "n1.0", "raft: [INFO] raft: entering follower state"), ask},
			"no core leader",
			"liveness: no core leader within 6s of 16.65s: core n0,n1 elected no leader, and nothing past index 5 was applied", ""},
	} {
		r := Check(lvTraceClient(false, "", tc.before, tc.extra...), 3)
		if r.Liveness.Clear != 16650*time.Millisecond {
			t.Errorf("%s: Clear = %v", name, r.Liveness.Clear)
		}
		if r.Liveness.TimeToProgress != -1 {
			t.Errorf("%s: TimeToProgress = %v, want -1: nothing in the window counts as progress", name, r.Liveness.TimeToProgress)
		}
		v := liveViolations(r)
		if tc.kind != "" {
			if len(v) != 1 || v[0] != tc.wantV || r.Liveness.Kind != tc.kind || len(r.Liveness.Inconclusive) != 0 {
				t.Errorf("%s: got violation %q (kind %q, reasons %q), want %q (kind %q)",
					name, v, r.Liveness.Kind, r.Liveness.Inconclusive, tc.wantV, tc.kind)
			}
			continue
		}
		if len(v) != 0 {
			t.Errorf("%s: want no violation, got %q", name, v)
		}
		if got := strings.Join(r.Liveness.Inconclusive, "|"); got != tc.wantI {
			t.Errorf("%s: reasons %q, want [%q]", name, got, tc.wantI)
		}
	}
}
