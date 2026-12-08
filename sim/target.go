package sim

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"go.escoza.com/mangosim/shard"
)

// Target is one simulated system the host can run: its guest build, its
// option flags and the per-seed runner that sweep and nightly drive. It is
// data, not an interface: the registry (targets.All) is a table literal, and
// a target missing a capability is a nil field a caller sees, not a method
// silently absent. The behaviour lives in the two functions and in the
// shard.Target the Seed function returns.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
type Target struct {
	// Name is the registry key, the -target value and Header.Target ("raft").
	Name string
	// Summary is one line for mangosim help and the -target usage text.
	Summary string
	// Guest is the package built for wasip1 when no -wasm is given ("./raftguest").
	Guest string
	// Modfile is the -modfile for that build ("targets/raft/modfiles/raft-4c8f61a.mod"); "" = none.
	Modfile string
	// WASM is the default -wasm path ("raft.wasm").
	WASM string
	// Flags registers the target's scenario flags on fs and returns the
	// options the flags fill plus the resolve step to run after Parse; nil on
	// a target with no scenario flags.
	Flags func(fs *flag.FlagSet) (*RaftOptions, func() error)
	// Seed builds the per-seed runner: a shard.Target for sweep and nightly;
	// never nil on a registered target.
	Seed func(SeedSpec) shard.Target
	// Family is the registry name of the target whose scenario, flags, checks
	// and runner this entry shares under an own Name, WASM and Guest: the kit
	// guests the raft runner sweeps under their own names name "raft". "" =
	// the entry is no other target's family. A run is named by Name (the
	// record, the trace header, the shard directory); a command that runs
	// that scenario (mangosim replay) takes the family's traces as the
	// family target's own.
	Family string
}

// SeedSpec is what a per-seed runner needs that the flags do not hold.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
type SeedSpec struct {
	// Wasm is the guest module bytes; nil is refused by the run.
	Wasm []byte
	// O is the resolved scenario options (after the Flags resolve step, with
	// the Compiler and Fast the command chose).
	O RaftOptions
	// NoRelax skips the relax re-run on a violation (-no-relax-check).
	NoRelax bool
	// Bounds are the harness-side wall bounds on one seed; the zero value
	// bounds nothing.
	Bounds Bounds
}

// DefaultSeedTimeout is mangosim sweep's default -seed-timeout. A seed's
// wall time is not recorded (shard.Record has none), so the value is set from
// the slowest seeds sweep evidence shows: the bbolt runaway seed that took
// 150 s at -mem 512 before it ended (one seed, one server), against ordinary
// seeds of about 3.5 s (4 seeds in 14 s at -j 1; a sweep12h chunk of 2000
// seeds in about 30 min at -j 4). 10 min is 4x that runaway, so no seed seen so far would
// end by it, and it frees a slot held by a stalled seed (the raft-main stall
// held one for over 300 s) within one sweep12h chunk.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
const DefaultSeedTimeout = 10 * time.Minute

// Bounds are the harness-side bounds on one seed's run: none of them is
// run identity (no run id or replay line carries them), and none changes the
// trace of a seed that finishes. mangosim sweep builds one from its flags
// (BoundsFlags), the nightly from its config.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
type Bounds struct {
	// WallLimit is the wall time one seed may run; 0 = no limit.
	// Without Preempt it is host.Config.WallLimit, checked at scheduler step
	// boundaries: free, but a guest that does not yield is not bounded by it.
	WallLimit time.Duration
	// Preempt enforces WallLimit through a cancellable host.Config.Ctx
	// instead: the guest is compiled with termination checks (slower, about
	// 1.5-1.9x), and a guest spinning without yielding is stopped too.
	// Needs WallLimit > 0.
	Preempt bool
	// Watchdog is the D4 watchdog per scheduler step (host.Config.Watchdog);
	// 0 = off. It needs Preempt (the watchdog stops a run through its Ctx).
	Watchdog time.Duration
}

// BoundsFlags registers mangosim sweep's seed bound flags on fs; call check
// after parsing. The defaults are the step-boundary wall limit
// (DefaultSeedTimeout), no preemption, no watchdog.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
func BoundsFlags(fs *flag.FlagSet) (b *Bounds, check func() error) {
	b = &Bounds{}
	fs.DurationVar(&b.WallLimit, "seed-timeout", DefaultSeedTimeout, "wall time one seed may run before it is stopped and recorded as an errored seed (\"wall limit:\"); checked at scheduler steps, so a guest that does not yield is not bounded by it (see -seed-timeout-preempt); 0 = no limit")
	fs.BoolVar(&b.Preempt, "seed-timeout-preempt", false, "enforce -seed-timeout with termination checks compiled into the guest: also stops a guest spinning without yielding, at about 1.5-1.9x the guest's run time")
	return b, func() error {
		if b.WallLimit < 0 {
			return fmt.Errorf("bad -seed-timeout %v: want 0 (no limit) or a positive duration", b.WallLimit)
		}
		if b.Preempt && b.WallLimit == 0 {
			return errors.New("-seed-timeout-preempt needs a positive -seed-timeout")
		}
		return nil
	}
}

// Apply returns o with b's wall bound applied, and the cancel that releases
// it (nil without Preempt: the step-boundary limit holds no resource). It is
// the one place a bounded options set is built: every scenario run a target
// makes for one seed — the main run and the relax-check replay — goes
// through it, so a new caller cannot miss the bound.
// parent is the run's parent context (the nightly's night deadline;
// context.Background in mangosim sweep).
func (b Bounds) Apply(parent context.Context, o RaftOptions) (RaftOptions, context.CancelFunc) {
	if b.Preempt {
		ctx, cancel := context.WithTimeout(parent, b.WallLimit)
		o.Ctx, o.Watchdog = ctx, b.Watchdog
		return o, cancel
	}
	o.WallLimit = b.WallLimit
	return o, nil
}
