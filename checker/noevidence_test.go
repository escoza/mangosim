package checker

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// progressTrace is a clean 3-server raft run with w acknowledged puts (k<i>,
// applied on every node), r acknowledged gets of k0 after them, one refused
// put (so the run is never vacuous), the client's dump request to every
// server when asked (the DUMPREQ lines of raftguest/workload) and a final
// dump from the first d nodes.
func progressTrace(w, r, d int, asked bool) []string {
	ls := []string{line(0.4, "n0.0", "LEADER 2")}
	var logs []string
	for i := range w {
		k, v, idx := fmt.Sprintf("k%d", i), fmt.Sprintf("0.%d", i+1), 5+i
		h := CmdHash(k, v)
		at := 1.0 + 0.1*float64(i)
		ls = append(ls, line(at, "n3.0", fmt.Sprintf("H inv %d %d put %s %s n0", i+1, i, k, v)))
		for n := range 3 {
			ls = append(ls, line(at+0.01, fmt.Sprintf("n%d.0", n), fmt.Sprintf("APPEND %d 2 0 %s", idx, h)))
			ls = append(ls, line(at+0.02, fmt.Sprintf("n%d.0", n), fmt.Sprintf("APPLY %d 2 %s", idx, h)))
		}
		ls = append(ls, line(at+0.03, "n3.0", fmt.Sprintf("H ok %d %d", i+1, idx)))
		logs = append(logs, fmt.Sprintf("LOG %d 2 0 %s", idx, h))
	}
	val, ridx := "-", 0
	if w > 0 {
		val, ridx = "0.1", 4+w
	}
	for j := range r {
		id, at := 100+j, 5.0+0.1*float64(j)
		ls = append(ls, line(at, "n3.0", fmt.Sprintf("H inv %d %d get k0 log n0", id, w+j)),
			line(at+0.05, "n3.0", fmt.Sprintf("H ok %d %d %s", id, ridx, val)))
	}
	ls = append(ls, line(8.0, "n3.0", fmt.Sprintf("H inv 900 %d put kz 9 n1", w+r)),
		line(8.1, "n3.0", "H fail 900 notleader n1"))
	if asked {
		for n := range 3 {
			ls = append(ls, line(18.9, "n3.0", fmt.Sprintf("DUMPREQ n%d 200 <nil>", n)))
		}
	}
	for n := range d {
		who := fmt.Sprintf("n%d.0", n)
		head := "DUMP first=0 last=0 commit=0 applied=0 snap=0 term=2 state=Follower"
		if w > 0 {
			head = fmt.Sprintf("DUMP first=5 last=%d commit=%d applied=%d snap=0 term=2 state=Follower", 4+w, 4+w, 4+w)
		}
		ls = append(ls, dumpBlock(19, who, head, true, logs...)...)
	}
	return ls
}

// The ruling of SPEC.md invariant 22 over the product of acknowledged
// writes {0,1,2} x acknowledged reads {0,1,2} x dumps {0,1,2,3} of 3, with
// and without the client's dump request: no acknowledged op, or 0/3 dumps
// after a request, is inconclusive (NoEvidence); reads without a write,
// 1..2/3 dumps and 0/3 without a request stay warnings. Each row's wanted
// Inconclusive is written out from the ruling, not computed.
func TestNoEvidenceMatrix(t *testing.T) {
	const (
		noOp   = NoAckedOp
		noDump = "only 0/3 servers dumped their logs"
		rOnly  = "no acknowledged writes (no progress)"
	)
	for _, c := range []struct {
		w, r, d int
		asked   bool     // the client printed DUMPREQ lines
		inc     []string // wanted Inconclusive(), in order
		warn    []string // each also wanted in Warnings
	}{
		{0, 0, 0, true, []string{noDump, noOp}, nil},
		{0, 0, 1, true, []string{noOp}, []string{"only 1/3 servers dumped their logs"}},
		{0, 0, 2, true, []string{noOp}, []string{"only 2/3 servers dumped their logs"}},
		{0, 0, 3, true, []string{noOp}, nil},
		{0, 1, 0, true, []string{noDump}, []string{rOnly}},
		{0, 1, 1, true, nil, []string{rOnly, "only 1/3 servers dumped their logs"}},
		{0, 1, 2, true, nil, []string{rOnly, "only 2/3 servers dumped their logs"}},
		{0, 1, 3, true, nil, []string{rOnly}},
		{0, 2, 0, true, []string{noDump}, []string{rOnly}},
		{0, 2, 3, true, nil, []string{rOnly}},
		{1, 0, 0, true, []string{noDump}, nil},
		{1, 0, 1, true, nil, []string{"only 1/3 servers dumped their logs"}},
		{1, 0, 2, true, nil, []string{"only 2/3 servers dumped their logs"}},
		{1, 0, 3, true, nil, nil},
		{2, 0, 0, true, []string{noDump}, nil},
		{2, 0, 3, true, nil, nil},
		{1, 1, 0, true, []string{noDump}, nil},
		{1, 1, 1, true, nil, []string{"only 1/3 servers dumped their logs"}},
		{1, 1, 2, true, nil, []string{"only 2/3 servers dumped their logs"}},
		{1, 1, 3, true, nil, nil},
		{2, 2, 0, true, []string{noDump}, nil},
		{2, 2, 1, true, nil, []string{"only 1/3 servers dumped their logs"}},
		{2, 2, 3, true, nil, nil},
		{1, 2, 0, true, []string{noDump}, nil},
		{1, 2, 3, true, nil, nil},
		{2, 1, 0, true, []string{noDump}, nil},
		// no dump request (a run stopped before the dump time): 0/3 is a warning
		{0, 0, 0, false, []string{noOp}, []string{noDump}},
		{0, 1, 0, false, nil, []string{rOnly, noDump}},
		{1, 0, 0, false, nil, []string{noDump}},
		{1, 1, 0, false, nil, []string{noDump}},
		{2, 2, 0, false, nil, []string{noDump}},
		{1, 1, 1, false, nil, []string{"only 1/3 servers dumped their logs"}},
		{1, 1, 3, false, nil, nil},
		{0, 0, 3, false, []string{noOp}, nil},
	} {
		name := fmt.Sprintf("w=%d r=%d dumps=%d/3 asked=%v", c.w, c.r, c.d, c.asked)
		rep := check(t, progressTrace(c.w, c.r, c.d, c.asked)...)
		if !rep.OK() || rep.OKWrites != c.w || rep.OKReads != c.r || len(rep.Vacuous) > 0 {
			t.Fatalf("%s: fixture is not a clean non-vacuous run: %s violations %q vacuous %q", name, rep.Summary(), Texts(rep.Violations), rep.Vacuous)
		}
		if got := rep.Inconclusive(); !slices.Equal(got, c.inc) {
			t.Errorf("%s: Inconclusive() = %q, want %q", name, got, c.inc)
		}
		if !slices.Equal(rep.NoEvidence, c.inc) {
			t.Errorf("%s: NoEvidence = %q, want %q", name, rep.NoEvidence, c.inc)
		}
		for _, w := range append(slices.Clone(c.inc), c.warn...) {
			if !slices.Contains(rep.Warnings, w) {
				t.Errorf("%s: Warnings %q lack %q", name, rep.Warnings, w)
			}
		}
		// No other raft warning is raised: 3/3 dumps say nothing, one write
		// silences both no-progress texts.
		for _, w := range rep.Warnings {
			if !slices.Contains(c.inc, w) && !slices.Contains(c.warn, w) {
				t.Errorf("%s: unwanted warning %q", name, w)
			}
		}
	}
}

// A vacuous run (no client op) already says why in Vacuous: NoEvidence
// stays nil and Inconclusive is the Vacuous reasons alone; a kit-only
// run raises no raft-only warning and so no NoEvidence either.
func TestNoEvidenceNotForVacuousOrKitOnly(t *testing.T) {
	rep := check(t, line(0.4, "n0.0", "LEADER 2"))
	if len(rep.Vacuous) == 0 {
		t.Fatalf("a run with no client op is not vacuous: %s", rep.Summary())
	}
	if rep.NoEvidence != nil || !slices.Equal(rep.Inconclusive(), rep.Vacuous) {
		t.Errorf("vacuous run: NoEvidence %q Inconclusive %q, want nil and Vacuous %q", rep.NoEvidence, rep.Inconclusive(), rep.Vacuous)
	}
	var k tr
	k.ev(1*ms, 1, "kv.inv", "id", "c0", "op", "put", "key", "k", "val", "v")
	k.ev(2*ms, 1, "kv.ok", "id", "c0")
	k.ev(3*ms, 0, "effect", "scope", "kvs", "id", "c0")
	k.ev(4*ms, 1, "ack", "scope", "kvs", "id", "c0")
	kr := Check([]byte(k.b.String()), 1)
	if !kr.KitOnly() || kr.NoEvidence != nil || len(kr.Inconclusive()) != 0 {
		t.Errorf("kit-only run: KitOnly %v NoEvidence %q Inconclusive %q, want true, nil, none", kr.KitOnly(), kr.NoEvidence, kr.Inconclusive())
	}
}

// The hunt-1126 shape: every op refused or timed out, no dump. Not vacuous
// (ClientOps counts failed ops), and before the fix Inconclusive() was empty.
func TestNoProgressNoDumpIsInconclusive(t *testing.T) {
	rep := check(t,
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.5, "n3.0", "H fail 1 notleader n0"),
		line(2.0, "n3.0", "H inv 2 0 put k0 0.2 n1"),
		line(4.0, "n3.0", "H info 2 0 timeout"),
		line(5.0, "n3.0", "H inv 3 1 get k0 log n2"),
		line(5.5, "n3.0", "H fail 3 notleader n2"),
	)
	if len(rep.Vacuous) > 0 || rep.ClientOps != 3 {
		t.Fatalf("fixture: vacuous %q client_ops %d, want none and 3", rep.Vacuous, rep.ClientOps)
	}
	want := []string{NoAckedOp} // no DUMPREQ line: 0/3 stays a warning
	if got := rep.Inconclusive(); !slices.Equal(got, want) {
		t.Errorf("Inconclusive() = %q, want %q", got, want)
	}
	// The same run after the client asked for the dumps: 0/3 is a reason too.
	asked := check(t,
		line(1.0, "n3.0", "H inv 1 0 put k0 0.1 n0"),
		line(1.5, "n3.0", "H fail 1 notleader n0"),
		line(19, "n3.0", "DUMPREQ n0 0 connection refused"),
	)
	want = []string{"only 0/3 servers dumped their logs", NoAckedOp}
	if got := asked.Inconclusive(); !slices.Equal(got, want) {
		t.Errorf("after a dump request: Inconclusive() = %q, want %q", got, want)
	}
	if !strings.Contains(NoAckedOp, "no acknowledged writes") || !strings.Contains(NoAckedOp, "no progress") {
		t.Errorf("NoAckedOp %q lost the texts the warning readers match", NoAckedOp)
	}
}

// Only the client's own DUMPREQ line is the dump request (parse.go, the
// DUMPREQ case; SPEC.md invariant 22). A 1-write 1-read run with no dump
// carries, on top of its H lines, each other line kind the client prints
// (raftguest/workload: CLIENT DONE, CLIENT EXIT), a server's DUMPREQ line,
// and words that are a prefix, an extension or another case of DUMPREQ.
// None of them is a request, so 0/3 stays a warning. The client's DUMPREQ
// line, in every shape strings.Fields reads as that word, is one.
// parseServer reads no DUMPREQ verb, so a server's line has no other effect.
func TestDumpRequestIsOnlyTheClientsDumpreq(t *testing.T) {
	const noDump = "only 0/3 servers dumped their logs"
	client := func(msg string) string { return line(18.9, "n3.0", msg) }
	for _, c := range []struct {
		name  string
		extra []string
		asked bool
	}{
		{"none", nil, false},
		{"client done", []string{client("CLIENT DONE ops=3")}, false},
		{"client exit", []string{client("CLIENT EXIT")}, false},
		{"client done and exit", []string{client("CLIENT DONE ops=3"), client("CLIENT EXIT")}, false},
		{"server dumpreq n0", []string{line(18.9, "n0.0", "DUMPREQ n0 200 <nil>")}, false},
		{"server dumpreq n2, client done and exit", []string{client("CLIENT DONE ops=3"), line(18.9, "n2.0", "DUMPREQ n2 200 <nil>"), client("CLIENT EXIT")}, false},
		{"client DUMPX", []string{client("DUMPX n0 200 <nil>")}, false},
		{"client DUMP", []string{client("DUMP n0 200 <nil>")}, false},
		{"client DUMPRE", []string{client("DUMPRE n0 200 <nil>")}, false},
		{"client DUMPREQX", []string{client("DUMPREQX n0 200 <nil>")}, false},
		{"client XDUMPREQ", []string{client("XDUMPREQ n0 200 <nil>")}, false},
		{"client dumpreq lower case", []string{client("dumpreq n0 200 <nil>")}, false},
		{"client DUMPREQ", []string{client("DUMPREQ n0 200 <nil>")}, true},
		{"client DUMPREQ after done, then exit", []string{client("CLIENT DONE ops=3"), client("DUMPREQ n1 0 connection refused"), client("CLIENT EXIT")}, true},
		{"client DUMPREQ with no fields after it", []string{client("DUMPREQ")}, true},
		{"client DUMPREQ with a trailing space", []string{client("DUMPREQ n0 200 <nil> ")}, true},
		{"client DUMPREQ with a trailing CR", []string{client("DUMPREQ n0 200 <nil>\r")}, true},
	} {
		rep := check(t, append(progressTrace(1, 1, 0, false), c.extra...)...)
		if !rep.OK() || rep.OKWrites != 1 || rep.OKReads != 1 || len(rep.Vacuous) > 0 {
			t.Fatalf("%s: fixture is not a clean non-vacuous run: %s violations %q vacuous %q", c.name, rep.Summary(), Texts(rep.Violations), rep.Vacuous)
		}
		var want []string
		if c.asked {
			want = []string{noDump}
		}
		if got := rep.Inconclusive(); !slices.Equal(got, want) {
			t.Errorf("%s: Inconclusive() = %q, want %q", c.name, got, want)
		}
		if !slices.Equal(rep.NoEvidence, want) {
			t.Errorf("%s: NoEvidence = %q, want %q", c.name, rep.NoEvidence, want)
		}
		if !slices.Contains(rep.Warnings, noDump) {
			t.Errorf("%s: Warnings %q lack %q", c.name, rep.Warnings, noDump)
		}
	}
}
