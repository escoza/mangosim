package bboltadapter

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// sweepOpts is the registered sweep target's guest line (scripts/sweep_lib.sh):
// -servers 1 -faults 4 -mix kill=3,power=3,slowdisk=1,clock=1 -eio 0.0002 -torn
// -tornprofile ordered -fs ext4, without the row's supervisor-restart flags
// (-restart-on-exit -restart-max 3). The guest acks a failed start either way;
// these tests pin the ack and the verdict around it unsupervised, where the
// failed start is the end of the story (with the supervisor, n0.2 of the later
// test would be its restart, and the every-restart-fails test would need its
// picks widened past Max restarts to keep the store unread).
func sweepOpts(t *testing.T) sim.RaftOptions {
	o := opts(t, 4, fullMix)
	o.EIO = 0.0002
	// The row's disk model: -fs ext4 with the default fsync-error model
	// (opts pins the strict model for the recorded-seed tests).
	o.FS, o.FsyncErr = disk.FSExt4, sim.Defaults().FsyncErr
	return o
}

// startupEIO is one forced startup failure: on seed, the restart n0.1 of the
// server (after the seed's first fault: on both seeds at stream layouts 2 and 3 a
// power loss, at 5.26 s on seed 288 and 3.16 s on seed 4287) runs its
// first commit as fault-eligible disk op number op of node 0. Forcing that op
// to EIO with -faultpick n0:<op>=eio makes the failure independent of the
// seed's random draws (the 2026-11-05 sweep found it by a draw that the disk
// -fs profile change of #372 moved). op is the number Result.DiskFaults
// reports; re-derive it from a run stopped just before the restart
// (Result.Disks[0].Ops()) when the guest's or the disk's op sequence changes:
// the preconditions below then fail loudly instead of the test passing.
// The ops below are from 4096-byte DB pages (the stdoverlay syscall set's
// Getpagesize), at stream layout 3 with an fsync costing 1 ms of virtual
// time (ext4). Node 0's disk has seen 2189 ops on seed 288 and 877 on seed
// 4287 before n0.1's start (5.62 s and 4.57 s). n0.1 follows a power loss, so
// the start's first op, the meta page 0 read, is uncached and fault-eligible
// (op 2189 and 877; an EIO there is the page-size probe's failure, not these
// tests'). Then come the first commit's write and fsync. A run stopped just
// after the spawn instant counts the read and the write (2191 and 879 ops;
// the fsync ends 1 ms later), so the ops were found by forcing one EIO at
// each op near that count and reading which restart-failed-<kind> n0.1 acks
// (job f2-scanA, the same scan as streams4-c5a-scan-bb: 2190 and 2191, 878
// and 879, ack write and sync). The seeds' plans did not move with the cost
// (same spawn instants); their op counts did, because the puts before the
// power loss changed. Before the cost (stream layout 3) the ops were
// 2345/2346 and 950/951 (job streams4-c5a-scan-bb); at stream layout 2
// 2192/2193 and 783/784 (job streams3f4-bbolt-pick); at stream layout 1,
// n0.1 followed a kill (meta read cached) and the ops were 1080/1081 and
// 4352/4353; with wasm's 64 KiB pages 893/894 and 4178/4179.
type startupEIO struct {
	seed uint64
	op   int
	kind string // the restart-failed-<kind> ack n0.1 names it with
}

var startupEIOCases = []startupEIO{
	{288, 2190, "write"}, {288, 2191, "sync"},
	{4287, 878, "write"}, {4287, 879, "sync"},
}

// failSpan is how many restarts from n0.1 on the "every restart fails" run
// forces to EIO: as many as the four restarts seed 288's plan has (n0.1 to
// n0.4), and more than seed 4287's three (n0.1 to n0.3).
const failSpan = 4

// pickStride is the op distance from one restart's failing op to the next:
// each later start is one read of bbolt's meta page 0 (op k) and then the
// first commit's write (op k+1). The picks skip that read: a read EIO at
// start is a different failure (bbolt's page-size probe, which reads on and
// may open anyway), not the write or fsync failure these tests are about.
// The read is not always cached: a power loss that lands while the previous
// incarnation is down empties the page cache (host #580), so the next start
// reads meta page 0 from the device and a pick on it fires (seed 288's plan
// has a power loss at 6.34 s, after n0.1's start at 5.62 s and before n0.2's
// at 8.29 s, so with n0.1's start failed it lands in n0.1's dead window).
const pickStride = 2

func (c startupEIO) name() string { return fmt.Sprintf("seed%d-%s", c.seed, c.kind) }

// picks forces ops op, op+pickStride, ... (n of them) of node 0 to outcome.
func (c startupEIO) picks(t *testing.T, n int, outcome string) []host.DiskPick {
	var ps []host.DiskPick
	for op := c.op; op < c.op+n*pickStride; op += pickStride {
		p, err := host.ParsePick(fmt.Sprintf("n0:%d=%s", op, outcome))
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	return ps
}

// ackRE is the restart-failed ack of server incarnation inc (kind "" = any).
func ackRE(inc int, kind string) *regexp.Regexp {
	if kind == "" {
		kind = `\w+`
	}
	return regexp.MustCompile(fmt.Sprintf(`(?m) n0\.%d +\| EV ack scope=harness id=restart-failed-%s$`, inc, kind))
}

// firedEIO is the precondition shared by the forced runs: the pick of c.op fired
// as an EIO of node 0, and n0.1 named it. Without it the run says nothing about
// a startup EIO.
func (c startupEIO) firedEIO(t *testing.T, out *scenario.Outcome) {
	t.Helper()
	fired := false
	for _, f := range out.Result.DiskFaults {
		fired = fired || (f.Node == 0 && f.Op == c.op && f.Errno == disk.EIO)
	}
	if !fired {
		t.Fatalf("precondition: the pick of op %d did not fire (faults %v): the op numbering of seed %d moved, re-derive the pick", c.op, out.Result.DiskFaults, c.seed)
	}
	if !ackRE(1, c.kind).Match(out.Result.Trace) {
		t.Fatalf("precondition: no n0.1 ack restart-failed-%s after the forced EIO at op %d (faults %v)", c.kind, c.op, out.Result.DiskFaults)
	}
}

// A startup that failed on an injected EIO (forced with picks, the seed's draws
// not relied on) is reported as inconclusive and not as data loss. The sweep had
// reported it as ack-without-effect "dump-failed". The guest now acks
// "restart-failed-<op>" first, and the checkers report the run as inconclusive
// (a warning, no violation): the store was never read back. Here every restart
// fails (the picks cover the ops of the next restarts too), so the last
// incarnation is one that acked and the dump never runs.
func TestStartupEIOIsRestartFailedNotDataLoss(t *testing.T) {
	for _, tc := range startupEIOCases {
		t.Run(tc.name(), func(t *testing.T) {
			o := sweepOpts(t)
			o.Picks = tc.picks(t, failSpan, "eio")
			out, r := run(t, tc.seed, o)
			sum := out.Report.Summary()
			t.Logf("%s: %s", tc.name(), sum)

			tc.firedEIO(t, out)
			_, final := checker.RestartFailedIncarnations(out.Result.Trace)
			if final["n0.1"] || len(final) == 0 {
				t.Fatalf("precondition: want a later incarnation than n0.1 that acked a failed restart and is the last, got final %v (faults %v)", final, out.Result.DiskFaults)
			}

			if out.Bad() || !r.OK() || len(r.Violations) != 0 {
				t.Fatalf("restart failure under EIO reported as bad: scenario %s, adapter %v", sum, r.Violations)
			}
			// The run is inconclusive (OK() with a warning): it must not read clean.
			if !r.Inconclusive() || readsClean(out, r) {
				t.Fatalf("restart failure under EIO must read inconclusive, never clean: inconclusive=%v, adapter %s", r.Inconclusive(), r.Summary())
			}
			if strings.Contains(sum, "ack-without-effect") {
				t.Fatalf("summary still has ack-without-effect: %s", sum)
			}
			ws := strings.Join(out.Report.Warnings, "\n")
			if !strings.Contains(ws, "restart-failed-"+tc.kind) || !strings.Contains(ws, "inconclusive") {
				t.Fatalf("want an inconclusive restart-failed-%s warning, got %q", tc.kind, out.Report.Warnings)
			}
			if !out.Report.KitOnly() {
				t.Fatalf("a bbolt trace is not kit-only: %s", sum)
			}
			if strings.Contains(ws, "servers dumped their logs") || strings.Contains(ws, "no acknowledged writes") {
				t.Fatalf("raft-only warning on a bbolt run: %q", out.Report.Warnings)
			}
			if !r.Stats.DumpFailed || r.Stats.Dumped {
				t.Fatalf("want a failed dump, stats %+v", r.Stats)
			}
		})
	}
}

// Only the first restart fails: n0.1 acks and exits 1, the host respawns n0.2,
// and n0.2 runs the dump. The ack covers n0.1's exit only (B2 of #376), and the
// dump is judged on its own: it found every acked put, so the run has no
// violation, still the inconclusive warning for the failed incarnation, and no
// ack-without-effect.
func TestStartupEIOLaterIncarnationServes(t *testing.T) {
	for _, tc := range startupEIOCases {
		t.Run(tc.name(), func(t *testing.T) {
			o := sweepOpts(t)
			o.Picks = tc.picks(t, 1, "eio")
			out, r := run(t, tc.seed, o)
			t.Logf("%s: %s", tc.name(), out.Report.Summary())

			tc.firedEIO(t, out)
			acked, final := checker.RestartFailedIncarnations(out.Result.Trace)
			if !acked["n0.1"] || len(final) != 0 {
				t.Fatalf("precondition: want n0.1 acked and not the last incarnation, got acked %v final %v", acked, final)
			}

			if out.Bad() || !r.OK() {
				t.Fatalf("a failed restart followed by a good one reported as bad: %s / %v", out.Report.Summary(), r.Violations)
			}
			if !r.Stats.Dumped || r.Stats.Effects < r.Stats.Acked {
				t.Fatalf("want the dump of the later incarnation to find every acked put, stats %+v", r.Stats)
			}
			ws := strings.Join(r.Warnings, "\n")
			if !strings.Contains(ws, "n0.1 exited with status 1") || !strings.Contains(ws, "inconclusive") {
				t.Fatalf("want n0.1's exit as an inconclusive warning, got %q", r.Warnings)
			}
		})
	}
}

// The control of each case: the same run with the same ops picked ok restarts,
// the dump finds every acked put, and the run is clean with no restart-failed
// ack. So the EIO was the only difference. The control fails when the pick names
// an op the run never reached (it would be clean for nothing).
func TestStartupEIOControlClean(t *testing.T) {
	for _, tc := range startupEIOCases {
		t.Run(tc.name(), func(t *testing.T) {
			o := sweepOpts(t)
			o.Picks = tc.picks(t, failSpan, "ok")
			out, r := run(t, tc.seed, o)
			t.Logf("%s: %s", tc.name(), r.Summary())
			if got := out.Result.Disks[0].Ops(); got <= tc.op {
				t.Fatalf("precondition: node 0's disk saw %d ops, the picked op %d was never reached", got, tc.op)
			}
			if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
				t.Fatalf("with the pick ok not clean: %s / %v / %v", out.Report.Summary(), r.Violations, r.Warnings)
			}
			if !r.Stats.Dumped || r.Stats.Acked == 0 || r.Stats.Effects < r.Stats.Acked {
				t.Fatalf("control run is vacuous or incomplete: %+v", r.Stats)
			}
			if strings.Contains(string(out.Result.Trace), "restart-failed-") {
				t.Fatal("restart-failed ack in the control run")
			}
			// the restart the pick is about really happened in the control too
			if !regexp.MustCompile(`(?m) n0\.1 +spawn$`).Match(out.Result.Trace) {
				t.Fatal("precondition: the server was never restarted in the control run")
			}
		})
	}
}
