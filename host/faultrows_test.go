package host

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The row oracle pins, per fault kind, the three columns the draw oracle
// (genfaults_test.go) cannot see: what applyFaults appends to the Config and
// traces, what Plan.Validate reports for each of the kind's checks, and how
// FaultEvent.String describes the event. Everything goes through the
// behaviour (applyFaults, Validate, String), never the table, so the same
// golden holds for the switch code and the faultKinds refactor: a changed
// row is a changed golden line.

// faultRowEvents is one representative event per fault kind, valid against
// Validate(3): apply and each kind's "ok" validate line run on all of them.
// The kill kinds carry the restart arm; the stays-dead arm (Dur 0) is
// faultRowExtra.
var faultRowEvents = []FaultEvent{
	{ID: 1, At: Dur(time.Second), Kind: FPartition, Nodes: []int{1}, Dur: Dur(2 * time.Second)},
	{ID: 2, At: Dur(1500 * time.Millisecond), Kind: FOneWay, Nodes: []int{0}, Dur: Dur(2 * time.Second)},
	{ID: 3, At: Dur(2 * time.Second), Kind: FIsolate, Dur: Dur(3 * time.Second), OneWay: true},
	{ID: 4, At: Dur(2500 * time.Millisecond), Kind: FKill, Nodes: []int{2}, Dur: Dur(1200 * time.Millisecond)},
	{ID: 5, At: Dur(3 * time.Second), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(900 * time.Millisecond)},
	{ID: 6, At: Dur(3500 * time.Millisecond), Kind: FPowerLossAll, Nodes: []int{0, 1, 2},
		Durs: []Dur{Dur(700 * time.Millisecond), Dur(1 * time.Second), Dur(1500 * time.Millisecond)}},
	{ID: 7, At: Dur(4 * time.Second), Kind: FPause, Nodes: []int{1}, Dur: Dur(2 * time.Second)},
	{ID: 8, At: Dur(4500 * time.Millisecond), Kind: FClockStep, Nodes: []int{2},
		Mono: Dur(time.Second), Real: Dur(-30 * time.Minute)},
	{ID: 9, At: Dur(5 * time.Second), Kind: FSlowDisk, Nodes: []int{0}, Dur: Dur(2 * time.Second), Factor: 40},
	{ID: 10, At: Dur(5500 * time.Millisecond), Kind: FDiskFull, Nodes: []int{0, 2}, Dur: Dur(2 * time.Second)},
	{ID: 11, At: Dur(6 * time.Second), Kind: FBadRange, Nodes: []int{1}, Dur: Dur(2 * time.Second),
		Path: "wal", From: 512, To: 4096},
	{ID: 12, At: Dur(6500 * time.Millisecond), Kind: FFSReadonly, Nodes: []int{2}, Dur: Dur(2 * time.Second)},
	{ID: 13, At: Dur(7 * time.Second), Kind: FFSShutdown, Nodes: []int{0}, Dur: Dur(2 * time.Second)},
	// Appended with the slow-io row (PR-A2): ID 17, after the extras' 14-16.
	{ID: 17, At: Dur(7500 * time.Millisecond), Kind: FSlowIO, Nodes: []int{1}, Dur: Dur(3 * time.Second), Factor: 25},
	// Appended with the cross-file row (PR-C): both paths named, and both
	// left to resolve when the event fires.
	{ID: 18, At: Dur(8 * time.Second), Kind: FCrossFile, Nodes: []int{2}, Path: "wal", Path2: "dir/m1"},
	{ID: 19, At: Dur(8500 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}},
}

// faultRowExtra pins apply arms the representative events miss: a restart
// delay of 0 (RestartAt 0, "stays dead") per kill kind, and a 0 delay inside
// a power-loss-all list.
var faultRowExtra = []FaultEvent{
	{ID: 14, At: Dur(time.Second), Kind: FKill, Nodes: []int{0}, Dur: Dur(0)},
	{ID: 15, At: Dur(1500 * time.Millisecond), Kind: FPowerLoss, Nodes: []int{1}, Dur: Dur(0)},
	{ID: 16, At: Dur(3 * time.Second), Kind: FPowerLossAll, Nodes: []int{0, 1},
		Durs: []Dur{Dur(0), Dur(1 * time.Second)}},
}

// faultRowCheck is one Validate probe: ev is validated alone against 3
// servers and must trip exactly its named check (or, named "ok", nothing).
type faultRowCheck struct {
	name string     // golden label: the check it trips, or "ok"
	ev   FaultEvent // the event validated alone; only its named check may fire
}

// faultRowChecks covers every kind's checks once each: a dropped check or a
// reworded message in a row changes its line; a check that fires when it
// should not adds one. The two bad-range lines after the row's own checks
// pin Validate's outer from/to check for that kind.
var faultRowChecks = []faultRowCheck{
	{"partition nodes-empty", FaultEvent{At: Dur(time.Second), Kind: FPartition, Dur: Dur(2 * time.Second)}},
	{"partition dur-le-0", FaultEvent{At: Dur(time.Second), Kind: FPartition, Nodes: []int{1}}},
	{"oneway nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FOneWay, Nodes: []int{0, 1}, Dur: Dur(2 * time.Second)}},
	{"oneway dur-le-0", FaultEvent{At: Dur(time.Second), Kind: FOneWay, Nodes: []int{0}}},
	{"isolate nodes-ne-0", FaultEvent{At: Dur(time.Second), Kind: FIsolate, Nodes: []int{1}, Dur: Dur(2 * time.Second)}},
	{"isolate dur-le-0", FaultEvent{At: Dur(time.Second), Kind: FIsolate}},
	{"kill nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FKill, Nodes: []int{0, 1}, Dur: Dur(time.Second)}},
	{"kill dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FKill, Nodes: []int{2}, Dur: Dur(-time.Second)}},
	{"power nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FPowerLoss, Nodes: []int{0, 1}, Dur: Dur(time.Second)}},
	{"power dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(-time.Second)}},
	{"powerall durs-mismatch", FaultEvent{At: Dur(time.Second), Kind: FPowerLossAll, Nodes: []int{0, 1}, Durs: []Dur{Dur(time.Second)}}},
	{"powerall dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FPowerLossAll, Nodes: []int{0, 1},
		Durs: []Dur{Dur(-time.Second), Dur(time.Second)}}},
	{"pause nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FPause, Nodes: []int{0, 1}, Dur: Dur(2 * time.Second)}},
	{"pause dur-le-0", FaultEvent{At: Dur(time.Second), Kind: FPause, Nodes: []int{0}}},
	{"clock nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FClockStep, Nodes: []int{0, 1}, Mono: Dur(time.Second)}},
	{"clock mono-lt-0", FaultEvent{At: Dur(time.Second), Kind: FClockStep, Nodes: []int{0}, Mono: Dur(-time.Second)}},
	{"slowdisk nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FSlowDisk, Nodes: []int{0, 1}, Dur: Dur(2 * time.Second), Factor: 2}},
	{"slowdisk dur-le-0", FaultEvent{At: Dur(time.Second), Kind: FSlowDisk, Nodes: []int{0}, Factor: 2}},
	{"slowdisk factor-lt-1", FaultEvent{At: Dur(time.Second), Kind: FSlowDisk, Nodes: []int{0}, Dur: Dur(2 * time.Second)}},
	{"diskfull nodes-empty", FaultEvent{At: Dur(time.Second), Kind: FDiskFull, Dur: Dur(2 * time.Second)}},
	{"diskfull dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FDiskFull, Nodes: []int{0}, Dur: Dur(-time.Second)}},
	{"badrange nodes-empty", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Dur: Dur(2 * time.Second), From: 512, To: 4096}},
	{"badrange dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{0}, Dur: Dur(-time.Second)}},
	{"badrange outer from-lt-0", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{0}, Dur: Dur(2 * time.Second), From: -512}},
	{"badrange outer to-le-from", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{0}, Dur: Dur(2 * time.Second), From: 512, To: 512}},
	{"fsro nodes-empty", FaultEvent{At: Dur(time.Second), Kind: FFSReadonly, Dur: Dur(2 * time.Second)}},
	{"fsro dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FFSReadonly, Nodes: []int{0}, Dur: Dur(-time.Second)}},
	{"fsshutdown nodes-empty", FaultEvent{At: Dur(time.Second), Kind: FFSShutdown, Dur: Dur(2 * time.Second)}},
	{"fsshutdown dur-lt-0", FaultEvent{At: Dur(time.Second), Kind: FFSShutdown, Nodes: []int{0}, Dur: Dur(-time.Second)}},
	{"slowio nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FSlowIO, Nodes: []int{0, 1}, Dur: Dur(2 * time.Second), Factor: 2}},
	{"slowio dur-le-0", FaultEvent{At: Dur(time.Second), Kind: FSlowIO, Nodes: []int{0}, Factor: 2}},
	{"slowio factor-lt-1", FaultEvent{At: Dur(time.Second), Kind: FSlowIO, Nodes: []int{0}, Dur: Dur(2 * time.Second)}},
	{"slowio factor-eq-1 ok", FaultEvent{At: Dur(time.Second), Kind: FSlowIO, Nodes: []int{0}, Dur: Dur(2 * time.Second), Factor: 1}},
	{"slowio node-out-of-range", FaultEvent{At: Dur(time.Second), Kind: FSlowIO, Nodes: []int{3}, Dur: Dur(2 * time.Second), Factor: 2}},
	{"crossfile nodes-ne-1", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0, 1}}},
	{"crossfile nodes-empty", FaultEvent{At: Dur(time.Second), Kind: FCrossFile}},
	{"crossfile dur-ne-0", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0}, Dur: Dur(time.Second)}},
	{"crossfile same-path", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0}, Path: "wal", Path2: "wal"}},
	{"crossfile both-empty ok", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0}}},
	{"crossfile path2-only ok", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0}, Path2: "wal"}},
	{"crossfile node-out-of-range", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{3}}},
	{"crossfile from-set", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0}, From: 512}},
	{"path2 on bad-range", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{1}, Dur: Dur(2 * time.Second), Path: "wal", Path2: "m1"}},
	{"path2 on kill", FaultEvent{At: Dur(time.Second), Kind: FKill, Nodes: []int{1}, Path2: "m1"}},
}

// faultRowDescribe pins FaultEvent.String per kind, including the arms the
// representative events miss: the multi-node node column, bad-range's path /
// no-path and to / until-the-end arms, and the kill kinds' stays-dead arm.
var faultRowDescribe = []faultRowCheck{
	{"partition 2 nodes", FaultEvent{At: Dur(time.Second), Kind: FPartition, Nodes: []int{0, 1}, Dur: Dur(2 * time.Second)}},
	{"oneway", FaultEvent{At: Dur(time.Second), Kind: FOneWay, Nodes: []int{0}, Dur: Dur(2 * time.Second)}},
	{"isolate oneway=true", FaultEvent{At: Dur(time.Second), Kind: FIsolate, Dur: Dur(2 * time.Second), OneWay: true}},
	{"isolate oneway=false", FaultEvent{At: Dur(time.Second), Kind: FIsolate, Dur: Dur(2 * time.Second), OneWay: false}},
	{"kill restart", FaultEvent{At: Dur(time.Second), Kind: FKill, Nodes: []int{2}, Dur: Dur(1200 * time.Millisecond)}},
	{"kill stays dead", FaultEvent{At: Dur(time.Second), Kind: FKill, Nodes: []int{2}, Dur: Dur(0)}},
	{"power restart", FaultEvent{At: Dur(time.Second), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(900 * time.Millisecond)}},
	{"power stays dead", FaultEvent{At: Dur(time.Second), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(0)}},
	{"powerall", FaultEvent{At: Dur(time.Second), Kind: FPowerLossAll, Nodes: []int{0, 1},
		Durs: []Dur{Dur(0), Dur(1 * time.Second)}}},
	{"pause", FaultEvent{At: Dur(time.Second), Kind: FPause, Nodes: []int{1}, Dur: Dur(2 * time.Second)}},
	{"clock real negative", FaultEvent{At: Dur(time.Second), Kind: FClockStep, Nodes: []int{2},
		Mono: Dur(time.Second), Real: Dur(-30 * time.Minute)}},
	{"slowdisk", FaultEvent{At: Dur(time.Second), Kind: FSlowDisk, Nodes: []int{0}, Dur: Dur(2 * time.Second), Factor: 40}},
	{"diskfull for dur", FaultEvent{At: Dur(time.Second), Kind: FDiskFull, Nodes: []int{0}, Dur: Dur(2 * time.Second)}},
	{"diskfull until end", FaultEvent{At: Dur(time.Second), Kind: FDiskFull, Nodes: []int{0}, Dur: Dur(0)}},
	{"badrange path to", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{1}, Dur: Dur(2 * time.Second),
		Path: "wal", From: 512, To: 4096}},
	{"badrange path end", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{1}, Dur: Dur(2 * time.Second),
		Path: "wal", From: 512, To: 0}},
	{"badrange largest to", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{1}, Dur: Dur(2 * time.Second),
		From: 0, To: 4096}},
	{"badrange largest end until end", FaultEvent{At: Dur(time.Second), Kind: FBadRange, Nodes: []int{1}, Dur: Dur(0),
		From: 0, To: 0}},
	{"fsro", FaultEvent{At: Dur(time.Second), Kind: FFSReadonly, Nodes: []int{2}, Dur: Dur(2 * time.Second)}},
	{"fsshutdown", FaultEvent{At: Dur(time.Second), Kind: FFSShutdown, Nodes: []int{0}, Dur: Dur(2 * time.Second)}},
	{"slowio", FaultEvent{At: Dur(time.Second), Kind: FSlowIO, Nodes: []int{2}, Dur: Dur(2 * time.Second), Factor: 33}},
	{"crossfile paths", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{2}, Path: "wal", Path2: "dir/m1"}},
	{"crossfile resolved", FaultEvent{At: Dur(time.Second), Kind: FCrossFile, Nodes: []int{0}}},
}

// dumpFaultRowApply applies one event to a bare Sim and renders the trace
// line and every Config fault list the apply touched (a bare Sim starts
// empty, so each list is exactly what the row appended).
func dumpFaultRowApply(b *strings.Builder, e FaultEvent) {
	s := &Sim{}
	s.applyFaults([]FaultEvent{e})
	fmt.Fprintf(b, "apply %s %d\n", e.Kind, e.ID)
	fmt.Fprintf(b, "trace %q\n", strings.TrimSuffix(s.trace.String(), "\n"))
	fmt.Fprintf(b, "cfg partitions=%+v kills=%+v pauses=%+v clocksteps=%+v slowdisks=%+v diskfaults=%+v\n",
		s.cfg.Net.Partitions, s.cfg.Kills, s.cfg.Pauses, s.cfg.ClockSteps, s.cfg.SlowDisks, s.cfg.DiskFaults)
	if len(s.cfg.SlowIOs) > 0 { // printed only when set, so the older rows' lines keep their bytes
		fmt.Fprintf(b, "cfg slowios=%+v\n", s.cfg.SlowIOs)
	}
}

// dumpFaultRows renders the whole row oracle: the apply, validate and
// describe sections, one line per kind per arm, in a fixed order.
func dumpFaultRows(b *strings.Builder) {
	for _, e := range faultRowEvents {
		dumpFaultRowApply(b, e)
	}
	for _, e := range faultRowExtra {
		dumpFaultRowApply(b, e)
	}
	for _, c := range faultRowChecks {
		err := (&Plan{Faults: []FaultEvent{c.ev}}).Validate(3)
		if err == nil {
			fmt.Fprintf(b, "validate %s <nil>\n", c.name)
		} else {
			fmt.Fprintf(b, "validate %s %s\n", c.name, err)
		}
	}
	for _, e := range faultRowEvents {
		err := (&Plan{Faults: []FaultEvent{e}}).Validate(3)
		if err != nil {
			fmt.Fprintf(b, "validate %s ok want <nil>, have %s\n", e.Kind, err)
		} else {
			fmt.Fprintf(b, "validate %s ok <nil>\n", e.Kind)
		}
	}
	for _, c := range faultRowDescribe {
		fmt.Fprintf(b, "describe %s %q\n", c.name, c.ev.String())
	}
}

// TestFaultRowsOracle pins every fault-kind row's apply (the trace line and
// the Config appends), validate (each check's exact message, one probe per
// check, plus a valid event per kind) and describe (FaultEvent.String, every
// arm) against testdata/faultrows.golden. The golden was recorded from the
// pre-refactor switch code and must never move: a row is behaviour, and a
// changed row is a changed golden line. Regenerate with -update only to
// re-review a deliberate behaviour change.
func TestFaultRowsOracle(t *testing.T) {
	var b strings.Builder
	dumpFaultRows(&b)
	const path = "testdata/faultrows.golden"
	if *updateGolden {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %s", path)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	got, wl := b.String(), strings.Split(string(want), "\n")
	gl := strings.Split(got, "\n")
	i := 0
	for ; i < len(gl) && i < len(wl) && gl[i] == wl[i]; i++ {
	}
	if got != string(want) {
		t.Fatalf("fault row oracle moved: first differing line %d (of %d want %d):\n got %s\nwant %s\nregenerate with -update only for a deliberate behaviour change",
			i+1, len(gl), len(wl), lineAt(gl, i), lineAt(wl, i))
	}
}

// lineAt returns line i of ls, or a marker when i is past the end.
func lineAt(ls []string, i int) string {
	if i < len(ls) {
		return ls[i]
	}
	return "<no such line>"
}
