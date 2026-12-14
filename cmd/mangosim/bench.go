package main

// mangosim bench: the fixed scenarios of the master plan (section 2) on one
// command. It prints seeds/s and seeds/s/core for the raft reference scenario
// and the kv scenario, the slowdown of the net-bound and CPU-bound workloads
// versus a native build of the same guest, the -prof wall-time breakdown, and
// (with -guestprof) the guest's top-N function table. -gogc-list reruns the
// seed sweeps under several guest GOGC settings and compares trace hashes.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"crypto/sha256"

	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/finals"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

type benchOpts struct {
	out           io.Writer       // where the report goes
	comp          *host.Compiler  // the -cache dir's Compiler; nil = the default
	gogc          string          // guest GOGC for every row; "" = none set (empty guest environ)
	memMiB        int             // guest linear-memory cap, MiB (0 = wazero default)
	gp            *host.GuestProf // -guestprof sampler; nil = off
	wakes         *host.WakeStats // -wakes statistics collector; nil = off
	prof          *host.Prof      // -prof wall-time breakdown; nil = off
	kvWasm        []byte          // the kv guest binary; nil until loaded
	raftWasm      []byte          // the raft guest binary; nil until loaded
	raftOpts      sim.RaftOptions // the raft target's scenario options (its flag defaults; bench parses none)
	kvStop        time.Duration   // the kv scenario's virtual stop time
	sched         string          // -schedmode: the guests' run-queue order ("" = the guest's default)
	maxGuestBytes atomic.Uint64   // the largest guest memory a sweep saw, bytes (sweep workers update it)
}

func loadavg() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "?"
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return "?"
	}
	return strings.Join(f[:3], "/")
}

// kvConfig is the kv scenario of `mangosim -sweep` (3 nodes, mode kv, 10 s).
func (b *benchOpts) kvConfig(seed uint64) host.Config {
	return host.Config{
		RunSpec: host.RunSpec{
			Crash:    host.CrashOff,
			Seed:     seed,
			Nodes:    3,
			StopAt:   b.kvStop,
			Net:      host.DefaultNet(),
			Sched:    b.kvSched(),
			Env:      host.GOGCEnv(b.gogc),
			MemPages: host.MiBToPages(b.memMiB),
			Args:     func(id int) []string { return []string{"-id", fmt.Sprint(id), "-mode", "kv", "-bench", "2000"} },
		},
		Harness: host.Harness{
			Fast:      true,
			Compiler:  b.comp,
			GuestProf: b.gp,
			Prof:      b.prof,
			Wakes:     b.wakes,
		},
	}
}

// kvSched is -schedmode for the kv rows: only a kv guest built with the sched
// set honours it, and the stock one is not (Config.Sched is ignored there, but
// say so rather than pass a mode that does nothing).
func (b *benchOpts) kvSched() string {
	if host.SchedMode(b.kvWasm) == "" {
		return ""
	}
	return b.sched
}

func (b *benchOpts) raftO() sim.RaftOptions {
	o := b.raftOpts
	o.GOGC, o.MemMiB, o.GuestProf, o.Prof, o.Wakes = b.gogc, b.memMiB, b.gp, b.prof, b.wakes
	o.Compiler = b.comp
	if b.sched != "" {
		o.Sched = b.sched
	}
	return o
}

type sweepResult struct {
	wall   time.Duration     // the sweep's wall time
	runs   int               // how many seeds ran (an errored seed counts in neither)
	bad    int               // how many of those runs were bad (diverged or failed the scenario's check)
	hashes map[uint64]string // seed -> trace hash, for digest and writeHashes
	load   string            // loadavg before and after the sweep
}

func (r sweepResult) rate() float64 { return float64(r.runs) / r.wall.Seconds() }

// digest is a short hash over "seed trace_sha256" lines, for comparing sweeps.
func (r sweepResult) digest() string {
	var seeds []uint64
	for s := range r.hashes {
		seeds = append(seeds, s)
	}
	sort.Slice(seeds, func(i, j int) bool { return seeds[i] < seeds[j] })
	h := sha256.New()
	for _, s := range seeds {
		fmt.Fprintf(h, "%d %s\n", s, r.hashes[s])
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:6])
}

func (r sweepResult) writeHashes(path string) error {
	var seeds []uint64
	for s := range r.hashes {
		seeds = append(seeds, s)
	}
	sort.Slice(seeds, func(i, j int) bool { return seeds[i] < seeds[j] })
	var sb strings.Builder
	for _, s := range seeds {
		fmt.Fprintf(&sb, "%d %s\n", s, r.hashes[s])
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

// sweep runs seeds 1..n with j workers; one is a func per seed returning the
// trace hash, whether the run was bad, and the guest memory it ended with.
func benchSweep(n, j int, one func(seed uint64) (hash string, bad bool, mem uint64, err error), maxMem *atomic.Uint64) (sweepResult, error) {
	res := sweepResult{hashes: map[uint64]string{}, load: loadavg()}
	var mu sync.Mutex
	var firstErr error
	t0 := time.Now()
	shard.ForEachSeed(j, shard.SeedRange{First: 1, Last: uint64(n)}, func(s uint64) bool {
		h, bad, mem, err := one(s)
		mu.Lock()
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("seed %d: %w", s, err)
		}
		if err == nil {
			res.hashes[s] = h
			res.runs++
			if bad {
				res.bad++
			}
			for {
				old := maxMem.Load()
				if mem <= old || maxMem.CompareAndSwap(old, mem) {
					break
				}
			}
		}
		mu.Unlock()
		return true
	})
	res.wall = time.Since(t0)
	res.load += " -> " + loadavg()
	return res, firstErr
}

func (b *benchOpts) raftSweep(n, j int) (sweepResult, error) {
	o := b.raftO()
	// Compile (and create the pooled runtimes' module) before the clock starts.
	if _, err := host.Run(b.raftWasm, host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff, Nodes: 1, StopAt: 1, MemPages: host.MiBToPages(b.memMiB)}, Harness: host.Harness{Fast: true, Compiler: b.comp, GuestProf: b.gp}}); err != nil {
		return sweepResult{}, err
	}
	return benchSweep(n, j, func(s uint64) (string, bool, uint64, error) {
		out, err := scenario.Run(b.raftWasm, s, o)
		if err != nil {
			return "", false, 0, err
		}
		return out.Result.TraceHash, out.Bad(), out.Result.GuestMem, nil
	}, &b.maxGuestBytes)
}

func (b *benchOpts) kvSweep(n, j int) (sweepResult, error) {
	if _, err := host.Run(b.kvWasm, host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff, Nodes: 1, StopAt: 1, MemPages: host.MiBToPages(b.memMiB)}, Harness: host.Harness{Fast: true, Compiler: b.comp, GuestProf: b.gp}}); err != nil {
		return sweepResult{}, err
	}
	return benchSweep(n, j, func(s uint64) (string, bool, uint64, error) {
		c := b.kvConfig(s)
		r, err := host.Run(b.kvWasm, c)
		if err != nil {
			return "", false, 0, err
		}
		return r.TraceHash, kvRowBad(r), r.GuestMem, nil
	}, &b.maxGuestBytes)
}

// kvRowBad is the kv row's bad column for result r: whether the guest
// diverged. It reads the finished trace with the node count the run used.
func kvRowBad(r *host.Result) bool {
	_, bad := finals.Of(r.Trace, r.Nodes)
	return bad
}

// ---- native baselines ----

var (
	cpuRe   = regexp.MustCompile(`CPU sha=\S+ map=\d+ json=\d+ sha256=(\S+) map=(\S+) json=(\S+)(?: gc=(\d+))? \(guest clock\)`)
	benchRe = regexp.MustCompile(`BENCH (\d+) requests in (\S+) \(guest clock\)`)
)

type cpuTimes struct {
	sha time.Duration // the CPU line's sha256 benchmark time, guest clock
	mp  time.Duration // its map benchmark time
	js  time.Duration // its json benchmark time
}

func parseCPU(s string) (cpuTimes, bool) {
	m := cpuRe.FindStringSubmatch(s)
	if m == nil {
		return cpuTimes{}, false
	}
	var t cpuTimes
	var err error
	if t.sha, err = time.ParseDuration(m[1]); err != nil {
		return t, false
	}
	if t.mp, err = time.ParseDuration(m[2]); err != nil {
		return t, false
	}
	if t.js, err = time.ParseDuration(m[3]); err != nil {
		return t, false
	}
	return t, true
}

func minCPU(a, b cpuTimes) cpuTimes {
	if a.sha == 0 || b.sha < a.sha {
		a.sha = b.sha
	}
	if a.mp == 0 || b.mp < a.mp {
		a.mp = b.mp
	}
	if a.js == 0 || b.js < a.js {
		a.js = b.js
	}
	return a
}

func nativeCPU(native string, reps int, procs string) (cpuTimes, error) {
	var best cpuTimes
	for i := 0; i < reps; i++ {
		cmd := exec.Command(native, "-mode", "cpu")
		if procs != "" {
			cmd.Env = append(os.Environ(), "GOMAXPROCS="+procs)
		}
		out, err := cmd.Output()
		if err != nil {
			return best, err
		}
		t, ok := parseCPU(string(out))
		if !ok {
			return best, fmt.Errorf("native cpu: no CPU line in %q", out)
		}
		best = minCPU(best, t)
	}
	return best, nil
}

func (b *benchOpts) simCPU(reps int) (cpuTimes, string, error) {
	var best cpuTimes
	gc := ""
	for i := 0; i < reps; i++ {
		cfg := host.Config{
			RunSpec: host.RunSpec{
				Crash:    host.CrashOff,
				Seed:     1,
				Nodes:    1,
				StopAt:   1000 * time.Second,
				Net:      host.DefaultNet(),
				Env:      host.GOGCEnv(b.gogc),
				MemPages: host.MiBToPages(b.memMiB),
				Args:     func(id int) []string { return []string{"-id", "0", "-mode", "cpu"} },
			},
			Harness: host.Harness{
				Fast:          true,
				Compiler:      b.comp,
				WallClockLeak: true,
			},
		}
		r, err := host.Run(b.kvWasm, cfg)
		if err != nil {
			return best, gc, err
		}
		t, ok := parseCPU(string(r.Trace))
		if !ok {
			return best, gc, fmt.Errorf("sim cpu: no CPU line in trace")
		}
		if m := cpuRe.FindStringSubmatch(string(r.Trace)); m != nil && m[4] != "" {
			gc = m[4]
		}
		best = minCPU(best, t)
	}
	return best, gc, nil
}

// nativeHTTP times n sequential keep-alive GETs from node 1 to node 0 over
// loopback, with nodes 0 and 2 as separate processes.
func nativeHTTP(native string, n, reps int, procs string) (time.Duration, error) {
	env := os.Environ()
	if procs != "" {
		env = append(env, "GOMAXPROCS="+procs)
	}
	var srv []*exec.Cmd
	defer func() {
		for _, c := range srv {
			c.Process.Kill()
			c.Wait()
		}
	}()
	for _, id := range []string{"0", "2"} {
		c := exec.Command(native, "-id", id, "-mode", "bench")
		c.Env = env
		if err := c.Start(); err != nil {
			return 0, err
		}
		srv = append(srv, c)
	}
	time.Sleep(500 * time.Millisecond)
	var best time.Duration
	for i := 0; i < reps; i++ {
		c := exec.Command(native, "-id", "1", "-mode", "bench", "-bench", fmt.Sprint(n), "-exit")
		c.Env = env
		out, err := c.Output()
		if err != nil {
			return 0, err
		}
		m := benchRe.FindStringSubmatch(string(out))
		if m == nil {
			return 0, fmt.Errorf("native http: no BENCH line in %q", out)
		}
		d, err := time.ParseDuration(m[2])
		if err != nil {
			return 0, err
		}
		if best == 0 || d < best {
			best = d
		}
	}
	return best, nil
}

// simHTTP is the extra wall time of n requests over a bench=0 run.
func (b *benchOpts) simHTTP(n, reps int) (time.Duration, error) {
	run := func(n int) (time.Duration, error) {
		cfg := host.Config{
			RunSpec: host.RunSpec{
				Crash:    host.CrashOff,
				Seed:     1,
				Nodes:    3,
				StopAt:   1000 * time.Second,
				Net:      host.DefaultNet(),
				Env:      host.GOGCEnv(b.gogc),
				MemPages: host.MiBToPages(b.memMiB),
				Args: func(id int) []string {
					return []string{"-id", fmt.Sprint(id), "-mode", "bench", "-bench", fmt.Sprint(n), "-exit"}
				},
			},
			Harness: host.Harness{
				Fast:     true,
				Compiler: b.comp,
				Wakes:    b.wakes,
			},
		}
		r, err := host.Run(b.kvWasm, cfg)
		if err != nil {
			return 0, err
		}
		return r.Wall, nil
	}
	var best time.Duration
	for i := 0; i < reps; i++ {
		base, err := run(0)
		if err != nil {
			return 0, err
		}
		full, err := run(n)
		if err != nil {
			return 0, err
		}
		if d := full - base; best == 0 || d < best {
			best = d
		}
	}
	return best, nil
}

// ---- building guests ----

// fastBuild, if set, is the fast-path overlay (bench -fastpath) that wasm
// guest builds use.
var fastBuild *fastpath.Build

func goBuild(dir string, env []string, out string, extra ...string) error {
	args := append([]string{"build", "-o", out}, extra...)
	gocmd := "go"
	if fastBuild != nil && slices.Contains(env, "GOOS=wasip1") {
		gocmd, env = fastBuild.Go, append(append([]string(nil), env...), fastBuild.Env...)
		args = append(append([]string{"build", "-o", out}, fastBuild.Flags()...), extra...)
	}
	cmd := exec.Command(gocmd, args...)
	cmd.Dir = dir
	// Strip mangosim env's GOOS, GOARCH and GOFLAGS (-overlay, -modfile,
	// -trimpath) via hostTestEnv before applying env: native builds (env == nil)
	// would otherwise build for wasip1 (exec format error) or inherit the
	// wasip1 overlay/modfile, and wasm guest builds (env sets GOOS=wasip1
	// GOARCH=wasm) would silently inherit mangosim env's -overlay (enabling
	// fastpath even with -fastpath=false) or another module's -modfile.
	cmd.Env = append(hostTestEnv(os.Environ()), env...)
	if o, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, o)
	}
	return nil
}

func median(d []float64) float64 {
	s := append([]float64(nil), d...)
	sort.Float64s(s)
	return s[len(s)/2]
}

func benchCmd(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(errw)
	// The raft rows run the registry's raft entry: its guest build and
	// default wasm name the flags and the build below (no -target until the
	// raft rows gain other targets, step 6+).
	rt, err := targets.Lookup(defaultTargetName)
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	src := fs.String("src", ".", "the mangosim module directory (guests are built from here)")
	kvWasm := fs.String("kv-wasm", "", "prebuilt kv guest (default: build ./guest for wasip1)")
	raftWasm := fs.String("raft-wasm", "", "prebuilt raft guest (default: build "+rt.Guest+" with -modfile "+rt.Modfile+")")
	native := fs.String("native", "", "prebuilt native kv guest (default: build ./guest)")
	jobs := fs.Int("j", runtime.NumCPU(), "workers for the parallel rows")
	only := fs.String("only", "raft,kv,net,cpu", "scenarios: raft, kv (seed sweeps), net, cpu (vs native)")
	raftN := fs.Int("raft-seeds", 12, "raft seeds at j=1 (the j>1 row runs 5x as many per worker)")
	kvN := fs.Int("kv-seeds", 30, "kv seeds at j=1 (the j>1 row runs 25x as many per worker)")
	reps := fs.Int("reps", 3, "repetitions for the native-vs-sim rows (best taken)")
	httpN := fs.Int("http", 2000, "requests in the net-bound workload")
	gogc := fs.String("gogc", "", "guest GOGC for every row (100, 400, 800, off); default: none set (an empty guest environ; any non-empty environ, even 100, can change raft traces)")
	memMiB := fs.Int("mem", 0, "cap each guest's linear memory, MiB (0 = wazero default 4 GiB)")
	schedMode := fs.String("schedmode", "", "guest run-queue order for every row: fifo, random, pct:<d> or pct:<d>/<h> (default: the guest's own). Needs a guest built with the sched set: pass one with -raft-wasm / -kv-wasm (the stock bench build has none, and an explicit mode is then an error)")
	gogcList := fs.String("gogc-list", "", "comma list of GOGC settings (unset,100,400,800,off): j=1 raft and kv sweeps per setting, interleaved; compares trace hashes")
	gogcReps := fs.Int("gogc-reps", 2, "rounds of -gogc-list, interleaved A/B/A/B")
	wantProf := fs.Bool("prof", false, "also print the wall-time breakdown (extra pass over -prof-seeds seeds)")
	gprof := fs.Duration("guestprof", 0, "also sample guest stacks every PERIOD (e.g. 1ms) over -prof-seeds raft seeds and print the top-20 table")
	gprofDump := fs.String("guestprof-dump", "", "with -guestprof, also write every guest function's est and raw share, calls, category and family to FILE (tab-separated)")
	wantWakes := fs.Bool("wakes", false, "also print poll_oneoff and wakeup statistics for raft, kv and the net-bound run (extra pass over -prof-seeds seeds)")
	profSeeds := fs.Int("prof-seeds", 3, "seeds in the -prof and -guestprof passes")
	hashes := fs.String("hashes", "", "write per-seed trace hashes of the widest raft and kv rows to PREFIX-raft and PREFIX-kv")
	cacheDir := fs.String("cache", "", "persistent wazero compilation cache dir")
	fast := fs.Bool("fastpath", false, "build the wasm guests with the host fast paths (go.escoza.com/mangosim/fastpath: sha256, crc32)")
	fs.Usage = func() {
		fmt.Fprintln(errw, "usage: mangosim bench [-only raft,kv,net,cpu] [-j N] [-raft-seeds N] [-kv-seeds N] [-src DIR] [-cache DIR] [-prof] [-guestprof 1ms]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(errw, err); return 2 }
	comp, err := compilerFor(*cacheDir)
	if err != nil {
		return fail(err)
	}
	want := map[string]bool{}
	for _, w := range strings.Split(*only, ",") {
		want[strings.TrimSpace(w)] = true
	}
	if *gogcList != "" {
		want["raft"], want["kv"], want["net"], want["cpu"] = false, false, false, false
	}

	tmp, err := os.MkdirTemp("", "mangosim-bench-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(tmp)
	fastBuild = nil
	if *fast {
		fb, err := fastpath.Write(fastpath.Options{Dir: *src}, filepath.Join(tmp, "fastpath"))
		if err != nil {
			return fail(err)
		}
		fastBuild = &fb
	}
	needKV := want["kv"] || want["net"] || want["cpu"] || *gogcList != "" || *wantWakes
	needRaft := want["raft"] || *gogcList != "" || *gprof > 0 || *wantWakes
	// bench parses no raft scenario flags: the target's flag set, unparsed,
	// holds exactly its defaults, which is what the raft rows run.
	raftDefaults, _ := rt.Flags(flag.NewFlagSet("bench raft options", flag.ContinueOnError))
	b := &benchOpts{out: out, comp: comp, gogc: *gogc, memMiB: *memMiB, kvStop: 10 * time.Second, raftOpts: *raftDefaults}
	load := func(flagVal, name string, buildEnv []string, pkg string, extra ...string) ([]byte, string, error) {
		path := flagVal
		if path == "" {
			path = filepath.Join(tmp, name)
			t0 := time.Now()
			if err := goBuild(*src, buildEnv, path, append(extra, "-trimpath", "-buildvcs=false", pkg)...); err != nil {
				return nil, "", err
			}
			fmt.Fprintf(out, "built %s in %v\n", name, time.Since(t0).Round(100*time.Millisecond))
		}
		data, err := os.ReadFile(path)
		return data, path, err
	}
	wasmEnv := []string{"GOOS=wasip1", "GOARCH=wasm"}
	if needKV {
		if b.kvWasm, _, err = load(*kvWasm, "guest.wasm", wasmEnv, "./guest"); err != nil {
			return fail(err)
		}
	}
	if needRaft {
		if b.raftWasm, _, err = load(*raftWasm, rt.WASM, wasmEnv, rt.Guest, "-modfile="+rt.Modfile); err != nil {
			return fail(err)
		}
	}
	if _, err := host.ParseSched(*schedMode); err != nil {
		return fail(fmt.Errorf("-schedmode: %w", err))
	}
	b.sched = *schedMode
	if b.sched != "" {
		if needRaft {
			if err := checkSchedMode(b.sched, b.raftWasm); err != nil {
				return fail(fmt.Errorf("raft guest: %w", err))
			}
		}
		if needKV && b.sched != host.SchedRandom && host.SchedMode(b.kvWasm) == "" {
			fmt.Fprintf(out, "note: -schedmode %s does not apply to the kv guest (no sched set); kv rows run its default order\n", b.sched)
		}
	}
	nativePath := *native
	if (want["net"] || want["cpu"]) && nativePath == "" {
		nativePath = filepath.Join(tmp, "guest-native")
		if err := goBuild(*src, nil, nativePath, "-trimpath", "-buildvcs=false", "./guest"); err != nil {
			return fail(err)
		}
	}
	fmt.Fprintf(out, "mangosim bench: %s %s/%s, %d cpus, load %s, gogc=%q mem=%dMiB fastpath=%v (imports in kv guest: %v, raft guest: %v)\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), loadavg(), b.gogc, b.memMiB, *fast, fastImports(b.kvWasm), fastImports(b.raftWasm))

	if *gogcList != "" {
		return b.gogcTable(strings.Split(*gogcList, ","), *gogcReps, *raftN, *kvN, fail)
	}

	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "scenario\tj\tseeds\tbad\twall\tseeds/s\tseeds/s/core\tguest MiB\tload (before -> after)")
	row := func(name string, j int, r sweepResult) {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%v\t%.2f\t%.2f\t%d\t%s\n", name, j, r.runs, r.bad, r.wall.Round(10*time.Millisecond), r.rate(), r.rate()/float64(j), b.maxGuestBytes.Load()>>20, r.load)
		tw.Flush()
	}
	var raftHashes, kvHashes sweepResult
	var s1raft, s1kv, parRaft, parKV float64
	J := *jobs
	if want["raft"] {
		r, err := b.raftSweep(*raftN, 1)
		if err != nil {
			return fail(err)
		}
		row("raft ref (3 servers+client, default fault mix, 20s virtual)", 1, r)
		s1raft = r.rate()
		if J > 1 {
			if raftHashes, err = b.raftSweep(5*J, J); err != nil {
				return fail(err)
			}
			row("raft ref", J, raftHashes)
			parRaft = raftHashes.rate() / float64(J)
		}
	}
	if want["kv"] {
		r, err := b.kvSweep(*kvN, 1)
		if err != nil {
			return fail(err)
		}
		row("kv (3 nodes, net/http, 10s virtual)", 1, r)
		s1kv = r.rate()
		if J > 1 {
			if kvHashes, err = b.kvSweep(25*J, J); err != nil {
				return fail(err)
			}
			row("kv", J, kvHashes)
			parKV = kvHashes.rate() / float64(J)
		}
	}
	fmt.Fprintln(out)
	if *hashes != "" {
		if raftHashes.hashes != nil {
			raftHashes.writeHashes(*hashes + "-raft")
		}
		if kvHashes.hashes != nil {
			kvHashes.writeHashes(*hashes + "-kv")
		}
	}

	var netSlow, mapSlow, jsonSlow, shaSlow float64
	if want["net"] {
		nat, err := nativeHTTP(nativePath, *httpN, *reps, "")
		if err != nil {
			return fail(err)
		}
		nat1, err := nativeHTTP(nativePath, *httpN, *reps, "1")
		if err != nil {
			return fail(err)
		}
		sim, err := b.simHTTP(*httpN, *reps)
		if err != nil {
			return fail(err)
		}
		netSlow = float64(sim) / float64(nat)
		fmt.Fprintf(out, "net-bound: %d sequential keep-alive GETs: native %v (GOMAXPROCS=1: %v), sim %v, slowdown %.1fx (%.1fx vs GOMAXPROCS=1)  load %s\n",
			*httpN, nat.Round(time.Millisecond), nat1.Round(time.Millisecond), sim.Round(time.Millisecond), netSlow, float64(sim)/float64(nat1), loadavg())
	}
	if want["cpu"] {
		nat, err := nativeCPU(nativePath, *reps, "")
		if err != nil {
			return fail(err)
		}
		nat1, err := nativeCPU(nativePath, *reps, "1")
		if err != nil {
			return fail(err)
		}
		sim, gc, err := b.simCPU(*reps)
		if err != nil {
			return fail(err)
		}
		mapSlow, jsonSlow, shaSlow = float64(sim.mp)/float64(nat.mp), float64(sim.js)/float64(nat.js), float64(sim.sha)/float64(nat.sha)
		ctw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
		fmt.Fprintln(ctw, "cpu-bound\tnative\tnative GOMAXPROCS=1\tsim\tslowdown\tvs GOMAXPROCS=1")
		line := func(n string, a, a1, s time.Duration) {
			fmt.Fprintf(ctw, "%s\t%v\t%v\t%v\t%.1fx\t%.1fx\n", n, a.Round(time.Millisecond), a1.Round(time.Millisecond), s.Round(time.Millisecond), float64(s)/float64(a), float64(s)/float64(a1))
		}
		line("map: 2M ops", nat.mp, nat1.mp, sim.mp)
		line("json: 50k Marshal", nat.js, nat1.js, sim.js)
		line("sha256: 200 MiB", nat.sha, nat1.sha, sim.sha)
		ctw.Flush()
		fmt.Fprintf(out, "(sim guest GCs during the cpu run: %s; load %s)\n", gc, loadavg())
	}

	fmt.Fprintln(out)
	printVerdicts(out, benchResults{J: J, S1Raft: s1raft, S1KV: s1kv, ParRaft: parRaft, ParKV: parKV,
		Net: netSlow, Map: mapSlow, JSON: jsonSlow, Sh: shaSlow})

	if *wantProf || *gprof > 0 || *wantWakes {
		fmt.Fprintln(out)
	}
	if *wantWakes {
		for _, sc := range []string{"raft", "kv", "net"} {
			if (sc == "raft" && b.raftWasm == nil) || (sc != "raft" && b.kvWasm == nil) {
				continue
			}
			b.wakes = &host.WakeStats{}
			var err error
			switch sc {
			case "raft":
				_, err = b.raftSweep(*profSeeds, 1)
			case "kv":
				_, err = b.kvSweep(*profSeeds, 1)
			case "net":
				_, err = b.simHTTP(*httpN, 1)
			}
			if err != nil {
				return fail(err)
			}
			fmt.Fprintf(out, "-wakes %s, j=1 (seeds 1..%d; net: one bench=0 and one bench=%d run):\n", sc, *profSeeds, *httpN)
			b.wakes.Report(out)
			fmt.Fprintln(out)
		}
		b.wakes = nil
	}
	if *wantProf {
		for _, sc := range []string{"raft", "kv"} {
			if (sc == "raft" && b.raftWasm == nil) || (sc == "kv" && b.kvWasm == nil) {
				continue
			}
			b.prof = &host.Prof{}
			var err error
			if sc == "raft" {
				_, err = b.raftSweep(*profSeeds, 1)
			} else {
				_, err = b.kvSweep(*profSeeds, 1)
			}
			if err != nil {
				return fail(err)
			}
			fmt.Fprintf(out, "-prof %s, seeds 1..%d, j=1:\n", sc, *profSeeds)
			b.prof.Report(out)
		}
		b.prof = nil
	}
	if *gprof > 0 {
		// A plain pass first, for the guest CPU time without the profiler;
		// then the profiled pass over the same seeds. Their difference over
		// the call count is the listener's cost per call, which Report removes.
		guestCPU := func(p *host.Prof) time.Duration { return p.D[host.CatGuest] + p.D[host.CatBoot] }
		b.prof = &host.Prof{}
		if _, err := b.raftSweep(*profSeeds, 1); err != nil {
			return fail(err)
		}
		plain := guestCPU(b.prof)
		b.gp = host.NewGuestProf(*gprof)
		b.prof = &host.Prof{}
		t0 := time.Now()
		r, err := b.raftSweep(*profSeeds, 1)
		if err != nil {
			return fail(err)
		}
		b.gp.Stop()
		fmt.Fprintf(out, "-guestprof raft reference scenario, seeds 1..%d, j=1, wall %v profiled (%d runs):\n", *profSeeds, time.Since(t0).Round(time.Second), r.runs)
		b.gp.Report(out, 20, guestCPU(b.prof), plain)
		if *gprofDump != "" {
			f, err := os.Create(*gprofDump)
			if err != nil {
				return fail(err)
			}
			b.gp.Dump(f, guestCPU(b.prof), plain)
			if err := f.Close(); err != nil {
				return fail(err)
			}
		}
	}
	return 0
}

// gogcTable runs j=1 raft and kv sweeps per GOGC setting, interleaved A/B/A/B
// over rounds, and compares the trace hashes of every setting.
func (b *benchOpts) gogcTable(settings []string, rounds, raftN, kvN int, fail func(error) int) int {
	type acc struct {
		raft     []float64 // the raft sweep's seeds/s, one per round
		kv       []float64 // the kv sweep's seeds/s, one per round
		raftDig  string    // the last round's raft trace digest (sweepResult.digest)
		kvDig    string    // the last round's kv trace digest
		raftSame bool      // false once a round's raft digest differed from the round before
		kvSame   bool      // false once a round's kv digest differed from the round before
		mem      uint64    // the largest guest memory any round ended with, bytes
		load     string    // the load line of the last round's sweeps
	}
	accs := make([]*acc, len(settings))
	for i := range accs {
		accs[i] = &acc{raftSame: true, kvSame: true}
	}
	for r := 0; r < rounds; r++ {
		for i, st := range settings {
			if st == "unset" {
				st = ""
			}
			b.gogc = st
			b.maxGuestBytes.Store(0)
			a := accs[i]
			rr, err := b.raftSweep(raftN, 1)
			if err != nil {
				return fail(err)
			}
			kr, err := b.kvSweep(kvN, 1)
			if err != nil {
				return fail(err)
			}
			a.raft, a.kv = append(a.raft, rr.rate()), append(a.kv, kr.rate())
			if a.raftDig != "" && a.raftDig != rr.digest() {
				a.raftSame = false
			}
			if a.kvDig != "" && a.kvDig != kr.digest() {
				a.kvSame = false
			}
			a.raftDig, a.kvDig = rr.digest(), kr.digest()
			a.mem = max(a.mem, b.maxGuestBytes.Load())
			a.load = rr.load + " | " + kr.load
		}
	}
	tw := tabwriter.NewWriter(b.out, 2, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "GOGC\traft seeds/s (j=1, seeds 1..%d)\traft hashes\tkv seeds/s (j=1, seeds 1..%d)\tkv hashes\tmax guest MiB\tload (last round)\n", raftN, kvN)
	for i, st := range settings {
		a := accs[i]
		f := func(v []float64) string {
			var s []string
			for _, x := range v {
				s = append(s, strconv.FormatFloat(x, 'f', 2, 64))
			}
			return strings.Join(s, " ") + fmt.Sprintf(" (median %.2f)", median(v))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n", st, f(a.raft), a.raftDig, f(a.kv), a.kvDig, a.mem>>20, a.load)
	}
	tw.Flush()
	base := accs[0]
	for i, st := range settings[1:] {
		a := accs[i+1]
		fmt.Fprintf(b.out, "GOGC=%s vs %s: raft hashes equal=%v, kv hashes equal=%v\n", st, settings[0], a.raftDig == base.raftDig, a.kvDig == base.kvDig)
	}
	return 0
}
