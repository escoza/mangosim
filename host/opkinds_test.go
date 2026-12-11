package host

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// wantOpKinds is every op fault kind with what each per-kind switch gave it
// before the opKinds table existed (written and run against the switches,
// then kept as the table's golden): the arm stream armInit keys a plan
// event by (-1: it keys none), the tail FaultEvent.String renders for node
// 2 and op 7, the first plan version Config.checkArm accepts it in, the
// lowest Op Plan.Validate accepts and its error tail one below it and at -1,
// and its error tail for two nodes ("" when accepted).
var wantOpKinds = []struct {
	kind   string
	stream int
	tail   string
	since  int
	minOp  int
	low    string
	neg1   string
	nodes2 string
}{
	{FDiskEIO, 0, " n2 disk op #7", 1, 0, "negative op index", "negative op index", ""},
	{FDiskENOSPC, 0, " n2 disk op #7", 1, 0, "negative op index", "negative op index", ""},
	{FNetDrop, 1, " n2 segment #7", 1, 0, "negative op index", "negative op index", ""},
	{FNetReset, 1, " n2 segment #7", 1, 0, "negative op index", "negative op index", ""},
	{FNetLoss, 1, " n2 segment #7", 1, 0, "negative op index", "negative op index", ""},
	{FUDPLoss, 2, " n2 datagram #7", 1, 0, "negative op index", "negative op index", ""},
	{FUDPReorder, 2, " n2 datagram #7", 1, 0, "negative op index", "negative op index", ""},
	{FUDPDup, 2, " n2 datagram #7", 1, 0, "negative op index", "negative op index", ""},
	{FSYNDrop, 3, " n2 SYN #7", 3, 0, "negative op index", "negative op index", ""},
	{FFINDrop, 4, " n2 FIN #7", 3, 0, "negative op index", "negative op index", ""},
	{FNetProbe, 5, " n2 accept #7", 3, 0, "negative op index", "negative op index", ""},
	{FNetHalfOpen, 1, " n2 segment #7", 3, 0, "negative op index", "negative op index", ""},
	{FCrashPoint, -1, " n2 power loss after crash-scope disk op #7", 1, 1,
		"crash-point op 0: candidates are numbered from 1",
		"crash-point op -1: candidates are numbered from 1", "want exactly one node, have [1 2]"},
}

// opKindList is the op fault kinds in table order (a copy), for the tests
// that walk every kind. It lives in this _test.go file, so the dead-code
// gate (B3) sees no non-test export for it.
func opKindList() []string {
	out := make([]string, len(opKinds))
	for i, r := range opKinds {
		out[i] = r.kind
	}
	return out
}

// TestOpKindGolden pins, per op fault kind, every behaviour the per-kind
// switches decide (A2): IsOpFault, the armInit plan key, the String tail,
// Plan.Validate's op and node checks, and Config.checkArm's version rule on
// each side of the kind's first version. Not op kinds: the disk pick,
// every timed kind, unknown and empty kinds.
func TestOpKindGolden(t *testing.T) {
	validate := func(e FaultEvent, want string) {
		t.Helper()
		err := (&Plan{Faults: []FaultEvent{e}}).Validate(3)
		if want == "" && err != nil {
			t.Errorf("%s: Validate of op %d nodes %v: %v, want accepted", e.Kind, e.Op, e.Nodes, err)
		}
		if want != "" && (err == nil || !strings.HasSuffix(err.Error(), "): "+want)) {
			t.Errorf("%s: Validate of op %d nodes %v: %v, want %q", e.Kind, e.Op, e.Nodes, err, want)
		}
	}
	for _, w := range wantOpKinds {
		if !IsOpFault(w.kind) {
			t.Errorf("IsOpFault(%q) = false", w.kind)
		}
		s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: &Arm{Ops: []FaultEvent{{Kind: w.kind, Nodes: []int{2}, Op: 7}}, OpsVersion: maxPlanVersion}}}}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		want := map[armKey]bool{}
		if w.stream >= 0 {
			want[armKey{w.stream, 7, w.kind}] = true
		}
		if fmt.Sprint(s.arm.plan) != fmt.Sprint(want) {
			t.Errorf("%s: armInit plan %v, want %v", w.kind, s.arm.plan, want)
		}
		e := FaultEvent{At: Dur(1500 * time.Millisecond), Kind: w.kind, Nodes: []int{2}, Op: 7}
		if got, want := e.String(), fmt.Sprintf("%-14v %-14s", e.At, e.Kind)+w.tail; got != want {
			t.Errorf("%s: String() = %q, want %q", w.kind, got, want)
		}
		validate(e, "")
		e.Op = w.minOp
		validate(e, "")
		e.Op = w.minOp - 1
		validate(e, w.low)
		validate(FaultEvent{At: e.At, Kind: w.kind, Nodes: []int{1, 2}, Op: 7}, w.nodes2)
		for v := 1; v <= maxPlanVersion; v++ {
			err := Config{RunSpec: RunSpec{Arm: &Arm{Ops: []FaultEvent{{Kind: w.kind, Op: 7}}, OpsVersion: v}}}.checkArm()
			if v >= w.since && err != nil {
				t.Errorf("%s in a version %d plan: %v, want accepted", w.kind, v, err)
			}
			if v < w.since && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s in a version %d plan", w.kind, v))) {
				t.Errorf("%s in a version %d plan: %v, want refused", w.kind, v, err)
			}
		}
	}
	// One plan holding every kind: armInit keys each (not only the first or
	// last), and an older plan is refused for a kind in its middle.
	var all []FaultEvent
	want := map[armKey]bool{}
	for i, w := range wantOpKinds {
		all = append(all, FaultEvent{ID: i, Kind: w.kind, Nodes: []int{2}, Op: i})
		if w.stream >= 0 {
			want[armKey{w.stream, i, w.kind}] = true
		}
	}
	s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: &Arm{Ops: all, OpsVersion: maxPlanVersion}}}}
	if err := s.armInit(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(s.arm.plan) != fmt.Sprint(want) {
		t.Errorf("armInit of every kind: %v, want %v", s.arm.plan, want)
	}
	for _, w := range wantOpKinds {
		if w.since == 1 {
			continue
		}
		mid := []FaultEvent{{Kind: FNetDrop, Op: 1}, {Kind: w.kind, Op: 2}, {Kind: FDiskEIO, Op: 3}}
		err := Config{RunSpec: RunSpec{Arm: &Arm{Ops: mid, OpsVersion: w.since - 1}}}.checkArm()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s in a version %d plan", w.kind, w.since-1)) {
			t.Errorf("%s in the middle of a version %d plan: %v, want refused", w.kind, w.since-1, err)
		}
	}
	notOp := append(TimedKinds(), FDiskPick, "", "no-such-kind", "disk-eio2", "SYN")
	for _, k := range notOp {
		if IsOpFault(k) {
			t.Errorf("IsOpFault(%q) = true, want false", k)
		}
		s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: &Arm{Ops: []FaultEvent{{Kind: k, Nodes: []int{2}, Op: 7, Path: "ok"}}, OpsVersion: 1}}}}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		if len(s.arm.plan) != 0 {
			t.Errorf("%q: armInit keyed %v, want nothing", k, s.arm.plan)
		}
		if err := (Config{RunSpec: RunSpec{Arm: &Arm{Ops: []FaultEvent{{Kind: k}}, OpsVersion: 1}}}).checkArm(); err != nil {
			t.Errorf("%q in a version 1 plan: checkArm %v, want nil (not an op kind)", k, err)
		}
	}
	for _, k := range []string{"", "no-such-kind", "disk-eio2", "SYN"} {
		if err := (&Plan{Faults: []FaultEvent{{Kind: k}}}).Validate(3); err == nil || !strings.HasSuffix(err.Error(), "): unknown kind") {
			t.Errorf("%q: Validate %v, want unknown kind", k, err)
		}
	}
}

// TestOpKindBelowOpBound probes, per op fault kind, the Ops just below
// every bound Plan.Validate checks (-1, and one below the kind's first
// legal op) and pins the exact error set: the number of joined errors and
// each full line, not a suffix. A row's own check replaces the default
// `Op < 0` rule; re-running that default after the row's check (the any/all
// mutant on the check-vs-default dispatch) would add a second
// "negative op index" line at Op -1, crash-point included.
func TestOpKindBelowOpBound(t *testing.T) {
	for _, w := range wantOpKinds {
		for _, tc := range []struct {
			op   int
			tail string
		}{
			{-1, w.neg1},
			{w.minOp - 1, w.low},
		} {
			e := FaultEvent{ID: 0, At: Dur(1500 * time.Millisecond), Kind: w.kind, Nodes: []int{2}, Op: tc.op}
			err := (&Plan{Faults: []FaultEvent{e}}).Validate(3)
			if err == nil {
				t.Errorf("%s: Validate of op %d: nil, want %q", w.kind, tc.op, tc.tail)
				continue
			}
			lines := strings.Split(err.Error(), "\n")
			want := fmt.Sprintf("fault 0 (%s at %v): %s", w.kind, e.At, tc.tail)
			if len(lines) != 1 || lines[0] != want {
				t.Errorf("%s: Validate of op %d:\n\t%q\nwant exactly one line:\n\t%q", w.kind, tc.op, lines, want)
			}
		}
	}
}

// TestOpKindsTable is the opKinds table test (A3): the rows are
// wantOpKinds in order (kind, stream, first version, and the noun of the
// String tail), each kind once, each first version one this host reads,
// each stream -1 or an arm stream;
// opKindList is the rows' kinds in that order; and segArm, which numbers a
// sent segment, puts a SYN, a FIN and a data segment in their rows'
// streams.
func TestOpKindsTable(t *testing.T) {
	if len(opKinds) != len(wantOpKinds) {
		t.Fatalf("opKinds has %d rows, want %d", len(opKinds), len(wantOpKinds))
	}
	seen := map[string]bool{}
	for i, r := range opKinds {
		w := wantOpKinds[i]
		if r.kind != w.kind || r.stream != w.stream || r.since != w.since || " n2 "+r.noun+" #7" != w.tail {
			t.Errorf("row %d is %+v, want %+v", i, r, w)
		}
		if seen[r.kind] {
			t.Errorf("kind %q is in the table twice", r.kind)
		}
		seen[r.kind] = true
		if r.since < 1 || r.since > maxPlanVersion {
			t.Errorf("row %s: since %d, want 1 to %d", r.kind, r.since, maxPlanVersion)
		}
		if r.stream < -1 || r.stream > 5 {
			t.Errorf("row %s: stream %d, want -1 (none) or an arm stream 0 to 5", r.kind, r.stream)
		}
	}
	ks := opKindList()
	for i, r := range opKinds {
		if ks[i] != r.kind {
			t.Errorf("opKindList()[%d] = %q, want %q", i, ks[i], r.kind)
		}
	}
	ks[0] = "changed"
	if opKindList()[0] != FDiskEIO {
		t.Error("opKindList shares its slice with the caller")
	}
	for _, what := range []string{"SYN", "FIN", "seg"} {
		st, k := segArm(what)
		if r := opRow(k); r == nil || r.stream != st {
			t.Errorf("segArm(%q) = stream %d kind %q, which is not its opKinds row %+v", what, st, k, r)
		}
	}
}

// TestOpKindConsts: every F* string constant of the package (read from the
// source, faultKindConsts) is exactly one of a faultKinds row, an opKinds
// row or FDiskPick, and every opKinds row's kind is such a constant. A kind
// constant added without its row, or a row whose constant is gone, fails
// here.
func TestOpKindConsts(t *testing.T) {
	consts := faultKindConsts(t)
	if len(consts) < len(faultKinds)+len(opKinds)+1 {
		t.Fatalf("found %d F* constants, want at least %d: the scan is not matching", len(consts), len(faultKinds)+len(opKinds)+1)
	}
	vals := map[string]bool{}
	for name, k := range consts {
		vals[k] = true
		if n := btoi(kindRow(k) != nil) + btoi(opRow(k) != nil) + btoi(k == FDiskPick); n != 1 {
			t.Errorf("%s (%q) is in %d of faultKinds, opKinds and FDiskPick, want exactly 1", name, k, n)
		}
	}
	for _, r := range opKinds {
		if !vals[r.kind] {
			t.Errorf("opKinds row %q is not an F* constant of the package", r.kind)
		}
	}
}
