package bboltadapter

// Fault scenario tests: the canary, the kill-only control, replay determinism
// and the posix-vs-ext4 causal A/B. Findings here are untriaged, never claimed
// as bbolt bugs.

import (
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/sim"
)

// fullMix is the fault mix the sweep registers for this target.
const fullMix = "kill=3,power=3,slowdisk=1,clock=1"

// Canary: with -bug nometasync (db.NoSync) power loss loses acked puts and the
// durability checker says so. It runs under -ext4 so the unbugged build is
// clean on the same seed (the posix model loses acked puts for another reason,
// which would let a canary pass with the bug wired out).
func TestNoSyncCanary(t *testing.T) {
	o := opts(t, 4, "power=3")
	o.Ext4 = true
	o.Bugs = "nometasync"
	for seed := uint64(1); seed <= 8; seed++ {
		out, r := run(t, seed, o)
		if r.OK() {
			continue
		}
		clean := o
		clean.Bugs = ""
		if cout, cr := run(t, seed, clean); !readsClean(cout, cr) {
			t.Fatalf("seed %d: unbugged -ext4 run not clean: %s / %v", seed, cr.Summary(), cr.Violations)
		}
		if !out.Bad() {
			t.Fatalf("seed %d: adapter checker flags %v but the scenario does not", seed, r.Classes())
		}
		// With NoSync the file can be left torn so the server cannot reopen
		// (restart failure, then the dump never runs): that is the bug showing
		// up as a failed open and a failed dump, not a harness fault.
		for _, c := range r.Classes() {
			switch c {
			case "ack-without-effect", "restart failure", "harness-incomplete":
			default:
				t.Fatalf("seed %d: unexpected class %q: %v", seed, c, r.Violations)
			}
		}
		t.Logf("seed %d: canary caught: %s", seed, r.Summary())
		return
	}
	t.Fatal("-bug nometasync was not caught on seeds 1-8")
}

// Kill-only faults (process restarts, no power loss) never lose an acked put on
// the fixed build: the page cache survives a process kill. This also pins the
// guest's no-retry, POST-put client: with GET puts or retries a connection
// reset produced false linearizability violations on seeds 6 and 8.
func TestKillOnlyClean(t *testing.T) {
	o := opts(t, 4, "kill=3")
	for _, seed := range []uint64{6, 8, 9} {
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
}

// Same seed, same trace hash, with faults on.
func TestReplayDeterministic(t *testing.T) {
	o := opts(t, 4, fullMix)
	a, _ := run(t, 6, o)
	b, _ := run(t, 6, o)
	if a.Result.TraceHash != b.Result.TraceHash {
		t.Fatalf("trace hashes differ: %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
}

// Candidate (strict model, not an upstream bug claim, untriaged): on the fixed
// build a power loss under the posix disk model loses acked puts, and the same
// seeds are clean when file fsync also commits directory ops (-ext4). This
// shows the loss depends on the disk model; it does not identify which entry is
// lost.
func TestPowerLossNeedsDirFsyncAB(t *testing.T) {
	bad := 0
	for _, seed := range []uint64{6, 9, 11} {
		o := opts(t, 4, fullMix)
		o.EIO = 0.0002
		out, r := run(t, seed, o)
		if !r.OK() {
			bad++
			if r.Classes()[0] != "ack-without-effect" || !out.Bad() {
				t.Fatalf("seed %d: unexpected %v", seed, r.Violations)
			}
		}
		o.Ext4 = true
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d with -ext4 not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
		// Posix again, but the guest fsyncs /data and / after every open at
		// process start: the same seeds are clean, so the loss is the directory entry of
		// my.db (never fsynced by bbolt when it creates the file), not a page.
		o.Ext4, o.ExtraArgs = false, []string{"-syncdir"}
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d with -syncdir not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
	if bad == 0 {
		t.Fatal("no seed lost an acked put under posix power loss")
	}
}

// The registered target runs unmodified bbolt under -fs ext4 (and -fs xfs is
// the second arm): the same seeds that lose acked puts under strict posix are
// clean on a real-FS crash profile, with no -syncdir.
func TestRegisteredFSProfilesClean(t *testing.T) {
	for _, fs := range []disk.FSProfile{disk.FSExt4, disk.FSXFS} {
		for _, seed := range []uint64{6, 9, 11} {
			o := opts(t, 4, fullMix)
			o.EIO = 0.0002
			// The row's model: the profile with the default fsync-error model
			// (opts pins the strict model for the recorded-seed tests).
			o.FS, o.FsyncErr = fs, sim.Defaults().FsyncErr
			if out, r := run(t, seed, o); !readsClean(out, r) {
				t.Fatalf("fs %d seed %d not clean: %s / %v", fs, seed, r.Summary(), r.Violations)
			}
		}
	}
}

// Regression for the checker on a guest-level, fault-free mutant: with -bug
// droplast recovery deletes the newest committed journal entry on every open,
// so the dump reopen finds an acked put missing. The unbugged control is clean.
func TestDropLastCaught(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3} {
		o := opts(t, 0, "")
		if out, r := run(t, seed, o); !readsClean(out, r) {
			t.Fatalf("seed %d control not clean: %s / %v", seed, r.Summary(), r.Violations)
		}
		o.Bugs = "droplast"
		out, r := run(t, seed, o)
		if r.OK() || !out.Bad() {
			t.Fatalf("seed %d: droplast not caught (adapter ok=%v scenario bad=%v)", seed, r.OK(), out.Bad())
		}
		if c := r.Classes(); len(c) == 0 || c[0] != "ack-without-effect" {
			t.Fatalf("seed %d: classes %v, want ack-without-effect first", seed, c)
		}
	}
}
