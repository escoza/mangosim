package recovery

// The stand-in's KEYREGISTRY case and its cleanup, driven on the real guest:
// an EIO on the KEYREGISTRY stand-in fsync (keyRegOp) fails the open attempt,
// and the registry the attempt wrote must not reach a later start, whichever
// fault lands after it. Each test puts the fault in one window of the cleanup
// and derives its time from a fault-free run of the same seed and picks (the
// sim is deterministic up to the fault's instant), failing loudly when the
// window moves.

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"

	"badgeradapter/internal/harness"
)

// keyRegOp is n0's disk op of the KEYREGISTRY stand-in fsync at the first
// start on seed 1 (ino 5): after 000001.vlog (n0:22), 00001.mem and DISCARD.
// keyRegRetry is the line the open retry prints for it (the tests read it
// off a fault-free control run: a kill before it suppresses it).
const (
	keyRegOp    = 25
	keyRegRetry = "RETRY open try 1 after fsync KEYREGISTRY"
)

// keyRegRun runs seed 1 with keyRegOp failed with EIO and the given faults
// of n0, under the Linux fsync-error model (a retried fsync reports success
// with the pages lost, where the artifact lived) and the given fs profile.
func keyRegRun(t *testing.T, fs disk.FSProfile, lat, stop time.Duration, faults ...host.FaultEvent) (string, *scenario.Outcome) {
	t.Helper()
	o := harness.Opts(t, 0, "")
	o.FS, o.FsyncErr, o.FsyncLat = fs, disk.FsyncErrLinux, lat
	ctx, cancel := harness.Deadline(t, 90*time.Second, o)
	defer cancel()
	o.Ctx, o.StopAt = ctx, stop
	if err := host.PickFlag(&o.Picks)(fmt.Sprintf("n0:%d=eio", keyRegOp)); err != nil {
		t.Fatal(err)
	}
	if len(faults) > 0 {
		for i := range faults {
			faults[i].ID, faults[i].Nodes = i, []int{0}
		}
		o.Plan = &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Faults: faults}
	}
	out, _ := harness.Run(t, 1, o)
	trace := string(out.Result.Trace)
	if fl := out.Result.DiskFaults; len(fl) != 1 || fl[0].Op != keyRegOp || fl[0].What != "fsync ino=5 path=data/KEYREGISTRY" {
		t.Fatalf("n0:%d no longer is the KEYREGISTRY stand-in fsync (injected %v): re-derive it from the trace's \"disk: EIO fsync ino=5 path=data/KEYREGISTRY\" line", keyRegOp, fl)
	}
	return trace, out
}

// incAt is the virtual time of the first trace line of incarnation inc (its
// second field, "n0.1") that contains s, or -1 if there is none.
func incAt(trace, inc, s string) time.Duration {
	for _, ln := range strings.Split(trace, "\n") {
		if f := strings.Fields(ln); len(f) > 1 && f[1] == inc && strings.Contains(ln, s) {
			if sec, err := strconv.ParseFloat(f[0], 64); err == nil {
				return time.Duration(sec * float64(time.Second))
			}
		}
	}
	return -1
}

// wantCleanStart: the incarnation inc of n0 came up, and no start of the run
// died on the registry (the mismatch of a zeroed one, or the EOF of an empty
// one).
func wantCleanStart(t *testing.T, trace, inc string) {
	t.Helper()
	if incAt(trace, inc, "| SERVER up") < 0 {
		t.Errorf("%s never came up", inc)
	}
	for _, bad := range []string{"| FATAL", "Encryption key mismatch", "reading IV"} {
		if strings.Contains(trace, bad) {
			t.Errorf("a start failed on the registry: %q in the trace", bad)
		}
	}
}

// A power loss anywhere from just after the KEYREGISTRY EIO to past the
// retry's line, every 10 ms under a 20 ms fsync latency: the removal must be
// durable before the failed attempt's Close ends (dropKeyRegistry fsyncs the
// data directory), else the name badger's own directory sync made durable
// comes back without its bytes and the restart dies on it ("reading IV").
// Under the posix profile only a directory fsync makes the removal durable,
// so the points inside the Close, before badger's own closing syncDir, pin
// dropKeyRegistry's. The ext4 subtest is the sweep's mode (no latency, the
// loss in the 500 ms wait before the retried badger.Open).
func TestScenarioKeyRegEIOThenPowerLoss(t *testing.T) {
	t.Run("posix", func(t *testing.T) {
		const lat = 20 * time.Millisecond
		ctrl, out := keyRegRun(t, disk.FSPosix, lat, time.Second)
		eio, retry := out.Result.DiskFaults[0].At, harness.EvAt(t, []byte(ctrl), keyRegRetry)
		if retry-eio < 4*lat {
			t.Fatalf("the cleanup after the EIO at %v ends at %v: no Close to lose power in", eio, retry)
		}
		for at := eio + 5*time.Millisecond; at <= retry+10*time.Millisecond; at += 10 * time.Millisecond {
			trace, _ := keyRegRun(t, disk.FSPosix, lat, 3*time.Second, host.FaultEvent{At: host.Dur(at), Kind: host.FPowerLoss, Dur: host.Dur(300 * time.Millisecond)})
			if incAt(trace, "n0.0", "| SERVER up") >= 0 {
				t.Fatalf("n0.0 came up before the power loss at %v: re-derive the window", at)
			}
			t.Run(fmt.Sprintf("+%v", at-eio), func(t *testing.T) { wantCleanStart(t, trace, "n0.1") })
		}
	})
	t.Run("ext4", func(t *testing.T) {
		ctrl, _ := keyRegRun(t, disk.FSExt4, 0, time.Second)
		retry := harness.EvAt(t, []byte(ctrl), keyRegRetry)
		at := retry + 250*time.Millisecond // inside the 500 ms wait before the retry's badger.Open
		trace, _ := keyRegRun(t, disk.FSExt4, 0, 2*time.Second, host.FaultEvent{At: host.Dur(at), Kind: host.FPowerLoss, Dur: host.Dur(300 * time.Millisecond)})
		if incAt(trace, "n0.0", "| SERVER up") >= 0 {
			t.Fatalf("the power loss at %v landed after the retried open: re-derive the window from the %v RETRY line", at, retry)
		}
		wantCleanStart(t, trace, "n0.1")
	})
}

// The residual window the guest cannot close (README): badger writes the
// registry with O_DSYNC, which wasip1 drops, then renames it and syncs the
// directory, so a power loss before dropKeyRegistry's directory fsync ends
// finds the durable name without its bytes. Under ext4 with a 20 ms fsync
// latency a loss 5 ms after the EIO lands there. This pins the stated
// residual: when it passes clean the window closed, so update the README.
func TestScenarioKeyRegResidualWindow(t *testing.T) {
	const lat = 20 * time.Millisecond
	_, out := keyRegRun(t, disk.FSExt4, lat, time.Second)
	at := out.Result.DiskFaults[0].At + 5*time.Millisecond
	trace, _ := keyRegRun(t, disk.FSExt4, lat, 3*time.Second, host.FaultEvent{At: host.Dur(at), Kind: host.FPowerLoss, Dur: host.Dur(300 * time.Millisecond)})
	if !strings.Contains(trace, "reading IV") {
		t.Fatalf("a power loss at %v (5 ms after the KEYREGISTRY EIO) left no empty registry: the residual window closed or moved; update the README", at)
	}
}

// A kill while the failed attempt's database closes (its fsyncs take virtual
// time with an fsync latency): a kill keeps the page cache, so a registry
// still named there would be opened by the restart, its stand-in fsync would
// succeed and persist the lost bytes as zeros, and the power loss after that
// would leave "Encryption key mismatch". dropKeyRegistry removes the name
// before the Close, so the restart writes a fresh registry and the power loss
// finds a good one.
func TestScenarioKeyRegEIOKillInClose(t *testing.T) {
	const lat = 20 * time.Millisecond
	ctrl, out := keyRegRun(t, disk.FSExt4, lat, time.Second)
	eio, retry := out.Result.DiskFaults[0].At, harness.EvAt(t, []byte(ctrl), keyRegRetry)
	if retry-eio < 2*lat {
		t.Fatalf("the cleanup after the EIO at %v ends at %v: no Close wait to kill in", eio, retry)
	}
	kill := eio + (retry-eio)*3/4 // past the directory fsync, inside the Close
	const power = 3 * time.Second
	trace, _ := keyRegRun(t, disk.FSExt4, lat, 5*time.Second,
		host.FaultEvent{At: host.Dur(kill), Kind: host.FKill, Dur: host.Dur(200 * time.Millisecond)},
		host.FaultEvent{At: host.Dur(power), Kind: host.FPowerLoss, Dur: host.Dur(300 * time.Millisecond)})
	if incAt(trace, "n0.0", keyRegRetry) >= 0 {
		t.Fatalf("the kill at %v landed after the cleanup (EIO %v, RETRY %v)", kill, eio, retry)
	}
	if up := incAt(trace, "n0.1", "| SERVER up"); up < 0 || up >= power {
		t.Fatalf("n0.1 came up at %v, after the power loss at %v: move the power loss", up, power)
	}
	wantCleanStart(t, trace, "n0.2")
}

// The review's probe of the error path: every in-place try of the
// 000001.vlog stand-in fsync fails (n0:22..25, the four tries). As before
// the KEYREGISTRY case, that ends the start: one FATAL, restart-failed-open,
// an inconclusive verdict. The attempt is not retried as a whole, and the
// server never serves (it served on the attempt's leaked database when the
// exhausted tail fed the open retry).
func TestScenarioStandInExhaustedEndsStart(t *testing.T) {
	out, r, trace := pickRun(t, 1, rng(22, 25), 0, 30*time.Second)
	if n := strings.Count(trace, "RETRY fsync 000001.vlog try"); n != 3 {
		t.Errorf("%d in-place retries, want 3 (4 tries)", n)
	}
	if strings.Contains(trace, "RETRY open try") || strings.Contains(trace, "SERVER up") {
		t.Errorf("the exhausted stand-in fed the open retry or the server came up")
	}
	if strings.Count(trace, "| FATAL ") != 1 || strings.Count(trace, "id=restart-failed-open") != 1 {
		t.Errorf("want one FATAL and one restart-failed-open ack")
	}
	if out.Bad() || !r.OK() {
		t.Fatalf("an exhausted stand-in under injected EIO must be inconclusive, got %s / %v / %v", r.Summary(), r.Violations, out.Report.Violations)
	}
	if s := r.Stats; s.Acked != 0 || s.Dumped || !s.DumpFailed {
		t.Errorf("not the never-up shape: %+v", s)
	}
}
