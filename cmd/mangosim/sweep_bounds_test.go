package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

// yieldloopOpts are the scenario options of a run of the nightlybusy guest
// that yields forever (-yieldloop): no faults, a virtual stop 1000 h away.
func yieldloopOpts() []string {
	return []string{"-faults", "0", "-stop", "1000h", "-args", "-yieldloop"}
}

// A sweep with no bound flags uses the step-boundary wall limit at its
// default, without preemption; the flag checks refuse a negative limit and
// preemption without a limit.
func TestSeedBoundsDefaults(t *testing.T) {
	parse := func(args ...string) (*sim.Bounds, error) {
		fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		b, check := sim.BoundsFlags(fs)
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		return b, check()
	}
	b, err := parse()
	if err != nil {
		t.Fatal(err)
	}
	if *b != (sim.Bounds{WallLimit: 10 * time.Minute}) {
		t.Fatalf("default bounds %+v, want {WallLimit:10m0s Preempt:false Watchdog:0s}", *b)
	}
	if b, err := parse("-seed-timeout", "0"); err != nil || *b != (sim.Bounds{}) {
		t.Fatalf("-seed-timeout 0: %+v %v, want no bound and no error", b, err)
	}
	if b, err := parse("-seed-timeout", "1h", "-seed-timeout-preempt"); err != nil || *b != (sim.Bounds{WallLimit: time.Hour, Preempt: true}) {
		t.Fatalf("-seed-timeout 1h -seed-timeout-preempt: %+v %v", b, err)
	}
	for _, bad := range [][]string{{"-seed-timeout", "-1s"}, {"-seed-timeout", "0", "-seed-timeout-preempt"}} {
		if _, err := parse(bad...); err == nil {
			t.Errorf("%q: accepted, want an error", bad)
		}
	}
}

// The bounds are not run identity: a sweep's run id is the same with any
// bounds (an existing resume dir stays valid when -seed-timeout changes).
func TestSweepRunIDIgnoresBounds(t *testing.T) {
	o := sim.Defaults()
	runID := func(b sim.Bounds) string {
		spec := shard.Spec{Target: raft.New(sim.SeedSpec{O: o, Bounds: b}), Identity: shard.Identity{Image: digest, GuestSHA256: "g"}, A: 1, B: 4}
		return spec.RunID()
	}
	base := runID(sim.Bounds{})
	for _, b := range []sim.Bounds{{WallLimit: sim.DefaultSeedTimeout}, {WallLimit: time.Second}, {WallLimit: time.Hour, Preempt: true}, {WallLimit: time.Hour, Preempt: true, Watchdog: time.Second}} {
		if got := runID(b); got != base {
			t.Errorf("bounds %+v change the run id: %s, want %s", b, got, base)
		}
	}
	if got := sweepRunID(t, nil); got != base {
		t.Errorf("default sweep run id %s, want %s (the bounds-free id)", got, base)
	}
}

// The docs state both flags, the default and the limit's blind spot.
func TestSeedBoundsDocumented(t *testing.T) {
	for _, doc := range []string{"../../docs/writing-tests.md", "../../docs/troubleshooting.md"} {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"-seed-timeout", "-seed-timeout-preempt", "`wall limit:`", "does not yield"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s does not mention %q", doc, want)
			}
		}
	}
	b, _ := os.ReadFile("../../docs/writing-tests.md")
	if !strings.Contains(string(b), "-seed-timeout` (default "+sim.DefaultSeedTimeout.String()) {
		t.Errorf("writing-tests.md does not state the -seed-timeout default %v", sim.DefaultSeedTimeout)
	}
}

// Without Preempt, raft.RunBounded arms the step-boundary wall limit and
// nothing else: a guest that yields forever ends with a "wall limit:" error
// wrapping host.ErrWallLimit, not a context error (no Ctx was set).
func TestSeedBoundsRunWallLimit(t *testing.T) {
	opts := sim.Defaults()
	opts.Faults, opts.StopAt, opts.ExtraArgs = 0, 1000*time.Hour, []string{"-yieldloop"}
	wasm := busyGuest(t)
	done := make(chan error, 1)
	go func() {
		_, err := raft.RunBounded(sim.Bounds{WallLimit: 300 * time.Millisecond}, context.Background(), wasm, 1, opts)
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Minute):
		t.Fatal("seed still running after 2m with a 300ms wall limit: the limit was not armed")
	}
	if err == nil || !strings.HasPrefix(err.Error(), "wall limit: seed 1 did not finish within 300ms") {
		t.Fatalf("err %v, want the wall limit: prefix naming the limit", err)
	}
	if !errors.Is(err, host.ErrWallLimit) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v: want host.ErrWallLimit and no context deadline in the chain", err)
	}
}

// The acceptance path: `mangosim sweep` over a guest that yields forever, at
// -j 1, ends every seed with a "wall limit:" error, one after the other (the
// sweep goes on past a stopped seed), counts them in shard.json and on
// stderr, exits 2, and a resume of the same shard runs nothing.
func TestSweepWallLimitEndsYieldingSeed(t *testing.T) {
	wasmPath := filepath.Join(t.TempDir(), "nightlybusy.wasm")
	if err := os.WriteFile(wasmPath, busyGuest(t), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	type res struct {
		rc     int    // the sweep's exit code
		so, se string // stdout and stderr of the sweep
	}
	done := make(chan res, 1)
	go func() {
		rc, so, se := sweep(t, wasmPath, dir, "1:2", yieldloopOpts(), "-j", "1", "-seed-timeout", "300ms")
		done <- res{rc, so, se}
	}()
	var r res
	select {
	case r = <-done:
	case <-time.After(3 * time.Minute):
		t.Fatal("sweep still running after 3m with -seed-timeout 300ms: the wall limit did not stop its seeds")
	}
	if r.rc != 2 {
		t.Fatalf("rc %d, want 2 (errored seeds)\n%s%s", r.rc, r.so, r.se)
	}
	if !strings.Contains(r.se, "of them, seeds a wall-time bound stopped (-seed-timeout 300ms): 2 [1 2]") {
		t.Errorf("stderr does not count the wall-limit seeds:\n%s", r.se)
	}
	if !strings.Contains(r.so, "WARNING: 2 of 2 seeds errored (100.0%, over 1%) (2 of them stopped by the wall limit") {
		t.Errorf("stdout lacks the errored warning naming the wall limit:\n%s", r.so)
	}
	sums, _ := filepath.Glob(filepath.Join(dir, "raft", "*", "*", "summary.jsonl"))
	metas, _ := filepath.Glob(filepath.Join(dir, "raft", "*", "*", "shard.json"))
	if len(sums) != 1 || len(metas) != 1 {
		t.Fatalf("summaries %v metas %v, want one each", sums, metas)
	}
	sb, _ := os.ReadFile(sums[0])
	recs, err := shard.ReadSummary(sb)
	if err != nil || len(recs) != 2 {
		t.Fatalf("records %d (%v), want 2", len(recs), err)
	}
	for _, rec := range recs {
		if rec.OK || !strings.HasPrefix(rec.Error, "wall limit: seed ") || !strings.Contains(rec.Error, "within 300ms of wall time") {
			t.Errorf("seed %d: ok=%v error %q, want not ok and a wall limit: error naming 300ms", rec.Seed, rec.OK, rec.Error)
		}
	}
	var m shard.Meta
	mb, _ := os.ReadFile(metas[0])
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Errors) != 2 || len(m.WallLimit) != 2 || m.Runs != 2 || len(m.Bad) != 0 {
		t.Fatalf("shard.json errors %v wall limit %v runs %d bad %v, want 2, 2, 2, none", m.Errors, m.WallLimit, m.Runs, m.Bad)
	}
	rc, so, se := sweep(t, wasmPath, dir, "1:2", yieldloopOpts(), "-j", "1", "-seed-timeout", "300ms")
	if rc != 2 || !strings.Contains(se, "refusing to overwrite") {
		t.Fatalf("resume: rc %d, want 2 and a refusal, no seed re-run\n%s%s", rc, so, se)
	}
	if mb2, _ := os.ReadFile(metas[0]); string(mb2) != string(mb) {
		t.Fatal("resume rewrote shard.json")
	}
}

// spinOpts are the scenario options of a run of the nightlybusy guest that
// spins without ever yielding to the host (-spin): no faults, a virtual stop
// 1000 h away. Only a compiled-in termination check (Ctx, Preempt) stops it.
func spinOpts() []string {
	return []string{"-faults", "0", "-stop", "1000h", "-args", "-spin"}
}

// -seed-timeout 0 is off through the whole path: the same endless-yielding
// guest that a 300ms bound stops (TestSeedBoundsRunWallLimit) is not stopped
// at all. The run goroutine is left behind, as runGuarded's does.
func TestSeedBoundsZeroIsOff(t *testing.T) {
	opts := sim.Defaults()
	opts.Faults, opts.StopAt, opts.ExtraArgs = 0, 1000*time.Hour, []string{"-yieldloop"}
	wasm := busyGuest(t)
	done := make(chan error, 1)
	go func() {
		_, err := raft.RunBounded(sim.Bounds{}, context.Background(), wasm, 1, opts)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a seed with -seed-timeout 0 ended with %v: 0 must be off, not a bound", err)
	case <-time.After(1500 * time.Millisecond):
	}
}

// A host panic inside a run is quarantined as a "panic:" error only under
// Preempt (the nightly, as main's runLimited always did). Without Preempt
// (mangosim sweep) it propagates with its stack, as before the bounds: a panic
// is a tool bug to fix, not one errored seed among thousands of a 12h sweep.
// The panic is real: a negative fault weight is not validated anywhere
// (host.checkFaults checks counts and windows, never the mix, which is
// normally built by ParseMix) and reaches genFaults' kind draw, math/rand's
// IntN(-5). Both directions are pinned; each direction's opposite mutant
// (recover always on; recover removed) fails here.
func TestSeedBoundsPanicBehaviour(t *testing.T) {
	panicOpts := func() sim.RaftOptions {
		o := sim.Defaults()
		o.Faults, o.Mix = 1, host.FaultMix{Partition: -5}
		return o
	}
	wasm := busyGuest(t)
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("propagated out of run: %v", p)
			}
		}()
		_, err = raft.RunBounded(sim.Bounds{WallLimit: time.Minute, Preempt: true}, context.Background(), wasm, 1, panicOpts())
		return err
	}()
	if err == nil || !strings.HasPrefix(err.Error(), "panic: ") {
		t.Fatalf("under Preempt a panic must be the run's \"panic:\" error, got %v", err)
	}
	defer func() {
		if p := recover(); p == nil {
			t.Fatal("without Preempt a panic inside a run was swallowed: it must propagate with its stack")
		}
	}()
	raft.RunBounded(sim.Bounds{WallLimit: time.Minute}, context.Background(), wasm, 1, panicOpts())
}

// The relax-check replay is bounded by the options it is given: an
// Options.WallLimit of 1ms stops the replay inside scenario.RelaxCheck (the
// error names the wall limit), while the same replay unbounded completes and
// tags the seed. The -bug guest is bad for every seed, so the replay runs.
// With raft.RelaxBounded building the replay's options through sim.Bounds.Apply, the
// sweep's replay cannot lose the bound; the structural pin is
// TestRelaxCheckGoesThroughBounds.
func TestRelaxCheckReplayIsBounded(t *testing.T) {
	o := sim.Defaults()
	scenario.ApplyModel(&o, disk.Strict)                  // -fs posix: the posix torn rule is in effect (beyond real)
	o.Faults, o.ExtraArgs = 0, []string{"-bug", "nosync"} // TornProfile stays posix (strict), so the replay happens
	wasm := busyGuest(t)
	if _, err := scenario.RelaxCheck(wasm, 1, o); err != nil {
		t.Fatalf("unbounded control replay: %v", err)
	}
	ob := o
	ob.WallLimit = time.Millisecond
	_, err := scenario.RelaxCheck(wasm, 1, ob)
	if err == nil || !strings.Contains(err.Error(), "wall limit") {
		t.Fatalf("bounded replay: err %v, want the wall limit to stop it", err)
	}
}

// raft.RelaxBounded builds the replay's options through sim.Bounds.Apply: the
// relax-check replay carries the main run's wall bound on both paths (the
// step-boundary WallLimit and the Preempt Ctx); the same input replays fine.
func TestSeedBoundsRelaxIsBounded(t *testing.T) {
	o := sim.Defaults()
	scenario.ApplyModel(&o, disk.Strict)                  // -fs posix: the posix torn rule is in effect (beyond real)
	o.Faults, o.ExtraArgs = 0, []string{"-bug", "nosync"} // TornProfile stays posix (strict), so the replay happens
	wasm := busyGuest(t)

	// A bounded cell runs in a goroutine with a guard, so a bound that never
	// fires fails here, not at the package timeout (the goroutine is left
	// behind, as TestSeedBoundsZeroIsOff's is).
	stopped := func(b sim.Bounds, guard time.Duration) error {
		done := make(chan error, 1)
		go func() {
			_, err := raft.RelaxBounded(b, context.Background(), wasm, 1, o)
			done <- err
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(guard):
			t.Fatalf("bounds %+v: replay still running after %v: the bound was not armed", b, guard)
			return nil
		}
	}

	// Step-boundary path: the replay stops at a scheduler step with the armed
	// limit in its error chain; no Ctx was set.
	err := stopped(sim.Bounds{WallLimit: time.Millisecond}, time.Minute)
	if err == nil || !errors.Is(err, host.ErrWallLimit) || errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "wall limit") || !strings.Contains(err.Error(), "1ms") {
		t.Fatalf("wall-limit replay: err %v, want a stop naming the 1ms wall limit (host.ErrWallLimit), no context deadline", err)
	}

	// Preempt path: the replay stops through its Ctx deadline; the Watchdog is
	// off (0), so only the Ctx can stop it — not a wall limit, not a watchdog.
	err = stopped(sim.Bounds{WallLimit: time.Millisecond, Preempt: true}, time.Minute)
	if err == nil || !errors.Is(err, host.ErrStopped) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, host.ErrWallLimit) {
		t.Fatalf("preempted replay: err %v, want a Ctx stop (host.ErrStopped wrapping context.DeadlineExceeded), not a wall limit", err)
	}

	// Control: no bound, the same input replays to a tag (not n/a), so the
	// bounded cells above failed because of the bound, not the input.
	res, err := raft.RelaxBounded(sim.Bounds{}, context.Background(), wasm, 1, o)
	if err != nil || res == nil || res.Tag == scenario.RelaxNA {
		t.Fatalf("unbounded control: result %+v err %v, want a replayed, tagged result", res, err)
	}
}

// The preempt cell of the state matrix, through the sweep CLI: a guest that
// spins without yielding is stopped by -seed-timeout under
// -seed-timeout-preempt (the Ctx path; the step-boundary limit cannot see
// it), both seeds end "timeout:" and errored, are listed in wall_limit_seeds
// in shard.json and on stderr, and the sweep exits 2.
func TestSweepPreemptThroughCLI(t *testing.T) {
	wasmPath := filepath.Join(t.TempDir(), "nightlybusy.wasm")
	if err := os.WriteFile(wasmPath, busyGuest(t), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	type res struct {
		rc     int    // the sweep's exit code
		so, se string // stdout and stderr of the sweep
	}
	done := make(chan res, 1)
	go func() {
		rc, so, se := sweep(t, wasmPath, dir, "1:2", spinOpts(), "-j", "1", "-seed-timeout", "2s", "-seed-timeout-preempt")
		done <- res{rc, so, se}
	}()
	var r res
	select {
	case r = <-done:
	case <-time.After(3 * time.Minute):
		t.Fatal("sweep still running after 3m with -seed-timeout 2s -seed-timeout-preempt: the spin was not stopped")
	}
	if r.rc != 2 {
		t.Fatalf("rc %d, want 2 (errored seeds)\n%s%s", r.rc, r.so, r.se)
	}
	if !strings.Contains(r.se, "of them, seeds a wall-time bound stopped (-seed-timeout 2s): 2 [1 2]") {
		t.Errorf("stderr does not count the preempted seeds:\n%s", r.se)
	}
	sums, _ := filepath.Glob(filepath.Join(dir, "raft", "*", "*", "summary.jsonl"))
	if len(sums) != 1 {
		t.Fatalf("summaries %v, want one", sums)
	}
	sb, _ := os.ReadFile(sums[0])
	recs, err := shard.ReadSummary(sb)
	if err != nil || len(recs) != 2 {
		t.Fatalf("records %d (%v), want 2", len(recs), err)
	}
	for _, rec := range recs {
		if rec.OK || !strings.HasPrefix(rec.Error, "timeout: seed ") || !strings.Contains(rec.Error, "within 2s of wall time") {
			t.Errorf("seed %d: ok=%v error %q, want not ok and a timeout: error naming 2s", rec.Seed, rec.OK, rec.Error)
		}
	}
	var m shard.Meta
	metas, _ := filepath.Glob(filepath.Join(dir, "raft", "*", "*", "shard.json"))
	if len(metas) != 1 {
		t.Fatalf("shard.json files %v, want one", metas)
	}
	mb, _ := os.ReadFile(metas[0])
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Errors) != 2 || len(m.WallLimit) != 2 || m.Runs != 2 {
		t.Fatalf("shard.json errors %v wall limit %v runs %d, want 2, 2, 2", m.Errors, m.WallLimit, m.Runs)
	}
}
