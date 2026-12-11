package main

// The bare mode's tally and exit rule: with no
// command, mangosim runs the 3-node kv guest once (-seed) or as a sweep
// (-sweep N). A divergence is the mode's reported observation, never judged
// (exit 0); a guest the -mem cap ended (host.Result.MemCapHit, a host bound)
// makes the run no result: one run exits 2, a sweep lists the seeds as
// inconclusive on stderr and exits 0, as raftsim -sweep does.

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// kvTally is what the bare mode keeps of its runs. add records each run, and
// exit is the only place the mode's exit code is decided once its runs were
// done, so a capped run cannot print a result without it.
type kvTally struct {
	runs     int                 // runs added: the N of "K of N seeds"
	diverged []uint64            // seeds whose finished trace diverged, in arrival order; sorted by sortedDiverged
	bound    map[uint64][]string // seed -> shard.MemCapReasons(Result.MemCapHit), only seeds with a hit; nil = none
}

// add records seed's result. The sweep calls it under its mutex.
func (t *kvTally) add(seed uint64, r *host.Result) {
	t.runs++
	if _, diverged := finals(r.Trace, r.Nodes); diverged {
		t.diverged = append(t.diverged, seed)
	}
	if rs := shard.MemCapReasons(r.MemCapHit); len(rs) > 0 {
		if t.bound == nil {
			t.bound = map[uint64][]string{}
		}
		t.bound[seed] = rs
	}
}

// sortedDiverged returns the diverged seeds in ascending order.
func (t *kvTally) sortedDiverged() []uint64 {
	sort.Slice(t.diverged, func(i, j int) bool { return t.diverged[i] < t.diverged[j] })
	return t.diverged
}

// exit returns the bare mode's exit code for the runs added and prints why
// to stderr: 0 and nothing when no guest hit the cap; otherwise the
// "memory cap: " reasons (one run: one line per incarnation; a sweep: the
// capped seeds, ascending) and one line saying the run is no result, then
// 2 for one run and 0 for a sweep. memMiB is the -mem value (0: the cap is
// the 4 GiB wasm limit, reported the same way).
func (t *kvTally) exit(stderr io.Writer, memMiB int, sweep bool) int {
	if len(t.bound) == 0 {
		return 0
	}
	seeds := make([]uint64, 0, len(t.bound))
	for s := range t.bound {
		seeds = append(seeds, s)
	}
	sort.Slice(seeds, func(i, j int) bool { return seeds[i] < seeds[j] })
	capText := fmt.Sprintf("the guest memory cap (-mem %d MiB; 0 = the 4 GiB wasm limit)", memMiB)
	if sweep {
		fmt.Fprintf(stderr, "%sseeds=%d %v\n", shard.MemCapPrefix, len(seeds), seeds)
		fmt.Fprintf(stderr, "mangosim: %s ended a guest in %d of %d seeds; those seeds are inconclusive, not results (exit 0, as a sweep with no capped seed does)\n", capText, len(seeds), t.runs)
		return 0
	}
	for _, s := range seeds {
		for _, r := range t.bound[s] {
			fmt.Fprintln(stderr, r)
		}
	}
	fmt.Fprintf(stderr, "mangosim: %s ended a guest; a host bound, not the guest, so this is not a result (exit 2)\n", capText)
	return 2
}

// kvOne runs the one seed of cfg, writes its trace to tracePath (if set),
// prints the seed line and, for the kv guest, the FINAL lines to stdout,
// and returns the tally of that run.
func kvOne(stdout io.Writer, wasm []byte, cfg host.Config, tracePath string, kvGuest bool) (*kvTally, error) {
	r, err := host.Run(wasm, cfg)
	if err != nil {
		return nil, err
	}
	if tracePath != "" {
		os.WriteFile(tracePath, r.Trace, 0o644)
	}
	_, diverged := finals(r.Trace, r.Nodes)
	fmt.Fprintf(stdout, "seed=%d trace_sha256=%s lines=%d steps=%d events=%d virt=%v wall=%v compile=%v diverged=%v\n",
		cfg.Seed, r.TraceHash, strings.Count(string(r.Trace), "\n"), r.Steps, r.Events, r.VirtEnd, r.Wall.Round(time.Millisecond), r.Compile.Round(time.Millisecond), diverged)
	if kvGuest {
		printFinals(stdout, r.Trace, r.Nodes)
	}
	t := &kvTally{}
	t.add(cfg.Seed, r)
	return t, nil
}

// kvSweep runs a 1-node warm-up with mk's cap and compiler (the compile,
// before timing, so seeds/s measures runs only; its result is discarded),
// then seeds 1..n of mk on jobs workers, writes the 'seed trace_sha256'
// lines to hashes (if set) and returns the tally and the sweep's wall
// time. A host.Run error of a seed exits 2.
func kvSweep(wasm []byte, mk func(uint64) host.Config, n, jobs int, hashes string) (*kvTally, time.Duration, error) {
	c := mk(0)
	warm := host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff, Nodes: 1, StopAt: 1, MemPages: c.MemPages}, Harness: host.Harness{Fast: c.Fast, Compiler: c.Compiler, GuestProf: c.GuestProf}}
	if _, err := host.Run(wasm, warm); err != nil {
		return nil, 0, err
	}
	t0 := time.Now()
	t := &kvTally{}
	hs := map[uint64]string{}
	var mu sync.Mutex
	shard.ForEachSeed(jobs, shard.SeedRange{First: 1, Last: uint64(n)}, func(s uint64) bool {
		c := mk(s)
		r, err := host.Run(wasm, c)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		mu.Lock()
		hs[s] = r.TraceHash
		t.add(s, r)
		mu.Unlock()
		return true
	})
	el := time.Since(t0)
	if hashes != "" {
		var b strings.Builder
		for s := uint64(1); s <= uint64(n); s++ {
			fmt.Fprintf(&b, "%d %s\n", s, hs[s])
		}
		os.WriteFile(hashes, []byte(b.String()), 0o644)
	}
	return t, el, nil
}

// finals extracts the last FINAL line of each node and checks convergence.
func finals(trace []byte, nodes int) (map[int]string, bool) {
	out := map[int]string{}
	for _, line := range strings.Split(string(trace), "\n") {
		i := strings.Index(line, "| FINAL ")
		if i < 0 {
			continue
		}
		var id, inc int
		f := strings.Fields(line)
		if len(f) < 2 || strings.Contains(f[1], "/") {
			continue // a child process ("n0.0/p4", proc.go) is not its node
		}
		fmt.Sscanf(f[1], "n%d.%d", &id, &inc)
		out[id] = line[i+len("| FINAL "):]
	}
	if len(out) != nodes {
		return out, true
	}
	for i := 1; i < nodes; i++ {
		if out[i] != out[0] {
			return out, true
		}
	}
	return out, false
}

// printFinals writes the kv guest's FINAL lines, one per node, as the bare
// mode always has: a node that printed none prints an empty payload.
func printFinals(w io.Writer, trace []byte, nodes int) {
	final, _ := finals(trace, nodes)
	for i := 0; i < nodes; i++ {
		fmt.Fprintf(w, "  n%d FINAL %s\n", i, final[i])
	}
}
