package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// ---- options, help and seeds ----

const execHelpFmt = `usage: mangosim exec <test.wasm> [-test.* flags]

Runs a wasip1 go test binary under the deterministic host. Meant for
	GOOS=wasip1 GOARCH=wasm go test -exec 'mangosim exec' ./...
Each test (from -test.list, less those -test.skip excludes) runs in its own
guest instance once per seed: virtual time, seeded random_get and scheduling,
the module root around the package copied onto the simulated disk at its real
path (snapshot at start; a symlink inside it is copied as what it points to,
and one is left out, with a warning, when it leads outside the module root,
into its .git, mangosim-out or .mangosim, or is broken or loops; node_modules
is not copied; a module over 256 MiB falls back to the package directory
alone, with a warning),
TMPDIR=/tmp on the simulated disk, and the time zone database ($ZONEINFO if it
names a readable zip file, else $GOROOT/lib/time/zoneinfo.zip, with a warning
if $ZONEINFO was set; a readable file that time's zip reader cannot load
every entry from is refused: not a zip archive, bytes before or after it, an
archive comment, compressed entries, or zip64 entries)
mounted at <GOROOT>/lib/time/zoneinfo.zip, where
the guest's runtime.GOROOT() fallback finds it (wasip1 Go has no system
zoneinfo, so time.LoadLocation needs it). The guest's environment is exactly
PWD=<the package directory>, TMPDIR=/tmp and HOME=/tmp, plus ZONEINFO for a
-trimpath binary that has a time zone database mounted (see below); nothing
from the host's environment is passed through.

Same seed, same trace, from any checkout or machine: that needs a test binary
without the checkout's path in it, and go test builds the binary, so build it
with -trimpath (eval "$(mangosim env)" sets it in GOFLAGS). For such a binary the
module root is at /mangosim/mod (PWD is /mangosim/mod/<the package directory
relative to the module root>), the time zone database
at /mangosim/zoneinfo.zip (ZONEINFO is set; runtime.GOROOT() is empty), and the
trace hashes of the same test and seed match across checkouts and hosts. Any
other binary keeps the host paths (the module root at its real path, the
package directory as PWD), so it gets a warning and its traces depend
on them.
mangosim replay of such a trace looks for the package in the current checkout (the
module around the working directory), not at the recorded host path.
Tests that locate fixtures with runtime.Caller(0) fail under mangosim env: with
-trimpath the file name is module-relative, not a directory on disk. A file
beside the package, though - the module root's testdata, a sibling package -
is on the disk now; open any fixture by a path relative to the package
(os.ReadFile("testdata/x.json"), os.ReadFile("../testdata/x.json")): go test
and mangosim exec run the test in its package directory. -trimpath=false in
GOFLAGS turns trimming off (then the binary holds host paths, with the
warning above).
go test passes no extra arguments, so options come from the environment.

options:

  MANGOSIM_SEEDS=a:b         seed range per test (default 1:5)
  MANGOSIM_FAULTS=PROFILE    seeded per-op faults, injected only inside a test's
                          window: from the testing package's "=== RUN " stdout
                          line to its "--- PASS/FAIL/SKIP" line (so not in
                          process init or after the test, e.g. TestMain
                          teardown). The host reads that text from the guest's
                          stdout; a guest that prints such a line itself moves
                          the window. A setup wrapped in crashtest.Setup (the
                          go.escoza.com/mangosim/mangosim/crashtest package)
                          holds the window closed while it runs, so the setup
                          takes no faults; see docs/exec.md#faults-after-setup.
                          Profiles:
%s  MANGOSIM_PLAN=FILE        replay an exact fault plan (a faults.json mangosim exec
                          wrote, or one mangosim shrink -exec wrote): its seed (unless
                          MANGOSIM_SEEDS is set), its profile's draws, its faults only
  MANGOSIM_TIMEOUT=DUR       wall-clock limit per (test, seed). On Linux a worker process
                          makes the runs without the loop checks and stops one at
                          its next host call past DUR; a guest that makes no host
                          call is killed DUR's grace later (a quarter of DUR, 2s
                          to 30s) and the package runs again with the checks
                          compiled, so a guest that spins is stopped too (default
                          60s). -test.timeout runs in virtual time and does not
                          fire on busy loops. The run that lists the tests (and
                          -test.list) is bounded by max(DUR, 5m) instead: it runs
                          init and TestMain, no test.
  MANGOSIM_OUT=DIR           report root: each package writes <DIR>/<package import path>, so
                          one MANGOSIM_OUT serves go test ./... (default <module root>/mangosim-out/exec).
                          An absolute path outside the package directory (which is copied
                          onto the simulated disk), or under a mangosim-out directory there:
                          go test runs mangosim exec in the package directory, so a relative
                          path would resolve there, not where you ran go test. Refused otherwise.
  MANGOSIM_J=N               parallel runs (default 1)
%s
  MANGOSIM_REPLAY=TRACE      replay one recorded (test, seed) instead (= mangosim replay TRACE)

experimental options (may change or be removed in any 0.x release):

  MANGOSIM_KEEP_DISK=DIR     with MANGOSIM_REPLAY: write the replayed seed's surviving files to
                          DIR (must not exist, or be empty): one directory per power loss, one
                          at the first t.Error or t.Fatal line (before the test's cleanup removes
                          its files), one at the end of the run, and MANIFEST.json last. Needs a
                          test binary built with Go 1.27 or newer; without MANGOSIM_REPLAY it is
                          an error (a seed range is not captured). Run it on one package with
                          go test -count=1 -exec 'mangosim exec'
  MANGOSIM_KEEP_DISK_MAX_MB=N  with MANGOSIM_KEEP_DISK: the most MiB the tree may take (default
                          1024); a tree over it is an error and has no MANIFEST.json
  MANGOSIM_SCHED=MODE        goroutine order of a test binary built with the sched set
                          (mangosim env -std ...,sched): random (default; a seeded
                          uniform pick at each dequeue), fifo (Go's order), or
                          pct:D with 0 <= D <= 16 (random per-goroutine priorities,
                          the highest runnable goroutine runs; D change points
                          each demote the goroutine about to run below the others;
                          reaches orders where one goroutine is overtaken by
                          several). The report's sched: line names it; a non-random
                          mode is recorded in the trace header, which replays use,
                          and a recording or plan with no sched entry is random. An
                          error for a binary without the set.
  MANGOSIM_FS=NAME          the filesystem profile of the test's disk: ext4 (default for
                          crash tests using crashtest; the measured kernel's writeback
                          timers, commit and full-disk rules), xfs (the same for xfs), or
                          posix (default for every other run; every ordering a power loss
                          may keep, stricter than any measured filesystem, which never
                          tore an unsynced append at every instant). Under ext4 and xfs
                          an fsync costs 1ms of virtual time. The crash helper's image
                          tears under it. Recorded in the trace header (disk) and in
                          every fault plan; a plan's entry wins and the environment may
                          only repeat it
  MANGOSIM_FAULT_RATE=X     multiply every probability of the profile (EIO, ENOSPC, slow,
                          drop, reset, loss, probe) by X >= 0, each clamped to 1; latencies
                          stay. The profile's rates are low (a test with a few disk
                          ops rarely sees a fault): 10 or 20 makes faults common.
                          Default: unset. Unset, every seed draws its own rate from
                          1, 0.3 and 0.1, one third each, a pure function of the seed,
                          so one seed range covers the rates a test may need;
                          MANGOSIM_FAULT_RATE=1 gives the old run. The rate a seed
                          ran at is recorded in the trace header and the plan, which
                          replays use; a seed that drew 1 records none (an absent rate
                          reads as 1, for ever). Needs a MANGOSIM_FAULTS profile other
                          than none.
  MANGOSIM_FAULTS_MIN=1      at least one fault in every test that does a faultable disk
                          op or TCP segment in its window (UDP is not forced): the
                          first eligible disk op (or TCP segment, if the profile has
                          net and it comes first) is faulted when nothing has been
                          injected by then. The seed picks the kind
                          (disk: EIO or ENOSPC; net: drop, reset or loss) and no random
                          draw is spent, so the rest of the run is the unforced
                          run's. Recorded as an ordinary fault in the plan (and
                          MANGOSIM_FAULTS_MIN=1 in its args), so replays are exact.
                          Tests with no eligible op still get none.
  MANGOSIM_NETCLOSE=linux    close host sockets as Linux does (default posix): a killed or
                          exiting process (a child of the test) sends FIN, or RST where
                          it left received data unread, instead of always RST; close()
                          with unread data sends RST; data for a closed socket gets RST.
                          A peer then reads EOF where it read ECONNRESET, which surfaces
                          "EOF means the message is complete" bugs. Not a fault: no
                          profile needed, the whole run uses it. Recorded in the trace
                          header and the plan, which replays use.
  MANGOSIM_WATCHDOG=DUR      the watchdog, off by default: DUR arms it. When
                          armed, a run whose one scheduler step (the guest
                          running without yielding control back, through
                          non-blocking host calls too) has held its OS thread's
                          CPU for DUR of wall time is stopped and classed
                          watchdog, ahead of MANGOSIM_TIMEOUT, even if the step
                          would have finished (a correct test that computes
                          longer than DUR without yielding fails; raise DUR or
                          unset it to turn the watchdog off, 0 = off). A guest
                          that blocks (or a box too starved for its thread to
                          run) never trips it; MANGOSIM_TIMEOUT stays the bound.
                          Recorded in the trace header, which replays use. An
                          armed watchdog needs the compiled checks, so it turns
                          the worker off too.
  MANGOSIM_TIMEOUT_PREEMPT=1 enforce MANGOSIM_TIMEOUT through the compiled loop checks in one
                          process, without the worker (slower on a loop-heavy
                          test): the way to turn the worker off
  MANGOSIM_VIRTUAL_LIMIT=DUR virtual-time limit per run (default 1h)
  MANGOSIM_CLOCK_CHARGE=DUR  mean virtual time charged to the test per clock read, e.g. 1us:
                          guest time moves during compute (default 0 = off). Recorded in
                          the trace header, which replays use.
  MANGOSIM_CLOCK_STEP=DUR    fixed virtual time added to every clock read (default 1ns,
                          0 = off): one read is later than the one before, so a guest
                          that compares two readings strictly (a time must be after the
                          last) sees them ordered. A guest that spins on the clock
                          still needs MANGOSIM_CLOCK_CHARGE. Recorded in the trace
                          header, which replays use; a header without it replays with
                          the step off, as it was recorded.
  MANGOSIM_CLOCK_PHASE=MODE  realtime clock start: none (default, %s in every
                          run) or seed (plus a per-seed phase in [0, %s); the monotonic
                          clock is unchanged). Recorded in the trace header, which replays use.
  MANGOSIM_CLOCK_EPOCH=TIME  realtime clock start, RFC3339 with whole seconds, e.g.
                          2026-12-01T00:00:00Z (default: %s; any offset is
                          read as that instant). For a test whose certificate or fixture is
                          not yet valid on %s (x509: certificate ... is not yet valid).
                          MANGOSIM_CLOCK_PHASE adds on top; the monotonic clock is unchanged.
                          Recorded in the trace header, which replays use.
  MANGOSIM_READ_LAT=DUR      mean virtual time of one disk read, e.g. 2ms (default 0 = off; reads
                          stay free, so a store's hot path keeps its cost). Recorded in the
                          trace header, which replays use.
  MANGOSIM_WRITE_LAT=DUR     mean virtual time of one disk write, e.g. 2ms (default 8us, the
                          measured p50 of the shape's 64 KiB write, 0 = off): one write of 2us
                          or more moves the clock past the next microsecond, so a store that
                          names files by the microsecond (examples/usname) no longer meets
                          its own name. Recorded in the trace header, which replays use.
  MANGOSIM_OP_LAT=DUR        mean virtual time of one metadata disk call (open, stat, readdir,
                          truncate, rename, unlink, mkdir), e.g. 2ms (default 2us, 0 = off; the
                          least value whose lowest draw is one microsecond, for the create that
                          follows each name). Recorded in the trace header, which replays use.
  MANGOSIM_SPIN_YIELD=DUR    after every 1024 host calls without a real block, the test blocks
                          for DUR of virtual time (0 to 1s, default 0 = off), so a loop of
                          non-blocking syscalls cannot freeze virtual time. Recorded in the
                          trace header, which replays use.
  MANGOSIM_WHOLE=1           run the whole binary per seed instead of each test
  MANGOSIM_CACHE=DIR         the compile cache (default <user cache dir>/mangosim/wazero): the
                          guest's compiled code is kept there across processes, so a go test
                          process after the first skips the multi-second compile. The same
                          setting sim.Run reads. "off" compiles in memory in every process.
                          A dir that cannot be opened, or whose entry for this binary fails
                          to load, is reported once and that process compiles in memory.
  MANGOSIM_CACHE_MAX=BYTES   the size cap of the compile cache per wazero version (default
                          2147483648): at most once a day, entries older than 7 days go, then
                          the oldest until the rest fit; the newest entry always stays. A
                          byte count of 1 or more; 0 or anything else is an error.
  MANGOSIM_DEMO_BUG=1        passed to the test binary when set (of the caller's variables,
                          only this and MANGOSIM_KNOBS reach the guest): the examples' switch
                          to their planted bug. Recorded in the trace header's env, which replays
                          use; a plan replay line repeats it.
  MANGOSIM_KNOBS=VALUE      passed to the test binary when set: a test's knob.Int
                          and knob.Choice calls (package mangosim/knob) give each
                          tunable its default under off, a value drawn from the
                          run's seed under draw, and a pinned name's value under a
                          list like draw,a=3 or a=3,b=2. Each drawn or pinned value
                          is one EV knob trace line. Recorded in the trace header's
                          env, which replays use; a plan replay line repeats it.
  MANGOSIM_NATIVE=N       run the native go test of every stable-fail test N times (1
                          to 10000): mangosim builds the package's test binary once
                          and runs the test N times with this machine's go tool (2
                          minutes of wall time per test, 5 per package), then prints
                          "failed X of N runs" under the test's row, with the
                          ready-to-paste native command. A build that fails natively,
                          no go tool or a limit spent first prints native: not run:
                          <reason> instead. The result never changes a class, a
                          roll-up, the exit code or a trace. Unset, the command
                          alone is printed.
  MANGOSIM_PAIRS_REQUIRE=1   fail the package (exit 1) when a test declared a
                          pair (mangosim.Want) that no seed reached; the summary
                          names each with a "pairs required:" line. Off by
                          default; a missing pair changes nothing.

Classes per (test, seed): pass, fail, fault-fail, timeout, watchdog,
inconclusive, unsupported(reason); per test: stable-pass, stable-fail, flaky,
fault-fail, timeout, watchdog, inconclusive, unsupported. Every non-pass seed
that finished (a watchdog or wall timeout leaves no trace) gets
<out>/<test>/<seed>/trace.txt with its header (the guest, the host and the Go
toolchain a replay checks them against, and the run's settings); its replay
command is printed.

Under faults, a failing (test, seed) that injected any fault is re-run with
faults off at the same seed. It is fault-fail when that baseline passes (the
record has the seed, faults.json with every injected fault, and a replay
command that reproduces it identically); a plain fail when the baseline fails
too, or when the baseline did not pass or fail (it is then not attributed to
the faults; never a pass). A fault-fail whose every t.Error/t.Fatal block
(subtests and every -test.count iteration included) names an injected error
(I/O error, no space left on
device, connection reset), that did not panic and that did not end inside the
test (log.Fatal, os.Exit: no verdict of its own) is tagged fault-surfaced (the
name may be on an indented continuation line of that message, as testify
prints it): the test's own check reported an injected error. The summary names
such a test, when its other seeds all passed, in one fault-surfaced line, not
one row each (report.json and report.md list them). Untagged, it failed some other way under faults (wrong data, a
panic) or the injected error was only logged (a logger line, or a message
that does not name it), so untagged does not by itself mean corrupted
state. mangosim shrink -exec TRACE minimises a fault-fail plan.

A run is unsupported only when the package imports a known-unsupported client
(docker) or the host itself ended the guest on an unimplemented WASI call
(os.Symlink: the host runs in strict mode and records the call out of
band, never in text) or tried to run a program that is not a wasm module
(exec.Command of a shell script or git on the simulated disk: unsupported(exec:
<path>)) before any --- FAIL or t.Error/t.Fatal output (file.go:N: lines; a recorded
failure makes it a fail, even with MANGOSIM_UNSUPPORTED_OK=1). A --- FAIL, or any other nonzero
exit (a panic after --- PASS, a fatal error, log.Fatal), is a fail. os/exec
in a binary built without the stdlib exec overlay fails inside the guest
without the host seeing it, and so does a dial in a binary built without the
stdlib net overlay (mangosim env), so they are fails. With the net overlay, a
dial outside the simulation (8.8.8.8:53) ends the run as unsupported
("net: dial 8.8.8.8:53").

os/exec: a test binary built with the standard-library exec overlay runs
exec.Command as a child guest of the same simulated node (same disk and
address, own pipes, exit code, Wait/Kill; the test binary is argv[0]
/mangosim/self.wasm, so the helper-process pattern exec.Command(os.Args[0],
"-test.run=TestHelperProcess") works). Build it with
    eval "$(mangosim env)" && go test -exec 'mangosim exec' ./...
(mangosim build applies the same overlay). A program on the simulated disk that is
not a wasm module is unsupported(exec: <path>); a name not on the disk is the
stock "executable file not found in $PATH" error. A binary built without the
overlay keeps failing in os/exec, and the report says "std overlay: none" with
this hint. report.json has std_sets.

An unsupported test could not be evaluated, so like an inconclusive one it is
never clean. The summary always gives the unsupported count and names (up to 20).

exit: 0 every test stable-pass; 1 any fail, flaky, fault-fail, timeout or
watchdog;
2 runner error, or an internal error of mangosim itself (a seed class "internal":
a Go panic in a host import, a failed module instantiation; it says nothing
about the test, and no MANGOSIM_*_OK excuses it, so it is 2 even with
MANGOSIM_FLAKY_OK=1 and MANGOSIM_INCONCLUSIVE_OK=1); 3 no failure but some seed
inconclusive or unsupported (0 instead when MANGOSIM_INCONCLUSIVE_OK=1 /
MANGOSIM_UNSUPPORTED_OK=1 excuse them; each excuses only seeds of its own
class, and MANGOSIM_FLAKY_OK never a timeout, watchdog, inconclusive or
unsupported seed of a flaky test). A fault-fail test tagged fault-surfaced
is exit 1 unless MANGOSIM_FAULT_SURFACED_OK=1 excuses it: that excuse covers
the fault-fail seeds of such a test and nothing else, never an untagged
fault-fail, a fail, a timeout or a watchdog seed, and it needs a
MANGOSIM_FAULTS profile.
With MANGOSIM_REPLAY the codes are mangosim replay's: 0 the seed now passes,
1 identical trace and the failure reproduced, 2 refused (the build or the
package directory differs) or an identical trace reproduced an internal
error ("internal error reproduced"), 3 the trace DIFFERS, there was none to compare
(the replay hit the wall timeout), or an identical trace reproduced an
unsupported or inconclusive run ("unsupported reproduced (not a failure)",
"inconclusive reproduced (not a failure)").
`

// clockPhaseBoundText formats host.ClockPhaseMax for CLI help ("180 days" when
// an exact multiple of 24h, otherwise its Go duration string).
func clockPhaseBoundText() string {
	const day = 24 * time.Hour
	if host.ClockPhaseMax%day == 0 {
		return fmt.Sprintf("%d days", host.ClockPhaseMax/day)
	}
	return host.ClockPhaseMax.String()
}

func execHelp() string {
	def := host.DefaultEpoch()
	defRFC := def.Format(time.RFC3339)
	return fmt.Sprintf(execHelpFmt, profileHelp(), excuseHelp(), defRFC, clockPhaseBoundText(), defRFC, def.Format(time.DateOnly))
}

// execOpts are mangosim exec's options, from the environment.
type execOpts struct {
	lo, hi      uint64              // the seed range per test, inclusive (MANGOSIM_SEEDS, default 1:5)
	faults      string              // the profile name
	profile     execProfile         // its rates
	tune        faultTune           // MANGOSIM_FAULT_RATE, MANGOSIM_FAULTS_MIN
	arm         *host.Arm           // nil: no faults
	plan        *host.Plan          // time-based D2 faults of MANGOSIM_PLAN (host.Config.Plan)
	fullPlan    *host.Plan          // MANGOSIM_PLAN as read
	planFile    string              // the MANGOSIM_PLAN file (or MANGOSIM_FAULTS, when its value is not a profile name), absolute; "" without a plan
	planNote    host.PlanNote       // MANGOSIM_PLAN's note (host.ParsePlan): how a run of a plan older than this host writes differs; execPrepare prints it once the binary is accepted. "" = none
	timeout     time.Duration       // MANGOSIM_TIMEOUT: wall-clock limit per (test, seed) (default 60s)
	vlimit      time.Duration       // MANGOSIM_VIRTUAL_LIMIT: the run's virtual-time limit (default 1h)
	watchdog    time.Duration       // MANGOSIM_WATCHDOG (the D4 watchdog), 0 = off; set into host.Config.Watchdog by hostConfig
	clockCharge time.Duration       // MANGOSIM_CLOCK_CHARGE, 0 = off
	clockStep   time.Duration       // MANGOSIM_CLOCK_STEP: virtual ns added per clock read; unset = execClockStepDefault, 0 = off
	clockPhase  host.ClockPhaseMode // MANGOSIM_CLOCK_PHASE, host.ClockPhaseNone = off
	epoch       time.Time           // MANGOSIM_CLOCK_EPOCH, the realtime start; zero time = unset (host.DefaultEpoch())
	readLat     time.Duration       // MANGOSIM_READ_LAT: mean virtual time of one disk read; 0 = off (no default)
	writeLat    time.Duration       // MANGOSIM_WRITE_LAT: mean virtual time of one disk write; unset = execWriteLatDefault, 0 = off
	opLat       time.Duration       // MANGOSIM_OP_LAT: mean virtual time of one metadata disk call; unset = execOpLatDefault, 0 = off
	spinYield   time.Duration       // MANGOSIM_SPIN_YIELD, 0 = off
	out         string              // MANGOSIM_OUT: the report root; "" = execOutDir's default
	whole       bool                // MANGOSIM_WHOLE=1: run the whole binary per seed, not each test
	jobs        int                 // MANGOSIM_J: parallel runs (default 1)
	excused     map[string]bool     // the MANGOSIM_*_OK excuses that are set (setExcuses), by the class each excuses (execExcuses); nil or an absent class = not excused, so the class fails the package
	sched       string              // MANGOSIM_SCHED; resolveSched fills "" for a sched binary (random, fresh or under a plan), and a binary without the set keeps ""
	knobs       string              // MANGOSIM_KNOBS this run passes to the guest: the environment's value, or the plan's pins when it has them (setKnobs)
	fs          disk.FSProfile      // MANGOSIM_FS (execFSEnv), or the plan's: the run's disk.Model FS; zero = posix, filled by resolveFS with fsDefault when !fsSet
	fsSet       bool                // whether MANGOSIM_FS or MANGOSIM_PLAN fixed fs (setFS); false = resolveFS applies fsDefault
	fsDefault   disk.FSProfile      // default FS profile for this run kind (resolveFS): execCrashFSDefault (ext4) for a crash binary, posix (zero) otherwise; faultsLabel names fs when fs != fsDefault
	pairsReq    bool                // MANGOSIM_PAIRS_REQUIRE=1: a test's missing pair (declared, never reached) fails the package (execExit)
	native      int                 // MANGOSIM_NATIVE: run each eligible stable-fail test's native go test this many times (1 to nativeMaxRuns); 0 = off, print the command alone
}

// execWatchdogDefault is MANGOSIM_WATCHDOG's default, the D4 watchdog: off. The
// knob is the wall time one scheduler step may hold its thread's CPU before
// the run is stopped and classed watchdog (host.Config.Watchdog); 0 leaves
// every class, report and trace exactly as a run without the knob (R2). A
// correct test that computes longer than a non-zero window without yielding
// is stopped and classed watchdog even though it would have finished, which
// is why the default is off: with it on by default such a test would fail
// (review r1 BLOCKING 1); MANGOSIM_TIMEOUT stays the default bound.
const execWatchdogDefault = 0

// execClockStepDefault is MANGOSIM_CLOCK_STEP's default: a fixed advance of
// 1ns per clock read, on — the clock-fidelity design's option (ii), as a
// reading offset. It is the least step that makes one read later than the
// one before, so a guest comparing two readings strictly (a block time must
// be after the last) sees them ordered, and a ratio between two spans stays
// a property of the code, not of a seed: no draw, no stream. 0 turns it off
// (the frozen clock every release before this one recorded); the trace
// header names the step only when it is on, and the replay reader reads an
// absent key as 0, so a trace recorded before this default replays exactly
// as it was recorded. The host's own default stays 0 (host.Config.ClockStep),
// so raftsim, sweep and bench keep replaying their pins byte for byte.
const execClockStepDefault = time.Nanosecond

// execWriteLatDefault and execOpLatDefault are MANGOSIM_WRITE_LAT's and
// MANGOSIM_OP_LAT's defaults. They fix the microsecond-name shape
// (examples/usname, clock-fidelity design section 7): a store that names a
// file by time.Now().UnixNano()/1000 and creates it with O_EXCL met its own
// name again under exec, because the create and the write between two names
// cost nothing; with one call whose lowest draw is a microsecond or more
// between two reads (a latency draw is uniform in [x/2, 3x/2) of the value,
// the host's callDelay) the next name is in a later microsecond on every
// seed, where a 1us value leaves it a per-seed chance
// (examples/usname/README.md's table). execOpLatDefault is that least value,
// 2us. execWriteLatDefault is the bench's write p50 raised from it, 8us: the
// shape's write (64 KiB, one write) measured 7.65-8.20us p50 across three
// runs of the section 7.2 bench (box pg, AMD Ryzen 7 8845HS, the job dir on
// btrfs over /dev/loop0; provisional until a bench box is named), and the
// plan's rule raises a default to the bench's p50 when that is higher — the
// pooled metadata calls' p50, 0.99-1.16us, stays under 2us, so the
// metadata-call default keeps the least value. MANGOSIM_READ_LAT keeps no
// default: the shape needs no read, and every read is on the store's hot
// path. 0 turns either off (the frozen-disk run every release before this
// one recorded); the trace header records a key only when the value is on,
// and the replay reader reads an absent key as 0, so a trace recorded
// before this default replays exactly as it was recorded. The host's own
// defaults stay 0 (host.Config.Disk), so raftsim, sweep and bench keep
// replaying their pins byte for byte.
const (
	execWriteLatDefault = 8 * time.Microsecond
	execOpLatDefault    = 2 * time.Microsecond
)

// execListTimeout is the least wall-clock budget of the run that lists a
// package's tests (-test.list, before any test runs). MANGOSIM_TIMEOUT is a
// per-(test, seed) budget, often set short on purpose so that a spinning test
// times out; it must not decide whether the listing finishes, and under heavy
// load a 3s budget did not (the listing run took 3.3s).
const execListTimeout = 5 * time.Minute

// listTimeout is the wall-clock bound of the listing run: execListTimeout, or
// MANGOSIM_TIMEOUT when that is larger.
func (o *execOpts) listTimeout() time.Duration { return max(o.timeout, execListTimeout) }

func execOptions(getenv func(string) string) (*execOpts, error) {
	o := &execOpts{lo: 1, hi: 5, faults: "none", timeout: 60 * time.Second, vlimit: time.Hour, watchdog: execWatchdogDefault, clockStep: execClockStepDefault, writeLat: execWriteLatDefault, opLat: execOpLatDefault, jobs: 1}
	if s := getenv("MANGOSIM_SEEDS"); s != "" {
		lo, hi, err := parseExecSeeds(s)
		if err != nil {
			return nil, fmt.Errorf("MANGOSIM_SEEDS=%q: %w", s, err)
		}
		o.lo, o.hi = lo, hi
	}
	for _, d := range []struct {
		env string         // the environment variable's name
		v   *time.Duration // the option field it sets; the duration must be positive
	}{{"MANGOSIM_TIMEOUT", &o.timeout}, {"MANGOSIM_VIRTUAL_LIMIT", &o.vlimit}} {
		if s := getenv(d.env); s != "" {
			v, err := time.ParseDuration(s)
			if err != nil || v <= 0 {
				return nil, fmt.Errorf("%s=%q: want a positive duration", d.env, s)
			}
			*d.v = v
		}
	}
	wd, err := execWatchdogOpt(getenv)
	if err != nil {
		return nil, err
	}
	o.watchdog = wd
	if s := getenv("MANGOSIM_CLOCK_CHARGE"); s != "" {
		v, err := time.ParseDuration(s)
		if err != nil || v < 0 {
			return nil, fmt.Errorf("MANGOSIM_CLOCK_CHARGE=%q: want a duration >= 0 (0 = off)", s)
		}
		o.clockCharge = v
	}
	if s := getenv("MANGOSIM_CLOCK_STEP"); s != "" {
		v, err := time.ParseDuration(s)
		if err != nil || v < 0 {
			return nil, fmt.Errorf("MANGOSIM_CLOCK_STEP=%q: want a duration >= 0 (0 = off)", s)
		}
		o.clockStep = v
	}
	if s := getenv("MANGOSIM_CLOCK_PHASE"); s != "" {
		v, err := host.ParseClockPhase(s)
		if err != nil {
			return nil, fmt.Errorf("MANGOSIM_CLOCK_PHASE=%q: %v", s, err)
		}
		o.clockPhase = v
	}
	if s := getenv("MANGOSIM_CLOCK_EPOCH"); s != "" {
		v, err := parseClockEpoch(s)
		if err != nil {
			return nil, fmt.Errorf("MANGOSIM_CLOCK_EPOCH=%q: %v", s, err)
		}
		o.epoch = v
	}
	for _, d := range []struct {
		env string         // the environment variable's name
		v   *time.Duration // its option field; 0 = off
	}{{"MANGOSIM_READ_LAT", &o.readLat}, {"MANGOSIM_WRITE_LAT", &o.writeLat}, {"MANGOSIM_OP_LAT", &o.opLat}} {
		if s := getenv(d.env); s != "" {
			v, err := time.ParseDuration(s)
			if err != nil || v < 0 {
				return nil, fmt.Errorf("%s=%q: want a duration >= 0 (0 = off)", d.env, s)
			}
			*d.v = v
		}
	}
	if s := getenv("MANGOSIM_SPIN_YIELD"); s != "" {
		v, err := time.ParseDuration(s)
		if err != nil || v < 0 || v > host.SpinYieldMax {
			return nil, fmt.Errorf("MANGOSIM_SPIN_YIELD=%q: want a duration from 0 (off) to %v", s, host.SpinYieldMax)
		}
		o.spinYield = v
	}
	if err := o.setFaults(getenv("MANGOSIM_FAULTS"), getenv("MANGOSIM_PLAN"), getenv("MANGOSIM_SEEDS") != "", getenv("MANGOSIM_FAULT_RATE"), getenv("MANGOSIM_FAULTS_MIN"), getenv("MANGOSIM_NETCLOSE")); err != nil {
		return nil, err
	}
	o.out = getenv("MANGOSIM_OUT")
	o.whole = getenv("MANGOSIM_WHOLE") == "1"
	if err := o.setExcuses(getenv); err != nil {
		return nil, err
	}
	if err := o.setFS(getenv(execFSEnv)); err != nil {
		return nil, err
	}
	if err := o.setSched(getenv("MANGOSIM_SCHED")); err != nil {
		return nil, err
	}
	if err := o.setKnobs(getenv(knobsEnv)); err != nil {
		return nil, err
	}
	switch s := getenv("MANGOSIM_PAIRS_REQUIRE"); s {
	case "1":
		o.pairsReq = true
	case "", "0":
	default:
		return nil, fmt.Errorf("MANGOSIM_PAIRS_REQUIRE=%q: want 1 (or 0/unset)", s)
	}
	if s := getenv("MANGOSIM_NATIVE"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > nativeMaxRuns {
			return nil, fmt.Errorf("MANGOSIM_NATIVE=%q: want an integer from 1 to %d (unset = off)", s, nativeMaxRuns)
		}
		o.native = n
	}
	if s := getenv("MANGOSIM_J"); s != "" {
		j, err := strconv.Atoi(s)
		if err != nil || j < 1 {
			return nil, fmt.Errorf("MANGOSIM_J=%q: want a positive integer", s)
		}
		o.jobs = j
	}
	return o, nil
}

// execMaxSeeds is the most seeds MANGOSIM_SEEDS may name per test.
const execMaxSeeds = 1 << 31

// execWatchdogOpt is MANGOSIM_WATCHDOG parsed once, for both readers at the
// edge (R3): execOptions, and the supervisor's own decision, which needs the
// knob before any option is built (newExecSup). Unset is 0, off; anything
// but a duration >= 0 is refused.
func execWatchdogOpt(getenv func(string) string) (time.Duration, error) {
	s := getenv("MANGOSIM_WATCHDOG")
	if s == "" {
		return 0, nil
	}
	v, err := time.ParseDuration(s)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("MANGOSIM_WATCHDOG=%q: want a duration >= 0 (0 = off)", s)
	}
	return v, nil
}

// parseExecSeeds parses MANGOSIM_SEEDS: exactly a:b, two decimal numbers with
// a <= b and at most execMaxSeeds seeds. fmt.Sscanf("%d:%d") stopped at the
// first non-digit, so "1:1e3" ran seed 1 alone; and a range ending at the
// largest uint64 never ended (the seed loop wrapped).
func parseExecSeeds(s string) (lo, hi uint64, err error) {
	a, b, ok := strings.Cut(s, ":")
	lo, err1 := strconv.ParseUint(a, 10, 64)
	hi, err2 := strconv.ParseUint(b, 10, 64)
	switch {
	case !ok || err1 != nil || err2 != nil || hi < lo:
		return 0, 0, fmt.Errorf("want a:b with a <= b")
	case hi-lo >= execMaxSeeds:
		return 0, 0, fmt.Errorf("want at most %d seeds", uint64(execMaxSeeds))
	}
	return lo, hi, nil
}

// clockEpochForm is how a trace header records MANGOSIM_CLOCK_EPOCH
// (writeExecTrace) and the only spelling headerClockEpoch reads back: one
// instant has one form, so a replay compares like with like.
const clockEpochForm = time.RFC3339

// clockEpochExample is the value the parse error shows: RFC3339, UTC, whole
// seconds, in the window.
const clockEpochExample = "2026-12-01T00:00:00Z"

// parseClockEpoch parses MANGOSIM_CLOCK_EPOCH and the trace header's
// clock_epoch (Header.Exec["clock_epoch"]): RFC3339 with any offset, whole
// seconds, within host's window [host.EpochMin, host.EpochMax), returned in
// UTC whatever offset it was written with. execOptions and headerClockEpoch
// share this one parse (R3), so what a test exercises is the parse both the
// run and the replay really use. The caller names the variable: the error
// says only what the value must be.
func parseClockEpoch(s string) (time.Time, error) {
	t, err := time.Parse(clockEpochForm, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("want RFC3339, e.g. %s", clockEpochExample)
	}
	// RFC3339 has no "." or "," elsewhere, and Go's parse takes a fraction after
	// the seconds even when the layout has none (either separator), so a zero
	// fraction (.000Z) would otherwise pass as a second spelling of the second.
	if t.Nanosecond() != 0 || strings.ContainsAny(s, ".,") {
		return time.Time{}, fmt.Errorf("want whole seconds, e.g. %s", clockEpochExample)
	}
	if t.Before(host.EpochMin) || !t.Before(host.EpochMax) {
		return time.Time{}, fmt.Errorf("want a time in [%s, %s)", host.EpochMin.Format(clockEpochForm), host.EpochMax.Format(clockEpochForm))
	}
	return t.UTC(), nil
}
