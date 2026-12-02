package host

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// pickRun is the probe guest on one node with an EIO rate (or none) and
// the given picks and plan.
func pickRun(t *testing.T, wasm []byte, seed uint64, eio float64, picks []DiskPick, plan *Plan, arm *Arm) *Result {
	t.Helper()
	c := Config{
		RunSpec: RunSpec{
			Seed:      seed,
			Nodes:     1,
			StopAt:    900 * time.Millisecond,
			Net:       DefaultNet(),
			Disk:      disk.Mode{EIOProb: eio},
			DiskPicks: picks,
			Plan:      plan,
			Arm:       arm,
			Args:      func(int) []string { return nil },
		},
	}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// pickSeed is a probe-guest seed whose run at EIO rate 0.03 injects an
// error, with that run's result.
func pickSeed(t *testing.T, wasm []byte) (uint64, *Result) {
	t.Helper()
	for seed := uint64(1); seed <= 20; seed++ {
		if r := pickRun(t, wasm, seed, 0.03, nil, nil, nil); len(r.DiskFaults) > 0 {
			return seed, r
		}
	}
	t.Fatal("no seed injects an EIO")
	return 0, nil
}

// R2: no picks, an empty list and a pick of an op the run never reaches
// all leave the trace as it was; Result.DiskFaults lists every injected
// error the trace shows, once.
func TestDiskPicksOffByDefault(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	seed, base := pickSeed(t, wasm)
	for _, picks := range [][]DiskPick{{}, {{Node: 0, Op: 1 << 30, Errno: disk.EIO}}} {
		if r := pickRun(t, wasm, seed, 0.03, picks, nil, nil); !bytes.Equal(r.Trace, base.Trace) {
			t.Fatalf("picks %v changed the trace", picks)
		}
	}
	lines := bytes.Count(base.Trace, []byte(" disk: EIO ")) + bytes.Count(base.Trace, []byte(" disk: ENOSPC "))
	st := base.Disks[0].Stats
	if len(base.DiskFaults) != lines || len(base.DiskFaults) != st.EIOs+st.ENOSPCs {
		t.Fatalf("DiskFaults %v: %d entries, trace has %d fault lines, stats %+v", base.DiskFaults, len(base.DiskFaults), lines, st)
	}
	for i, f := range base.DiskFaults {
		if i > 0 && f.Op <= base.DiskFaults[i-1].Op {
			t.Fatalf("DiskFaults not in op order: %v", base.DiskFaults)
		}
		if !bytes.Contains(base.Trace, []byte("disk: EIO "+f.What+"\n")) {
			t.Fatalf("fault %v: no trace line \"disk: EIO %s\"", f, f.What)
		}
	}
}

// Suppressing the first reported fault by its pick gives the same trace up
// to that fault's line, and the op succeeds there; forcing it back (at zero
// rate) through a plan's disk-pick event or through DiskPicks gives one
// trace, and the op fails there again.
func TestDiskPickSuppressAndForce(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	seed, base := pickSeed(t, wasm)
	f := base.DiskFaults[0]
	line := []byte(" disk: EIO " + f.What + "\n")
	cut := bytes.Index(base.Trace, line)
	cut = bytes.LastIndexByte(base.Trace[:cut], '\n') + 1 // the start of the fault's line
	sup := pickRun(t, wasm, seed, 0.03, []DiskPick{f.Pick()}, nil, nil)
	if !bytes.Equal(sup.Trace[:cut], base.Trace[:cut]) {
		t.Fatalf("suppressing %v changed the trace before it", f.Pick())
	}
	if bytes.HasPrefix(sup.Trace[cut:], base.Trace[cut:cut+bytes.IndexByte(base.Trace[cut:], '\n')+1]) {
		t.Fatalf("suppressed fault %v still traced", f)
	}
	for _, g := range sup.DiskFaults {
		if g.Node == f.Node && g.Op == f.Op {
			t.Fatalf("suppressed fault %v still reported: %v", f, sup.DiskFaults)
		}
	}
	force := DiskPick{Node: f.Node, Op: f.Op, Errno: disk.EIO}
	viaCfg := pickRun(t, wasm, seed, 0, []DiskPick{force}, nil, nil)
	viaPlan := pickRun(t, wasm, seed, 0, nil, &Plan{Format: PlanFormat, Version: PlanVersion, Seed: seed, Faults: []FaultEvent{force.Event()}}, nil)
	if !bytes.Equal(viaCfg.Trace, viaPlan.Trace) {
		t.Fatal("a disk-pick plan event and Config.DiskPicks give different traces")
	}
	if len(viaCfg.DiskFaults) != 1 || viaCfg.DiskFaults[0] != f {
		t.Fatalf("forced %v: DiskFaults %v, want [%v]", force, viaCfg.DiskFaults, f)
	}
}

// Under an Arm window the Hook sees the picked outcome, so a forced error
// is recorded as an op fault (Result.OpFaults) and replays from it.
func TestDiskPickSeenByArm(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	var f InjectedFault
	var seed uint64
	for seed = 1; seed <= 20; seed++ {
		r := pickRun(t, wasm, seed, 0, nil, nil, &Arm{On: "RECOVER", Disk: disk.Mode{EIOProb: 0.05}})
		if len(r.DiskFaults) > 0 && len(r.OpFaults) > 0 {
			f = r.DiskFaults[0]
			break
		}
	}
	if f.What == "" {
		t.Fatal("no armed seed injects an EIO")
	}
	r := pickRun(t, wasm, seed, 0, []DiskPick{{Node: f.Node, Op: f.Op, Errno: disk.EIO}}, nil, &Arm{On: "RECOVER"})
	if len(r.OpFaults) != 1 || r.OpFaults[0].Kind != FDiskEIO {
		t.Fatalf("forced %v under Arm: OpFaults %v, want one disk-eio", f, r.OpFaults)
	}
}

// B2 (review 583): under an Arm plan (Ops non-nil, mangosim exec's MANGOSIM_PLAN)
// a pick wins over the plan's outcome for its op: a forced EIO on an op the
// plan leaves OK is injected and recorded, and an =ok pick of a planned
// fault suppresses it. (Before, the plan replaced every armed op's outcome
// and dropped the pick.)
func TestDiskPickOverridesArmPlan(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	var rec *Result
	var seed uint64
	for seed = 1; seed <= 20; seed++ {
		r := pickRun(t, wasm, seed, 0, nil, nil, &Arm{On: "RECOVER", Disk: disk.Mode{EIOProb: 0.05}})
		if len(r.DiskFaults) > 0 && len(r.OpFaults) > 0 {
			rec = r
			break
		}
	}
	if rec == nil {
		t.Fatal("no armed seed injects an EIO")
	}
	f := rec.DiskFaults[0]
	force := []DiskPick{{Node: f.Node, Op: f.Op, Errno: disk.EIO}}
	r := pickRun(t, wasm, seed, 0, force, nil, &Arm{On: "RECOVER", Ops: []FaultEvent{}, OpsVersion: PlanVersion})
	if len(r.OpFaults) != 1 || r.OpFaults[0].Kind != FDiskEIO || len(r.DiskFaults) != 1 || r.DiskFaults[0].Op != f.Op {
		t.Fatalf("forced %v under an empty Arm plan: OpFaults %v DiskFaults %v, want the one forced EIO", force[0], r.OpFaults, r.DiskFaults)
	}
	plan := []FaultEvent{rec.OpFaults[0]}
	r = pickRun(t, wasm, seed, 0, nil, nil, &Arm{On: "RECOVER", Ops: plan, OpsVersion: PlanVersion})
	if len(r.DiskFaults) == 0 || r.DiskFaults[0] != f {
		t.Fatalf("plan %v: DiskFaults %v, want %v first", plan, r.DiskFaults, f)
	}
	r = pickRun(t, wasm, seed, 0, []DiskPick{f.Pick()}, nil, &Arm{On: "RECOVER", Ops: plan, OpsVersion: PlanVersion})
	if len(r.DiskFaults) != 0 || len(r.OpFaults) != 0 {
		t.Fatalf("pick %v of the planned fault: OpFaults %v DiskFaults %v, want none", f.Pick(), r.OpFaults, r.DiskFaults)
	}
}

// N7 (review 583): the forced fault (Arm.MinDisk, MANGOSIM_FAULTS_MIN=1) never
// replaces an =ok pick: the picked op succeeds and the forced fault goes to
// the next eligible op.
func TestDiskPickBeatsMinFault(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	arm := func() *Arm { return &Arm{On: "RECOVER", MinDisk: true} }
	base := pickRun(t, wasm, 1, 0, nil, nil, arm())
	if len(base.DiskFaults) != 1 || len(base.OpFaults) != 1 {
		t.Fatalf("MinDisk at zero rates: DiskFaults %v OpFaults %v, want one forced fault", base.DiskFaults, base.OpFaults)
	}
	f := base.DiskFaults[0]
	r := pickRun(t, wasm, 1, 0, []DiskPick{f.Pick()}, nil, arm())
	if len(r.DiskFaults) != 1 || r.DiskFaults[0].Node != f.Node || r.DiskFaults[0].Op <= f.Op {
		t.Fatalf("pick %v of the forced fault: DiskFaults %v, want one forced fault after op %d", f.Pick(), r.DiskFaults, f.Op)
	}
}

// DiskFaultLines lists every fault up to max and then the count of the rest,
// and with max or fewer faults it prints no "more" line (raftsim, natsim and
// mangosim replay all cap the listing at 20).
func TestDiskFaultLines(t *testing.T) {
	for _, n := range []int{0, 1, 19, 20, 21, 25} {
		faults := make([]InjectedFault, n)
		for i := range faults {
			faults[i] = InjectedFault{Node: i % 3, Op: 100 + i, Errno: disk.EIO, At: time.Duration(i) * time.Millisecond, What: "write /data/x"}
		}
		got := DiskFaultLines(faults, 20)
		wantLen := min(n, 20)
		if n > 20 {
			wantLen = 21
		}
		if len(got) != wantLen {
			t.Fatalf("%d faults: %d lines, want %d", n, len(got), wantLen)
		}
		for i, l := range got[:min(len(got), 20)] {
			if l != fmt.Sprintf("disk fault %v (suppress: -faultpick %v)", faults[i], faults[i].Pick()) {
				t.Fatalf("%d faults: line %d is %q, want the listing of fault %v", n, i+1, l, faults[i])
			}
		}
		if n > 20 {
			if got[20] != fmt.Sprintf("disk faults: %d more", n-20) {
				t.Fatalf("%d faults: line 21 is %q, want \"disk faults: %d more\"", n, got[20], n-20)
			}
		} else if strings.Contains(strings.Join(got, "\n"), "disk faults:") {
			t.Fatalf("%d faults: unexpected \"more\" line: %v", n, got)
		}
	}
}

func TestParsePick(t *testing.T) {
	for _, s := range []string{"n0:0=ok", "n2:4123=eio", "n11:7=enospc"} {
		p, err := ParsePick(s)
		if err != nil || p.String() != s {
			t.Fatalf("%q: %v %v", s, p, err)
		}
		if q := pickOf(p.Event()); q != p {
			t.Fatalf("%q: event round trip %v", s, q)
		}
	}
	for _, s := range []string{"", "n2:1", "2:1=ok", "n2=ok", "n:1=ok", "n-1:1=ok", "n2:-1=ok", "n2:x=ok", "n2:1=EIO", "n2:1=ebadf", "n2:1=", "n2:1:3=ok"} {
		if p, err := ParsePick(s); err == nil {
			t.Fatalf("%q parsed as %v", s, p)
		}
	}
}

func TestDiskPicksRejected(t *testing.T) {
	for _, tc := range []struct {
		name  string
		picks []DiskPick
		plan  []FaultEvent
	}{
		{"node out of range", []DiskPick{{Node: 3, Op: 1}}, nil},
		{"negative op", []DiskPick{{Node: 0, Op: -1}}, nil},
		{"bad errno", []DiskPick{{Node: 0, Op: 1, Errno: disk.EBADF}}, nil},
		{"duplicate", []DiskPick{{Node: 0, Op: 1}, {Node: 0, Op: 1, Errno: disk.EIO}}, nil},
		{"duplicate with plan", []DiskPick{{Node: 1, Op: 4}}, []FaultEvent{{Kind: FDiskPick, Nodes: []int{1}, Op: 4, Path: "eio"}}},
		{"plan bad outcome", nil, []FaultEvent{{Kind: FDiskPick, Nodes: []int{1}, Op: 4, Path: "EIO"}}},
		{"plan two nodes", nil, []FaultEvent{{Kind: FDiskPick, Nodes: []int{0, 1}, Op: 4, Path: "ok"}}},
	} {
		cfg := Config{RunSpec: RunSpec{Nodes: 3, DiskPicks: tc.picks}}
		if tc.plan != nil {
			cfg.Plan = &Plan{Format: PlanFormat, Version: PlanVersion, Faults: tc.plan}
		}
		if err := cfg.check(); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
	ok := Config{
		RunSpec: RunSpec{
			Nodes:     3,
			DiskPicks: []DiskPick{{Node: 2, Op: 9, Errno: disk.ENOSPC}},
			Plan:      &Plan{Format: PlanFormat, Version: PlanVersion, Faults: []FaultEvent{{Kind: FDiskPick, Nodes: []int{1}, Op: 4, Path: "ok"}}},
		},
	}
	if err := ok.check(); err != nil {
		t.Fatal(err)
	}
}

// TestKindRegistry finds every fault kind constant (an F* string constant
// of this package, from the source, so a new kind cannot be missed) and
// checks that each is known to Validate and to FaultEvent.String, and is in
// exactly one class: an op fault (IsOpFault, Arm plans), a disk state
// (IsDiskState), the disk pick, or a timed fault applyFaults handles.
func TestKindRegistry(t *testing.T) {
	kinds := faultKindConsts(t)
	if len(kinds) < 20 {
		t.Fatalf("found only %d kinds: %v", len(kinds), kinds)
	}
	timed := map[string]bool{FPartition: true, FOneWay: true, FIsolate: true, FKill: true, FPowerLoss: true,
		FPowerLossAll: true, FPause: true, FClockStep: true, FSlowDisk: true, FSlowIO: true, FCrossFile: true}
	for name, k := range kinds {
		classes := 0
		for _, in := range []bool{IsOpFault(k), IsDiskState(k), k == FDiskPick, timed[k]} {
			if in {
				classes++
			}
		}
		if classes != 1 {
			t.Errorf("%s (%q) is in %d kind classes, want 1", name, k, classes)
		}
		p := &Plan{Faults: []FaultEvent{{Kind: k}}}
		if err := p.Validate(3); err != nil && strings.Contains(err.Error(), "unknown kind") {
			t.Errorf("%s (%q): Validate does not know it", name, k)
		}
		e := FaultEvent{Kind: k, Nodes: []int{0}}
		if head := strings.TrimRight(fmt.Sprintf("%-14v %-14s", e.At, e.Kind), " "); len(strings.TrimRight(e.String(), " ")) <= len(head) {
			t.Errorf("%s (%q): String renders nothing for it: %q", name, k, e.String())
		}
	}
	if IsOpFault(FDiskPick) {
		t.Error("disk-pick is not an Arm op fault: mangosim exec's splitPlan would send it to Arm.Ops, which ignores it")
	}
}

// faultKindConsts are the package's F[A-Z]* constants with a string literal
// value, by name.
func faultKindConsts(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, sp := range g.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if len(n.Name) < 2 || n.Name[0] != 'F' || n.Name[1] < 'A' || n.Name[1] > 'Z' || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						out[n.Name] = v
					}
				}
			}
		}
	}
	return out
}
