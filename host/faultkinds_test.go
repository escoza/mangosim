package host

import (
	"testing"
)

// wantFaultKinds is the table's draw order, the trace contract H1 pins: the
// kinds and -mix names in the order genFaults walks them.
var wantFaultKinds = []struct{ kind, mix string }{
	{FPartition, "partition"}, {FOneWay, "oneway"}, {FIsolate, "leader"},
	{FKill, "kill"}, {FPowerLoss, "power"}, {FPowerLossAll, "powerall"},
	{FPause, "pause"}, {FClockStep, "clock"}, {FSlowDisk, "slowdisk"},
	{FDiskFull, "diskfull"}, {FBadRange, "badrange"}, {FFSReadonly, "fsro"},
	{FFSShutdown, "fsshutdown"}, {FSlowIO, "slowio"}, {FCrossFile, "crossfile"},
}

// TestFaultKindsTable is the faultKinds table test (A3): the golden draw
// order, unique non-empty names, every drawable F* constant of the package
// in the table exactly once, the weight accessors on the FaultMix fields in
// table order, and IsDiskState exactly the table's disk rows.
func TestFaultKindsTable(t *testing.T) {
	if len(faultKinds) != len(wantFaultKinds) {
		t.Fatalf("faultKinds has %d rows, want %d", len(faultKinds), len(wantFaultKinds))
	}
	rows := map[string]int{} // kind -> times seen
	for i, fk := range faultKinds {
		w := wantFaultKinds[i]
		if fk.kind != w.kind || fk.mix != w.mix {
			t.Errorf("row %d is {%s %s}, want {%s %s}: the draw order is append-only (H1)", i, fk.kind, fk.mix, w.kind, w.mix)
		}
		if fk.kind == "" || fk.mix == "" {
			t.Errorf("row %d has an empty kind or mix name", i)
		}
		if fk.weight == nil || fk.gen == nil || fk.apply == nil || fk.validate == nil || fk.describe == nil {
			t.Errorf("row %d (%s) is missing a func", i, fk.kind)
		}
		rows[fk.kind]++
	}
	for k, n := range rows {
		if n != 1 {
			t.Errorf("kind %q is in the table %d times, want 1", k, n)
		}
	}
	// Every F* constant of this package the seeded draw can pick (not an op
	// fault, arm.go; not the disk pick, pick.go) is a table row, exactly
	// once: a kind constant added without its row fails here.
	drawn := map[string]bool{}
	for _, k := range faultKindConsts(t) {
		if !IsOpFault(k) && k != FDiskPick {
			drawn[k] = true
		}
	}
	for k := range drawn {
		if rows[k] != 1 {
			t.Errorf("kind %q (an F* constant the draw can pick) is in the table %d times, want exactly 1", k, rows[k])
		}
	}
	if len(drawn) != len(faultKinds) {
		t.Errorf("%d drawable F* constants but %d table rows", len(drawn), len(faultKinds))
	}
	// The weight accessors hit the FaultMix fields in table order: two rows
	// sharing a field would make one weight shadow the other's band.
	var m FaultMix
	for i, fk := range faultKinds {
		*fk.weight(&m) = i + 1
	}
	want := FaultMix{Partition: 1, OneWay: 2, IsolateLeader: 3, Kill: 4, PowerLoss: 5, PowerLossAll: 6,
		Pause: 7, ClockStep: 8, SlowDisk: 9, DiskFull: 10, BadRange: 11, FSReadonly: 12, FSShutdown: 13, SlowIO: 14, CrossFile: 15}
	if m != want {
		t.Fatalf("weight accessors do not hit the FaultMix fields in table order: %+v", m)
	}
	// IsDiskState is the table's disk flag: exactly the persistent disk
	// kinds, and nothing else (op kinds, the pick, unknown kinds).
	disk := map[string]bool{FDiskFull: true, FBadRange: true, FFSReadonly: true, FFSShutdown: true}
	for _, fk := range faultKinds {
		if fk.disk != disk[fk.kind] {
			t.Errorf("row %s: disk = %v, want %v", fk.kind, fk.disk, disk[fk.kind])
		}
		if IsDiskState(fk.kind) != fk.disk {
			t.Errorf("IsDiskState(%q) does not match the row's disk flag", fk.kind)
		}
	}
	// quiet is exactly slow-io and cross-file: Spec lists them only when
	// their weight is set.
	for _, fk := range faultKinds {
		if q := fk.kind == FSlowIO || fk.kind == FCrossFile; fk.quiet != q {
			t.Errorf("row %s: quiet = %v, want %v", fk.kind, fk.quiet, q)
		}
	}
	// window is exactly the window kinds, never with disk; the rows that
	// are neither are the point kinds. IsWindow reads the flag, IsTimed is
	// "a row", and TimedKinds is the rows' kinds in table order.
	window := map[string]bool{FPartition: true, FOneWay: true, FIsolate: true, FPause: true, FSlowDisk: true, FSlowIO: true}
	point := map[string]bool{FKill: true, FPowerLoss: true, FPowerLossAll: true, FClockStep: true, FCrossFile: true}
	tk := TimedKinds()
	if len(tk) != len(faultKinds) {
		t.Fatalf("TimedKinds() = %v, want the %d rows", tk, len(faultKinds))
	}
	for i, fk := range faultKinds {
		if fk.window != window[fk.kind] {
			t.Errorf("row %s: window = %v, want %v", fk.kind, fk.window, window[fk.kind])
		}
		if n := btoi(fk.window) + btoi(fk.disk) + btoi(point[fk.kind]); n != 1 {
			t.Errorf("row %s: window=%v disk=%v point=%v, want exactly one", fk.kind, fk.window, fk.disk, point[fk.kind])
		}
		if IsWindow(fk.kind) != fk.window || !IsTimed(fk.kind) || tk[i] != fk.kind {
			t.Errorf("row %s: IsWindow=%v IsTimed=%v TimedKinds[%d]=%q", fk.kind, IsWindow(fk.kind), IsTimed(fk.kind), i, tk[i])
		}
	}
	tk[0] = "changed"
	if TimedKinds()[0] != FPartition || tk[0] != "changed" {
		t.Error("TimedKinds shares its slice with the caller")
	}
	for _, k := range []string{FDiskEIO, FDiskENOSPC, FNetDrop, FNetReset, FNetLoss, FUDPLoss, FUDPReorder, FUDPDup, FSYNDrop, FFINDrop, FDiskPick, "no-such-kind", ""} {
		if IsDiskState(k) || IsWindow(k) || IsTimed(k) {
			t.Errorf("%q: IsDiskState=%v IsWindow=%v IsTimed=%v, want all false", k, IsDiskState(k), IsWindow(k), IsTimed(k))
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestParseMixKinds: every -mix name in the table round-trips through
// ParseMix (a bare name zeroes only its own weight, name=n sets n), and the
// error texts are byte-for-byte the ones the hand-written map gave.
func TestParseMixKinds(t *testing.T) {
	all := FaultMix{Partition: 1, OneWay: 1, IsolateLeader: 1, Kill: 1, PowerLoss: 1, PowerLossAll: 1,
		Pause: 1, ClockStep: 1, SlowDisk: 1, DiskFull: 1, BadRange: 1, FSReadonly: 1, FSShutdown: 1, SlowIO: 1, CrossFile: 1}
	spec := ""
	for _, fk := range faultKinds {
		if spec != "" {
			spec += ","
		}
		spec += fk.mix + "=1"
		m := all
		if err := ParseMix(fk.mix, &m); err != nil {
			t.Fatalf("ParseMix(%q): %v", fk.mix, err)
		}
		if w := *fk.weight(&m); w != 0 {
			t.Errorf("ParseMix(%q) left weight %d, want 0", fk.mix, w)
		}
		*fk.weight(&m) = 1
		if m != all {
			t.Errorf("ParseMix(%q) moved another kind's weight: %+v", fk.mix, m)
		}
		m = FaultMix{}
		if err := ParseMix(fk.mix+"=7", &m); err != nil {
			t.Fatalf("ParseMix(%q=7): %v", fk.mix, err)
		}
		if w := *fk.weight(&m); w != 7 {
			t.Errorf("ParseMix(%q=7) set weight %d, want 7", fk.mix, w)
		}
	}
	m := FaultMix{}
	if err := ParseMix(spec, &m); err != nil {
		t.Fatalf("ParseMix(every name): %v", err)
	}
	if n := m.total(); n != len(faultKinds) {
		t.Errorf("every kind at weight 1 totals %d, want %d", n, len(faultKinds))
	}
	if err := ParseMix("nope", &m); err == nil || err.Error() != `unknown fault kind "nope"` {
		t.Errorf("unknown mix name: got %v, want %q", err, `unknown fault kind "nope"`)
	}
	if err := ParseMix("kill=x", &m); err == nil || err.Error() != `bad weight "x" for fault kind "kill"` {
		t.Errorf("bad weight: got %v, want %q", err, `bad weight "x" for fault kind "kill"`)
	}
}

// TestMixSpecPinned: FaultMix.Spec (a swarm's -mix spelling, carried in run
// ids) still lists the kinds in table order, the disk kinds only when set.
func TestMixSpecPinned(t *testing.T) {
	m := FaultMix{Partition: 3, OneWay: 2, IsolateLeader: 3, Kill: 2, PowerLoss: 3, PowerLossAll: 1,
		Pause: 2, ClockStep: 2, SlowDisk: 2, BadRange: 4}
	want := "partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2,slowdisk=2,badrange=4"
	if got := m.Spec(); got != want {
		t.Fatalf("Spec() = %q, want %q", got, want)
	}
}
