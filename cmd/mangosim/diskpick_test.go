package main

import (
	"testing"

	"go.escoza.com/mangosim/host"
)

// A MANGOSIM_PLAN disk-pick event is not an Arm op fault: splitPlan keeps it
// in the timed plan (host.Config.Plan), where the host applies it when it
// creates the disk. In Arm.Ops it would be ignored.
func TestSplitPlanKeepsDiskPick(t *testing.T) {
	pick := host.DiskPick{Node: 0, Op: 12}.Event()
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Faults: []host.FaultEvent{
		pick, {Kind: host.FDiskEIO, Op: 3}}}
	ops, timed := splitPlan(p)
	if len(ops) != 1 || ops[0].Kind != host.FDiskEIO {
		t.Fatalf("ops %v", ops)
	}
	if timed == nil || len(timed.Faults) != 1 || timed.Faults[0].Kind != host.FDiskPick {
		t.Fatalf("timed %+v", timed)
	}
	if err := timed.Validate(1); err != nil {
		t.Fatal(err)
	}
}

// The sweep run id changes with -faultpick, and with which op it picks.
func TestSweepRunIDFaultPick(t *testing.T) {
	base := sweepRunID(t, nil)
	a := sweepRunID(t, []string{"-faultpick", "n1:5=ok"})
	b := sweepRunID(t, []string{"-faultpick", "n1:6=ok"})
	if a == base || b == base || a == b {
		t.Fatalf("run ids base %s n1:5 %s n1:6 %s", base, a, b)
	}
	// Every pick is in the id, not only the first (review 583 N2), and the
	// order on the command line is not.
	ab := sweepRunID(t, []string{"-faultpick", "n1:5=ok", "-faultpick", "n1:6=ok"})
	ac := sweepRunID(t, []string{"-faultpick", "n1:5=ok", "-faultpick", "n1:7=ok"})
	ba := sweepRunID(t, []string{"-faultpick", "n1:6=ok", "-faultpick", "n1:5=ok"})
	if ab == a || ab == ac || ab != ba {
		t.Fatalf("run ids n1:5 %s, n1:5+n1:6 %s, n1:5+n1:7 %s, n1:6+n1:5 %s", a, ab, ac, ba)
	}
}
