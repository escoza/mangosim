package recovery

// Two harness artifacts of the round-2 pre-flight (diskfull=1,badrange=1 in the
// mix), each a false ack-without-effect "dump-failed" before the fix:
//   - seeds 5, 23, 36 (bucket A): a kill or power restart lands inside a
//     disk-full window, badger.Open fails writing the /data/LOCK pid file with
//     ENOSPC, the guest exited and the server never came back. The guest now
//     retries ENOSPC for longer than any window (guest/main.go diskFullWindow).
//   - seeds 42, 44 (bucket B): the stand-in fsync loop lists /data, badger's
//     flush removes a .mem file, and OpenFile's ENOENT was a FATAL. It is now
//     skipped.
//
// The options are the ones of the pre-flight (scripts/sweep_preflight.sh badger,
// arm c, ext4). The seeds' schedules are pinned to this guest build; if one
// stops reaching its trigger the test says so instead of passing on a run that
// is no longer the case.
//
// Stream layout 2 moved the fault plans: seeds 23 and 36 no longer reach "RETRY
// open try" or an injected ENOSPC, and seed 42 draws no injected EIO. Of seeds
// 1-120 (search streams3f5-badger-search), bucket A's trigger holds on a clean
// run at 3, 5, 13, 19, 31, 34, 37, ... and bucket B's at 1, 4, 6, 7, 9, ...
// (44 too). The cases are now 3, 5, 13 (A) and 1, 44 (B).

import (
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/sim"

	"badgeradapter/internal/harness"
)

func diskFullOpts(t *testing.T, fs disk.FSProfile) sim.RaftOptions {
	o := harness.Opts(t, 4, "kill=3,power=5,diskfull=1,badrange=1")
	o.EIO = 0.0002
	o.FS = fs
	return o
}

func TestScenarioDiskFullHarnessArtifacts(t *testing.T) {
	cases := []struct {
		seed uint64
		// the trigger the seed must still reach
		want string
		// and what must not be in the trace
		never string
	}{
		{3, "RETRY open try", "FATAL"},
		{5, "RETRY open try", "FATAL"},
		{13, "RETRY open try", "FATAL"},
		{1, "disk: EIO", "FATAL open"},
		{44, "disk: EIO", "FATAL open"},
	}
	for _, c := range cases {
		o := diskFullOpts(t, disk.FSExt4)
		ctx, cancel := harness.Deadline(t, 180*time.Second, o)
		o.Ctx = ctx
		out, r := harness.Run(t, c.seed, o)
		cancel()
		trace := string(out.Result.Trace)
		if !harness.Clean(out, r) {
			t.Errorf("seed %d: %s / %v / %v", c.seed, r.Summary(), r.Violations, out.Report.Violations)
		}
		if !strings.Contains(trace, c.want) {
			t.Errorf("seed %d: the trace has no %q: the seed no longer reaches its trigger", c.seed, c.want)
		}
		if strings.Contains(trace, c.never) {
			t.Errorf("seed %d: the trace has %q", c.seed, c.never)
		}
		if c.want == "RETRY open try" && !strings.Contains(trace, "disk: ENOSPC") {
			t.Errorf("seed %d: no injected ENOSPC in the trace", c.seed)
		}
	}
}
