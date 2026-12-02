package pebble

// Fault scenario tests: the canary, the kill-only control, replay determinism,
// the registered -fs arms and the fail-stop path. Findings here are untriaged,
// never claimed as pebble bugs.

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// Canary: with -bug nosync (pebble.NoSync) a power loss loses acked writes and
// the durability checker says so; the unbugged build is clean on the same
// seed. Pre-flight rate: 48 of 50 seeds (README).
func TestNoSyncCanary(t *testing.T) {
	caught := 0
	for seed := uint64(1); seed <= 4; seed++ {
		o := arm(t, "canary")
		out, r := run(t, seed, o)
		if r.OK() {
			continue
		}
		o.Bugs = ""
		if cout, cr := run(t, seed, o); cout.Bad() || !cr.OK() || len(cr.Warnings) != 0 {
			t.Fatalf("seed %d: unbugged run not clean: %s %v", seed, cr.Summary(), cr.Violations)
		}
		if !out.Bad() {
			t.Fatalf("seed %d: adapter checker flags %v but the kit verdict is ok", seed, r.Classes())
		}
		for _, c := range r.Classes() {
			if c != "ack-without-effect" && c != "kv linearizability" {
				t.Fatalf("seed %d: unexpected class %q: %v", seed, c, r.Violations)
			}
		}
		caught++
	}
	if caught < 3 {
		t.Fatalf("-bug nosync caught on %d of seeds 1-4, want at least 3", caught)
	}
}

// Kill -9 only (no power loss): the page cache survives, nothing acked is
// lost, and the no-retry POST client gives no false linearizability report.
func TestKillOnlyClean(t *testing.T) {
	o := arm(t, "c5-kill")
	o.FS, o.Torn, o.TornProfile = disk.FSExt4, true, disk.TornOrdered
	for _, seed := range []uint64{1, 2, 3} {
		if out, r := run(t, seed, o); out.Bad() || !r.OK() || len(r.Warnings) != 0 {
			t.Fatalf("seed %d: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
}

// Same seed, same trace hash, with faults on.
func TestReplayDeterministic(t *testing.T) {
	o := arm(t, "ext4")
	a, _ := run(t, 6, o)
	b, _ := run(t, 6, o)
	if a.Result.TraceHash != b.Result.TraceHash {
		t.Fatalf("trace hashes differ: %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
}

// The registered arms (-fs ext4, the target default, and -fs xfs) with the
// target's faults are clean and live on a few seeds, with power losses.
// Seeds 1 and 3 (2 and 3 before stream layout 2, where seed 2 has no power
// loss on either arm): the lowest two of 1-12 clean with a power loss on
// both arms (job streams3r3-s1).
func TestRegisteredFSArmsClean(t *testing.T) {
	for _, name := range []string{"ext4", "xfs"} {
		for _, seed := range []uint64{1, 3} {
			out, r := run(t, seed, arm(t, name))
			if out.Bad() || !r.OK() || len(r.Warnings) != 0 || r.Stats.Acked == 0 {
				t.Fatalf("%s seed %d: %s %v", name, seed, r.Summary(), r.Violations)
			}
			// A power loss on a live process ("KILL (power loss)") or on one
			// that is already down ("KILL (power loss, process down)",
			// host/sim.go kill's dead path) both count: both crash the disk.
			if !strings.Contains(string(out.Result.Trace), "KILL (power loss)") &&
				!strings.Contains(string(out.Result.Trace), "KILL (power loss, process down)") {
				t.Fatalf("%s seed %d: no power loss in the run", name, seed)
			}
		}
	}
}

// Ext4 seed 19 (pre-flight seed 10 before stream layout 2; the lowest of
// 1-60 that shows it, job streams3r3-s1): an injected EIO ends the server in
// pebble's deliberate fail-stop, no later kill restarts it, and the dump
// never runs. The adapter checker says inconclusive (not a violation) and
// names the cause; the kit sees the named harness ack.
func TestFailStopUnreadInconclusive(t *testing.T) {
	out, r := run(t, 19, arm(t, "ext4"))
	if !r.OK() || !slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, "fail-stopped") }) || r.Stats.FailStops == 0 {
		t.Fatalf("want inconclusive fail-stop: %s %v %v", r.Summary(), r.Violations, r.Warnings)
	}
	tr := string(out.Result.Trace)
	if !strings.Contains(tr, "| FAILSTOP io=") && !strings.Contains(tr, rotateWALFrame) {
		t.Fatal("no FAILSTOP line and no rotateWAL panic in the trace")
	}
	if !strings.Contains(tr, "EV ack scope=harness id=dump-failed") {
		t.Fatal("the client did not name the failed dump")
	}
}

const rotateWALFrame = "pebble/v2.(*DB).rotateWAL("
