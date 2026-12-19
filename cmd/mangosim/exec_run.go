package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// ---- plan, host config and runs ----

// execPrepare parses the options and the test binary, refuses a binary under
// the mangosim env of another module (execEnvModule), snapshots the package
// directory and builds the report header. Warnings go to held (heldWarn: the
// refusals of the binary print alone, and every warning after them prints
// once the binary is accepted, in the order it is earned). comp is the
// Compiler the plan's runs and first compile use (compilerForEnv).
func execPrepare(args []string, getenv func(string) string, held *heldWarn, comp *host.Compiler) (*execPlan, error) {
	o, err := execOptions(getenv)
	if err != nil {
		return nil, err
	}
	x := &execPlan{o: o, name: args[0], comp: comp}
	if x.wasm, err = readWasm(args[0]); err != nil {
		return nil, held.refuse(err)
	}
	x.mod = host.Load(x.wasm) // the process's one hash of the module (host.ModuleHashes; TestExecHashesModuleOnce)
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	// os.Getwd returns $PWD when it names the working directory and is
	// absolute, keeping any ".." in it (a t.TempDir() under a TMPDIR that has
	// one: os.MkdirTemp joins by concatenation). The disk model refuses a ".."
	// component, so the mount, the guest's PWD and the report all take the
	// clean path.
	dir = filepath.Clean(dir)
	modRoot, pkg, pkgRel := execPackage(dir)
	if err := execEnvModule(getenv, dir, modRoot, x.wasm); err != nil {
		return nil, held.refuse(err)
	}
	// Accepted: from here on every warning prints as it is earned.
	if o.planNote != "" {
		fmt.Fprintf(held, "mangosim exec: warning: %s\n", o.planNote)
	}
	// A binary built with -trimpath carries no checkout or GOROOT path, so
	// the guest must not see them either: the module root is mounted at
	// execModuleDir and the working directory is execModuleDir/<pkgRel>, so
	// the same seed gives the same trace from any checkout or machine, and a
	// test that reads a file beside its package or in a sibling one finds
	// it. Any other binary mounts the module root at its real path modRoot,
	// with the package directory as PWD. A run whose package has no go.mod
	// above it (moduleAt's no) has no module root to mount, whatever the
	// binary: the package scope at the package guest root, exactly as every
	// run before the module mount did. A module over execMountMax falls back
	// to the package snapshot (execMountFor): execVirtualDir and PWD
	// execVirtualDir for a trimmed binary, the package directory at its real
	// path for any other, with one warning. The scope decides execOutDir's
	// refusal before the mount is taken: the snapshot it guards is the
	// module root's when there is one.
	x.trimmed = wasmTrimpath(x.wasm)
	_, _, haveModule := moduleAt(dir)
	if o.out, err = execOutDir(o.out, modRoot, dir, pkg, haveModule); err != nil {
		return nil, err
	}
	zoneinfo, zoneGuest, zoneWarn, err := execZoneinfo(getenv)
	if err != nil {
		return nil, err
	}
	x.zoneinfo = zoneinfo
	if zoneWarn != "" {
		fmt.Fprintf(held, "mangosim exec: warning: %s\n", zoneWarn)
	}
	scope := execMountPackage
	root, guestRoot, pkgGuest := dir, dir, dir
	pkgFallback := dir
	if x.trimmed {
		// A trimmed binary keeps its path-independent guest paths whatever
		// the scope: the package snapshot is at execVirtualDir.
		pkgFallback = execVirtualDir
		guestRoot = execVirtualDir
	}
	if haveModule {
		scope = execMountModule
		root, guestRoot = modRoot, modRoot
		if x.trimmed {
			guestRoot = execModuleDir
			pkgGuest = filepath.Join(execModuleDir, filepath.FromSlash(pkgRel))
		}
	}
	if x.trimmed && zoneinfo != "" {
		zoneGuest = execVirtualZoneinfo
	}
	mount, scope, err := execMountFor(scope, root, guestRoot, dir, pkgFallback, zoneinfo, zoneGuest)
	if err != nil {
		return nil, err
	}
	x.guestDir = pkgGuest
	if scope == execMountPackage {
		// The module was over the limit and the run mounts the package
		// directory alone, at its own guest path.
		x.guestDir = pkgFallback
	}
	for _, w := range mount.warns {
		fmt.Fprintf(held, "mangosim exec: warning: %s\n", w)
	}
	// The report's guest sum is the Module's (Load's), the header's own
	// spelling of it, and its host version is that header's: the process's one
	// evaluation of host.HostVersion (host.exeDigest reads and hashes the
	// executable when the build carries no vcs stamp; TestExecHostVersionOnce),
	// which every trace header then takes from the report (writeExecTrace).
	mh := host.NewModuleHeader(x.mod, 0, nil, disk.Strict) // build identity only
	x.rep = &execReport{Package: pkg, pkgRel: pkgRel, Dir: dir, GuestSHA256: mh.GuestSHA256, MountSHA256: mount.sha, ZoneinfoSHA: mount.zoneSHA, zoneSrc: zoneinfo, zoneGuest: zoneGuest, Host: mh.Host, mountScope: scope,
		Seeds: fmt.Sprintf("%d:%d", o.lo, o.hi), Faults: o.faultsLabel(), Timeout: o.timeout.String()}
	x.userGOFLAGS = getenv(envUserGoflagsVar) // the reader's own GOFLAGS (mangosim env recorded them); the native command keeps them
	x.nativeUndo = nativeUndoEnv(getenv)      // the shell's shadow GOROOT and GOWORK=off, while in force; the native build and command undo them
	if x.trimmed {
		x.rep.GuestDir = x.guestDir
	}
	x.rep.Net = netNote(x.wasm)
	if err := x.planGuest(args[1:], mount.files, getenv, held); err != nil {
		return nil, err
	}
	return x, nil
}

// planGuest splits the test flags, refuses what the run cannot honour (a
// -test.run it would run differently, a -test.bench outside MANGOSIM_WHOLE
// and -test.list,
// MANGOSIM_SCHED for a binary without the
// sched set) and sets the guest's environment, disk and the build notes of
// the report.
func (x *execPlan) planGuest(testArgs []string, mount []host.File, getenv func(string) string, stderr io.Writer) error {
	o, rep := x.o, x.rep
	x.marks = guestErrMarks(x.wasm)
	x.sqliteLockless = guestSQLiteLockless(x.wasm)
	x.base, x.userRun, x.verbose, x.list, x.json = execArgs(testArgs, x.marks)
	// A -test.list run only lists names (userList): it runs no test and no
	// benchmark, so neither refusal applies to it.
	if !o.whole && x.list == "" {
		if err := checkRunPattern(x.userRun); err != nil {
			return err
		}
		if err := checkBenchFlag(x.base); err != nil {
			return err
		}
	}
	// HOME is /tmp, a directory that exists and is writable, so
	// os.UserHomeDir, os.UserCacheDir and os.UserConfigDir answer as on a
	// machine (a test that keeps a cache under $HOME runs). Not the host's:
	// nothing of the caller's environment reaches the guest. A trace keeps
	// the environment it ran with, so a replay of an older one is unchanged.
	x.env = []string{"PWD=" + x.guestDir, "TMPDIR=/tmp", "HOME=/tmp"}
	for _, k := range execGuestEnv {
		v := getenv(k)
		if k == knobsEnv {
			v = o.knobs // setKnobs: the run's own value, or the plan's pins
		}
		if v != "" {
			x.env = append(x.env, k+"="+v) // in the header's env too: a replay runs the same variant
		}
	}
	if x.trimmed && x.zoneinfo != "" {
		// runtime.GOROOT() is empty in a -trimpath binary, so
		// time.LoadLocation cannot find <GOROOT>/lib/time/zoneinfo.zip.
		x.env = append(x.env, "ZONEINFO="+rep.zoneGuest)
	}
	if x.list == "" && noMangosimEnv(getenv) {
		// Before the -trimpath warning, whose cause this is: the env sets
		// -trimpath, so a shell without one is why the binary has none.
		fmt.Fprint(stderr, execNoEnvWarning+"\n")
	}
	if !x.trimmed && x.list == "" {
		fmt.Fprint(stderr, execNoTrimpathWarning)
	}
	x.fast = true
	if err := x.comp.FastErrModule(x.mod); err != nil {
		// Same verdicts, a new runtime and a full compile per seed: said
		// once by execSteps once the module has loaded, so a slow run is
		// never silent and a run that fails before a test is not promised
		// results (TestExecNotFastSaidOnceLoaded).
		x.fast = false
		x.notFast = err.Error()
	}
	x.imp, _ = fastImportNames(x.wasm)
	// One resolution site: every reader of o.fs (the host spec, the trace
	// header, the fault plan and the report's faults label) runs after this.
	o.resolveFS(hasCrashHelper(x.imp))
	rep.Faults = o.faultsLabel()
	rep.Sched = "none"
	if host.SchedMode(x.wasm) != "" {
		// One resolution site: every reader of o.sched (the host spec, the
		// trace header and the fault plan) runs after this.
		o.resolveSched()
		rep.Sched = o.sched
	} else if o.sched != "" {
		// Running it in FIFO order would look like a pass under the mode.
		return fmt.Errorf("MANGOSIM_SCHED=%s: %s was built without the sched set (mangosim env -std ...,sched), so its goroutine order cannot be chosen", o.sched, x.name)
	}
	cx := execCompat(x.wasm, getenv, cwdModuleRoot())
	rep.Compat, rep.CompatStale, rep.MainOverlay = cx.applied, cx.stale, execMainOverlayOf(cx.mainOverlay)
	if cx.stale {
		fmt.Fprintf(stderr, execStaleWarning+"\n", cx.changed)
	}
	if cx.mainOverlayWhy != "" {
		fmt.Fprintf(stderr, execMainOverlayElsewhereMsg+"\n", cx.mainOverlayWhy)
	}
	rep.StdSets = strings.Join(wasmStdSets(x.imp), ",")
	if rep.StdSets == "" {
		rep.StdSets = "none"
	}
	x.argv0, x.files = execSelf(x.imp, mount)
	return nil
}

// planUntakenErr refuses a run of an unedited MANGOSIM_PLAN whose disk-enospc
// event fell on an op that cannot take ENOSPC (host Result.PlanUntaken; any
// other kind there, net-halfopen and net-probe included, is untakenOtherErr's):
// the plan predates the per-profile ENOSPC rule (or was hand-edited), and
// replaying it as OK would silently differ from the recording (plan
// the plan document, code step 9). nil when r is nil or
// has none.
func planUntakenErr(r *host.Result) error {
	if r == nil || len(r.PlanUntaken) == 0 {
		return nil
	}
	ev := r.PlanUntaken[0]
	if ev.Kind != host.FDiskENOSPC {
		return untakenOtherErr(ev)
	}
	fs := "?"
	if len(ev.Nodes) > 0 && ev.Nodes[0] >= 0 && ev.Nodes[0] < len(r.Disks) {
		fs = r.Disks[ev.Nodes[0]].Mode().FS.String()
	}
	return fmt.Errorf("plan event %d (%s at disk op %d) cannot be taken by that op under -fs %s: the plan predates the per-profile ENOSPC rule; re-record it", ev.ID, ev.Kind, ev.Op, fs)
}

// runT runs the binary once at seed with guestArgs, the wall-clock bound
// timeout and the faults (arm, plan) given. label names the run for the
// supervisor's stderr line (a test's display name, or the listing run). In a
// worker (x.sup) the run is unchecked and bounded by WallLimit read at every
// host call, with a B record before it and an E after it (deferred, so every
// return of host.RunModule ends the run for the supervisor); in any other
// process it is bounded by the Ctx whose checks the guest was compiled with.
func (x *execPlan) runT(label string, crash host.CrashMode, timeout time.Duration, seed uint64, guestArgs []string, arm *host.Arm, plan *host.Plan) (*host.Result, error) {
	if sup := x.sup; sup != nil {
		id := sup.begin(timeout, label)
		defer sup.end(id)
		return host.RunModule(x.mod, sup.config(x, crash, timeout, seed, guestArgs, arm, plan))
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return host.RunModule(x.mod, x.hostConfig(ctx, crash, seed, guestArgs, arm, plan))
}

// execCrashMode is the crash helper's mode (host.Config.Crash) of a
// mangosim exec test run of o (docs/exec.md "Crash and recover"): under
// MANGOSIM_PLAN the plan's crash-point and no other (CrashPlan), otherwise a
// point the seed picks (CrashSeeded), whatever the fault profile: calling
// the helper is the request. The faults-off baseline and the listing run
// are CrashOff, set where they are made (runOne, listRun).
func execCrashMode(o *execOpts) host.CrashMode {
	if o.fullPlan != nil {
		return host.CrashPlan
	}
	return host.CrashSeeded
}

// execHostSpec is the set of exec options that reach host.Config, read
// wherever the run's config comes from: execOpts (the environment, for mangosim
// exec's own runs) or a recorded trace header (replay -exec and shrink -exec).
// One type feeds one builder (execHostConfig), so a knob cannot be threaded
// into one of the two paths and not the other (R1).
type execHostSpec struct {
	// vlimit is MANGOSIM_VIRTUAL_LIMIT or the header's virtual_limit: the
	// run's virtual stop time (host.Config.StopAt).
	vlimit time.Duration
	// fs is the FS profile of the run's disk model (host.Config.Disk.FS):
	// execModel's for a mangosim exec run, the recorded model's for a re-run.
	fs disk.FSProfile
	// sched is MANGOSIM_SCHED or the header's sched: the run-queue order,
	// "" = the default.
	sched string
	// closeMode is the run's net-close mode (MANGOSIM_NETCLOSE / the header's
	// net_close), host.ClosePosixSim when unset.
	closeMode host.CloseMode
	// clockCharge is MANGOSIM_CLOCK_CHARGE, 0 = off.
	clockCharge time.Duration
	// clockStep is MANGOSIM_CLOCK_STEP (or the header's clock_step): virtual
	// ns added per clock read; 0 = off (a header without the key, the
	// recorded frozen clock).
	clockStep time.Duration
	// readLat is MANGOSIM_READ_LAT (or the header's read_lat), 0 = off.
	readLat time.Duration
	// writeLat is MANGOSIM_WRITE_LAT (or the header's write_lat), 0 = off.
	writeLat time.Duration
	// opLat is MANGOSIM_OP_LAT (or the header's op_lat), 0 = off.
	opLat time.Duration
	// clockPhase is MANGOSIM_CLOCK_PHASE or the header's clock_phase,
	// host.ClockPhaseNone when unset.
	clockPhase host.ClockPhaseMode
	// epoch is MANGOSIM_CLOCK_EPOCH or the header's clock_epoch, the realtime
	// clock's start; the zero time when unset (host.DefaultEpoch()).
	epoch time.Time
	// spinYield is MANGOSIM_SPIN_YIELD, 0 = off.
	spinYield time.Duration
	// watchdog is MANGOSIM_WATCHDOG or the header's watchdog exactly as parsed:
	// 0 = off, and nothing between the option and the host may turn a 0 into
	// a default window (R2).
	watchdog time.Duration
	// wallLimit is the run's wall bound read at every host call too
	// (host.Config.WallLimit with WallLimitCalls), the worker's bound; 0 =
	// the run is bounded by its Ctx instead. Exactly one of the two is set.
	wallLimit time.Duration
	// tap is replay -keep-disk's disk tap (host.Config.DiskTap), nil = none: a
	// seed-range run never has one.
	tap host.DiskTap
	// crash is the run's crash helper mode (host.Config.Crash): execCrashMode
	// for a test run, host.CrashOff for a faults-off baseline or the listing
	// run, the recorded mode (or CrashPlan under a plan) for a re-run of a
	// trace (execRun.crashMode). Never CrashUnset: execHostConfig refuses it
	// (errNoCrashMode).
	crash host.CrashMode
}

// execFastConfigs, execSlowConfigs and execCheckedConfigs count the host
// configs execHostConfig builds, one per guest run, on the Fast path, on the
// non-Fast path, and with a Ctx (a checked run: every run of a process that
// is not a worker; a worker's run carries the wall limit instead), so a test
// can check that a run took the path it should.
var execFastConfigs, execSlowConfigs, execCheckedConfigs atomic.Int64

// errHostConfigBound is the panic value of execHostConfig given a run with
// no bound (no Ctx and no wall limit: nothing would ever stop a spinning
// guest) or with both (host refuses the pair, and the two would race to stop
// the run): a programmer error at an API boundary (R21).
var errHostConfigBound = errors.New("mangosim exec: execHostConfig needs exactly one bound: a Ctx, or a wall limit")

// errNoCompiler is the panic value of execHostConfig given no Compiler: a
// programmer error at an API boundary (R21), since the parameter is what
// keeps a run off the process default (a nil host.Config.Compiler would mean
// DefaultCompiler, and the run would compile in memory without a word).
var errNoCompiler = errors.New("mangosim exec: execHostConfig needs the run's Compiler (nil would be the process default)")

// errNoCrashMode is the panic value of execHostConfig given a spec whose
// crash mode is host.CrashUnset: a programmer error at an API boundary
// (R21). The host would refuse a helper guest under it and run any other
// guest, so a run kind that forgot its mode must fail at once, not only
// when its guest calls the helper.
var errNoCrashMode = errors.New("mangosim exec: execHostConfig needs the run's crash mode (execHostSpec.crash is unset)")

// execCompilerHook is a test-only hook: execHostConfig calls it with the
// Compiler of each config it builds (nil in production), so the counting
// tests see that every run of a process carried the one Compiler.
var execCompilerHook func(*host.Compiler)

// execTestMemPages is a test-only cap: execHostConfig sets it as
// host.Config.MemPages (64 KiB pages) on every config it builds when it is
// not 0 (0 in production, so exec stays at wasm32's 4 GiB), so the fixture
// rows whose guest really allocates until the cap refuses fill a small guest
// instead of a 4 GiB one — the host grows linear memory by copying, so each
// such row cost the test process gigabytes of RSS for nothing its assertions
// read (they read the refusal, not the cap's size). Tests set it through
// setExecTestMemCapPages, never by hand.
var execTestMemPages uint32

// execHostConfig builds the host.Config of one guest run: the one place every
// exec option that reaches the host is set (R1) — for mangosim exec's own runs
// (execPlan.hostConfig, filled from execOpts) and for the re-runs replay -exec
// and shrink -exec make from a recorded trace header (execRun.hostConfig), so
// the two paths cannot drift apart and a test can pin what a run carries
// without building a wasm. comp, the Compiler the run compiles on (the
// process's, from compilerForEnv), is a required parameter: nil is refused
// (errNoCompiler), never read as the process default. MANGOSIM_WATCHDOG
// arrives exactly as parsed (0 = off): nothing here may turn a 0 into a
// default window (R2). A run has exactly one bound, refused with
// errHostConfigBound otherwise: the Ctx its guest's loop checks stop it
// under, or spec.wallLimit read at every host call (WallLimitCalls, the
// worker's run, which compiles no checks).
func execHostConfig(ctx context.Context, comp *host.Compiler, fast bool, spec execHostSpec, seed uint64, env []string, argv0 string, files []host.File, guestArgs []string, arm *host.Arm, plan *host.Plan) host.Config {
	if comp == nil {
		panic(errNoCompiler)
	}
	if (ctx != nil) == (spec.wallLimit > 0) {
		panic(errHostConfigBound)
	}
	if spec.crash == host.CrashUnset {
		panic(errNoCrashMode)
	}
	if execCompilerHook != nil {
		execCompilerHook(comp)
	}
	if fast {
		execFastConfigs.Add(1)
	} else {
		execSlowConfigs.Add(1)
	}
	if ctx != nil {
		execCheckedConfigs.Add(1)
	}
	cfg := host.Config{
		RunSpec: host.RunSpec{
			Crash:             spec.crash,
			Seed:              seed,
			Nodes:             1,
			Servers:           1,
			StopAt:            spec.vlimit,
			Plan:              plan,
			Arm:               arm,
			Env:               env,
			Files:             files,
			Argv0:             argv0,
			Args:              func(int) []string { return guestArgs },
			StrictUnsupported: true,
			Sched:             spec.sched,
		},
		Harness: host.Harness{
			Fast:           fast,
			Ctx:            ctx,
			Compiler:       comp,
			WallLimit:      spec.wallLimit,
			WallLimitCalls: spec.wallLimit > 0,
		},
	}
	cfg.Net.Close = spec.closeMode
	cfg.Disk.FS = spec.fs
	cfg.Disk.ReadLat = spec.readLat
	cfg.Disk.WriteLat = spec.writeLat
	cfg.Disk.OpLat = spec.opLat
	cfg.ClockCharge = spec.clockCharge
	cfg.ClockStep = spec.clockStep
	cfg.ClockPhase = spec.clockPhase
	cfg.Epoch = spec.epoch
	cfg.SpinYield = spec.spinYield
	cfg.Watchdog = spec.watchdog
	cfg.DiskTap = spec.tap
	if execTestMemPages != 0 {
		// The test rows' small guest (setExecTestMemCapPages): 0 leaves
		// exec's cap unset, wasm32's 4 GiB.
		cfg.MemPages = execTestMemPages
	}
	return cfg
}

// spec is this plan's options as the host reads them (execHostSpec), with
// the run's crash mode: what both of the plan's run configs, the checked
// one (hostConfig) and the worker's (execWorkerPipe.config), are built from.
func (x *execPlan) spec(crash host.CrashMode) execHostSpec {
	o := x.o
	return execHostSpec{vlimit: o.vlimit, fs: execModel(o.profile, o.fs).FS, sched: o.sched, closeMode: o.tune.Close,
		clockCharge: o.clockCharge, clockStep: o.clockStep, clockPhase: o.clockPhase, epoch: o.epoch, readLat: o.readLat, writeLat: o.writeLat, opLat: o.opLat,
		spinYield: o.spinYield, watchdog: o.watchdog, crash: crash}
}

// hostConfig is the config of one checked run of the binary at seed:
// execHostConfig, the one builder, filled from this plan's options and
// prepared guest state, bounded by ctx.
func (x *execPlan) hostConfig(ctx context.Context, crash host.CrashMode, seed uint64, guestArgs []string, arm *host.Arm, plan *host.Plan) host.Config {
	return execHostConfig(ctx, x.comp, x.fast, x.spec(crash), seed, x.env, x.argv0, x.files, guestArgs, arm, plan)
}

// execCompileConfig is the host.Config of a process's first compile
// (execFirstCompile: host.Precompile before any run). It is not a run's
// config: it carries what decides the pool entry the runs then find (poolKey:
// Fast, the Compiler, and whether a Ctx with a Done channel is set, as every
// checked run's is and no worker run's is) and none of the knobs that reach
// no pool key (disk, net, clock). checked says which runs the process makes,
// so the first compile lands in their pool entry; a caller states it, and a
// mismatch makes the runs compile again, which TestExecCompileCacheCounts
// sees (Compiles above 1).
func execCompileConfig(fast bool, comp *host.Compiler, checked bool) host.Config {
	h := host.Harness{Fast: fast, Compiler: comp}
	if checked {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel() // only Done() != nil is read from it (poolKey's preempt); nothing runs under it
		h.Ctx = ctx
	}
	return host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff}, Harness: h}
}

// execFirstCompile makes the process's first compile before any run
// (host.PrecompileModule of m on cfg, which carries Fast and the Compiler), and
// returns the Compiler the process goes on with. On a directory Compiler a
// failure is a damaged cache entry (wazero checks a CRC of the machine code
// and does not delete a bad file, so one would fail every later run): the
// process then compiles in memory for good and stderr gets one line naming
// the directory and the error. When the in-memory compile fails too, the
// module is bad, not the cache: that error is returned and nothing is
// printed, so a real compile error is never hidden behind a fallback line. A
// module compiled mid-run (proc.go) has no such retry.
func execFirstCompile(m *host.Module, cfg host.Config, stderr io.Writer) (*host.Compiler, error) {
	c := cfg.Compiler
	err := host.PrecompileModule(m, cfg)
	if err == nil || c.CacheDir() == "" {
		return c, err
	}
	mem, _ := host.NewCompiler("") // in memory: never fails
	cfg.Compiler = mem
	if err := host.PrecompileModule(m, cfg); err != nil {
		return nil, err
	}
	fmt.Fprintf(stderr, "mangosim: warning: the compile cache %s failed on the first compile (%v); compiling in memory for this process (MANGOSIM_CACHE=off silences this)\n", c.CacheDir(), err)
	return mem, nil
}

// firstCompile is execFirstCompile of the test binary for this plan's runs: x.comp
// becomes the Compiler the runs go on with. A worker compiles without the loop
// checks, as its runs do (x.sup decides: unchecked implies supervised).
func (x *execPlan) firstCompile(stderr io.Writer) error {
	comp, err := execFirstCompile(x.mod, execCompileConfig(x.fast, x.comp, x.sup == nil), stderr)
	x.comp = comp
	return err
}

// listRun is a -test.list run: it runs init and TestMain but no test, so
// MANGOSIM_TIMEOUT (a per-test budget) does not apply; it has its own bound,
// listTimeout.
func (x *execPlan) listRun(guestArgs []string) (*host.Result, error) {
	return x.runT("listing", host.CrashOff, x.o.listTimeout(), x.o.lo, guestArgs, x.o.arm, x.o.plan)
}

// userList is the -test.list the user asked for: one plain run, its output
// unchanged.
func (x *execPlan) userList(stdout io.Writer) (int, error) {
	r, err := x.listRun(append(x.base, "-test.list="+x.list))
	if err != nil {
		return 0, err
	}
	g, exit, _, _, _ := guestLines(r.Trace)
	for _, l := range g.plain() {
		fmt.Fprintln(stdout, l)
	}
	if exit < 0 {
		return 0, fmt.Errorf("-test.list: the test binary did not exit by MANGOSIM_VIRTUAL_LIMIT (%v)", x.o.vlimit)
	}
	return exit, nil
}

// unsupported reports a package that imports a known-unsupported client:
// no test runs.
func (x *execPlan) unsupported(why string, stdout io.Writer) (int, error) {
	rep := x.rep
	rep.Unsupported = why
	fmt.Fprintf(stdout, "mangosim exec: %s: unsupported(%s); no test run\n", rep.Package, why)
	printMainOverlay(stdout, rep)
	rep.Exit = execExit(rep, x.o)
	if err := writeExecReport(x.o.out, rep); err != nil {
		return 0, err
	}
	printUnsupported(stdout, []string{rep.Package})
	printVerdict(stdout, rep, x.o)
	return rep.Exit, nil
}

// printVerdict prints the package's one verdict line for rep.Exit: PASS at
// exit 0, the NO VERDICT line (noVerdictLine) at exit 3, FAIL otherwise.
func printVerdict(stdout io.Writer, rep *execReport, o *execOpts) {
	switch rep.Exit {
	case 0:
		fmt.Fprintln(stdout, "PASS")
	case 3:
		fmt.Fprintln(stdout, noVerdictLine(rep, o))
	default:
		fmt.Fprintln(stdout, "FAIL")
	}
}

// listTests lists the tests to run (Benchmarks run only with -test.bench,
// which mangosim exec leaves to the whole-binary mode: checkBenchFlag refuses
// it in the per-test mode); under MANGOSIM_WHOLE the
// one "test" is "", the whole binary.
func (x *execPlan) listTests(stderr io.Writer) ([]string, error) {
	if x.o.whole {
		return []string{""}, nil
	}
	// -test.list does not split on "/": list with the top-level element.
	pat, _ := splitRunPattern(x.userRun)
	if pat == "" {
		pat = "."
	}
	// A list run runs TestMain too, and the guest's output cannot tell a line
	// TestMain prints from a listed name (C4). So a line is a test only when
	// it names a test function the binary declares (testFuncs), each name
	// once, in the order first printed. The table is read before any run, so
	// a binary without one never starts.
	decl, err := testFuncs(x.wasm)
	if err != nil {
		return nil, fmt.Errorf("listing tests: %w", err)
	}
	declared := decl.tests
	out, err := x.listOut(pat, "listing tests", stderr)
	if err != nil {
		return nil, err
	}
	// A table with no function under the package's symbol prefixes means
	// the prefixes are not the ones the linker wrote, not that the package
	// has no functions: its tests, TestMain and init would be there. So a
	// list that prints test names fails the listing rather than run nothing
	// and pass (B3).
	if decl.funcs == 0 && slices.ContainsFunc(out, isTestFunc) {
		return nil, fmt.Errorf("listing tests: the test binary's function table has no function of its package %s (symbol prefix %q or %q), so its tests cannot be told from what TestMain prints",
			decl.pkg, decl.prefixes[0], decl.prefixes[1])
	}
	// -test.list ignores -test.skip: drop the tests it excludes, which
	// would otherwise run nothing and look inconclusive (BH1).
	skip, _ := testFlagValue(x.base, "test.skip")
	seen := map[string]bool{}
	var tests []string
	for _, l := range out {
		if !isTestFunc(l) || l == "TestMain" || strings.HasPrefix(l, "Benchmark") || !declared[l] || seen[l] || skipExcludes(skip, l) {
			continue
		}
		seen[l] = true
		tests = append(tests, l)
	}
	if len(tests) > 0 {
		return tests, nil
	}
	return x.declaredFallback(decl, pat, skip)
}

// declaredFallback handles a -test.list run that exited 0 with no listed tests
// even though the binary's function table declares matching test names. When
// TestMain (or init) calls os.Exit(0) before m.Run(), -test.list prints
// nothing; returning the registered test names lets runTests classify each test
// as inconclusive (NO VERDICT, exit 3), matching MANGOSIM_WHOLE=1.
//
// Because pclntab holds function names without signatures, a non-test helper
// (e.g. func TestHelper(int)) or an unrunnable Example (no Output comment) can
// also appear in decl.tests. Two layers filter those out:
//  1. host.FuncTableRegistered keeps only functions with a static {Name, F}
//     registration entry in initial memory (testing.InternalTest,
//     InternalFuzzTarget, InternalExample), which works even when TestMain
//     exits 0 before m.Run().
//  2. probeNoTests runs the binary once without -test.list: if m.Run() ran and
//     found no registered tests (isNoTestsProbe), the package has 0 tests to
//     run; if some tests ran (len(ran) > 0), any unreached candidate is probed
//     individually by filterProbeMatch and dropped only if m.Run() reports no
//     tests for it alone.
func (x *execPlan) declaredFallback(decl pkgDecl, pat, skip string) ([]string, error) {
	reg, err := host.FuncTableRegistered(x.wasm, func(sym string) (string, bool) {
		name, ok := decl.pkgFuncName(sym)
		if !ok || !isTestFunc(name) {
			return "", false
		}
		return name, true
	})
	if err != nil {
		return nil, fmt.Errorf("listing tests: %w", err)
	}
	match, err := declaredMatching(reg, pat, skip)
	if err != nil || len(match) == 0 {
		return nil, err
	}
	noTests, ran, err := x.probeNoTests(match)
	if err != nil {
		return nil, err
	}
	if noTests {
		return nil, nil
	}
	if len(ran) == 0 {
		return match, nil
	}
	return x.filterProbeMatch(match, ran)
}

// filterProbeMatch keeps every name in match that ran in the combined probe
// and probes each remaining name individually, dropping it only when m.Run()
// confirms no registered test matches that name alone (isNoTestsProbe). Real
// tests that did not run in the combined probe (for example after an earlier
// test panicked or exited) fail the no-tests check and are kept.
func (x *execPlan) filterProbeMatch(match []string, ran map[string]bool) ([]string, error) {
	var kept []string
	for _, name := range match {
		if ran[name] {
			kept = append(kept, name)
			continue
		}
		noTests, _, err := x.probeNoTests([]string{name})
		if err != nil {
			return nil, err
		}
		if !noTests {
			kept = append(kept, name)
		}
	}
	return kept, nil
}

// declaredMatching returns the sorted test names in declared that match pat
// (the -test.list top-level element) and are not excluded by skip, leaving out
// TestMain and Benchmark functions. When declared has no runnable candidates,
// it returns nil without compiling pat so a package with no tests stays as
// today.
func declaredMatching(declared map[string]bool, pat, skip string) ([]string, error) {
	var cand []string
	for name := range declared {
		if name == "TestMain" || strings.HasPrefix(name, "Benchmark") || skipExcludes(skip, name) {
			continue
		}
		cand = append(cand, name)
	}
	if len(cand) == 0 {
		return nil, nil
	}
	re, err := regexp.Compile(rewriteTestPattern(pat))
	if err != nil {
		return nil, fmt.Errorf("listing tests: invalid -test.run regexp %q: %w", pat, err)
	}
	var match []string
	for _, name := range cand {
		if re.MatchString(name) {
			match = append(match, name)
		}
	}
	sort.Strings(match)
	return match, nil
}

// probeNoTests runs the binary once without -test.list, selecting match, to
// tell a package whose m.Run() genuinely found no registered tests matching
// match from a TestMain or init that exited 0 before m.Run().
func (x *execPlan) probeNoTests(match []string) (bool, map[string]bool, error) {
	ga := append(append([]string{}, x.base...), "-test.run=^("+strings.Join(match, "|")+")$")
	r, err := x.runT("listing", host.CrashOff, x.o.listTimeout(), x.o.lo, ga, nil, nil)
	return isNoTestsProbe(x.marks, x.json || bool(x.marks), r, err)
}

// pkgDecl is what a test binary's function table declares for its package
// under test (testFuncs).
type pkgDecl struct {
	pkg      string          // the import path its build info names
	prefixes [2]string       // the symbol prefixes of pkg and pkg_test, "." included
	tests    map[string]bool // the top-level test functions (isTestFunc) under them
	funcs    int             // the functions of pkg and pkg_test under them, of any name
}

// pkgFuncName strips d's package or external _test package symbol prefix from
// sym, rejecting symbols of subpackages whose path starts with the prefix.
func (d pkgDecl) pkgFuncName(sym string) (string, bool) {
	for _, prefix := range d.prefixes {
		name, ok := strings.CutPrefix(sym, prefix)
		if fn, _, _ := strings.Cut(name, "["); ok && !strings.Contains(fn, "/") {
			return name, true
		}
	}
	return "", false
}

// testFuncs is the top-level test functions (isTestFunc) the test binary
// declares in its package under test: the functions <pkg>.<Name> and
// <pkg>_test.<Name> of its Go function table (host.FuncTableNames, present
// in every build mode), with <pkg> the import path its build info names
// (the main package is <pkg>.test) in the linker's symbol form
// (pathToPrefix). Methods and closures (a further '.' in <Name>, which
// isTestFunc refuses) are not. A binary without that table or that build
// info is an error, so the listing fails closed.
func testFuncs(wasm []byte) (pkgDecl, error) {
	names, err := host.FuncTableNames(wasm)
	if err != nil {
		return pkgDecl{}, err
	}
	bi, ok := wasmBuildInfo(wasm)
	if !ok || !strings.HasSuffix(bi.Path, ".test") {
		return pkgDecl{}, fmt.Errorf("the test binary's build info names no package under test (want the main package <pkg>.test)")
	}
	return declaredFuncs(strings.TrimSuffix(bi.Path, ".test"), names), nil
}

// declaredFuncs is the pkgDecl of import path pkg in a function table that
// holds names. A name of another package that only starts with a prefix
// (x/a.b/c.F for x/a, which pathToPrefix leaves unescaped) has a '/' before
// any type argument list and is not counted.
func declaredFuncs(pkg string, names []string) pkgDecl {
	d := pkgDecl{pkg: pkg, prefixes: [2]string{pathToPrefix(pkg) + ".", pathToPrefix(pkg+"_test") + "."}, tests: map[string]bool{}}
	for _, n := range names {
		name, ok := d.pkgFuncName(n)
		if !ok {
			continue
		}
		d.funcs++
		if isTestFunc(name) {
			d.tests[name] = true
		}
	}
	return d
}

// pathToPrefix is the symbol prefix the linker writes for import path s in
// the function name table: go1.27.3 cmd/internal/objabi/path.go:18
// PathToPrefix, ported byte for byte (cmd/compile/internal/types/pkg.go:49
// sets each package's Prefix with it). Control bytes, space, '%', '"' and
// bytes >= 0x7F become %xx (lower-case hex) everywhere, '.' only after the
// last '/'; so example.com/yaml.v3's TestA is example.com/yaml%2ev3.TestA.
func pathToPrefix(s string) string {
	slash := strings.LastIndex(s, "/")
	const hex = "0123456789abcdef"
	p := make([]byte, 0, len(s))
	for r := 0; r < len(s); r++ {
		if c := s[r]; c <= ' ' || (c == '.' && r > slash) || c == '%' || c == '"' || c >= 0x7F {
			p = append(p, '%', hex[c>>4], hex[c&0xF])
		} else {
			p = append(p, c)
		}
	}
	return string(p)
}

// isTestFunc reports whether name is a Go identifier the testing package
// takes for a Test, Benchmark, Fuzz or Example function: the prefix, then
// nothing or a rune that is not lower case (cmd/go's isTest).
func isTestFunc(name string) bool {
	for _, r := range name {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			r, _ := utf8.DecodeRuneInString(rest)
			return rest == "" || !unicode.IsLower(r)
		}
	}
	return false
}

// listOut is the output lines of a -test.list=pat run; a run that fails,
// does not exit or exits non-zero is an error prefixed with what (its lines
// go to stderr).
func (x *execPlan) listOut(pat, what string, stderr io.Writer) ([]string, error) {
	r, err := x.listRun(append(append([]string{}, x.base...), "-test.list="+pat))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	// The listing run's exit clock is the virtual baseline every test of the
	// package starts from (execRecord.virtBase): it is the virtual time init
	// and TestMain consumed, which the spin-stall hint must not read as the
	// test's own progress. It ran to an exit, so the clock is exact.
	x.listVirt = int64(r.VirtEnd)
	// The listing run's peak streak is TestMain's setup reads carried into
	// every test (execRecord.listMono): the peak, not the end-of-run streak,
	// because a TestMain teardown block after m.Run resets the end streak while
	// a test run stopped inside m.Run never reaches that teardown (review
	// pr77-gemini-r3 claim 2).
	x.listMono = r.PeakMonoReads
	g, exit, _, _, _ := guestLines(r.Trace)
	out := g.plain()
	if exit != 0 {
		for _, l := range out {
			fmt.Fprintln(stderr, l)
		}
		if exit < 0 {
			return nil, fmt.Errorf("%s: the test binary did not exit by MANGOSIM_VIRTUAL_LIMIT (%v)", what, x.o.vlimit)
		}
		return nil, fmt.Errorf("%s: the test binary exited %d", what, exit)
	}
	return out, nil
}

// runTests runs every (test, seed) on o.jobs workers: recs[test][seed-lo].
// The error is a trace that could not be written.
func (x *execPlan) runTests(tests []string) ([][]execRecord, error) {
	o := x.o
	type job struct {
		ti   int    // index into tests
		seed uint64 // seed to run, within [o.lo, o.hi]
	}
	nseeds := int(o.hi - o.lo + 1)
	recs := make([][]execRecord, len(tests))
	for i := range recs {
		recs[i] = make([]execRecord, nseeds)
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var runErr error
	for w := 0; w < o.jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if execJobsHook != nil {
					execJobsHook(true)
				}
				rec, err := x.runOne(tests[j.ti], j.seed)
				if execJobsHook != nil {
					execJobsHook(false)
				}
				if err != nil {
					mu.Lock()
					runErr = err
					mu.Unlock()
				}
				recs[j.ti][j.seed-o.lo] = rec
			}
		}()
	}
	for ti := range tests {
		// Not "s <= o.hi": with hi the largest uint64 that never ends.
		for s := o.lo; ; s++ {
			jobs <- job{ti, s}
			if s == o.hi {
				break
			}
		}
	}
	close(jobs)
	wg.Wait()
	return recs, runErr
}

// execJobsHook is a test-only hook: runTests calls it with true once a worker
// has taken a (test, seed) job and with false after runOne filed it (nil in
// production, so the call costs one nil check per job and changes nothing
// else). TestExecJobsParallel uses it to hold every worker in its first job
// until o.jobs are in flight, so the test asserts MANGOSIM_J's worker count
// by construction, without a wall clock.
var execJobsHook func(begin bool)

// execRunHook is a test-only hook: runOne calls it with each run's *host.Result —
// the faulted run's and, when one is made, its faults-off baseline's (nil in production).
var execRunHook func(*host.Result)

// baselineWanted reports whether a run's class is decided against a
// faults-off baseline: a failure under faults, or a virtual-time timeout
// (runErr == nil) under faults. A wall timeout (runErr != nil) is load
// dependent and keeps its class, and a run with no fault and no plan has
// nothing to compare. A stopped run has no host.Result, so this is only
// called for a run that returned one.
func baselineWanted(class string, runErr error, faults int, plan bool) bool {
	if faults == 0 && !plan {
		return false
	}
	return class == clsFail || (class == clsTimeout && runErr == nil)
}

// testRunPattern is the -test.run value that runs exactly test: one
// ^element$ per slash-separated level of its name, each element quoted for
// the regexp, so a name holding a regexp metachar matches literally. The
// testing package rewrites each pattern element itself, as it rewrites the
// subtest names it matches them against (testing's match.go), so the name
// goes in as printed. runOne and the native command build it once, here.
func testRunPattern(test string) string {
	levels := strings.Split(test, "/")
	for i, l := range levels {
		levels[i] = "^" + regexp.QuoteMeta(l) + "$"
	}
	return strings.Join(levels, "/")
}

// runOne runs one (test, seed) and classifies it: under faults, a failing or
// virtually hanging run that injected a fault is re-run with faults off
// (attribute); a non-pass run's trace is written (writeExecTrace, whose error
// is returned with the record).
func (x *execPlan) runOne(test string, seed uint64) (execRecord, error) {
	o := x.o
	ga := append([]string{}, x.base...)
	if test != "" {
		run := testRunPattern(test)
		if _, sub := splitRunPattern(x.userRun); sub != "" {
			run += "/" + sub // the user's subtest elements
		}
		ga = append(ga, "-test.run="+run)
	} else if x.userRun != "" {
		ga = append(ga, "-test.run="+x.userRun)
	}
	t0 := time.Now()
	// The seed's own arm: at its drawn rate when the run draws (drawsRate),
	// o.arm otherwise (an explicit rate or a plan applies to every seed).
	r, err := x.runT(displayName(test), execCrashMode(o), o.timeout, seed, ga, o.seedArm(seed), o.plan)
	if execRunHook != nil {
		execRunHook(r)
	}
	if err := planUntakenErr(r); err != nil {
		return execRecord{Test: displayName(test), Seed: seed}, err
	}
	oc := classify(x.marks, test, r, err, o.timeout.String(), o.watchdog.String())
	rec := execRecord{Test: displayName(test), Seed: seed, Class: oc.Class, Reason: oc.Reason, Skipped: oc.Skipped, WallNS: int64(time.Since(t0)), out: oc.Out.plain(), rawOut: oc.Out, Net: x.rep.Net, verdict: oc.Verdict, failedEarly: oc.FailedEarly, virtBase: x.listVirt, listMono: x.listMono}
	if rt := o.seedTune(seed).Rate; rt != "" && rt != "1" {
		rec.FaultRate = rt // named when it is not 1; an absent rate reads as 1
	}
	if o.whole {
		rec.virtBase = -1 // no listing run, so no per-test start (execRecord.virtBase)
		rec.listMono = 0  // and no TestMain baseline to subtract
	}
	// The faults a run injected: under a fault profile, and the crash
	// helper's crash-point under any profile, none included. A run that
	// injected none records the zero values (0, faultSummary(nil) = "", no
	// crash note). A failure that injected one, or ran under MANGOSIM_PLAN,
	// gets the faults-off baseline, which runs CrashOff. So does a
	// virtual-time timeout (err == nil): a test that hangs only because a
	// fault was injected is the faults' too (attribute). A wall timeout is
	// load dependent and keeps its class: err != nil there, so it runs no
	// baseline. No gate on the profile: with o.arm nil, o.plan is nil too
	// (planArm sets both), and a run with no fault and no plan changes
	// nothing here.
	var werr error
	if r != nil {
		rec.Knobs = knobsOf(r.Trace) // every seed, pass or fail: what package knob resolved
		rec.Pairs = coverage.Analyze(r.Trace).Pairs()
		rec.pairsWant = coverage.Wants(r.Trace)
		rec.FaultsInjected, rec.FaultKinds = len(r.OpFaults), faultSummary(r.OpFaults)
		rec.Setup, rec.SetupEnd, rec.SetupBreak = r.SetupCalls > 0, r.SetupHeld, r.SetupBreak
		rec.pendWait = r.MaxPendWait
		rec.monoReads = r.MaxMonoReads
		rec.capMonoReads = r.CapMonoReads
		rec.crash = crashNote(r)
		rec.unreached = unreachedPoints(o, r)
		if baselineWanted(oc.Class, err, len(r.OpFaults), o.plan != nil) {
			// The faulted run's own ending is what the spin-stall hint reads:
			// attribute overwrites Class and Reason with the baseline's
			// verdict below, so they are kept here first (execRecord).
			rec.faultCls, rec.faultReason = rec.Class, rec.Reason
			br, berr := x.runT(displayName(test)+" (faults-off baseline)", host.CrashOff, o.timeout, seed, ga, nil, nil)
			if execRunHook != nil {
				execRunHook(br)
			}
			attribute(&rec, test, rec.out, oc.Errs, r.OpFaults, classify(x.marks, test, br, berr, o.timeout.String(), o.watchdog.String()))
		}
		rec.VirtualNS, rec.TraceSHA256 = int64(r.VirtEnd), r.TraceHash
		rec.Emulated = r.Emulated
		if oc.Class != clsPass {
			werr = writeExecTrace(o, x.rep, x.wasmCopy, test, seed, ga, x.env, r, &rec)
		}
	} else {
		var st *host.StoppedError
		if errors.As(err, &st) {
			rec.pendWait, rec.stopVirt = st.MaxPendWait, int64(st.VirtNow)
			rec.monoReads = st.MaxMonoReads
			rec.capMonoReads = st.CapMonoReads
			rec.Setup, rec.SetupEnd, rec.SetupBreak = st.SetupCalls > 0, st.SetupHeld, st.SetupBreak
		}
	}
	return rec, werr
}

// ---- test flag patterns ----

// execArgs splits the go command's test flags: base keeps everything but
// -test.run, -test.v and -test.list, and adds -test.v=test2json for a guest
// whose testing marks a t.Error line (marks: only that mode marks it, so the
// memory-cap rule can tell a failure from a t.Log) or when go test -json
// asked for it (json, so its parser gets the frames), and -test.v=true
// otherwise (a Go 1.25/1.26 guest: plainOut is defined only for a stream
// that escapes marker bytes). The output is printed plain unless json.
func execArgs(args []string, marks errMarks) (base []string, run string, verbose bool, list string, json bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		takeVal := func() string {
			if hasVal {
				return val
			}
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch name {
		case "test.run":
			run = takeVal()
		case "test.list":
			list = takeVal()
		case "test.v":
			if !hasVal || val == "true" || val == "test2json" {
				verbose = true
			}
			json = json || val == "test2json"
		default:
			base = append(base, a)
		}
	}
	v := "true"
	if json || bool(marks) {
		v = "test2json"
	}
	return append(base, "-test.v="+v), run, verbose, list, json
}

// splitRunPattern splits a -test.run pattern at its first "/" that is outside
// brackets, parentheses and escapes (the testing package's splitRegexp rule):
// top selects the top-level tests, rest the subtests ("" when none).
func splitRunPattern(s string) (top, rest string) {
	cs, cp := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			cs++
		case ']':
			if cs--; cs < 0 {
				cs = 0
			}
		case '(':
			if cs == 0 {
				cp++
			}
		case ')':
			if cs == 0 {
				cp--
			}
		case '\\':
			i++
		case '/':
			if cs == 0 && cp == 0 {
				return s[:i], s[i+1:]
			}
		}
	}
	return s, ""
}

// checkRunPattern rejects a -test.run pattern that has 2 or more top-level
// alternatives (splitAlternatives: the testing package splits at every
// top-level "|", before or after a "/") when any of them has a top-level "/".
// exec lists with the pattern's first top-level element and runs each listed
// test with the rest as its subtest part, so "A|B/x" would run A/x as well as
// B/x, where go test runs all of A and only B/x, and "A/x|B" would never list
// B, or run it inside A's run under A's name. Silently under-testing is worse
// than refusing.
func checkRunPattern(s string) error {
	alts := splitAlternatives(s)
	if len(alts) < 2 {
		return nil
	}
	for _, a := range alts {
		if top, _ := splitRunPattern(a); len(top) < len(a) {
			return fmt.Errorf("-test.run=%q: a top-level \"|\" together with \"/\" is not supported (go test runs each alternative on its own, some as whole tests and some as subtests); use a separate -test.run per alternative, or MANGOSIM_WHOLE=1", s)
		}
	}
	return nil
}

// checkBenchFlag rejects a non-empty -test.bench in the per-test mode: exec
// lists no benchmarks and every per-test run carries the flag, so
// "-run '^$' -bench ." would run nothing and exit 0 where go test fails on a
// failing benchmark, and "-bench ." would run every benchmark inside each
// test's run and blame the test. An empty value runs no benchmark, as in the
// testing package.
func checkBenchFlag(base []string) error {
	if b, _ := testFlagValue(base, "test.bench"); b != "" {
		return fmt.Errorf("-test.bench=%q: benchmarks run only with MANGOSIM_WHOLE=1 (the per-test mode lists and judges tests, not benchmarks)", b)
	}
	return nil
}

// cwdModuleRoot is the module root of the working directory, as execPrepare
// names it for execEnvModule: the directory of the nearest go.mod above the
// cleaned working directory (execPackage), "" when there is none. A go test
// that ran this exec built the package under that spelling of the module.
func cwdModuleRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	modRoot, _, _ := execPackage(filepath.Clean(dir))
	return modRoot
}
