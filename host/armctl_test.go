package host

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A SYN or FIN the net profile draws a drop on is a recorded op fault
// (FSYNDrop, FFINDrop; arm.go), as a data segment's drop is: one
// Result.OpFaults entry per "drop SYN" / "drop FIN" trace line, numbered in
// streams apart from the data segments, so the recorded plan replays the
// run, a plan without the fault injects nothing, and with the profile off
// nothing is recorded. Guest: host/testdata/tcponce, which after "SERVER
// listening" sends one SYN (n1->n0), one data segment (n1->n0) and two FINs
// (n1->n0, then n0->n1).

var (
	ctlOnce sync.Once
	ctlWasm []byte
)

func tcponceWasm(t *testing.T) []byte {
	t.Helper()
	ctlOnce.Do(func() { ctlWasm = buildWasm(t, "./testdata/tcponce") })
	if ctlWasm == nil {
		t.Fatal("tcponce guest did not build")
	}
	return ctlWasm
}

// ctlNet is the latency and RTO of every run below, with the drop coin at drop.
func ctlNet(drop float64) NetConfig {
	return NetConfig{MinLat: time.Millisecond, MaxLat: 4 * time.Millisecond, RTO: 200 * time.Millisecond, DropProb: drop}
}

// tcponceCfg arms on "SERVER listening" at net's rates, with the op plan ops
// of this host's plan version (nil: the drawn outcomes; empty: no fault).
func tcponceCfg(seed uint64, net NetConfig, ops []FaultEvent) Config {
	c := Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  2,
			StopAt: time.Second,
			Net:    ctlNet(0),
			Args:   func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
		},
	}
	c.Arm = &Arm{On: "SERVER", Net: net, Ops: ops, OpsVersion: PlanVersion}
	return c
}

// runOnce runs tcponce and fails unless both nodes finished cleanly after
// the window opened.
func runOnce(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(tcponceWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"faults armed", "SYN arrived", "FINAL read=eof", "FINAL shut=ok read=eof"} {
		if !bytes.Contains(r.Trace, []byte(want)) {
			t.Fatalf("trace has no %q:\n%s", want, r.Trace)
		}
	}
	return r
}

// ctlWant is the recorded fault of each tcponce segment the profile can
// drop, by its trace's drop line "<what> n<a>->n<b>": the kind, the sender
// and the op, the count of that stream's sends before it (so the data
// segment is op 0 whether or not the SYN before it was dropped).
var ctlWant = map[string]FaultEvent{
	"SYN n1->n0": {Kind: FSYNDrop, Nodes: []int{1}, Op: 0},
	"seg n1->n0": {Kind: FNetDrop, Nodes: []int{1}, Op: 0},
	"FIN n1->n0": {Kind: FFINDrop, Nodes: []int{1}, Op: 0},
	"FIN n0->n1": {Kind: FFINDrop, Nodes: []int{0}, Op: 1},
}

// drops lists a trace's net "drop <what> n<a>->n<b>" lines as
// "<what> n<a>->n<b>".
func drops(trace []byte) []string {
	var out []string
	for _, l := range strings.Split(string(trace), "\n") {
		if f := strings.Fields(l); len(f) >= 5 && f[1] == "net" && f[2] == "drop" {
			out = append(out, f[3]+" "+f[4])
		}
	}
	return out
}

// ctlRecorded fails unless r's drop lines and its OpFaults say the same
// thing, in order, each as ctlWant has it.
func ctlRecorded(t *testing.T, what string, r *Result) {
	t.Helper()
	got := drops(r.Trace)
	if len(got) != len(r.OpFaults) {
		t.Fatalf("%s: %d drop lines %v but %d OpFaults %v", what, len(got), got, len(r.OpFaults), r.OpFaults)
	}
	for i, f := range r.OpFaults {
		w, ok := ctlWant[got[i]]
		if !ok {
			t.Fatalf("%s: drop line %q is not a tcponce segment", what, got[i])
		}
		if f.Kind != w.Kind || f.Op != w.Op || len(f.Nodes) != 1 || f.Nodes[0] != w.Nodes[0] || f.ID != i {
			t.Errorf("%s: OpFaults[%d] = %+v, want %+v with ID %d", what, i, f, w, i)
		}
		name := map[string]string{FSYNDrop: "SYN", FFINDrop: "FIN", FNetDrop: "segment"}[w.Kind]
		if want := fmt.Sprintf(" n%d %s #%d", w.Nodes[0], name, w.Op); !strings.HasSuffix(f.String(), want) {
			t.Errorf("%s: OpFaults[%d] renders %q, want it to end with %q", what, i, f.String(), want)
		}
	}
}

// withoutKind is the plan fs without its kind events: never nil, which
// would mean "no plan" to Arm.Ops.
func withoutKind(fs []FaultEvent, kind string) []FaultEvent {
	out := make([]FaultEvent, 0, len(fs))
	for _, f := range fs {
		if f.Kind != kind {
			out = append(out, f)
		}
	}
	return out
}

// ctlKinds reports whether fs holds exactly the kinds want, in order.
func ctlKinds(fs []FaultEvent, want ...string) bool {
	if len(fs) != len(want) {
		return false
	}
	for i, f := range fs {
		if f.Kind != want[i] {
			return false
		}
	}
	return true
}

// ctlSeed is the first seed of [1, 64] whose armed run at rates records
// exactly the kinds want, in order. It fails when no seed does: the coin at
// 1/2 over the guest's four sends gives each pattern of kinds a 1 in 16
// chance a seed.
func ctlSeed(t *testing.T, rates NetConfig, want ...string) uint64 {
	t.Helper()
	for seed := uint64(1); seed <= 64; seed++ {
		r, err := Run(tcponceWasm(t), tcponceCfg(seed, rates, nil))
		if err == nil && ctlKinds(r.OpFaults, want...) {
			return seed
		}
	}
	t.Fatalf("no seed in 1..64 records exactly %v", want)
	return 0
}

// TestArmCtlDropRecorded: a seed whose only drawn fault is a SYN drop (a
// FIN drop; a SYN and a data-segment drop) records exactly that fault; the
// recorded plan replays the trace; the plan without the SYN fault (without
// any one fault) records the rest and nothing of it, and the empty plan is
// the profile-off run, which records nothing.
func TestArmCtlDropRecorded(t *testing.T) {
	rates := ctlNet(0.5)
	rows := []struct {
		name string
		want []string
	}{
		{"only the SYN is dropped", []string{FSYNDrop}},
		{"only a FIN is dropped", []string{FFINDrop}},
		{"a SYN and the data segment are dropped", []string{FSYNDrop, FNetDrop}},
	}
	for _, row := range rows {
		seed := ctlSeed(t, rates, row.want...)
		a := runOnce(t, tcponceCfg(seed, rates, nil))
		if !ctlKinds(a.OpFaults, row.want...) {
			t.Fatalf("%s: seed %d: OpFaults = %v", row.name, seed, a.OpFaults)
		}
		ctlRecorded(t, row.name, a)
		b := runOnce(t, tcponceCfg(seed, rates, append([]FaultEvent{}, a.OpFaults...)))
		if !bytes.Equal(a.Trace, b.Trace) || !sameOpFaults(a.OpFaults, b.OpFaults) {
			t.Errorf("%s: seed %d: replay of the recorded plan differs", row.name, seed)
		}
		for _, kind := range row.want {
			c := runOnce(t, tcponceCfg(seed, rates, withoutKind(a.OpFaults, kind)))
			ctlRecorded(t, row.name+", "+kind+" removed", c)
			if len(c.OpFaults) != len(a.OpFaults)-1 {
				t.Errorf("%s: seed %d: plan without %s records %v", row.name, seed, kind, c.OpFaults)
			}
			if bytes.Equal(a.Trace, c.Trace) {
				t.Errorf("%s: seed %d: removing %s changed nothing", row.name, seed, kind)
			}
		}
		off := runOnce(t, tcponceCfg(seed, ctlNet(0), nil))
		if len(off.OpFaults) != 0 || len(drops(off.Trace)) != 0 {
			t.Errorf("%s: seed %d: the profile off records %v, drops %v", row.name, seed, off.OpFaults, drops(off.Trace))
		}
		none := runOnce(t, tcponceCfg(seed, rates, []FaultEvent{}))
		if len(none.OpFaults) != 0 || !bytes.Equal(none.Trace, off.Trace) {
			t.Errorf("%s: seed %d: the empty plan (%d faults) is not the profile-off run (trace equal: %v)", row.name, seed, len(none.OpFaults), bytes.Equal(none.Trace, off.Trace))
		}
	}
}

// A window that never opens numbers nothing: with the profile's rates never
// armed, no fault is recorded and nothing is dropped, SYN and FIN included.
func TestArmCtlUnarmedRecordsNothing(t *testing.T) {
	c := tcponceCfg(3, ctlNet(0.5), nil)
	c.Arm.On = "never printed"
	r, err := Run(tcponceWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.OpFaults) != 0 || len(drops(r.Trace)) != 0 || bytes.Contains(r.Trace, []byte("faults armed")) {
		t.Fatalf("faults before arming: %v, drops %v", r.OpFaults, drops(r.Trace))
	}
}

// armNet is ctlNet with an RTO of 20ms: a tcparm connection whose every
// segment is dropped is done about 75ms after its dial, before the guest's
// next marker or dial (testdata/tcparm).
func armNet(drop float64) NetConfig {
	return NetConfig{MinLat: time.Millisecond, MaxLat: 4 * time.Millisecond, RTO: 20 * time.Millisecond, DropProb: drop}
}

var (
	armOnce sync.Once
	armWasm []byte
)

func tcparmWasm(t *testing.T) []byte {
	t.Helper()
	armOnce.Do(func() { armWasm = buildWasm(t, "./testdata/tcparm") })
	if armWasm == nil {
		t.Fatal("tcparm guest did not build")
	}
	return armWasm
}

// armCfg runs tcparm with base as the Config's own net (the knobs in effect
// while the window is closed) under arm (nil: no Arm).
func armCfg(base NetConfig, arm *Arm) Config {
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: time.Second,
			Net:    base,
			Args:   func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
		},
	}
	c.Arm = arm
	return c
}

// armRun runs tcparm and fails unless n1's five dials all ended cleanly.
func armRun(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(tcparmWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		want := fmt.Sprintf("FINAL %d shut=ok read=eof", i)
		if !bytes.Contains(r.Trace, []byte(want)) {
			t.Fatalf("trace has no %q:\n%s", want, r.Trace)
		}
	}
	return r
}

// ctlList renders fs as "kind n<node> #<op>": what a replay keeps of each.
func ctlList(fs []FaultEvent) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = fmt.Sprintf("%s n%d #%d", f.Kind, f.Nodes[0], f.Op)
	}
	return out
}

// ctlSections lists a trace's drop lines ("<what> n<a>->n<b>", as drops) per
// arm-window section, and the marker lines in order: one list for the lines
// before the first marker, then one per stretch between the "faults armed"
// and "faults disarmed" lines.
func ctlSections(trace []byte) (sections [][]string, markers []string) {
	sections = [][]string{{}}
	for _, l := range strings.Split(string(trace), "\n") {
		f := strings.Fields(l)
		if len(f) >= 4 && f[1] == "sim" && f[2] == "faults" {
			markers = append(markers, f[3])
			sections = append(sections, nil)
		}
		if len(f) >= 5 && f[1] == "net" && f[2] == "drop" {
			i := len(sections) - 1
			sections[i] = append(sections[i], f[3]+" "+f[4])
		}
	}
	return sections, markers
}

// ctlWindow fails unless r's OpFaults are want (ctlList) and its drop lines
// per window section are sections, split at the markers named (armed and
// disarmed, in order).
func ctlWindow(t *testing.T, what string, r *Result, want []string, sections [][]string, markers ...string) {
	t.Helper()
	if got := ctlList(r.OpFaults); !slices.Equal(got, want) {
		t.Errorf("%s: OpFaults %v, want %v", what, got, want)
	}
	gotSections, gotMarkers := ctlSections(r.Trace)
	if !reflect.DeepEqual(gotSections, sections) {
		t.Errorf("%s: drop lines per window section %v, want %v", what, gotSections, sections)
	}
	if !slices.Equal(gotMarkers, markers) {
		t.Errorf("%s: window markers %v, want %v", what, gotMarkers, markers)
	}
}

// ctlOp is one op fault of kind at op, sent by n1.
func ctlOp(kind string, op int) FaultEvent {
	return FaultEvent{Kind: kind, Op: op, Nodes: []int{1}}
}

// ctlConns is n tcparm connections' drop lines in a row: each sends one SYN,
// one data segment and two FINs, and with the net at drop probability 1
// every one of them is dropped.
func ctlConns(n int) []string {
	var out []string
	for range n {
		out = append(out, "SYN n1->n0", "seg n1->n0", "FIN n1->n0", "FIN n0->n1")
	}
	return out
}

// ctlCtl is n tcparm connections' control-segment drop lines, SYN and FINs
// only: what a version 2 plan leaves to the draw under an empty Ops, where
// the data segments are planned not to drop.
func ctlCtl(n int) []string {
	var out []string
	for range n {
		out = append(out, "SYN n1->n0", "FIN n1->n0", "FIN n0->n1")
	}
	return out
}

// TestArmCtlWindow is the state matrix of the control-segment counters
// (armState.syns, fins) against the data-segment one: window state {no Arm;
// Arm never opened; before the window opens; armed; closed by Off; reopened}
// x segment {SYN; FIN; data}, as the cells where the outcome differs. While
// the window is closed nothing is numbered or recorded, so a drop the
// Config's own net draws on a SYN, a FIN or a data segment stays a trace
// line; from arming on each stream numbers its own sends, continuing across
// a close, and a drop is recorded (no plan) or decided by a version 3 plan; a
// version 2 plan decides no SYN or FIN (ctlPlanVersion), which drop as drawn,
// unrecorded. Guest: host/testdata/tcparm, both nets at drop probability 1,
// which sends one SYN, one data segment and two FINs in each state (two
// connections while armed), so the second armed SYN is op 1 and the
// reopened one op 2.
func TestArmCtlWindow(t *testing.T) {
	all := armNet(1)
	window := &Arm{On: "READY", Off: "PAUSE", Net: all}
	marks := []string{"armed", "disarmed", "armed"}
	one := ctlConns(1)
	drawn := []string{
		"syn-drop n1 #0", "net-drop n1 #0", "fin-drop n1 #0", "fin-drop n0 #1",
		"syn-drop n1 #1", "net-drop n1 #1", "fin-drop n1 #2", "fin-drop n0 #3",
		"syn-drop n1 #2", "net-drop n1 #2", "fin-drop n1 #4", "fin-drop n0 #5",
	}
	draw := armRun(t, armCfg(all, window))
	ctlWindow(t, "draw", draw, drawn, [][]string{one, ctlConns(2), one, one}, marks...)

	for _, tc := range []struct {
		name string
		arm  *Arm // nil: no Arm
	}{
		{"no Arm", nil},
		{"never armed", &Arm{On: "never printed", Off: "PAUSE", Net: all}},
	} {
		r := armRun(t, armCfg(all, tc.arm))
		ctlWindow(t, tc.name, r, nil, [][]string{ctlConns(5)})
	}

	for _, tc := range []struct {
		name             string
		ver              int
		ops              func() []FaultEvent
		want             []string
		closed, in, reop []string // drop lines before the window / while closed, armed, reopened
		same             bool     // the trace is the draw's, byte for byte
	}{
		{"version 3, the recorded faults", 3, func() []FaultEvent { return draw.OpFaults }, drawn,
			one, ctlConns(2), one, true},
		{"version 3, only the second armed SYN", 3, func() []FaultEvent { return []FaultEvent{ctlOp(FSYNDrop, 1)} },
			[]string{"syn-drop n1 #1"}, one, []string{"SYN n1->n0"}, nil, false},
		{"version 3, empty", 3, func() []FaultEvent { return []FaultEvent{} }, nil, one, nil, nil, false},
		{"version 2, the data segments", 2, func() []FaultEvent {
			return []FaultEvent{ctlOp(FNetDrop, 0), ctlOp(FNetDrop, 1), ctlOp(FNetDrop, 2)}
		}, []string{"net-drop n1 #0", "net-drop n1 #1", "net-drop n1 #2"}, one, ctlConns(2), one, true},
		{"version 2, empty", 2, func() []FaultEvent { return []FaultEvent{} }, nil, one, ctlCtl(2), ctlCtl(1), false},
	} {
		r := armRun(t, armCfg(all, &Arm{On: "READY", Off: "PAUSE", Net: all, Ops: tc.ops(), OpsVersion: tc.ver}))
		ctlWindow(t, tc.name, r, tc.want, [][]string{tc.closed, tc.in, one, tc.reop}, marks...)
		if tc.same && !bytes.Equal(r.Trace, draw.Trace) {
			t.Errorf("%s: the replay differs from the draw it agrees with, byte for byte", tc.name)
		}
	}
	if _, err := Run(tcparmWasm(t), armCfg(all, &Arm{On: "READY", Off: "PAUSE", Net: all, Ops: []FaultEvent{ctlOp(FSYNDrop, 0)}, OpsVersion: 2})); err == nil || !strings.Contains(err.Error(), "syn-drop in a version 2 plan") {
		t.Errorf("a syn-drop in a version 2 plan: %v, want the refusal", err)
	}
}

// TestArmCtlOldPlan: a version 2 plan is what the host before syn-drop
// recorded for a seed whose SYN or FIN it dropped, no event for it, and
// decides no SYN or FIN: the drop stays the seed's draw, unrecorded, so the
// replay is the seed run byte for byte (ctlPlanVersion), for a version 1
// plan too. A version 3 plan with the same empty Ops is the profile-off run
// (the replay of the recorded syn-drop is TestArmCtlDropRecorded's row).
// OpsVersion is refused outside 1 to maxPlanVersion with Ops set, on each
// side of both bounds, and a version 2 plan holding a syn-drop or fin-drop
// is refused.
func TestArmCtlOldPlan(t *testing.T) {
	rates := ctlNet(0.5)
	for _, want := range [][]string{{FSYNDrop}, {FFINDrop}} {
		seed := ctlSeed(t, rates, want...)
		a := runOnce(t, tcponceCfg(seed, rates, nil))
		old := tcponceCfg(seed, rates, []FaultEvent{})
		old.Arm.OpsVersion = 2
		b := runOnce(t, old)
		if len(b.OpFaults) != 0 || !bytes.Equal(a.Trace, b.Trace) {
			t.Errorf("seed %d: a version 2 plan (what the host that recorded this seed wrote: nothing) replays %d faults, trace equal to the seed run: %v", seed, len(b.OpFaults), bytes.Equal(a.Trace, b.Trace))
		}
		if got := drops(b.Trace); !slices.Equal(got, drops(a.Trace)) || len(got) == 0 {
			t.Errorf("seed %d: a version 2 plan drops %v, want the seed run's %v", seed, got, drops(a.Trace))
		}
		for _, ver := range []int{1, 2} {
			c := tcponceCfg(seed, rates, []FaultEvent{})
			c.Arm.OpsVersion = ver
			r := runOnce(t, c)
			if len(r.OpFaults) != 0 || !bytes.Equal(r.Trace, a.Trace) {
				t.Errorf("seed %d: an empty version %d plan: %d faults, trace equal to the seed run: %v", seed, ver, len(r.OpFaults), bytes.Equal(r.Trace, a.Trace))
			}
		}
		off := runOnce(t, tcponceCfg(seed, ctlNet(0), nil))
		none := runOnce(t, tcponceCfg(seed, rates, []FaultEvent{}))
		if len(none.OpFaults) != 0 || !bytes.Equal(none.Trace, off.Trace) {
			t.Errorf("seed %d: an empty version 3 plan is not the profile-off run", seed)
		}
		bad := tcponceCfg(seed, rates, a.OpFaults)
		bad.Arm.OpsVersion = 2
		if _, err := Run(tcponceWasm(t), bad); err == nil || !strings.Contains(err.Error(), "in a version 2 plan") {
			t.Errorf("seed %d: a version 2 plan holding %v: %v, want the refusal", seed, a.OpFaults, err)
		}
		// The control event is neither the plan's first nor its last: every
		// event is checked, not only an end one.
		for _, ver := range []int{1, 2} {
			ops := []FaultEvent{{Kind: FNetDrop, Op: 1}, a.OpFaults[0], {ID: 2, Kind: FNetDrop, Op: a.OpFaults[0].Op + 1}}
			m := tcponceCfg(seed, rates, ops)
			m.Arm.OpsVersion = ver
			if _, err := Run(tcponceWasm(t), m); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s in a version %d plan", a.OpFaults[0].Kind, ver)) {
				t.Errorf("seed %d: a version %d plan holding %v in the middle: %v, want the refusal", seed, ver, ops, err)
			}
		}
	}
	for _, tc := range []struct {
		ver  int
		want string // "" accepted, else a substring of the error
	}{
		{-1, "OpsVersion -1 with Ops set"}, {0, "OpsVersion 0 with Ops set"}, {1, ""}, {PlanVersion, ""}, {maxPlanVersion, ""},
		{maxPlanVersion + 1, fmt.Sprintf("OpsVersion %d with Ops set", maxPlanVersion+1)}, {1000, "OpsVersion 1000 with Ops set"},
	} {
		c := tcponceCfg(3, rates, []FaultEvent{})
		c.Arm.OpsVersion = tc.ver
		_, err := Run(tcponceWasm(t), c)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("OpsVersion %d: %v, want accepted", tc.ver, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("OpsVersion %d: %v, want %q", tc.ver, err, tc.want)
		}
	}
	c := tcponceCfg(3, rates, nil) // no Ops: OpsVersion is not read
	c.Arm.OpsVersion = 0
	if _, err := Run(tcponceWasm(t), c); err != nil {
		t.Errorf("OpsVersion 0 without Ops: %v, want accepted", err)
	}
	if PlanVersion < ctlPlanVersion || ctlPlanVersion != 3 {
		t.Errorf("PlanVersion %d, ctlPlanVersion %d: this host writes a plan version that decides SYN and FIN drops (from 3)", PlanVersion, ctlPlanVersion)
	}
}

// TestArmCtlMinNet: MANGOSIM_FAULTS_MIN=1 (Arm.MinNet) guarantees one net
// fault in an armed run, and a recorded SYN or FIN drop is that fault: at a
// seed whose first drop is a SYN (the data segment) nothing is forced and
// the run is the seed's; where no control segment and no data segment is
// drawn, the first data segment is forced as before, with the kind the seed
// picks (netMinKinds).
func TestArmCtlMinNet(t *testing.T) {
	rates := ctlNet(0.5)
	forced := func(seed uint64) string { return netMinKinds[splitmix(seed^0x6d696e666c74)%3] + " n1 #0" }
	for _, tc := range []struct {
		name string
		want []string // the kinds the seed draws, to find it
		min  []string // OpFaults with MinNet
	}{
		{"the first drop is a SYN", []string{FSYNDrop}, []string{"syn-drop n1 #0"}},
		{"the data segment is drawn", []string{FNetDrop}, []string{"net-drop n1 #0"}},
	} {
		seed := ctlSeed(t, rates, tc.want...)
		a := runOnce(t, tcponceCfg(seed, rates, nil))
		c := tcponceCfg(seed, rates, nil)
		c.Arm.MinNet = true
		r := runOnce(t, c)
		if got := ctlList(r.OpFaults); !slices.Equal(got, tc.min) {
			t.Errorf("%s (seed %d): MinNet records %v, want %v: a recorded control-segment drop is the fault", tc.name, seed, got, tc.min)
		}
		if !slices.Equal(drops(r.Trace), drops(a.Trace)) || !bytes.Equal(r.Trace, a.Trace) {
			t.Errorf("%s (seed %d): MinNet moves the trace: drops %v, the draw's %v", tc.name, seed, drops(r.Trace), drops(a.Trace))
		}
		ctlRecorded(t, tc.name+", MinNet", r)
	}
	seed := ctlSeed(t, rates) // nothing drawn: the forced fault ends the connection its own way
	c := tcponceCfg(seed, rates, nil)
	c.Arm.MinNet = true
	r, err := Run(tcponceWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if got := ctlList(r.OpFaults); !slices.Equal(got, []string{forced(seed)}) {
		t.Errorf("nothing drawn (seed %d): MinNet records %v, want the forced %v on the data segment", seed, got, forced(seed))
	}
	// Under a plan MinNet is ignored, as before: an empty plan records nothing.
	seed = ctlSeed(t, rates, FSYNDrop)
	c = tcponceCfg(seed, rates, []FaultEvent{})
	c.Arm.MinNet = true
	if r := runOnce(t, c); len(r.OpFaults) != 0 || len(drops(r.Trace)) != 0 {
		t.Errorf("seed %d: MinNet under an empty plan records %v, drops %v", seed, r.OpFaults, drops(r.Trace))
	}
}
