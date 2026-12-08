// Package sim is the Go API of mangosim: it runs a scenario (a stock Go program
// compiled to wasip1, one instance per node) under the deterministic host
// across a range of seeds, checks every run, and reports failures with a
// ready-to-run replay command.
//
// From a test:
//
//	func TestMyService(t *testing.T) {
//		sim.Run(t, sim.Scenario{
//			Guest:      "./guest",            // a main package, built for GOOS=wasip1
//			Nodes:      3,
//			Args:       func(id int) []string { return []string{"-id", fmt.Sprint(id)} },
//			Faults:     true,                 // the default fault mix (or Partitions, Kills, Tune)
//			Check:      []sim.Check{sim.Converge, sim.AtMostOnce("EFFECT ")},
//		})
//	}
//
// Run builds the guest, sweeps the seed range through the shard runner
// (shard, the same one behind `mangosim sweep`), writes mangosim-out/, and
// calls t.Errorf once per scenario if any seed violates a check. Plain
// `go test` sweeps seeds 1:20; `mangosim test ./... -seeds 1:100 -j 6` sets the
// range, the parallelism and the output directory through the environment:
//
//	MANGOSIM_SEEDS=a:b   seed range (inclusive)             default 1:20
//	MANGOSIM_J=n         parallel runs                      default min(4, NumCPU)
//	MANGOSIM_OUT=dir     output directory                   default <module root>/mangosim-out
//	MANGOSIM_CACHE=dir   persistent compile cache, or "off" default <user cache dir>/mangosim/wazero
//	MANGOSIM_REPLAY=f    replay trace file f instead of sweeping (see Run)
//	MANGOSIM_PLAN=f      run fault plan f (a mangosim shrink plan) instead of sweeping (see Run)
//	MANGOSIM_SHRINK=f    shrink the trace request file f names (mangosim shrink -sim sets it)
//	MANGOSIM_KEEP_DISK=d with MANGOSIM_REPLAY: write the replayed seed's surviving files to directory d
//	MANGOSIM_KEEP_DISK_MAX_MB=n  with it: the most MiB the tree may take  default 1024
//	MANGOSIM_FASTPATH=1  build the guest with the sha256/crc32 host fast paths (fastpath) default off
//
// The compile cache is wazero's (the -cache of raftsim and mangosim sweep): it
// keeps the guest's machine code across processes, so a go test process
// after the first skips the multi-second compile. <user cache dir> is
// os.UserCacheDir() ($XDG_CACHE_HOME or ~/.cache on Linux, ~/Library/Caches
// on macOS). The entries are keyed by the wasm, the wazero version and the
// CPU, so a stale entry is never used; delete the directory to reclaim space.
//
// What a guest tells the checks: everything it prints to stdout or stderr is
// in the trace as "<time> <node> | <line>". The checks read those lines
// (Result.Lines). Two lines have a meaning to the host: "FINAL <state>" (the
// last one per node is compared by Converge) and "VIOLATION <msg>" (a guest
// assertion; always a failure). Lines written with mangosim.Event ("EV <kind>
// k=v ...") feed the invariant kit, which runs on every seed (Scenario.Kit,
// checker/KIT.md).
//
// When the output directory is the default, the module's own mangosim-out, it
// gets a .gitignore of the single line "*" when it has none (an existing one is
// kept), so a mangosim-out/ in a git repository stays out of git status. An
// output directory that was named instead (MANGOSIM_OUT) gets none: it is the
// user's directory.
//
// Output layout, one directory per scenario:
//
//	mangosim-out/<name>/summary.jsonl, shard.json    one record per seed; the shard summary
//	mangosim-out/<name>/fail/<seed>/trace.txt        the trace, with the D1 header
//	mangosim-out/<name>/fail/<seed>/faults.json      seed, fault options, planned faults, replay command
//	mangosim-out/<name>/fail/<seed>/report.txt       the violations
//
// What must stay true of this package: SPEC.md in this directory.
package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
	"go.escoza.com/mangosim/internal/gitignore"
	"go.escoza.com/mangosim/shard"
)

// TB is the part of testing.TB that Run uses (so *testing.T and *testing.B
// satisfy it, and a test can pass a recorder to check the failure output).
type TB interface {
	Helper()
	Name() string
	Logf(format string, args ...any)
	Errorf(format string, args ...any)
}

// Scenario is a system under test and the faults to throw at it.
type Scenario struct {
	// Name is the output directory name under mangosim-out and the Target in
	// trace headers. Default: the test's name with "/" turned into "-" (so
	// two tests that use the same guest do not share a directory), or, for
	// Sweep, the last element of Guest. Two scenarios in one test need names.
	Name string
	// Guest is the main package of one node, as `go build` takes it (a path
	// relative to the test's directory, or an import path). It is built with
	// GOOS=wasip1 GOARCH=wasm; every node runs the same binary and is told
	// its id through Args. It reaches the simulated network through
	// simnet (Listen and Dial on "nX:port" addresses).
	Guest string
	// Nodes is the number of instances (default 1).
	Nodes int
	// Servers is the number of server nodes: the seeded random faults that
	// pick a node (the Faults mix, Partitions, Kills) draw their targets
	// from nodes 0..Servers-1 only, so a client node above them is never
	// faulted at random. 0 means all Nodes (what runs without it do).
	// Faults reads it before Tune. Not gated by it: the rate-based disk and
	// net faults and explicit Net.Partitions/plan entries, which still hit
	// every node.
	Servers int
	// Args is the argv (without argv[0]) of node id.
	Args func(id int) []string
	// Stop is the virtual run length (default 10s).
	Stop time.Duration
	// Faults turns on a default fault mix, a starting point for when you do
	// not know yet which faults your bug needs: every run gets two random
	// partitions that drop what crosses them (Net.PartitionDrops) and, when
	// at least two nodes are fault targets, two kill-then-restarts of
	// servers other than node 0 (nodes 1..Servers-1; with Servers unset
	// every node but 0, a client included). The kill default follows
	// Servers and is final before Tune runs: with fewer than two fault
	// targets there is no server besides node 0 to kill, so Faults plans
	// no random kills; the partitions still fire. A kill count that was
	// set — Kills, or Tune's c.RandKills, any value, 0 included — is kept
	// verbatim (a negative one is refused: sim refuses Kills < 0, host a
	// negative RandKills), and host refuses the run when a positive one
	// leaves fewer than two targets, instead of silently dropping the
	// count. They
	// start anywhere in the first three quarters of Stop (not in the first
	// 1.5 s, as Partitions and Kills do), so a client that starts late is
	// still faulted; the price is that a short workload inside a long Stop
	// meets few of them, which the coverage line shows (set Stop near the
	// workload, or place faults in Tune). Partitions and Kills, when set,
	// replace the counts; Tune runs after them and can change anything (a
	// count it writes, 0 included, wins; the mix's defaults apply only to
	// counts nobody set; c.Net.PartitionDrops = false to hold instead).
	// Dropping partitions
	// suit lost-message bugs; timeout/retry/duplicate bugs are better found
	// with held Partitions, so sweep those as well.
	//
	// Without Faults, Partitions only HOLD segments and deliver them after
	// the heal, which hides every "acknowledged before replicated" bug: a
	// fire-and-forget request is merely late. A sweep with such weak faults
	// comes out clean, and the summary says how many seeds lost a message or
	// crashed a node (Report.FaultSeeds) and warns when it was few.
	Faults bool
	// Partitions and Kills are seeded random network partitions and
	// kill-then-restart events per run. Both target only nodes
	// 0..Servers-1 (host.Config.Servers, default all nodes); kills never
	// hit node 0. A partition holds segments until it heals unless Faults
	// or Net.PartitionDrops is set.
	Partitions, Kills int
	// Tune, if set, edits the host config of every run (before the seed is
	// applied): any other fault or network knob, e.g. c.Net.RandWindow, c.Disk.
	// The field and its type are stable; the fields and methods of host.Config
	// it reaches are experimental (docs/compatibility.md).
	Tune func(c *host.Config)
	// Timeout is the wall-clock limit per seed (default 60s). A seed that
	// runs longer is stopped, even inside a guest that spins without ever
	// yielding (host.Config.Ctx), and reported as errored with "timeout"; it
	// is never a pass or a violation, and it never changes the trace of a
	// seed that finishes in time. The stop costs guest speed, in sim.Run and
	// sim.Sweep only: every wasm loop checks for it, 1.5-1.9x (kv 1.52x,
	// raft 1.87x). A negative Timeout turns it off: full speed, but a
	// spinning guest then hangs the whole test process (Go's GC cannot stop
	// the world while a goroutine runs wazero machine code; the checks are
	// what give it an interruption point).
	Timeout time.Duration
	// Kit tunes the invariant kit (checker.KitConfig), which runs on every
	// seed: the guest's mangosim.Event lines are checked for duplicate effects,
	// overlapping leases, stale fencing tokens, non-convergence and KV
	// non-linearizability. nil is the zero config; most scenarios only set
	// Kit.Converge.After to the time the faults are over. A run without
	// events is unaffected.
	Kit *checker.KitConfig
	// Check are the invariants, run on every seed's result. Violations of the
	// built-in checks (guest crash, "VIOLATION" lines) are always reported.
	Check []Check
	// AllowUDP runs a guest whose own module calls UDP APIs (net.ListenUDP,
	// DialUDP, ListenPacket, ...). Those standard calls do not reach the
	// simulator: Go's wasip1 net is an in-process fake and packets go nowhere,
	// so every seed would see total loss. (UDP between simulated nodes exists
	// since X3, through simnet.ListenPacket, which a guest calls itself.) Sweep refuses such a guest unless
	// this is set (or MANGOSIM_ALLOW_UDP is non-empty; `mangosim test -allow-udp`).
	// UDP in dependencies only (hashicorp/raft's statsd sink, say) is a
	// warning, not a refusal. Traces of UDP guests say so in their header.
	//
	// Experimental: UDP (this field, simnet's ListenPacket and PacketConn)
	// may change or be removed in any 0.x release.
	AllowUDP bool
}

// Check inspects one run and returns one message per violation (none = ok).
// It must be deterministic and safe to call from several goroutines.
type Check func(r *Result) []string

// Result is one run: the host's result plus the seed.
type Result struct {
	Seed uint64 // the seed this run ran with
	*host.Result
}

// Line is one line a guest node printed.
type Line struct {
	At   time.Duration // virtual time
	Node int           // node id, from the trace line's "n<k>"
	Inc  int           // incarnation: 0, then 1 after the first restart, ...
	Text string        // the whole line the guest printed, without the "<time> <node> | " prefix and including the prefix you passed to Lines ("APPLIED k1" for Lines("APPLIED "))
}

var lineRE = regexp.MustCompile(`^(\d+)\.(\d{9}) n(\d+)\.(\d+)\s+\| (.*)$`)

// Lines returns what guest nodes printed, in trace order, whose text starts
// with prefix. Line.Text is the whole line, prefix included: for a guest that
// printed "APPLIED k1", Lines("APPLIED ")[0].Text is "APPLIED k1", so the key
// is strings.TrimPrefix(l.Text, "APPLIED ").
func (r *Result) Lines(prefix string) []Line {
	var out []Line
	for _, l := range strings.Split(string(r.Trace), "\n") {
		m := lineRE.FindStringSubmatch(l)
		if m == nil || !strings.HasPrefix(m[5], prefix) {
			continue
		}
		sec, _ := strconv.ParseInt(m[1], 10, 64)
		ns, _ := strconv.ParseInt(m[2], 10, 64)
		node, _ := strconv.Atoi(m[3])
		inc, _ := strconv.Atoi(m[4])
		out = append(out, Line{At: time.Duration(sec)*time.Second + time.Duration(ns), Node: node, Inc: inc, Text: m[5]})
	}
	return out
}

// Converge fails when the nodes' last "FINAL" lines differ or a node never
// printed one (the kv example's replica-convergence check).
func Converge(r *Result) []string {
	if !r.Diverged {
		return nil
	}
	var ids []int
	for id := range r.Final {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, " n%d=%q", id, r.Final[id])
	}
	return []string{"nodes did not converge:" + b.String()}
}

// AtMostOnce returns a check that no guest line "<prefix><key>" occurs twice
// across the whole run (a side effect, keyed by an idempotency key, applied
// more than once).
func AtMostOnce(prefix string) Check {
	return func(r *Result) []string {
		seen := map[string][]Line{}
		var order []string
		for _, l := range r.Lines(prefix) {
			k := strings.TrimSpace(strings.TrimPrefix(l.Text, prefix))
			if _, ok := seen[k]; !ok {
				order = append(order, k)
			}
			seen[k] = append(seen[k], l)
		}
		var v []string
		for _, k := range order {
			if ls := seen[k]; len(ls) > 1 {
				var at []string
				for _, l := range ls {
					at = append(at, fmt.Sprintf("n%d@%v", l.Node, l.At))
				}
				v = append(v, fmt.Sprintf("%q applied %d times (%s)", strings.TrimSpace(prefix)+" "+k, len(ls), strings.Join(at, ", ")))
			}
		}
		return v
	}
}

var exitRE = regexp.MustCompile(`^\d+\.\d{9} (n\d+\.\d+)\s+exit (\d+)$`)

// builtin checks: a node that exited with anything but 0 or 137 (killed by
// the host) crashed; a guest "VIOLATION" line is a failed assertion. An
// incarnation the -mem cap refused memory (host.Result.MemCapHit) died of a
// host bound, not of the system under test: its exit is no crash, and runOne
// makes the seed inconclusive with its "memory cap:" reason instead. Every
// other incarnation's crash still counts.
func builtin(r *Result) []string {
	var v []string
	for _, l := range strings.Split(string(r.Trace), "\n") {
		if m := exitRE.FindStringSubmatch(l); m != nil && m[2] != "0" && m[2] != "137" && !slices.Contains(r.MemCapHit, m[1]) {
			v = append(v, fmt.Sprintf("%s crashed (exit %s)", m[1], m[2]))
		}
	}
	for _, l := range r.Lines("VIOLATION ") {
		v = append(v, fmt.Sprintf("n%d@%v: %s", l.Node, l.At, l.Text))
	}
	return v
}

// ---- options ----

// Options says which seeds to run and where to write.
type Options struct {
	A, B uint64 // inclusive seed range
	Jobs int    // parallel runs
	Out  string // output directory (the scenario gets Out/<name>)
}

// EnvOptions reads MANGOSIM_SEEDS, MANGOSIM_J and MANGOSIM_OUT, with the defaults
// documented on the package.
func EnvOptions() (Options, error) {
	o := Options{A: 1, B: 20, Jobs: min(4, runtime.NumCPU())}
	if s := os.Getenv("MANGOSIM_SEEDS"); s != "" {
		r, err := shard.ParseSeedRange(s)
		if err != nil || r.Last < r.First {
			return o, fmt.Errorf("bad MANGOSIM_SEEDS %q (want a:b)", s)
		}
		o.A, o.B = r.First, r.Last
	}
	if s := os.Getenv("MANGOSIM_J"); s != "" {
		j, err := strconv.Atoi(s)
		if err != nil || j < 1 {
			return o, fmt.Errorf("bad MANGOSIM_J %q", s)
		}
		o.Jobs = j
	}
	o.Out = os.Getenv("MANGOSIM_OUT")
	if o.Out == "" {
		o.Out = defaultOut(moduleRoot())
	}
	return o, nil
}

// defaultOut is the output directory of a sweep that names none
// (MANGOSIM_OUT unset): mangosim-out in the root of the module the test runs
// in. It is the one output directory a sweep may give a .gitignore
// (sweepGitignore).
func defaultOut(modRoot string) string {
	return filepath.Join(modRoot, "mangosim-out")
}

// sweepGitignore gives a sweep's output directory a .gitignore of the single
// line "*" when it has none, and only while that directory is the one the
// sweep names by itself (defaultOut). An output directory the user named
// (MANGOSIM_OUT, mangosim test -out, Options.Out) is the user's, and is left
// alone: `mangosim test -out .` from a module root must not hide the module
// from git.
func sweepGitignore(out, modRoot string) error {
	if !sameDir(out, defaultOut(modRoot)) {
		return nil
	}
	return gitignore.Write(out)
}

// sameDir reports whether a and b name one directory, as absolute, cleaned
// paths. A link is not resolved, so a path to the same directory through a
// link is not the same, and neither is a path that cannot be made absolute.
func sameDir(a, b string) bool {
	aa, err := filepath.Abs(a)
	if err != nil {
		return false
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		return false
	}
	return aa == bb
}

// moduleRoot is the directory of the go.mod that contains the working
// directory ("." if there is none).
func moduleRoot() string {
	out, err := exec.Command(goTool(), "env", "GOMOD").Output()
	if err != nil {
		return "."
	}
	mod := strings.TrimSpace(string(out))
	if mod == "" || mod == os.DevNull {
		return "."
	}
	return filepath.Dir(mod)
}

func goTool() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	//lint:ignore SA1019 this fallback runs only when go is not on PATH, so there is no `go env GOROOT` to ask
	return filepath.Join(runtime.GOROOT(), "bin", "go")
}

// ---- the compile cache ----

var (
	compilersMu sync.Mutex                    // guards compilers
	compilers   = map[string]*host.Compiler{} // by CacheDir() result ("" = in memory); entries are never removed
)

// compiler is the host Compiler for MANGOSIM_CACHE (see the package comment),
// one per cache dir for the life of the process. It is passed in
// host.Config.Compiler, so sim never changes the host's process-wide
// default. A cache that cannot be opened is not an error: the guest is then
// compiled in memory, as without one, and t (if not nil) is told the first
// time.
func compiler(t TB) *host.Compiler {
	dir, err := CacheDir()
	compilersMu.Lock()
	defer compilersMu.Unlock()
	if c := compilers[dir]; c != nil {
		return c
	}
	var c *host.Compiler
	if err == nil {
		c, err = host.NewCompiler(dir)
	}
	if err != nil {
		if t != nil {
			t.Logf("mangosim: no compile cache (%v); set MANGOSIM_CACHE=off to silence", err)
		}
		c, _ = host.NewCompiler("") // in memory: never fails
	}
	compilers[dir] = c
	return c
}

// CacheDir is the compile cache directory from MANGOSIM_CACHE: "" (no cache)
// for "off", the default <user cache dir>/mangosim/wazero when unset. It is
// the one rule for the cache dir: sim.Run's compiler and mangosim exec (which
// has its own getenv, CacheDirFrom) both resolve it here.
func CacheDir() (string, error) { return CacheDirFrom(os.Getenv) }

// CacheDirFrom is CacheDir with getenv in place of the process environment
// (R8), so a caller that was handed its own getenv applies the same rule.
//
// Experimental: a seam for mangosim exec; its shape may change in any 0.x
// release.
func CacheDirFrom(getenv func(string) string) (string, error) {
	switch dir := getenv("MANGOSIM_CACHE"); dir {
	case "off":
		return "", nil
	case "":
		d, err := userCacheDir(getenv)
		if err != nil {
			return "", err
		}
		return filepath.Join(d, "mangosim", "wazero"), nil
	default:
		return filepath.Abs(dir)
	}
}

// userCacheDir is os.UserCacheDir's rule for Linux and darwin read through
// getenv, not the process environment (R8): an exec handed a getenv with no
// HOME must not write into the process's user cache. darwin: $HOME/Library/Caches;
// elsewhere $XDG_CACHE_HOME (absolute), else $HOME/.cache.
func userCacheDir(getenv func(string) string) (string, error) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		if h := getenv("HOME"); h != "" {
			return h + "/Library/Caches", nil
		}
		return "", errors.New("$HOME is not defined")
	}
	if x := getenv("XDG_CACHE_HOME"); x != "" {
		if !filepath.IsAbs(x) {
			return "", errors.New("path in $XDG_CACHE_HOME is relative")
		}
		return x, nil
	}
	if h := getenv("HOME"); h != "" {
		return h + "/.cache", nil
	}
	return "", errors.New("neither $XDG_CACHE_HOME nor $HOME are defined")
}

// ---- building the guest ----

// builds stays process-wide, unlike the compile cache: it is a memo of a
// deterministic build keyed by everything that changes its output, and
// nothing sets or replaces it, so it cannot leak a setting between callers.
var (
	buildMu sync.Mutex            // guards builds; held across the go build
	builds  = map[string][]byte{} // guest wasm by working dir, package and MANGOSIM_FASTPATH
)

// Build compiles the guest package for wasip1 and returns the wasm. The
// result is cached for the life of the process. -trimpath and -buildvcs=false
// make the same source give the same wasm (and so the same guest sha) on any
// machine. With MANGOSIM_FASTPATH=1 the build carries the host fast paths
// (fastpath): the same traces, a different guest sha.
func Build(guest string) ([]byte, error) {
	wd, _ := os.Getwd()
	fast := os.Getenv("MANGOSIM_FASTPATH") == "1"
	key := fmt.Sprint(wd, "\x00", guest, "\x00", fast)
	buildMu.Lock()
	defer buildMu.Unlock()
	if b, ok := builds[key]; ok {
		return b, nil
	}
	dir, err := os.MkdirTemp("", "mangosim-guest-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "guest.wasm")
	gocmd, args, env := goTool(), []string{"build", "-trimpath", "-buildvcs=false", "-o", out}, []string{"GOOS=wasip1", "GOARCH=wasm"}
	if fast {
		fb, err := fastpath.Write(fastpath.Options{Go: gocmd}, filepath.Join(dir, "fastpath"))
		if err != nil {
			return nil, fmt.Errorf("MANGOSIM_FASTPATH: %v", err)
		}
		gocmd, args, env = fb.Go, append(args, fb.Flags()...), append(env, fb.Env...)
	}
	cmd := exec.Command(gocmd, append(args, guest)...)
	cmd.Env = append(os.Environ(), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, buildError(guest, err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		return nil, err
	}
	builds[key] = wasm
	return wasm, nil
}

// buildError explains a failed guest build the way `mangosim build` does: every
// failing package with its class and a fix. The raw compiler output is kept
// when MANGOSIM_BUILD_VERBOSE is set (mangosim test -v sets it), when diagnosis finds
// nothing to blame, or when the diagnosis itself fails.
func buildError(guest string, err error, raw []byte) error {
	head := fmt.Sprintf("building guest %q for wasip1: %v\n", guest, err)
	rep, derr := diag.Diagnose(diag.Options{Go: goTool()}, []string{guest})
	if derr != nil || rep.Ok() {
		return fmt.Errorf("%s%s", head, raw)
	}
	out := rep.Format(false)
	if os.Getenv("MANGOSIM_BUILD_VERBOSE") != "" {
		out += "\n--- raw go build output ---\n" + string(raw)
	} else {
		out += "\n(raw compiler output: set MANGOSIM_BUILD_VERBOSE=1, or run `mangosim build -v " + guest + "`)\n"
	}
	return fmt.Errorf("%s%s", head, out)
}

// scanGuest reads the built guest for code that compiles for wasip1 and does
// not work there. It returns the warnings as text (also for a build that
// succeeded), who uses UDP ("guest", "deps" or ""), and an error when the
// guest's own module calls UDP APIs and nothing allows that.
func (s Scenario) scanGuest() (warnings, udp string, err error) {
	fs, serr := diag.Scan(diag.Options{Go: goTool()}, []string{s.Guest})
	if serr != nil || len(fs) == 0 {
		return "", "", nil // the build worked; a scan problem must not stop the sweep
	}
	var own []string
	for _, f := range fs {
		if f.Class != diag.UDP {
			continue
		}
		if f.Own {
			udp = "guest"
			own = append(own, fmt.Sprintf("%s (%s)", f.Pos, strings.Join(f.Msgs, ", ")))
		} else if udp == "" {
			udp = "deps"
		}
	}
	if len(own) > 0 && !s.AllowUDP && os.Getenv("MANGOSIM_ALLOW_UDP") == "" {
		return "", "", fmt.Errorf("sim: guest %q calls UDP APIs in its own module: %s\n"+
			"net.ListenUDP and friends do not reach the simulator (Go's wasip1 net is an in-process fake), so every seed would see total loss.\n"+
			"Use simnet.ListenPacket (UDP between simulated nodes) or TCP through simnet, or set Scenario.AllowUDP (mangosim test -allow-udp) to run anyway; see %s#udp", s.Guest, strings.Join(own, "; "), diag.DocsURL)
	}
	return (&diag.Report{Warnings: fs}).Format(false), udp, nil
}

// ---- running ----

var nameFix = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// withName fills in the default name from the test's name.
func (s Scenario) withName(t TB) Scenario {
	if s.Name == "" {
		s.Name = strings.Trim(nameFix.ReplaceAllString(t.Name(), "-"), "-.")
	}
	return s
}

func (s Scenario) name() string {
	if s.Name != "" {
		return s.Name
	}
	return filepath.Base(filepath.Clean(s.Guest))
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s Scenario) validate() error {
	if s.Guest == "" {
		return errors.New("sim: Scenario.Guest is empty")
	}
	if !nameRE.MatchString(s.name()) {
		return fmt.Errorf("sim: scenario name %q must match %s", s.name(), nameRE)
	}
	// A negative kill count is refused here — and any negative RandKills,
	// e.g. one a Tune writes, by host's checkFaults — instead of being
	// read as "no kills": no value is silently reinterpreted.
	if s.Kills < 0 {
		return fmt.Errorf("sim: Scenario.Kills=%d: negative kill count; set Kills to 0 or more", s.Kills)
	}
	return nil
}

// precompile compiles the guest for the scenario's runs (a pooled runtime
// with the same options, including the termination checks).
func (s Scenario) precompile(m *host.Module) error {
	c := s.config(0)
	if s.timeout() > 0 {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.Ctx = ctx
	}
	return host.PrecompileModule(m, c)
}

func (s Scenario) config(seed uint64) host.Config {
	c := host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff, Seed: seed, Nodes: max(s.Nodes, 1), StopAt: s.Stop, Net: host.DefaultNet(), Args: s.Args}, Harness: host.Harness{Fast: true}}
	c.Compiler = compiler(nil)
	if c.StopAt == 0 {
		c.StopAt = 10 * time.Second
	}
	c.Net.RandPartitions = s.Partitions
	c.RandKills = s.Kills
	c.Servers = s.Servers
	if s.Faults {
		if c.Net.RandPartitions == 0 {
			c.Net.RandPartitions = 2
		}
		// The kill default is final before Tune sees the config: it follows
		// Servers (0 = all nodes), so a Tune that reads c.RandKills (adds to
		// it, caps it, branches on it) works on the real default, exactly as
		// before Servers existed, and any count it writes, 0 included, wins
		// verbatim. With fewer than two fault targets there is no server
		// besides node 0 to kill, so the default is no random kills; the
		// partitions still fire.
		srv := c.Servers
		if srv == 0 {
			srv = c.Nodes
		}
		if c.RandKills == 0 && srv >= 2 {
			c.RandKills = 2
		}
		c.Net.PartitionDrops = true
		// Spread the faults over the first three quarters of the run, not
		// the first 1.5 s: a service whose clients start late (waiting for
		// readiness) is still faulted while it works.
		spread := c.StopAt * 3 / 4
		c.Net.RandWindow, c.RandKillWindow = spread, spread
	}
	if s.Tune != nil {
		s.Tune(&c)
	}
	return c
}

func (s Scenario) timeout() time.Duration {
	if s.Timeout == 0 {
		return 60 * time.Second
	}
	return s.Timeout
}

// runOne runs and checks one seed, within the scenario's Timeout.
func (s Scenario) runOne(m *host.Module, seed uint64) (r *Result, viol []checker.Violation, inconclusive []string, err error) {
	return s.runCfg(m, s.config(seed))
}

// runPlan runs and checks the plan p of this scenario: its seed's config with
// p as the fault plan (host.Config.Plan), within the scenario's Timeout. It is
// the one setter of Config.Plan for a Scenario run (RaftOptions.Plan sets it
// for raft runs, table.go); a lifted plan
// (host.LiftPlan) makes the host skip the seed's legacy draw, so the counts
// on the config apply no fault twice.
func (s Scenario) runPlan(m *host.Module, p *host.Plan) (r *Result, viol []checker.Violation, inconclusive []string, err error) {
	c := s.config(p.Seed)
	c.Plan = p
	return s.runCfg(m, c)
}

// runCfg runs and checks one config c, within the scenario's Timeout.
func (s Scenario) runCfg(m *host.Module, c host.Config) (r *Result, viol []checker.Violation, inconclusive []string, err error) {
	seed := c.Seed
	if limit := s.timeout(); limit > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		c.Ctx = ctx
	}
	hr, err := host.RunModule(m, c)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, nil, nil, fmt.Errorf("timeout: seed %d did not finish within %v of wall time and was stopped (a guest spinning without yielding?): %v", seed, s.timeout(), err)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	r = &Result{Seed: seed, Result: hr}
	viol, inconclusive = s.verdict(r)
	inconclusive = append(inconclusive, shard.MemCapReasons(hr.MemCapHit)...) // a host bound killed a guest: never clean (builtin skips its exit)
	return r, viol, inconclusive, nil
}

// verdict is every violation of one run: the built-in checks, the invariant
// kit over the guest's events, then the scenario's own checks. The second
// result lists what the kit could not decide (a malformed event, a kv history
// that porcupine ran out of time on). A seed with no violation and a reason
// here is inconclusive: it is reported, counted and failed separately and is
// never clean.
func (s Scenario) verdict(r *Result) (violations []checker.Violation, inconclusive []string) {
	var v []checker.Violation
	for _, t := range builtin(r) {
		v = append(v, checker.NewViolation(t))
	}
	var kc checker.KitConfig
	if s.Kit != nil {
		kc = *s.Kit
	}
	k := checker.CheckKit(r.Trace, kc)
	v = append(v, k.Violations...)
	for _, c := range s.Check {
		for _, t := range c(r) {
			v = append(v, checker.NewViolation(t))
		}
	}
	return v, k.Warnings
}

// violationsOf converts violation lines read back from a run's artifacts
// (faults.json) into Violations, re-deriving each class; nil stays nil.
func violationsOf(lines []string) []checker.Violation {
	var vs []checker.Violation
	for _, l := range lines {
		vs = append(vs, checker.NewViolation(l))
	}
	return vs
}

// Failure is one seed that violated a check.
type Failure struct {
	Seed uint64 // the seed that violated a check
	// Violations are the seed's violation lines, read back from its
	// faults.json; empty = none recorded.
	Violations []checker.Violation
	Trace      string // path of the trace file
	Replay     string // ready-to-run replay command
}

// SeedError is a seed that errored: the run itself failed (or timed out), so
// it says nothing about the invariants.
type SeedError struct {
	Seed uint64 // the seed that could not be run or checked
	Err  string // the run's error message for it, read back from summary.jsonl
}

// Report is the outcome of a sweep. Sweep returns it together with a non-nil
// error when some seeds errored.
type Report struct {
	Scenario string    // scenario name (Scenario.Name, or the guest path's base name)
	Runs     int       // seeds run, with a record (shard.Meta.Runs)
	Failures []Failure // one entry per seed whose checks returned violations
	// Inconclusive are seeds with no violation where a check could not decide
	// (Failure.Violations holds the reasons). They are not clean: Run fails
	// the test for them.
	Inconclusive []Failure
	Errors       []SeedError // seeds that could not be run or checked (no verdict)
	Dir          string      // mangosim-out/<name>
	// FaultSeeds is, per fault kind (shard.FaultPartition and the other
	// Fault* constants), the number of seeds that exercised it, out of
	// FaultRuns seeds with a verdict, counting only faults that hit during the
	// workload (shard.Analyze). FaultLine is the same as one line;
	// FaultWarning is non-empty when the sweep was clean but under half of
	// its seeds lost any message or crashed any node (a vacuous sweep).
	FaultSeeds map[string]int
	FaultRuns  int // seeds with a verdict whose faults were tallied (shard.Meta.FaultRuns); 0 = no fault data
	// FaultLine is the one-line fault-coverage summary
	// (shard.Meta.FaultCoverage); "" when FaultRuns is 0.
	//
	// Experimental: its text may change in any 0.x release.
	FaultLine string
	// FaultWarning is "" or the vacuous-sweep warning: clean but under half
	// the seeds lost a message or crashed a node.
	//
	// Experimental: its text may change in any 0.x release.
	FaultWarning string
	// Warnings are the run-time-only problems found by reading the guest
	// (UDP, os/exec); also in Dir/build-warnings.txt.
	//
	// Experimental: its text may change in any 0.x release.
	Warnings string
	// Wall is the wall time of the seed runs (shard.Run) only; the guest build and precompile before them are not counted.
	Wall time.Duration
}

// Sweep builds the guest and runs seeds A..B through the shard runner,
// writing Out/<name>. A violation is a result (Report.Failures), not an
// error. test, if not empty, is the go test command prefix for replay lines
// (Run fills it in; library users can leave it empty).
func Sweep(s Scenario, o Options) (*Report, error) {
	return sweep(s, o, "", moduleRoot())
}

// sweep runs the seeds, writing Out/<name>. modRoot is the root of the module
// the test runs in, which decides where a .gitignore may go (sweepGitignore).
func sweep(s Scenario, o Options, testCmd, modRoot string) (*Report, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	compiler(nil)
	wasm, err := Build(s.Guest)
	if err != nil {
		return nil, err
	}
	warns, udp, err := s.scanGuest()
	if err != nil {
		return nil, err
	}
	// Loaded once: the module is hashed here and by no seed (host.ModuleHashes).
	mod := host.Load(wasm)
	// Compile once before the workers start, so they do not all compile.
	// Nothing runs: a guest that spins at start must not hang this.
	if err := s.precompile(mod); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Join(o.Out, s.name()))
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(dir); err != nil { // results of an earlier sweep of this scenario
		return nil, err
	}
	// The module's own mangosim-out gets a .gitignore when it has none, so git status
	// does not list the sweep; an Out the user named gets none (sweepGitignore). It
	// sits above dir on purpose: the backend lists every file under dir as a stored key.
	if err := sweepGitignore(filepath.Dir(dir), modRoot); err != nil {
		return nil, err
	}
	hdr := host.NewModuleHeader(mod, 0, nil, disk.Strict) // build identity only
	t := &runTarget{s: s, mod: mod, testCmd: testCmd, dir: dir, udp: udp}
	spec := shard.Spec{Target: t, Jobs: max(o.Jobs, 1), A: o.A, B: o.B,
		Identity: shard.Identity{Image: "local", GuestSHA256: hdr.GuestSHA256, Host: hdr.Host, Go: hdr.Go}}
	t0 := time.Now()
	meta, err := shard.Run(context.Background(), spec, flat{inner: shard.DirBackend{Root: dir}})
	if err != nil {
		return nil, err
	}
	rep := &Report{Scenario: s.name(), Runs: meta.Runs, Dir: dir, Wall: time.Since(t0), Warnings: warns,
		FaultSeeds: meta.FaultSeeds, FaultRuns: meta.FaultRuns}
	rep.FaultLine, rep.FaultWarning = meta.FaultCoverage()
	if warns != "" {
		os.WriteFile(filepath.Join(dir, "build-warnings.txt"), []byte(warns), 0o644)
	}
	var sumErr error
	if len(meta.Errors) > 0 {
		msgs := map[uint64]string{}
		if b, err := os.ReadFile(filepath.Join(dir, "summary.jsonl")); err == nil {
			recs, _ := shard.ReadSummary(b)
			for _, r := range recs {
				if r.Error != "" {
					msgs[r.Seed] = r.Error
				}
			}
		}
		for _, seed := range meta.Errors {
			rep.Errors = append(rep.Errors, SeedError{seed, msgs[seed]})
		}
		sumErr = fmt.Errorf("sim: %d of %d seeds errored (first: seed %d: %s); see %s", len(rep.Errors), rep.Runs, rep.Errors[0].Seed, rep.Errors[0].Err, filepath.Join(dir, "summary.jsonl"))
	}
	for _, seed := range meta.Bad {
		f := Failure{Seed: seed, Trace: filepath.Join(dir, "fail", fmt.Sprint(seed), "trace.txt")}
		if b, err := os.ReadFile(filepath.Join(dir, "fail", fmt.Sprint(seed), "faults.json")); err == nil {
			var fj faultsJSON
			json.Unmarshal(b, &fj)
			f.Violations, f.Replay = violationsOf(fj.Violations), fj.Replay
		}
		rep.Failures = append(rep.Failures, f)
	}
	for _, seed := range meta.Inconclusive {
		f := Failure{Seed: seed, Trace: filepath.Join(dir, "fail", fmt.Sprint(seed), "trace.txt")}
		if b, err := os.ReadFile(filepath.Join(dir, "fail", fmt.Sprint(seed), "faults.json")); err == nil {
			var fj faultsJSON
			json.Unmarshal(b, &fj)
			f.Violations, f.Replay = violationsOf(fj.Inconclusive), fj.Replay
		}
		rep.Inconclusive = append(rep.Inconclusive, f)
	}
	return rep, sumErr
}

// Run sweeps the scenario over the seed range from the environment (see the
// package comment) and reports a failing sweep with t.Errorf: the violations
// of the first few seeds, and for each a replay command.
//
// With MANGOSIM_REPLAY=<trace file> it instead replays that one trace, which
// must have been written by this scenario: the run must reproduce the trace
// byte for byte (D1's header check refuses a different guest, host or Go) and
// fails the test again if the checks still fire. Nothing is written. The four
// outcomes are the ReplayStatus values; go test can only tell 0 (identical,
// no violations) from 1 (all others), so the messages name the outcome, and
// `mangosim replay <trace>` runs this replay and exits with the status itself.
//
// With MANGOSIM_PLAN=<plan file> (experimental for sim.Run) it runs that one
// fault plan of this scenario, a plan mangosim shrink wrote, and fails the
// test if a check fires; with MANGOSIM_SHRINK=<request file> (set by mangosim
// shrink -sim) it shrinks the faults of a recorded trace of this scenario to
// a plan. Nothing is written under the output directory in either mode. A
// plan or trace of another scenario is skipped, and at most one of the three
// variables may be set.
//
// MANGOSIM_KEEP_DISK=<dir> (experimental; `mangosim replay -keep-disk` sets it
// for a sim: trace) applies to MANGOSIM_REPLAY only: the replay writes the
// files that survive each power loss, and the files at the end of the run, to
// dir, and MANIFEST.json last, only when the replay reproduced the trace and
// the tree is whole. With a sweep, MANGOSIM_PLAN or MANGOSIM_SHRINK it is an
// error, and nothing is written. A trace of another scenario is skipped
// before dir is made.
func Run(t TB, s Scenario) {
	t.Helper()
	o, err := EnvOptions()
	if err != nil {
		t.Errorf("mangosim: %v", err)
		return
	}
	s = s.withName(t)
	if err := s.validate(); err != nil {
		t.Errorf("mangosim: %v", err)
		return
	}
	compiler(t)
	req, err := diskkeep.Parse(os.Getenv(keepEnv), os.Getenv(keepEnvBound), keepEnv)
	if err != nil {
		t.Errorf("mangosim: %v", err)
		return
	}
	var keep *keepRequest
	if req != nil {
		keep = &keepRequest{open: func(run diskkeep.RunInfo) (keepSink, error) {
			sk, err := req.Open(run)
			if err != nil {
				return nil, err // a nil *diskkeep.Sink in keepSink would not be nil
			}
			return sk, nil
		}, dir: req.Dir()}
	}
	if re, f, err := rerunOf(os.Getenv); err != nil {
		t.Errorf("mangosim: %v", err)
		return
	} else if re != nil {
		switch {
		case keep == nil:
			re.run(t, s, f)
		case re.kept == nil:
			t.Errorf("mangosim: %s goes with MANGOSIM_REPLAY only: %s does not capture a disk", keepEnv, re.env)
		default:
			re.kept(t, s, f, keep)
		}
		return
	}
	if keep != nil {
		t.Errorf("mangosim: %s needs MANGOSIM_REPLAY: without a replay, Run sweeps a seed range and captures no disk", keepEnv)
		return
	}
	rep, err := sweep(s, o, testCommand(t), moduleRoot())
	if rep == nil {
		t.Errorf("mangosim: scenario %q: %v", s.name(), err)
		return
	}
	t.Logf("mangosim: scenario %q: %d seeds %d:%d, %d violating, %d inconclusive, %d errored, %v (-j %d), results in %s",
		rep.Scenario, rep.Runs, o.A, o.B, len(rep.Failures), len(rep.Inconclusive), len(rep.Errors), rep.Wall.Round(time.Millisecond), o.Jobs, rel(rep.Dir))
	if rep.Warnings != "" {
		t.Logf("%s", strings.TrimRight(rep.Warnings, "\n"))
	}
	if rep.FaultLine != "" {
		t.Logf("mangosim: scenario %q: %s", rep.Scenario, rep.FaultLine)
	}
	if rep.FaultWarning != "" {
		t.Logf("mangosim: scenario %q: %s", rep.Scenario, rep.FaultWarning)
	}
	if len(rep.Failures) == 0 && len(rep.Inconclusive) == 0 && err == nil {
		return
	}
	var b strings.Builder
	if len(rep.Inconclusive) > 0 {
		// Not clean and not a violation: a check could not decide.
		fmt.Fprintf(&b, "scenario %q: %d of %d seeds INCONCLUSIVE (a check could not decide; this is not a pass)\n", rep.Scenario, len(rep.Inconclusive), rep.Runs)
		for i, f := range rep.Inconclusive {
			if i == 3 {
				fmt.Fprintf(&b, "  ... and %d more; see %s\n", len(rep.Inconclusive)-3, rel(filepath.Join(rep.Dir, "fail")))
				break
			}
			fmt.Fprintf(&b, "  seed %d:\n", f.Seed)
			for j, v := range f.Violations {
				if j == 3 {
					fmt.Fprintf(&b, "      ... %d more in %s\n", len(f.Violations)-3, rel(filepath.Join(filepath.Dir(f.Trace), "report.txt")))
					break
				}
				fmt.Fprintf(&b, "      %s\n", v)
			}
			fmt.Fprintf(&b, "    replay: %s\n    view:   mangosim view %s\n", f.Replay, f.Trace)
		}
	}
	if err != nil {
		fmt.Fprintf(&b, "scenario %q: %v\n", rep.Scenario, err)
		for i, e := range rep.Errors {
			if i == 5 {
				fmt.Fprintf(&b, "  ... and %d more errored seeds\n", len(rep.Errors)-5)
				break
			}
			fmt.Fprintf(&b, "  seed %d errored: %s\n", e.Seed, e.Err)
		}
	}
	if len(rep.Failures) == 0 {
		t.Errorf("%s", strings.TrimRight(b.String(), "\n"))
		return
	}
	seeds := make([]string, len(rep.Failures))
	for i, f := range rep.Failures {
		seeds[i] = fmt.Sprint(f.Seed)
	}
	fmt.Fprintf(&b, "scenario %q: %d of %d seeds violated a check (seeds %s)\n", rep.Scenario, len(rep.Failures), rep.Runs, strings.Join(seeds, ","))
	for i, f := range rep.Failures {
		if i == 3 {
			fmt.Fprintf(&b, "  ... and %d more; see %s\n", len(rep.Failures)-3, rel(filepath.Join(rep.Dir, "fail")))
			break
		}
		fmt.Fprintf(&b, "  seed %d:\n", f.Seed)
		for j, v := range f.Violations {
			if j == 3 {
				fmt.Fprintf(&b, "      ... %d more in %s\n", len(f.Violations)-3, rel(filepath.Join(filepath.Dir(f.Trace), "report.txt")))
				break
			}
			fmt.Fprintf(&b, "      %s\n", v)
		}
		fmt.Fprintf(&b, "    replay: %s\n    view:   mangosim view %s\n", f.Replay, f.Trace)
		fmt.Fprintf(&b, "    shrink: %s\n", shrinkLine(f.Trace))
	}
	t.Errorf("%s", strings.TrimRight(b.String(), "\n"))
}

// testCommand is the go test command that runs this test; the replay line is
// that command with MANGOSIM_REPLAY set. Subtests become a slash-separated -run
// pattern with each element anchored.
func testCommand(t TB) string {
	root := moduleRoot()
	wd, _ := os.Getwd()
	pkg := "."
	if r, err := filepath.Rel(root, wd); err == nil && r != "." {
		pkg = "./" + filepath.ToSlash(r)
	}
	parts := strings.Split(t.Name(), "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return fmt.Sprintf("go test %s -run %s -count=1", shq(pkg), shq(strings.Join(parts, "/")))
}

// rel shortens a path relative to the module root when that is shorter.
func rel(p string) string {
	if r, err := filepath.Rel(moduleRoot(), p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

// ReplayStatus is the outcome of a MANGOSIM_REPLAY replay. Its value is the
// exit code of `mangosim replay` (go test itself can only exit 0 or 1).
type ReplayStatus int

const (
	// ReplayClean: the run reproduced the trace byte for byte and no check
	// fires. The test passes.
	ReplayClean ReplayStatus = 0
	// ReplayViolates: the run reproduced the trace byte for byte and the
	// checks fire, as they did when it was recorded: the expected outcome of
	// replaying a failing seed. The test fails with the violations.
	ReplayViolates ReplayStatus = 1
	// ReplayInconclusive: identical, and a check could not decide (not a
	// pass). It shares exit code 1 with ReplayViolates.
	ReplayInconclusive ReplayStatus = 4
	// ReplayRefused: nothing was compared. D1's header check refused the
	// trace (a different guest, host or Go), or the replay could not run (no
	// such file, no header, a build error, the seed errored or timed out).
	ReplayRefused ReplayStatus = 2
	// ReplayDiffers: the build matches but the run's trace is not the one in
	// the file. The run is not deterministic.
	ReplayDiffers ReplayStatus = 3
)

// ExitCode is the mangosim replay exit code: 0, 1 (violating or inconclusive),
// 2 or 3.
func (st ReplayStatus) ExitCode() int {
	if st == ReplayInconclusive {
		return 1
	}
	return int(st)
}

func (st ReplayStatus) String() string {
	switch st {
	case ReplayClean:
		return "identical"
	case ReplayViolates:
		return "identical-violating"
	case ReplayInconclusive:
		return "identical-inconclusive"
	case ReplayRefused:
		return "refused"
	case ReplayDiffers:
		return "differs"
	}
	return fmt.Sprintf("ReplayStatus(%d)", int(st))
}

// replay replays file and reports the outcome through t; with
// MANGOSIM_REPLAY_STATUS=<path> it also writes "<code> <word>" there, which is
// how `mangosim replay` learns its exit code. A trace of another scenario is
// skipped (no status).
func replay(t TB, s Scenario, file string) {
	t.Helper()
	replayKept(t, s, file, nil)
}

// Names of the disk-capture settings Run reads (the same as cmd/mangosim's).
const (
	keepEnv      = "MANGOSIM_KEEP_DISK"
	keepEnvBound = "MANGOSIM_KEEP_DISK_MAX_MB"
)

// keepRequest is a parsed MANGOSIM_KEEP_DISK setting as a replay uses it,
// built by Run from a *diskkeep.Request; nil = no capture. sim holds the
// request through these two values, not through the concrete type (B1).
type keepRequest struct {
	open func(run diskkeep.RunInfo) (keepSink, error) // opens the capture tree of one run (diskkeep.Request.Open)
	dir  string                                       // the capture directory, for messages
}

// replayKept is replay with the disk capture of keep (nil = off).
func replayKept(t TB, s Scenario, file string, keep *keepRequest) {
	t.Helper()
	st, ok := replayStatus(t, s, file, keep)
	if !ok {
		return
	}
	if p := os.Getenv("MANGOSIM_REPLAY_STATUS"); p != "" {
		if err := os.WriteFile(p, []byte(fmt.Sprintf("%d %s\n", st.ExitCode(), st)), 0o644); err != nil {
			t.Errorf("mangosim: MANGOSIM_REPLAY_STATUS: %v", err)
		}
	}
}

// replayStatus replays file and returns the outcome; ok is false when the trace
// is of another scenario (skipped). With keep set, the request is opened after
// the trace is loaded (a skipped scenario makes no DIR) and before the run,
// whose power losses and end go to the tree, and the tree is closed after the
// run with whether it reproduced the recorded body (keepEnd): a tree that
// failed or a run that differs has no MANIFEST.json.
func replayStatus(t TB, s Scenario, file string, keep *keepRequest) (ReplayStatus, bool) {
	t.Helper()
	l, err := loadTrace(t, s, file, "replay", "MANGOSIM_REPLAY")
	if err != nil {
		t.Errorf("%v", err)
		return ReplayRefused, true
	}
	if l == nil {
		return 0, false
	}
	file, hdr, body, mod, hostChange := l.file, l.hdr, l.body, l.mod, l.hostChange
	cfg := s.config(hdr.Seed)
	var sink keepSink
	if keep != nil {
		sk, err := keep.open(diskkeep.RunInfo{Target: hdr.Target, Seed: hdr.Seed})
		if err != nil {
			t.Errorf("mangosim: replay REFUSED (%s): %v", keepEnv, err)
			return ReplayRefused, true
		}
		sink = sk
		cfg.DiskTap = host.TapFor(sk)
	}
	r, viol, inc, err := s.runCfg(mod, cfg)
	if err != nil {
		keepEnd(t, keep, sink, "", false)
		t.Errorf("mangosim: replay REFUSED (could not run): seed %d errored: %v", hdr.Seed, err)
		return ReplayRefused, true
	}
	reproduced := string(r.Trace) == string(body)
	if !keepEnd(t, keep, sink, r.TraceHash, reproduced) && reproduced {
		return ReplayRefused, true
	}
	if !reproduced {
		if hostChange != "" {
			t.Errorf("mangosim: %s (seed %d, trace sha256 %s, file says %s)", host.ReplayHostDiffers(file, hostChange), hdr.Seed, r.TraceHash, hdr.TraceSHA256)
			return ReplayDiffers, true
		}
		t.Errorf("mangosim: replay of seed %d DIFFERS from %s (trace sha256 %s, file says %s): the run is not deterministic", hdr.Seed, file, r.TraceHash, hdr.TraceSHA256)
		return ReplayDiffers, true
	}
	t.Logf("mangosim: replay of seed %d reproduces %s exactly (trace sha256 %s, %d lines)%s", hdr.Seed, file, r.TraceHash, strings.Count(string(r.Trace), "\n"), hostIdentical(hostChange))
	if len(viol) > 0 && hostChange != "" {
		// Not "reproduced": the checks run in this host, which changed, so the
		// recording may never have had these violations.
		t.Errorf("mangosim: replay of seed %d: %s (go test reports it as FAIL):\n  %s", hdr.Seed, host.ReplayChecksNote, strings.Join(checker.Texts(viol), "\n  "))
		return ReplayViolates, true
	}
	if len(viol) > 0 {
		t.Errorf("mangosim: replay REPRODUCED the failure: seed %d is byte-identical to the recording and violates, as it did then (the expected outcome of replaying a failing seed; go test reports it as FAIL):\n  %s", hdr.Seed, strings.Join(checker.Texts(viol), "\n  "))
		return ReplayViolates, true
	}
	if len(inc) > 0 {
		t.Errorf("mangosim: replay of seed %d is byte-identical to the recording and INCONCLUSIVE (a check could not decide; not a pass):\n  %s", hdr.Seed, strings.Join(inc, "\n  "))
		return ReplayInconclusive, true
	}
	t.Logf("mangosim: no check fires on seed %d", hdr.Seed)
	return ReplayClean, true
}

// keepSink is the open capture tree of a replay (a *diskkeep.Sink): the
// host's two capture points and Close. replayStatus holds it through this
// interface (B1), so sim never depends on the sink's write state.
type keepSink interface {
	host.DiskSink
	Close(traceSHA256 string, reproduced bool) (diskkeep.Summary, error)
}

// keepEnd ends the tree of a replay opened with sink (a no-op without keep)
// and reports whether it is whole. A tree that failed, or a run that is not the
// recorded one, is told on t and has no MANIFEST.json. The caller's status is
// the replay's own, except that a reproduced run with a failed tree is refused
// (the caller reads false), so a replay never claims a capture it did not make.
func keepEnd(t TB, keep *keepRequest, sink keepSink, traceSHA256 string, reproduced bool) bool {
	if sink == nil {
		return true
	}
	t.Helper()
	if _, err := sink.Close(traceSHA256, reproduced); err != nil {
		t.Errorf("mangosim: %s: %v; the tree in %s is incomplete (no MANIFEST.json)", keepEnv, err, keep.dir)
		return false
	}
	return true
}

// loaded is a recorded trace of a scenario, read and checked for a re-run
// (loadTrace).
type loaded struct {
	file       string       // the trace file, resolved against the module root when relative
	hdr        host.Header  // the trace's header
	body       []byte       // the trace body the header's hash covers
	mod        *host.Module // the scenario's guest, built and loaded once
	hostChange string       // the host change the header shows (host.Header.HostChange); "" = none
}

// loadTrace reads file and checks it for a re-run of s, the checks every
// re-run of a recorded trace makes (a replay, a shrink): the header and the
// body's hash, the target, the guest build, and the build identity in the
// header's hard fields (all of them under MANGOSIM_STRICT_HOST). kind names
// the re-run and env the variable that gave file, in the messages. A trace of
// another scenario is logged and returns nil, nil; a refusal returns its
// message as the error, which the caller reports.
func loadTrace(t TB, s Scenario, file, kind, env string) (*loaded, error) {
	t.Helper()
	file = resolveFile(file)
	raw, err := os.ReadFile(file)
	var hdr host.Header
	var body []byte
	if err == nil {
		hdr, body, err = host.ReadTraceFile(raw, host.TraceForRerun) // a re-run runs the seed: a trace of another stream layout is refused
	}
	if err != nil {
		return nil, fmt.Errorf("mangosim: %s REFUSED: %s=%s: %v", kind, env, file, err)
	}
	if hdr.Target != "sim:"+s.name() {
		t.Logf("mangosim: skipping scenario %q: %s trace is from %q", s.name(), env, hdr.Target)
		return nil, nil
	}
	wasm, err := Build(s.Guest)
	if err != nil {
		return nil, fmt.Errorf("mangosim: %s REFUSED (could not run): %v", kind, err)
	}
	// Loaded once: the re-run's one hash of the module (host.ModuleHashes).
	mod := host.Load(wasm)
	cd := s.config(hdr.Seed).Disk // the scenario's own model: a recorded one that differs is refused (Diff)
	cur := host.NewModuleHeader(mod, hdr.Seed, nil, disk.Model{FS: cd.FS, FsyncErr: cd.FsyncErr})
	hard, soft := hdr.DiffSplit(cur)
	if host.StrictHost() {
		hard = append(hard, soft...)
	}
	if len(hard) > 0 {
		return nil, fmt.Errorf("mangosim: %s REFUSED: refusing to %s %s (seed %d): the build differs from the one that wrote it\n  %s", kind, kind, file, hdr.Seed, strings.Join(hard, "\n  "))
	}
	l := &loaded{file: file, hdr: hdr, body: body, mod: mod}
	if !host.StrictHost() {
		if l.hostChange = hdr.HostChange(cur); l.hostChange != "" {
			t.Logf("mangosim: %s", host.ReplayHostWarning(file, l.hostChange))
		}
	}
	return l, nil
}

// resolveFile is file, or when it does not exist and is relative, the same
// path under the module root when that exists: go test runs in the package
// directory, and mangosim-out lives at the module root.
func resolveFile(file string) string {
	if !exists(file) && !filepath.IsAbs(file) {
		if alt := filepath.Join(moduleRoot(), file); exists(alt) {
			return alt
		}
	}
	return file
}

// ---- shard target ----

type runTarget struct {
	// s is the scenario being run.
	s Scenario
	// mod is the compiled guest module, loaded once (host.Load): every seed's
	// run and header take it, so the module is hashed once per sweep.
	mod     *host.Module
	testCmd string // empty when called from Sweep without a test
	dir     string // the scenario's output directory
	udp     string // "guest", "deps" or "": who calls UDP APIs (trace header)
}

func (t *runTarget) Name() string { return "sim" }

func (t *runTarget) Options() json.RawMessage {
	c := t.s.config(0)
	j, _ := json.Marshal(struct {
		Name       string   `json:"name"`                      // scenario name
		Nodes      int      `json:"nodes"`                     // node count of the run's config
		Stop       string   `json:"stop"`                      // virtual stop time, as a string
		Partitions int      `json:"partitions"`                // seeded random partitions (Net.RandPartitions)
		Kills      int      `json:"kills"`                     // seeded random kills (RandKills)
		Drops      bool     `json:"partition_drops,omitempty"` // whether partitions drop data segments (Net.PartitionDrops)
		Args0      []string `json:"args_node0,omitempty"`      // node 0's args; omitted when empty
		Checks     int      `json:"checks"`                    // number of checks the scenario runs
	}{t.s.name(), c.Nodes, c.StopAt.String(), c.Net.RandPartitions, c.RandKills, c.Net.PartitionDrops, argsOf(c, 0), len(t.s.Check)})
	return j
}

func argsOf(c host.Config, id int) []string {
	if c.Args == nil {
		return nil
	}
	return c.Args(id)
}

// stopGrace is how long after Timeout a run may take to stop.
const stopGrace = 30 * time.Second

func (t *runTarget) Run(seed uint64) (*shard.Outcome, error) {
	type res struct {
		r    *Result             // the run's result
		viol []checker.Violation // the seed's violations from the checks
		inc  []string            // why a check could not decide (inconclusive)
		err  error               // the run's error, if it failed
	}
	ch := make(chan res, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- res{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		r, viol, inc, err := t.s.runOne(t.mod, seed)
		ch <- res{r, viol, inc, err}
	}()
	// runOne stops the run at Timeout (host.Config.Ctx). The backstop below
	// only fires if that stop itself failed; the run is then abandoned.
	var backstop <-chan time.Time
	if limit := t.s.timeout(); limit > 0 {
		tm := time.NewTimer(limit + stopGrace)
		defer tm.Stop()
		backstop = tm.C
	}
	var x res
	select {
	case x = <-ch:
	case <-backstop:
		return nil, fmt.Errorf("timeout: seed %d did not finish within %v of wall time, and was not stopped %v later; its run is abandoned", seed, t.s.timeout(), stopGrace)
	}
	r, viol, inc, err := x.r, x.viol, x.inc, x.err
	if err != nil {
		return nil, err
	}
	o := &shard.Outcome{TraceSHA256: r.TraceHash, Bad: len(viol) > 0, Violations: viol, Inconclusive: inc,
		Summary: fmt.Sprintf("%d violations", len(viol)), Steps: int64(r.Steps), VirtEnd: r.VirtEnd}
	shard.FillFaults(o, r.Trace) // the one cov-to-Outcome mapping, shared with the targets
	if len(inc) > 0 {
		o.Summary += fmt.Sprintf(", %d inconclusive", len(inc))
	}
	if o.Bad || len(inc) > 0 {
		o.Trace = r.Trace
	}
	if o.Bad {
		o.DiskModel, o.StrictTags = r.DiskModel, r.StrictTags // D9 labels, metadata only
	}
	return o, nil
}

// faultsJSON is the fail/<seed>/faults.json of a sim sweep: a record of the
// run's fault options and the plan lines the host traced, with the replay
// command. It is not a fault plan: mangosim shrink reads only the plan files
// of host.PlanFormat (host.ParsePlan refuses any other), which a sweep of a
// registry target writes in the same place.
type faultsJSON struct {
	Note       string   `json:"note"`       // fixed note about this file's format (faultsJSONNote)
	Scenario   string   `json:"scenario"`   // scenario name
	Seed       uint64   `json:"seed"`       // the failing seed
	Nodes      int      `json:"nodes"`      // node count of the run's config
	Stop       string   `json:"stop"`       // virtual stop time of the run's config, as a string
	Partitions int      `json:"partitions"` // Net.RandPartitions of the run's config
	Kills      int      `json:"kills"`      // RandKills of the run's config
	Plan       []string `json:"plan"`       // the host's traced "sim plan" lines; empty slice = none traced
	Violations []string `json:"violations"` // the seed's violation lines (checker.Texts)
	// Inconclusive: why the checks could not decide the seed.
	Inconclusive []string `json:"inconclusive,omitempty"`
	Replay       string   `json:"replay"` // ready-to-run replay command; "" when there is no test command
}

func (t *runTarget) replayCmd(seed uint64) string {
	if t.testCmd == "" {
		return ""
	}
	// Absolute paths and a cd: the line works from any directory, and the
	// test binary (which runs in the package directory) finds the trace.
	return fmt.Sprintf("cd %s && MANGOSIM_REPLAY=%s %s", shq(moduleRoot()), shq(filepath.Join(t.dir, "fail", fmt.Sprint(seed), "trace.txt")), t.testCmd)
}

// faultsJSONNote is the "note" of every faults.json a sim sweep writes: what
// the file holds, in a reader's words and with no internal code name.
const faultsJSONNote = "the options that generate the faults plus the plan lines the host traced; this file is a record, not a replayable fault plan (shrink the failing run with mangosim shrink -sim on the trace.txt beside it)"

func (t *runTarget) Artifacts(seed uint64, o *shard.Outcome) map[string][]byte {
	cmd := t.replayCmd(seed)
	c := t.s.config(seed)
	fj := faultsJSON{
		Note:     faultsJSONNote,
		Scenario: t.s.name(), Seed: seed, Nodes: c.Nodes, Stop: c.StopAt.String(), Partitions: c.Net.RandPartitions, Kills: c.RandKills,
		Plan: []string{}, Violations: checker.Texts(o.Violations), Inconclusive: o.Inconclusive, Replay: cmd,
	}
	for _, l := range strings.Split(string(o.Trace), "\n") {
		if f := strings.Fields(l); len(f) > 3 && f[1] == "sim" && f[2] == "plan" {
			fj.Plan = append(fj.Plan, strings.Join(f[3:], " "))
		}
	}
	j, _ := json.MarshalIndent(fj, "", "  ")
	h := host.NewModuleHeader(t.mod, seed, nil, disk.Model{FS: c.Disk.FS, FsyncErr: c.Disk.FsyncErr})
	h.Target, h.Replay, h.UDP = "sim:"+t.s.name(), cmd, t.udp
	tr := filepath.Join(t.dir, "fail", fmt.Sprint(seed), "trace.txt")
	text := strings.Join(checker.Texts(o.Violations), "\n")
	if len(o.Inconclusive) > 0 {
		text += "\nINCONCLUSIVE (a check could not decide; not a pass):\n" + strings.Join(o.Inconclusive, "\n")
	}
	report := fmt.Sprintf("scenario %s seed %d\n%s\n\nreplay: %s\nview:   mangosim view %s\n",
		t.s.name(), seed, text, cmd, tr)
	if cmd != "" && len(o.Violations) > 0 {
		report += "shrink: " + shrinkLine(tr) + "\n"
	}
	return map[string][]byte{
		"trace.txt":   h.Marshal(o.Trace),
		"faults.json": append(j, '\n'),
		"report.txt":  []byte(report),
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// hostIdentical is the suffix of a byte-identical replay report when the host
// changed since the trace was written.
func hostIdentical(change string) string {
	if change == "" {
		return ""
	}
	return host.ReplayHostIdentical(change)
}
