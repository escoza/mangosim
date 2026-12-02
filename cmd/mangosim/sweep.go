package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// sweepCmd is `mangosim sweep [-target raft] --shard <image-digest> --seeds a:b --out <dir|gs://...>`:
// one shard of the -target target (default raft; W1). It writes, under
// <out>/raft/<image-digest>/<a>-<b>-<run id>/, summary.jsonl (one record per seed),
// shard.json (written last) and fail/<seed>/{trace.txt,faults.json} for every
// failing seed. Exit 0 when the shard completed (violations are results, not
// errors), 2 when it could not run, a seed errored, or the key already holds
// a completed shard. The run id hashes image, guest sha, options and range.
func sweepCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	fs.SetOutput(stderr)
	// The named target's fields, read before the flags parse (sweepTarget):
	// the -wasm default and the scenario flags, with their defaults, come
	// from the registry entry, not from literals here. The -target value is
	// resolved again after Parse and must name the same target.
	rt, err := sweepTarget(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	v := registerSweep(fs, rt)
	imageDigest, seeds, out, wasmPath, cacheDir := v.imageDigest, v.seeds, v.out, v.wasmPath, v.cacheDir
	jobs, fast, noRelax, o, resolve := v.jobs, v.fast, v.noRelax, v.o, v.resolve
	bounds, checkBounds, lookupTarget := v.bounds, v.checkBounds, v.lookupTarget
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// Go's flag parser stops at the first non-flag word, so a -target behind
	// one (`-torn true -target pebble`) was never read, and the sweep would
	// run the default raft checker on a guest meant for a registry target
	// (every seed vacuous, no error). Refuse the words instead of silently
	// ignoring them (noLeftoverArgs); the scripts' own early check
	// (check_target_args, sweep_lib.sh) cannot copy this parser exactly.
	if err := noLeftoverArgs("sweep", fs); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fail := func(a ...any) int { fmt.Fprintln(stderr, a...); return 2 }
	tgt, err := lookupTarget()
	if err != nil {
		return fail(err)
	}
	if tgt.Name != rt.Name {
		return fail(fmt.Sprintf("-target %s parsed, but the flags were registered for %s (sweepTarget read the command line differently)", tgt.Name, rt.Name))
	}
	if err := checkBounds(); err != nil {
		return fail(err)
	}
	if err := envYield(fs, os.Getenv, &o.Yield); err != nil {
		return fail(err)
	}
	if *imageDigest == "" || *seeds == "" || *out == "" {
		return fail("usage: mangosim sweep --shard <image-digest> --seeds a:b --out <dir|gs://bucket/prefix> [-wasm raft.wasm] [-j N] [-cache DIR] [raft options]")
	}
	if !digestRE.MatchString(*imageDigest) {
		return fail("bad --shard", *imageDigest, "(want an image digest: sha256:<64 hex>)")
	}
	r, err := shard.ParseSeedRange(*seeds)
	if err != nil {
		return fail("bad --seeds (want a:b):", *seeds)
	}
	a, b := r.First, r.Last
	comp, err := compilerFor(*cacheDir)
	if err != nil {
		return fail(err)
	}
	if err := resolve(); err != nil {
		return fail(err)
	}
	o.Compiler = comp
	o.Fast = *fast
	wasm, err := os.ReadFile(*wasmPath)
	if err != nil {
		return fail(err)
	}
	if err := checkYield(o.Yield, wasm); err != nil {
		return fail(err)
	}
	be, err := shard.Open(*out, nil)
	if err != nil {
		return fail(err)
	}
	// Compile once before the workers start, so they do not all compile.
	cacheBefore := countFiles(*cacheDir)
	mod := host.Load(wasm) // the process's one hash of the module (host.ModuleHashes)
	if err := host.WarmModule(mod, o.Fast, comp); err != nil {
		return fail(err)
	}
	if *cacheDir != "" {
		if n := countFiles(*cacheDir) - cacheBefore; n > 0 {
			fmt.Fprintf(stderr, "warning: compile cache miss: compiled the guest and added %d entries to %s (the baked cache does not match this guest, wazero version or CPU features); every shard on this machine pays the compile\n", n, *cacheDir)
		}
	}
	hdr := host.NewModuleHeader(mod, 0, nil, disk.Strict) // build identity only
	id := shard.Identity{Image: *imageDigest, GuestSHA256: hdr.GuestSHA256, Host: hdr.Host, Go: hdr.Go}
	runner := tgt.Seed(sim.SeedSpec{Wasm: wasm, O: *o, NoRelax: *noRelax, Bounds: *bounds})
	spec := shard.Spec{Target: runner, Identity: id, A: a, B: b, Jobs: *jobs}
	t0 := time.Now()
	meta, err := shard.Run(context.Background(), spec, be)
	if errors.Is(err, shard.ErrShardExists) {
		return fail("refusing to overwrite:", err)
	}
	if err != nil {
		return fail(err)
	}
	if w := shard.ErroredWarning(len(meta.Errors), len(meta.WallLimit), meta.Runs); w != "" {
		fmt.Fprintln(stdout, w)
	}
	// kinds= is the per-kind seed tally of the run (Meta.FaultSeeds, each seed
	// counted once per kind from its record's faults), so a clean sweep can
	// still show its faults fired; map[] when no seed saw one.
	wall := time.Since(t0).Round(time.Millisecond)
	fmt.Fprint(stdout, shardLine(meta, id.Image, id.GuestSHA256, wall, *jobs, be, spec.Prefix()))
	if len(meta.Errors) > 0 {
		fmt.Fprintf(stderr, "seeds that errored: %v\n", meta.Errors)
		if len(meta.WallLimit) > 0 {
			fmt.Fprintf(stderr, "of them, seeds a wall-time bound stopped (-seed-timeout %v): %d %v\n", bounds.WallLimit, len(meta.WallLimit), meta.WallLimit)
		}
		return 2
	}
	if len(meta.Inconclusive) > 0 {
		fmt.Fprintf(stderr, "seeds with an inconclusive check (neither clean nor violating): %v\n", meta.Inconclusive)
		return 2
	}
	return 0
}

// shardLine formats the sweep's per-shard summary line: the outcome counts,
// then kinds= (the per-kind seed tally of the run, Meta.FaultSeeds, each seed
// counted once per kind from its record's faults), then the wall line. The
// format is natsim's TOTAL kinds= (driver.Tally.Report), after the outcome
// counts; a nil or empty FaultSeeds prints map[].
func shardLine(meta *shard.Meta, image, guestSHA string, wall time.Duration, jobs int, be shard.Backend, prefix string) string {
	return fmt.Sprintf("shard %s image=%s guest=%.12s runs=%d bad=%d %v errors=%d inconclusive=%d kinds=%v wall=%v seeds/s=%.2f (j=%d) -> %s/%s\n",
		meta.Shard, image, guestSHA, meta.Runs, len(meta.Bad), meta.Bad, len(meta.Errors), len(meta.Inconclusive), meta.FaultSeeds,
		wall, float64(meta.Runs)/wall.Seconds(), jobs, be, prefix)
}

// sweepFlags are the mangosim sweep flags registerSweep put on a flag set.
type sweepFlags struct {
	// imageDigest, seeds and out are --shard, --seeds and --out.
	imageDigest, seeds, out *string
	// wasmPath is -wasm (default the target's WASM); cacheDir is -cache.
	wasmPath, cacheDir *string
	// jobs is -j.
	jobs *int
	// fast is -fast; noRelax is -no-relax-check.
	fast, noRelax *bool
	// o is the target's scenario options (sim.Target.Flags), set by Parse.
	o *sim.RaftOptions
	// resolve finishes o after Parse (sim.Target.Flags); its error fails the
	// command.
	resolve func() error
	// bounds is -seed-timeout and -seed-timeout-preempt (sim.BoundsFlags).
	bounds *sim.Bounds
	// checkBounds validates bounds after Parse (sim.BoundsFlags).
	checkBounds func() error
	// lookupTarget resolves -target after Parse (targetFlag).
	lookupTarget func() (sim.Target, error)
}

// registerSweep registers every mangosim sweep flag on fs, the scenario flags
// with rt's defaults. sweepCmd and sweepTarget both call it, so the -target
// pre-parse reads args with the same flags as the real parse.
func registerSweep(fs *flag.FlagSet, rt sim.Target) sweepFlags {
	var v sweepFlags
	v.imageDigest = fs.String("shard", "", "image digest this shard runs under (sha256:...); stamped on every record")
	v.seeds = fs.String("seeds", "", "seed range a:b (inclusive)")
	v.out = fs.String("out", "", "result destination: a directory, or gs://bucket/prefix")
	v.wasmPath = fs.String("wasm", rt.WASM, "guest module")
	v.jobs = fs.Int("j", runtime.NumCPU(), "parallel runs")
	v.cacheDir = fs.String("cache", "", "persistent wazero compilation cache dir")
	v.fast = fs.Bool("fast", true, "fast instantiation (the slow path is the reference)")
	v.noRelax = fs.Bool("no-relax-check", false, "do not replay each violating seed with the realistic torn rule (-tornprofile ordered in place of posix) to tag it survives, strict-only (likely model artefact; confirm with a causal A/B) or n/a")
	v.o, v.resolve = rt.Flags(fs)
	v.bounds, v.checkBounds = sim.BoundsFlags(fs)
	v.lookupTarget = targetFlag(fs)
	return v
}

// sweepTarget is the target args name with -target, read through targetPre
// (the shared pre-parse) with sweep's own flags (registerSweep). Every
// registry target registers the same flag names
// (TestTargetsRegisterTheSameFlags), so the real parse with the named
// target's flags reads args the same way, and sweepCmd still checks that the
// parsed -target names the same target (fail closed).
func sweepTarget(args []string) (sim.Target, error) {
	return targetPre("sweep", args, func(fs *flag.FlagSet, def sim.Target) func() (sim.Target, error) {
		return registerSweep(fs, def).lookupTarget
	})
}

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// countFiles counts the regular files under dir (0 if it does not exist).
func countFiles(dir string) int {
	if dir == "" {
		return 0
	}
	n := 0
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// hashesCmd is `mangosim hashes [-seeds a:b] [-verdict] <dir>...`: it merges the
// shards under the directories and prints 'seed trace_sha256' lines sorted by
// seed (the format of raftsim -hashes), or with -verdict 'seed trace_sha256
// verdict classes' lines (shard.Verdicts, the format of
// scripts/targethash.sh's per-target hash files). It exits 2, printing every
// problem, unless the result set is complete and consistent (shard.Collect):
// no missing or duplicate seeds, no errored seed or empty hash, one
// image/guest/options, every shard finished. Fork records (mangosim replay
// -branch) are not seeds and are skipped, with a count on stderr. -seeds
// additionally pins the expected overall range
// (without it a missing first or last shard cannot be told from a smaller run).
func hashesCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hashes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	seeds := fs.String("seeds", "", "expected overall seed range a:b")
	verdict := fs.Bool("verdict", false, "print 'seed trace_sha256 verdict classes' lines (the targethash.sh format) instead")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: mangosim hashes [-seeds a:b] [-verdict] <result-dir>...")
		return 2
	}
	var want *shard.Range
	if *seeds != "" {
		sr, err := shard.ParseSeedRange(*seeds)
		r := shard.Range{A: sr.First, B: sr.Last}
		if err != nil || r.B < r.A {
			fmt.Fprintln(stderr, "bad -seeds (want a:b):", *seeds)
			return 2
		}
		want = &r
	}
	var bes []shard.Backend
	for _, dir := range fs.Args() {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			fmt.Fprintf(stderr, "%s: not a directory\n", dir)
			return 2
		}
		bes = append(bes, shard.DirBackend{Root: dir})
	}
	recs, forks, err := shard.CollectWithForks(context.Background(), bes, want)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim hashes: result set is not usable:\n%v\n", err)
		return 2
	}
	if *verdict {
		io.WriteString(stdout, shard.Verdicts(recs))
	} else {
		io.WriteString(stdout, shard.Hashes(recs))
	}
	if forks > 0 {
		fmt.Fprintf(stderr, "mangosim hashes: %d forks ignored (forks are not seeds)\n", forks)
	}
	return 0
}
