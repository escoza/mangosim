package main

// mangosim shrink -exec TRACE: minimise the fault plan of a mangosim exec
// fault-fail (or any failing faulted run) with the D2 shrinker, keeping the
// same failing assertion.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// execRun is one recorded mangosim exec (test, seed) set up for re-running
// with other faults: the header's build, package directory, limits and
// profile.
type execRun struct {
	h     host.Header  // the trace's exec header (Seed, Args, Exec[...])
	wasm  []byte       // the run's test binary, read from the recorded path or -wasm
	mod   *host.Module // wasm loaded once (host.Load): what the header check, the first compile and every re-run take; never hashed again
	tap   host.DiskTap // observation only: replay -keep-disk reads the run's disks; nil elsewhere
	marks errMarks     // guestErrMarks(wasm): classify's mark rule for every re-run; false = the plain rule (fail closed)
	mount *execMount   // the package directory matched to the trace's mount sha256
	// comp is the Compiler every re-run and the first compile use
	// (compilerForEnv: the MANGOSIM_CACHE rule, as the recording exec did, so
	// a replay or shrink on a warm dir loads the entry exec wrote); never nil,
	// execHostConfig refuses nil.
	comp *host.Compiler
	// fast is comp.FastErrModule(mod) == nil: whether the runs take the Fast path.
	fast bool
	// zoneinfo is the time zone database file resolveExecMount matched (the
	// recorded one when the current $ZONEINFO or $GOROOT database differs),
	// absolute whatever form its source took, "" when the mount has none.
	zoneinfo    string
	dir         string              // the package directory the mount was taken from (not the recorded one for a trimpath trace)
	vlimit      time.Duration       // Header.Exec["virtual_limit"]: the virtual-time stop
	timeout     time.Duration       // Header.Exec["timeout"]: the run's wall deadline
	tune        faultTune           // the header's fault knobs (fault_rate, faults_min, netclose)
	clockCharge time.Duration       // Header.Exec["clock_charge"], 0 when absent
	clockStep   time.Duration       // Header.Exec["clock_step"], virtual ns per read; 0 when absent (the frozen clock; an old trace replays as recorded)
	clockPhase  host.ClockPhaseMode // Header.Exec["clock_phase"], host.ClockPhaseNone when absent (an old trace replays as recorded)
	epoch       time.Time           // Header.Exec["clock_epoch"], the zero time when absent (the constant epoch; an old trace replays as recorded)
	readLat     time.Duration       // Header.Exec["read_lat"], 0 when absent
	writeLat    time.Duration       // Header.Exec["write_lat"], 0 when absent
	opLat       time.Duration       // Header.Exec["op_lat"], 0 when absent
	spinYield   time.Duration       // Header.Exec["spinyield"], 0 when absent
	watchdog    time.Duration       // Header.Exec["watchdog"] (the D4 watchdog), 0 = off (also when absent: an old trace recorded the watchdog off, and replays as it was recorded)
	prof        execProfile         // the header's profile, its FsyncErr set to model's
	model       disk.Model          // execReplayModel: the recorded disk model
	argv0       string              // execSelf of the wasm: host.SelfExe for a binary built with the exec set
	files       []host.File         // the mount, plus execSelf's marker
	sched       string              // Exec["sched"]: MANGOSIM_SCHED when it was not the default
	// crash is the run's recorded crash helper mode (headerCrashMode): what a
	// replay of the recorded run carries (replayRun passes it to run, with the
	// header's own plan); a shrink run of a candidate plan carries CrashPlan.
	crash host.CrashMode
	// pinKnobs makes every re-run use the plan's MANGOSIM_KNOBS pins in place
	// of the recorded environment's value (withPlanKnobs). Only shrink -exec
	// sets it: its runs are candidate plans of the recorded run, so they must
	// resolve the recorded knob values whatever the environment says. A
	// replay of the recorded trace leaves it false and runs the header's
	// environment as recorded.
	pinKnobs bool
	// hostWarn is the warning line printed once before the run when the
	// trace's host identity could not be verified (host.HostUnverifiable under
	// execHostWarn); "" = host matched, no warning and no verdict note.
	hostWarn string
}

// headerCrashMode parses the trace header's crash helper mode
// (Header.Exec["crash"], which writeExecTrace records only when it is not
// the default): absent is host.CrashSeeded, the mode of every exec test run
// without a plan, and a present value must be the name of a mode
// (host.CrashMode.String: off, seeded or plan); anything else is refused
// (fail closed), so a replay never draws a crash the recording did not.
func headerCrashMode(h host.Header) (host.CrashMode, error) {
	s, ok := h.Exec["crash"]
	if !ok {
		return host.CrashSeeded, nil
	}
	for _, m := range []host.CrashMode{host.CrashOff, host.CrashSeeded, host.CrashPlan} {
		if s == m.String() {
			return m, nil
		}
	}
	return host.CrashUnset, fmt.Errorf("crash %q: want off, seeded or plan", s)
}

// headerSched parses the trace header's goroutine order
// (Header.Exec["sched"], which writeExecTrace records only when it is not
// host.SchedRandom): absent or "" is host.SchedRandom, the mode of every
// recording without a sched entry, and a present value must be one
// host.ParseSched accepts (fifo, random or pct:<d>); anything else is refused
// (fail closed), so a replay never runs under an order the recording did not.
// An explicit "random" is returned as written: the header reader keeps what it
// read, and only resolveSched's absent-means-random rule for plans fills a
// default (R3: one reader per header key).
func headerSched(h host.Header) (string, error) {
	s := h.Exec["sched"]
	if _, err := host.ParseSched(s); err != nil {
		return "", err
	}
	return s, nil
}

// headerWatchdog parses the trace header's watchdog (Header.Exec["watchdog"],
// the D4 knob): absent is 0 (off — a trace recorded before the knob existed
// replays with the watchdog off, as it was recorded), and a present value must
// be a duration >= 0 (0 = off, fail closed). loadExecRun and the watchdog
// twins share this one parse, so what the tests exercise is the parse the
// re-run side really uses, not a copy of it.
func headerWatchdog(h host.Header) (time.Duration, error) {
	s := h.Exec["watchdog"]
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("watchdog %q: want a duration >= 0 (0 = off)", s)
	}
	return d, nil
}

// headerNetClose parses the trace header's net-close mode
// (Header.Exec["net_close"], the D10 knob): absent is posix (a trace recorded
// before the knob existed replays with the pre-netclose close model, as it
// was recorded), and a present value must be a mode the env knob's own parse
// accepts, so the header and MANGOSIM_NETCLOSE share one spelling and one
// refusal. loadExecRun and the net-close twins share this one parse, so what
// the tests exercise is the parse the re-run side really uses, not a copy of
// it.
func headerNetClose(h host.Header) (host.CloseMode, error) {
	return parseNetClose(h.Exec["net_close"])
}

// headerClockStep parses the trace header's clock step
// (Header.Exec["clock_step"], MANGOSIM_CLOCK_STEP): absent is 0 (off — a
// trace recorded before the step's default existed, or with the step off,
// replays with the frozen clock, as it was recorded), and a present value
// must be a positive duration (the writer records one only when the step is
// on; fail closed: 0, a negative one and garbage are refused). loadExecRun
// and the env knob share this one parse, so what the tests exercise is the
// parse the re-run side really uses, not a copy of it.
func headerClockStep(h host.Header) (time.Duration, error) {
	s := h.Exec["clock_step"]
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("clock_step %q: want a positive duration (0 = off, absent)", s)
	}
	return d, nil
}

// headerClockEpoch parses the trace header's clock epoch
// (Header.Exec["clock_epoch"], MANGOSIM_CLOCK_EPOCH): absent is the zero time
// (unset: a trace recorded before the knob existed, or without it, replays at
// the constant epoch, as it was recorded), and a present value must be what
// the writer records, the one UTC spelling of parseClockEpoch (writeExecTrace
// writes clockEpochForm; fail closed: another spelling of the same instant, a
// fractional second, a date outside the window, an empty value or garbage is
// refused). loadExecRun and the env knob share this one parse, so what the
// tests exercise is the parse the re-run side really uses, not a copy of it.
func headerClockEpoch(h host.Header) (time.Time, error) {
	s, ok := h.Exec["clock_epoch"]
	if !ok {
		return time.Time{}, nil
	}
	t, err := parseClockEpoch(s)
	if err != nil || t.Format(clockEpochForm) != s {
		return time.Time{}, fmt.Errorf("clock_epoch %q: want RFC3339 in UTC with whole seconds, e.g. %s", s, clockEpochExample)
	}
	return t, nil
}

// headerCallLat parses the trace header's disk-call latencies
// (Header.Exec["read_lat"/"write_lat"/"op_lat"], the L1 knobs): absent is 0
// (off — a trace recorded before the knobs existed replays with them off, as
// it was recorded), and a present value must be a positive duration (the
// writer records one only when > 0; fail closed). loadExecRun uses this one
// parse, so what the tests exercise is the parse the re-run side really
// uses, not a copy of it.
func headerCallLat(h host.Header) (read, write, op time.Duration, err error) {
	for _, d := range []struct {
		key string         // the header key's name
		v   *time.Duration // its latency; 0 = off
	}{{"read_lat", &read}, {"write_lat", &write}, {"op_lat", &op}} {
		if s := h.Exec[d.key]; s != "" {
			v, e := time.ParseDuration(s)
			if e != nil || v <= 0 {
				return 0, 0, 0, fmt.Errorf("%s %q: want a positive duration", d.key, s)
			}
			*d.v = v
		}
	}
	return read, write, op, nil
}

// execHostPolicy selects how loadExecRunZone handles a trace header whose host
// identity cannot be checked (host.HostUnverifiable). Its zero value is no
// policy: loadExecRunZone refuses it (fail closed, R1, R22), so no caller can
// omit the choice.
type execHostPolicy uint8

const (
	// execHostWarn lets an unverifiable host go ahead with a warning on stderr
	// and a note on the verdict line; a provably different host
	// (host.HostDiffers) and any Go, guest, fork or disk mismatch are still
	// refused.
	execHostWarn execHostPolicy = iota + 1 // 0 is the zero policy, refused
	// execHostStrict refuses an unverifiable host too (-strict-host).
	execHostStrict
)

// execHostPolicyOf maps a -strict-host boolean to an execHostPolicy.
func execHostPolicyOf(strict bool) execHostPolicy {
	if strict {
		return execHostStrict
	}
	return execHostWarn
}

// printHostWarn prints warn once on stderr (through termSafe) when non-empty
// and returns host.ReplayHostUnverifiableNote ("" when warn is empty).
func printHostWarn(warn string, stderr io.Writer) string {
	if warn == "" {
		return ""
	}
	fmt.Fprintln(stderr, termSafe(warn))
	return host.ReplayHostUnverifiableNote
}

// loadExecRun checks a trace's header against the build under policy (a
// provably different host, Go toolchain, guest, fork or disk model is always
// refused; an unverifiable host goes ahead under execHostWarn with a warning
// and verdict note, and is refused under execHostStrict) and the package
// directory (refusing a mismatch, as mangosim replay does). dirPath is replay's
// -dir ("" = no flag): given, it is the only package directory tried, still
// accepted only when its mount hashes to the trace's. allowBuild lets
// resolveExecWasm rebuild the test binary when no candidate has the trace's
// guest_sha256 (execBuildWasm; replay's, shrink's and report's -no-build
// turn it off).
func loadExecRun(file string, h host.Header, wasmPath, dirPath string, policy execHostPolicy, allowBuild bool, stderr io.Writer) (*execRun, error) {
	return loadExecRunZone(file, h, wasmPath, dirPath, "", policy, os.Getenv, allowBuild, stderr)
}

// loadExecRunBundle is loadExecRunZone on the process environment: the one
// place a report bundle replay (bundle.go reads no environment itself) gets
// MANGOSIM_CACHE from. A bundle replays its own test.wasm alone (replayBundle
// names it), so it never rebuilds.
func loadExecRunBundle(file string, h host.Header, wasmPath, dirPath, zoneFirst string, policy execHostPolicy, stderr io.Writer) (*execRun, error) {
	return loadExecRunZone(file, h, wasmPath, dirPath, zoneFirst, policy, os.Getenv, false, stderr)
}

// errBuildDiffers is wrapped by loadExecRun's refusal of a trace whose build
// (guest, host, Go toolchain, fork or disk model: Header.Diff) is not this
// one, so a caller can tell that refusal from a mount or header refusal
// (errors.Is).
var errBuildDiffers = errors.New("the build differs from the one that wrote it")

// loadExecRunZone is loadExecRun with zoneFirst, a time zone database file
// tried before every other candidate when the mount is matched ("" = the
// bundle file next to file, execZoneBeside): a report bundle's own copy, so
// the database on the replaying machine does not decide the mount hash. The
// guest is found by its sha256 among execWasmCandidates (resolveExecWasm), so
// a copied out dir replays without the recorded path; the package directory is
// found among execDirCandidates, where dirPath (-dir) alone when given. The
// re-runs' Compiler comes from MANGOSIM_CACHE through getenv (compilerForEnv,
// the rule the recording exec followed), and the guest's first compile is made
// here, after every refusal (execFirstCompile: on stderr, a dir cache that
// fails it is reported and the re-runs compile in memory). allowBuild lets
// resolveExecWasm rebuild the test binary (execBuildWasm) when no candidate
// has the trace's guest_sha256; a bundle replay never does (loadExecRunBundle).
func loadExecRunZone(file string, h host.Header, wasmPath, dirPath, zoneFirst string, policy execHostPolicy, getenv func(string) string, allowBuild bool, stderr io.Writer) (*execRun, error) {
	if policy != execHostWarn && policy != execHostStrict {
		return nil, fmt.Errorf("host policy: unset or unknown exec host policy %d (pass execHostWarn or execHostStrict)", policy)
	}
	model, err := execReplayModel(h)
	if err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	mod, wasm, wasmFile, err := resolveExecWasm(file, h, wasmPath, dirPath, model, allowBuild, stderr)
	if err != nil {
		return nil, err
	}
	got := host.NewModuleHeader(mod, h.Seed, h.Args, model)
	var d []string
	var hostWarn string
	if policy == execHostStrict {
		d = h.Diff(got)
	} else {
		var unver string
		d, unver = h.DiffBuild(got)
		if len(d) == 0 && unver != "" {
			hostWarn = host.ReplayHostUnverifiableWarning(file, unver)
		}
	}
	if len(d) > 0 {
		return nil, fmt.Errorf("refusing to replay %s (seed %d): %w\n  %s", file, h.Seed, errBuildDiffers, strings.Join(d, "\n  "))
	}
	dir, zoneinfo, mount, err := resolveExecMountZone(file, h, os.Getenv, zoneFirst, dirPath)
	if err != nil {
		return nil, err
	}
	vlimit, err1 := time.ParseDuration(h.Exec["virtual_limit"])
	timeout, err2 := time.ParseDuration(h.Exec["timeout"])
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("bad exec header in %s", file)
	}
	prof, ok := execProfiles[h.Exec["faults"]]
	if !ok {
		return nil, fmt.Errorf("%s: unknown fault profile %q (written by another mangosim)", file, h.Exec["faults"])
	}
	prof.Disk.FsyncErr = model.FsyncErr // the recorded model, not the profile table's
	tune := faultTune{Rate: h.Exec["fault_rate"], Min: h.Exec["faults_min"] == "1"}
	if _, err := newArm(prof, tune, nil); err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	if tune.Close, err = headerNetClose(h); err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	var clockCharge time.Duration
	if s := h.Exec["clock_charge"]; s != "" {
		if clockCharge, err = time.ParseDuration(s); err != nil || clockCharge <= 0 {
			return nil, fmt.Errorf("%s: bad exec header: clock_charge %q: want a positive duration", file, s)
		}
	}
	var readLat, writeLat, opLat time.Duration
	if readLat, writeLat, opLat, err = headerCallLat(h); err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	clockStep, err := headerClockStep(h)
	if err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	clockPhase := host.ClockPhaseNone
	if s, ok := h.Exec["clock_phase"]; ok {
		if clockPhase, err = host.ParseClockPhase(s); err != nil || clockPhase == host.ClockPhaseNone {
			return nil, fmt.Errorf("%s: bad exec header: clock_phase %q: want seed", file, s)
		}
	}
	epoch, err := headerClockEpoch(h)
	if err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	var spinYield time.Duration
	if s := h.Exec["spinyield"]; s != "" {
		if spinYield, err = time.ParseDuration(s); err != nil || spinYield <= 0 || spinYield > host.SpinYieldMax {
			return nil, fmt.Errorf("%s: bad exec header: spinyield %q: want a duration in (0, %v]", file, s, host.SpinYieldMax)
		}
	}
	watchdog, err := headerWatchdog(h)
	if err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	sched, err := headerSched(h)
	if err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	crash, err := headerCrashMode(h)
	if err != nil {
		return nil, fmt.Errorf("%s: bad exec header: %w", file, err)
	}
	imp, _ := fastImportNames(wasm)
	argv0, files := execSelf(imp, mount.files)
	comp, err := compilerForEnv(getenv, stderr)
	if err != nil {
		return nil, err
	}
	x := &execRun{h: h, wasm: wasm, marks: guestErrMarks(wasm), mount: mount, zoneinfo: zoneinfo, dir: dir, vlimit: vlimit, clockCharge: clockCharge, clockStep: clockStep, clockPhase: clockPhase, epoch: epoch, readLat: readLat, writeLat: writeLat, opLat: opLat, spinYield: spinYield, watchdog: watchdog, timeout: timeout, prof: prof, model: model, tune: tune, argv0: argv0, files: files, sched: sched, crash: crash,
		comp: comp, fast: comp.FastErrModule(mod) == nil, mod: mod, hostWarn: hostWarn}
	x.comp, err = execFirstCompile(mod, execCompileConfig(x.fast, x.comp, true), stderr) // re-runs are checked: bounded by their Ctx (execRun.run), never a worker's
	if err != nil {
		return nil, fmt.Errorf("%s: compiling %s: %w", file, wasmFile, err)
	}
	return x, nil
}

// execRuns counts the guest runs execRun.run makes, so tests can check that
// mangosim shrink -exec -budget N runs the guest at most N times.
var execRuns atomic.Int64

// hostConfig is the config of one re-run of the recorded (test, seed):
// execHostConfig, the one builder (R1), filled with the trace header's own
// values, so a replay's or a shrink's re-run carries exactly what the
// recorded run did — including Header.Exec["watchdog"] (0 = off when absent:
// an old trace replays as it was recorded). env is the caller's environment:
// the header's, or the header's with the plan's knob pins (withPlanKnobs).
func (x *execRun) hostConfig(ctx context.Context, crash host.CrashMode, arm *host.Arm, plan *host.Plan, env []string) host.Config {
	return execHostConfig(ctx, x.comp, x.fast, execHostSpec{vlimit: x.vlimit, fs: x.model.FS, sched: x.sched, closeMode: x.tune.Close,
		clockCharge: x.clockCharge, clockStep: x.clockStep, clockPhase: x.clockPhase, epoch: x.epoch, readLat: x.readLat, writeLat: x.writeLat, opLat: x.opLat,
		spinYield: x.spinYield, watchdog: x.watchdog, tap: x.tap, crash: crash}, x.h.Seed, env, x.argv0, x.files, x.h.Args, arm, plan)
}

// run runs the recorded (test, seed) with plan's faults (nil: the header's
// own draw, without a plan) and the crash helper in mode crash under ctx,
// bounded by the recorded timeout. The caller names the mode: a replay of
// the recorded run passes the recorded one (x.crash, with the header's own
// plan: replayRun), a shrink run of a candidate plan CrashPlan, the plan's
// crash-point and no other (shrinkExecCmd). A plan does not imply a mode: a
// run under a fault profile records a plan and ran CrashSeeded.
func (x *execRun) run(ctx context.Context, crash host.CrashMode, plan *host.Plan) (*host.Result, outcome) {
	execRuns.Add(1)
	var arm *host.Arm
	var timed *host.Plan
	if plan != nil {
		arm, timed = planArm(plan, x.prof, x.tune)
	} else if x.h.Exec["faults"] != "none" {
		arm = mustArm(x.prof, x.tune, nil)
	}
	h := x.h
	env := x.h.Env
	if x.pinKnobs && plan != nil {
		env = withPlanKnobs(env, plan)
	}
	ctx, cancel := context.WithTimeout(ctx, x.timeout)
	defer cancel()
	r, err := host.RunModule(x.mod, x.hostConfig(ctx, crash, arm, timed, env))
	return r, classify(x.marks, h.Exec["test"], r, err, x.timeout.String(), x.watchdog.String())
}

// keyVirtTimeout is failKey's key for a hang in virtual time. Virtual time,
// not the box's load, decided that the run did not finish, so the key is
// deterministic enough for shrink's Exact comparison; a wall timeout keys as
// the bare clsTimeout instead.
const keyVirtTimeout = clsTimeout + " (virtual time)"

// failKey is the class mangosim shrink -exec keeps: the run's class (a
// virtual-time timeout is keyVirtTimeout, never the bare clsTimeout a wall
// timeout keys as), and for a failure every t.Log/t.Error/t.Fatal location
// between the test's === RUN
// and its --- FAIL, sorted and each once, then the first unindented panic
// or Go runtime "fatal error: " line, then for a binary the host ended on a
// trap the first line of the host's error, the crash line with its
// addresses and goroutine numbers dropped ("fail (x_test.go:10, x_test.go:12; panic:
// ...)", "fail (fatal error: concurrent map writes)", "fail (host: wasm
// error: unreachable)"), so a shrunk plan fails the same assertions the
// same way. The text cannot tell t.Log from t.Error, so a candidate that
// drops an incidental log line keys apart (a less minimal plan, never a
// different failure). No location, no crash line and no trap is "fail".
// The crash line and the host's error are the guest's text, and shrink
// prints the key with %v, so each goes through termSafe before it joins the
// key (a location matches testLogLine, so it is safe text already). termSafe
// is deterministic, so the same crash still keys alike (no new split); it is
// not injective, so two crashes collide only when one message literally
// contains the other's escaped (strconv.Quote) form.
func failKey(test string, oc outcome) string {
	if oc.Class != clsFail {
		if oc.Class == clsTimeout && oc.virtTimeout {
			return keyVirtTimeout
		}
		return oc.Class
	}
	out := oc.Out.plain()
	start, end := 0, len(out)
	for i, l := range out {
		l = strings.TrimPrefix(strings.TrimLeft(l, " "), execVerdictMarker)
		if f := strings.Fields(l); test != "" && start == 0 && len(f) == 3 && f[0] == "===" && f[1] == "RUN" && f[2] == test {
			start = i + 1
		}
		if test != "" && strings.HasPrefix(l, "--- FAIL: "+test+" ") {
			end = i
			break
		}
	}
	seen := map[string]bool{}
	var parts []string
	for _, l := range out[start:end] {
		l = strings.TrimSpace(strings.TrimPrefix(l, execVerdictMarker))
		if loc, _, _ := strings.Cut(l, ": "); testLogLine.MatchString(l) && !seen[loc] {
			seen[loc] = true
			parts = append(parts, loc)
		}
	}
	slices.Sort(parts)
	key := strings.Join(parts, ", ")
	for _, l := range out[start:] {
		if l = strings.TrimPrefix(l, execVerdictMarker); strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ") {
			l = termSafe(panicGoroutine.ReplaceAllString(panicAddr.ReplaceAllString(l, "0x?"), "goroutine ?"))
			key = strings.TrimPrefix(key+"; "+l, "; ")
			break
		}
	}
	// classify's guestTrap Reason: "[fault: ...; ]the test binary crashed
	// (exit N): host: <host error>", the error one trace line (guestLines),
	// maybe quoted (guestStr) with its stack trace after a `\n`.
	// A Reason that is not termSafe (an unquoted host error holding a control
	// byte) is cut in its quoted form, so the line keyed is the escaped one.
	if _, after, ok := strings.Cut(termSafe(oc.Reason), trapReason); ok {
		if _, h, ok := strings.Cut(after, "): host: "); ok {
			h, _, _ = strings.Cut(strings.TrimPrefix(h, `"`), `\n`)
			key = strings.TrimPrefix(key+"; host: "+strings.TrimSuffix(h, `"`), "; ")
		}
	}
	if key == "" {
		return clsFail
	}
	return clsFail + " (" + key + ")"
}

// panicAddr and panicGoroutine are the parts of a panic line that differ
// between two runs of the same panic: a hex address, a goroutine number.
var (
	panicAddr      = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	panicGoroutine = regexp.MustCompile(`goroutine \d+`)
)

// shrinkExecUsage is the `mangosim shrink -exec` usage line without its
// "usage: " prefix: mangosim shrink's own usage prints it as its third mode.
const shrinkExecUsage = "mangosim shrink -exec <trace.txt> [-budget N] [-o shrunk.json] [-wasm test.wasm] [-dir DIR] [-no-build] [-q] [-merge]"

// shrinkStartPlan is the plan shrink -exec starts from: the trace header's
// plan (a run under a fault profile or MANGOSIM_PLAN), or, for a run under
// no profile, whose header keeps no plan, the crash-points the crash helper
// injected, which only the faults.json beside the trace holds
// (writeExecTrace). That file must be this run's: the header's target and
// seed, recorded under MANGOSIM_FAULTS=none, and one or more crash-points
// and nothing else; any other file is refused (fail closed), and without
// one there is nothing to shrink.
func shrinkStartPlan(trace string, h host.Header) (*host.Plan, host.PlanNote, error) {
	if h.Plan != nil {
		return h.Plan.Clone(), "", nil
	}
	f := filepath.Join(filepath.Dir(trace), "faults.json")
	b, err := os.ReadFile(f)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("%s has no fault plan (it ran with MANGOSIM_FAULTS=none and the crash helper injected no crash-point: no faults.json beside it): nothing to shrink", trace)
	}
	if err != nil {
		return nil, "", err
	}
	p, note, err := host.ParsePlan(b) // the note (a version 1 faults.json) is the caller's to print, as every ParsePlan caller does (PlanNote)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", f, err)
	}
	if p.Target != h.Target || p.Seed != h.Seed || planProfile(p) != "none" {
		return nil, "", fmt.Errorf("%s is not the plan of %s (it is %s seed %d under MANGOSIM_FAULTS=%s; the trace is %s seed %d under none)", f, trace, p.Target, p.Seed, planProfile(p), h.Target, h.Seed)
	}
	for _, e := range p.Faults {
		if e.Kind != host.FCrashPoint {
			return nil, "", fmt.Errorf("%s holds a %s event, but the trace ran under MANGOSIM_FAULTS=none, where only the crash helper injects (crash-point)", f, e.Kind)
		}
	}
	if len(p.Faults) == 0 {
		return nil, "", fmt.Errorf("%s holds no fault: nothing to shrink", f)
	}
	return p, note, nil
}

// shrinkExecCmd is `mangosim shrink -exec TRACE [-budget N] [-o FILE] [-q] [-merge]`.
// shrinkExecOpts holds the parsed command-line options of mangosim shrink -exec.
type shrinkExecOpts struct {
	trace       string // path to the trace file to shrink
	budget      int    // -budget: max runs including original and final check (>= 2)
	outPath     string // -o: output plan path; "" = shrunk.json next to trace
	wasmPath    string // -wasm: guest test binary; "" = header's copy, then a rebuild (execBuildWasm)
	dirPath     string // -dir: package directory to mount; "" = the recorded one, then the checkout
	noBuild     bool   // -no-build: true refuses a trace whose test binary no candidate has, as before the rebuild
	quiet       bool   // -q: true suppresses per-run logging
	merge       bool   // -merge: true tries merging two same-kind timed faults
	unrandomise bool   // -unrandomise: true resets MANGOSIM_KNOBS pins before shrinking
}

// parseShrinkExecFlags parses args for shrinkExecCmd, writing usage or parse
// errors to stderr. ok is false when the caller should exit 2.
func parseShrinkExecFlags(args []string, stderr io.Writer) (shrinkExecOpts, bool) {
	var o shrinkExecOpts
	fs := flag.NewFlagSet("shrink -exec", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.IntVar(&o.budget, "budget", 50, "max runs, the original and the final replay check included")
	fs.StringVar(&o.outPath, "o", "", "write the minimal plan here (default shrunk.json next to the trace)")
	fs.StringVar(&o.wasmPath, "wasm", "", "the test binary (default: the header's copy)")
	fs.StringVar(&o.dirPath, "dir", "", "experimental: the package directory to mount (default: the recorded directory, then the module around the working directory or the trace)")
	fs.BoolVar(&o.noBuild, "no-build", false, "experimental: do not rebuild the test binary when no candidate has the trace's guest_sha256 (refuse as before the rebuild existed)")
	fs.BoolVar(&o.quiet, "q", false, "do not log every run")
	fs.BoolVar(&o.merge, "merge", true, "when no single fault can go, try merging two same-kind timed faults (op faults never merge; a merge marks the plan derived)")
	fs.BoolVar(&o.unrandomise, "unrandomise", true, "first reset each knob the plan pins (MANGOSIM_KNOBS) to its default, keeping the resets that keep the failure")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: "+shrinkExecUsage)
		fs.PrintDefaults()
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: "+shrinkExecUsage)
		return o, false
	}
	o.trace = args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return o, false
	}
	return o, true
}

// Exit 0 with a plan that replays (minimal unless the summary line says the
// budget was reached), 1 if the shrunk plan does not
// reproduce on its final check, 2 on errors (including a trace whose run
// does not fail under its plan).
func shrinkExecCmd(args []string, stdout, stderr io.Writer) int {
	o, ok := parseShrinkExecFlags(args, stderr)
	if !ok {
		return 2
	}
	trace := o.trace
	fail := func(f string, a ...any) int { fmt.Fprintf(stderr, "mangosim shrink: "+f+"\n", a...); return 2 }
	// The original run and the final replay check are two of the budget.
	if o.budget < 2 {
		return fail("-budget must be at least 2")
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		return fail("%v", err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForRerun) // a shrink runs the seed: a trace of another stream layout is refused
	if err != nil {
		return fail("%v", err)
	}
	if !strings.HasPrefix(h.Target, "exec:") {
		return fail("%s is not a mangosim exec trace (target %q); mangosim shrink without -exec shrinks raft runs, and mangosim shrink -sim shrinks sim.Run traces", trace, h.Target)
	}
	start, startNote, err := shrinkStartPlan(trace, h)
	if err != nil {
		return fail("%v", err)
	}
	if startNote != "" { // printed before the plan runs, as shrink -plan prints it (shrink.go)
		fmt.Fprintln(stderr, "mangosim shrink: warning:", startNote)
	}
	// The replay line below names the header's test binary, and the default
	// -o is beside the trace: a header with no binary path (a report bundle's
	// trace.txt, hostPathKeys blanked) is refused before any run, so shrink
	// neither prints a line that cannot run nor writes into the bundle
	// (TestShrinkReportBundleFileForm).
	if h.Exec["wasm"] == "" {
		return fail("%s records no test binary path (a report bundle's trace.txt has its host paths blanked), so no replay line could name one: shrink the run's own trace, or replay the bundle with mangosim replay <bundle-dir>", trace)
	}
	x, err := loadExecRun(trace, h, o.wasmPath, o.dirPath, execHostWarn, !o.noBuild, stderr)
	if err != nil {
		return fail("%v", err)
	}
	printHostWarn(x.hostWarn, stderr)
	x.pinKnobs = true // every candidate runs under the plan's knob pins, not the recorded draw
	// Un-randomise: the plan's pins become the shrink's knobs, and the plan
	// loses its argument, so knobPlan writes the one each candidate runs
	// with. A plan whose argument is not a pin list keeps it and runs as
	// before, with a note saying so.
	start, startKnobs := startKnobPins(start, o.unrandomise, stderr)
	if o.outPath == "" {
		o.outPath = filepath.Join(filepath.Dir(trace), "shrunk.json")
	}
	test := h.Exec["test"]
	var log io.Writer = stderr
	if o.quiet {
		log = nil
	}
	// The first run is the start candidate's own plan (knobPlan), not the
	// header's recorded environment: shrink.Shrink's first call is that same
	// candidate, so the key and every candidate run the same workload.
	r0, oc0 := x.run(context.Background(), host.CrashPlan, knobPlan(shrink.Candidate{Plan: start, Knobs: startKnobs}))
	if err := planUntakenErr(r0); err != nil {
		return fail("%s: %v", trace, err) // the unedited plan (code step 9)
	}
	key := failKey(test, oc0)
	// shrink.Shrink's first call is the original plan, which is the run just
	// made: it is reused, so that run counts once against -budget.
	first := true
	// untaken maps a candidate plan (its Marshal) to its run's untaken
	// events (disk-enospc, net-halfopen, net-probe), so the written plan can drop
	// the best one's.
	untaken := map[string][]host.FaultEvent{}
	tf := func(c shrink.Candidate) ([]string, string, error) {
		p := knobPlan(c)
		r, oc := r0, oc0
		if !first {
			r, oc = x.run(context.Background(), host.CrashPlan, p)
			if err := planUntakenErr(r); err != nil {
				// A candidate can diverge (an earlier fault removed), so
				// its event lands on an op that cannot take it: not an
				// error. The run is kept; the event had no effect.
				untaken[string(p.Marshal())] = r.PlanUntaken
				if log != nil {
					fmt.Fprintf(log, "candidate: %v (run kept, the event untaken)\n", err)
				}
			}
		}
		first = false
		id := ""
		if r != nil {
			id = r.TraceHash
		}
		return []string{failKey(test, oc)}, id, nil
	}
	switch {
	case oc0.Class == clsFail, oc0.Class == clsTimeout && oc0.virtTimeout:
		// A failure, or a hang in virtual time: both key the same on every
		// run, which Exact needs.
	case oc0.Class == clsTimeout: // a wall timeout (a virtual one was accepted above)
		return fail("%s: the run under its plan hit the wall timeout (%s); only a virtual-time hang is deterministic enough to shrink: raise MANGOSIM_TIMEOUT and run shrink again", trace, x.timeout.String())
	default:
		return fail("%s: the run under its plan is %s (%s), not a failure: nothing to shrink", trace, oc0.Class, oc0.Reason)
	}
	// Exact: a fail key is one failure, so the bare "fail" (no location)
	// keeps no "fail (x_test.go:N)" run, which the final check would refuse.
	res, err := shrink.Shrink(shrink.Candidate{Plan: start, Knobs: startKnobs}, tf, shrink.Options{Class: key, Exact: true, Budget: o.budget - 1, NoMerge: !o.merge, Log: log})
	if err != nil {
		return fail("%v", err)
	}
	best, back, note, err := writeShrunkPlan(trace, o.outPath, res, untaken)
	if err != nil {
		return fail("%v", err)
	}
	if note != "" && note != startNote {
		fmt.Fprintln(stderr, "mangosim shrink: warning:", note)
	}
	r, oc := x.run(context.Background(), host.CrashPlan, back)
	fmt.Fprint(stdout, best.Describe())
	abs, _ := filepath.Abs(o.outPath)
	wantKey := key
	if msg := shrinkFinalErr(r, failKey(test, oc), wantKey); msg != "" {
		fmt.Fprintf(stdout, "mangosim shrink: the shrunk plan %s %s\n", abs, msg)
		return 1
	}
	sum := sha256.Sum256(r.Trace)
	fmt.Fprintf(stdout, "mangosim shrink: %s: %d -> %d faults in %d runs, keeps %q (trace %s)%s\n", h.Target, res.Start, len(best.Faults), res.Runs+1, wantKey, hex.EncodeToString(sum[:])[:12], budgetNote(res))
	if len(startKnobs) > 0 {
		fmt.Fprintln(stdout, knobsLine(res))
	}
	// The replay line goes through mangosim exec, which picks the pasting
	// shell's time zone database: it names the one the mount matched
	// (replayZoneinfo).
	// replayEnvPrefix: the header's knobs the plan file does not carry, which
	// mangosim exec reads from the environment only (P5).
	fmt.Fprintf(stdout, "mangosim shrink: replay: cd %s && MANGOSIM_PLAN=%s%s%s mangosim exec %s %s\n", shellQuote(x.dir), shellQuote(abs), replayEnvPrefix(h, back), replayZoneinfo(x.zoneinfo), shellQuote(h.Exec["wasm"]), shellJoin(planReplayArgs(h.Args)))
	return 0
}

// startKnobPins is the plan shrink -exec starts from with its
// MANGOSIM_KNOBS argument stripped into the knobs to un-randomise: start
// itself and no knobs when unrandomise is false, the plan carries no
// argument, or the argument is "off" (no pins); a value that is not a pin
// list prints the note and runs as before.
func startKnobPins(start *host.Plan, unrandomise bool, stderr io.Writer) (*host.Plan, []shrink.Knob) {
	if !unrandomise {
		return start, nil
	}
	v, ok := planKnobsArg(start)
	if !ok {
		return start, nil
	}
	ks, ok := parseKnobPins(v)
	if !ok {
		fmt.Fprintf(stderr, "mangosim shrink: note: the plan's %s=%s is not a pin list; its knobs are not reset\n", knobsEnv, v)
		return start, nil
	}
	if len(ks) == 0 {
		return start, nil
	}
	return stripKnobPlanArg(start), ks
}

// knobsLine is shrink -exec's line for the knobs the start plan pinned: the
// ones the best candidate keeps ("kept a=1, b=2"), the ones it reset to their
// default ("reset c, d"), and the ones whose reset judged nothing (Result
// .Untried), each list "none" when empty.
func knobsLine(res *shrink.Result) string {
	var kept, reset []string
	for _, k := range res.Best.Knobs {
		if k.AtDefault() {
			reset = append(reset, k.Flag)
		} else {
			kept = append(kept, k.Flag+"="+k.Value)
		}
	}
	orNone := func(s []string) string {
		if len(s) == 0 {
			return "none"
		}
		return strings.Join(s, ", ")
	}
	line := fmt.Sprintf("mangosim shrink: knobs: kept %s; reset %s", orNone(kept), orNone(reset))
	if len(res.Untried) > 0 {
		line += "; untried " + strings.Join(res.Untried, ", ")
	}
	return line
}

// writeShrunkPlan writes res's best plan to outPath, with a note that names
// trace, and reads it back: best is the plan written, back the plan parsed
// from the file, so the final run replays what is on disk, and note is the
// parsed plan's (host.PlanNote; "" unless the plan shrunk was of an older
// version than this host writes, since the shrinker keeps a plan's version).
// untaken maps a candidate plan (its Marshal) to its run's untaken
// events (disk-enospc, net-halfopen, net-probe).
func writeShrunkPlan(trace, outPath string, res *shrink.Result, untaken map[string][]host.FaultEvent) (best, back *host.Plan, note host.PlanNote, err error) {
	bp := knobPlan(res.Best)
	best = bp.Clone()
	// An untaken event of the best candidate's run had no effect (the op
	// ran as OK, or the prober SYN never reached its listener) and mangosim
	// exec refuses a plan that holds one, so the written plan leaves it out.
	nd := dropUntaken(best, untaken[string(bp.Marshal())])
	best.Note = fmt.Sprintf("shrunk from %s: %d of %d faults, %d runs", trace, len(best.Faults), res.Start, res.Runs)
	if nd > 0 {
		n := "events"
		if nd == 1 {
			n = "event"
		}
		best.Note += fmt.Sprintf("; %d untaken %s dropped", nd, n)
	}
	if len(res.Derived) > 0 {
		best.Derived = true
		best.Note += "; derived: " + strings.Join(res.Derived, "; ")
	}
	if err := os.WriteFile(outPath, best.Marshal(), 0o644); err != nil {
		return nil, nil, "", err
	}
	b, _ := os.ReadFile(outPath)
	back, note, err = host.ParsePlan(b)
	if err != nil {
		return nil, nil, "", err
	}
	return best, back, note, nil
}

// untakenOtherErr is planUntakenErr for an untaken event of a kind other
// than disk-enospc: a net-halfopen on a segment its connection cannot take
// (written before its SYN arrived, or a prober's), which a hand edit or an
// op shift puts there; any other kind this build does not know gets the
// kind-neutral text, so the refusal never names the wrong rule. A net-probe
// there is a prober whose SYN never reached its listener (cancelled or closed
// before delivery), so its accept op never ran.
func untakenOtherErr(ev host.FaultEvent) error {
	switch ev.Kind {
	case host.FNetHalfOpen:
		return fmt.Errorf("plan event %d (%s at segment op %d) cannot be taken by that op: the segment is not on an established guest connection (sent before its SYN arrived, or a prober's); re-record the plan", ev.ID, ev.Kind, ev.Op)
	case host.FNetProbe:
		return fmt.Errorf("plan event %d (%s at accept op %d) was not delivered to the listener (cancelled or closed before SYN arrived); re-record the plan", ev.ID, ev.Kind, ev.Op)
	}
	return fmt.Errorf("plan event %d (%s at op %d) cannot be taken by that op; re-record the plan", ev.ID, ev.Kind, ev.Op)
}

// dropUntaken removes from p every event that ev (a run's
// Result.PlanUntaken: disk-enospc, net-halfopen or net-probe) names, matched
// as the arm keys a plan's op fault: by kind and op (disk ops, segment ops
// and accept ops are separate counts). It returns how many it removed.
func dropUntaken(p *host.Plan, ev []host.FaultEvent) int {
	if len(ev) == 0 {
		return 0
	}
	type key struct {
		kind string // the event's fault kind (host.F*); never empty in a plan
		op   int    // the event's op number in its kind's count (disk op or segment op), >= 0
	}
	gone := map[key]bool{}
	for _, e := range ev {
		gone[key{e.Kind, e.Op}] = true
	}
	keep := p.Faults[:0:0]
	for _, f := range p.Faults {
		if !gone[key{f.Kind, f.Op}] {
			keep = append(keep, f)
		}
	}
	n := len(p.Faults) - len(keep)
	p.Faults = keep
	return n
}

// shrinkFinalErr is the final check of the written plan's run r, whose
// fail key is got: "" when it reproduces want and mangosim exec would accept
// the plan, else the reason the shrink fails (exit 1). It fails closed: no
// result, another key, or an untaken plan event (planUntakenErr,
// which the replay line's mangosim exec would refuse) is a failure.
func shrinkFinalErr(r *host.Result, got, want string) string {
	if got != want || r == nil {
		return fmt.Sprintf("did NOT reproduce %q on its final check (got %q)", want, got)
	}
	if err := planUntakenErr(r); err != nil {
		return fmt.Sprintf("did NOT pass its final check: %v", err)
	}
	return ""
}

// execDirCandidates lists, in order, the package directories to try rebuilding
// a recorded exec run's mount from, and (for the error message) where in the
// current checkout it looked. dirFirst is replay's -dir (or shrink -exec's):
// given, it is the only candidate, so a wrong one is refused rather than
// silently replaced by another directory that happens to hash right (the same
// alone rule as execWasmCandidates' -wasm). It is made absolute, so the replay
// line shrink prints works after a cd.
//
// A trace from a binary built without -trimpath (no guest_dir) holds host
// paths in the guest's view, so it is replayed from the recorded one only. A
// -trimpath trace does not: the guest sees /mangosim/mod/<pkg_rel> (the
// module root mounted around the package), or /mangosim/pkg when the run
// fell back to the package snapshot, whatever the host path was, and the
// point is that the trace replays from another checkout. So the candidates
// are the recorded directory (as on main, when it is intact), then the
// recorded module-relative path in the module around the working directory,
// then in the one around the trace file.
func execDirCandidates(file string, h host.Header, dirFirst string) (dirs []string, looked string) {
	if dirFirst != "" {
		if abs, err := filepath.Abs(dirFirst); err == nil {
			dirFirst = abs
		}
		return []string{dirFirst}, ""
	}
	seen := map[string]bool{}
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	add(h.Exec["dir"])
	if h.Exec["guest_dir"] == "" {
		return dirs, ""
	}
	rel, pkg := h.Exec["pkg_rel"], h.Exec["pkg"]
	if rel == "" || pkg == "" {
		// Recorded before the module-relative path was: the package is
		// the one the replay runs in, as for mangosim exec (execPrepare),
		// cleaned of ".." as it is: os.Getwd returns $PWD as the shell
		// spells it, and shrink prints this directory after a cd.
		if wd, err := os.Getwd(); err == nil {
			add(filepath.Clean(wd))
		}
		return dirs, ""
	}
	modPath := strings.TrimSuffix(pkg, "/"+rel)
	if rel == "." {
		modPath = pkg
	}
	var starts []string
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if abs, err := filepath.Abs(file); err == nil {
		starts = append(starts, filepath.Dir(abs))
	}
	for _, s := range starts {
		root, path, ok := moduleAt(s)
		if !ok || path != modPath {
			continue
		}
		d := filepath.Join(root, filepath.FromSlash(rel))
		add(d)
		looked += " " + d
	}
	return dirs, looked
}

// execWasmCandidates lists, in order, the test binaries a replay tries to find
// the recorded guest among. wasmPath is the explicit choice (-wasm, or a
// bundle's own test.wasm): given, it is the only candidate, so a wrong file is
// refused rather than silently replaced by another one that happens to hash
// right. Otherwise the candidates are the bundle's test.wasm beside the trace
// (when the trace file is a bundle's trace.txt, whose header blanks the
// recorded path), the exec out dir's copy beside the trace
// (<out>/<test>/<seed>/trace.txt, so <out>/test-<12 hex>.wasm: the name the
// writer gave it, execWasmCopyName), and the recorded path. No candidate is
// accepted on its name: resolveExecWasm takes one only when its sha256 is the
// header's guest_sha256.
func execWasmCandidates(file string, h host.Header, wasmPath string) []string {
	if wasmPath != "" {
		return []string{wasmPath}
	}
	seen := map[string]bool{}
	var cands []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			cands = append(cands, p)
		}
	}
	if w := filepath.Join(filepath.Dir(file), bundleName(roleWasm)); regularFile(w) {
		add(w)
	}
	if h.GuestSHA256 != "" {
		add(filepath.Join(filepath.Dir(file), "..", "..", execWasmCopyName(h.GuestSHA256)))
	}
	add(h.Exec["wasm"])
	return cands
}

// resolveExecWasm loads the first of execWasmCandidates whose sha256 is the
// trace's guest_sha256 and returns the loaded Module, its bytes and the path
// it came from. Every candidate is hashed through execAcceptWasm (host.Load,
// the one hashing site, host.ModuleHashes; host's TestOneModuleHashSite), and
// the caller takes the returned Module, so the accepted guest is hashed
// exactly once on the happy path. A candidate of the right name with other
// bytes is not the guest: if none matches, the replay is refused (exit 2,
// fail closed) with every candidate tried and why, in resolveExecMountZone's
// form, so a trace whose guest is not at hand is never replayed as if it were
// (TestReplayWrongGuestBeside, TestReplayHashesGuestOnce). The refusal ends
// with execSeedAgainLine: the command that re-runs the seed under the code as
// it is now, the way out of reading the refusal as "I cannot add a print"
// (TestReplaySeedAgainLine).
//
// When no candidate matched, the shell named no -wasm (an explicit one is the
// only candidate by the alone rule, execWasmCandidates) and allowBuild holds,
// the binary is built again (execBuildWasm) in each existing package
// directory the replay resolves (execRebuildDirs), in order, and taken only
// when its sha256 is the trace's; a match prints execRebuildNote on stderr
// and the replay goes ahead as with the saved binary, and a mismatch or
// failed build is one more entry of the refusal's tried list, with the
// rebuild's sha256 or the build's first error line — and, when a rebuild's
// hash differed, the refusal names what to check (execRebuildMismatch). Each
// build prints execRebuildStart on stderr first. dirPath is replay's -dir
// ("" = no flag): the only package directory a rebuild runs in, when given.
// The path returned for a rebuild names the package directory the bytes were
// rebuilt from; the temporary file itself is gone by then (execBuildWasm
// removes it before returning), so a later error may name a file that is not
// there, and the bytes are what the replay runs.
func resolveExecWasm(file string, h host.Header, wasmPath, dirPath string, model disk.Model, allowBuild bool, stderr io.Writer) (mod *host.Module, wasm []byte, path string, err error) {
	cands := execWasmCandidates(file, h, wasmPath)
	if len(cands) == 0 {
		return nil, nil, "", fmt.Errorf("refusing to replay %s: the trace records no test binary (guest_sha256 %q); pass -wasm <the test binary>", file, h.GuestSHA256)
	}
	var tried []string
	for _, p := range cands {
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			tried = append(tried, fmt.Sprintf("%s: %v", p, rerr))
			continue
		}
		m, got := execAcceptWasm(data, h, model)
		if got == h.GuestSHA256 {
			return m, data, p, nil
		}
		tried = append(tried, fmt.Sprintf("%s: sha256 %s", p, got))
	}
	mismatch := ""
	if wasmPath == "" && allowBuild {
		for _, dir := range execRebuildDirs(file, h, dirPath) {
			fmt.Fprint(stderr, execRebuildStart(dir))
			data, berr := execBuildWasm(dir, h)
			if berr != nil {
				tried = append(tried, berr.Error())
				continue
			}
			m, got := execAcceptWasm(data, h, model)
			if got == h.GuestSHA256 {
				fmt.Fprint(stderr, execRebuildNote(dir))
				return m, data, filepath.Join(dir, "test.wasm"), nil
			}
			tried = append(tried, fmt.Sprintf("rebuilt from %s: sha256 %s", dir, got))
			mismatch = execRebuildMismatch()
		}
	}
	return nil, nil, "", fmt.Errorf("refusing to replay %s: no test binary has the trace's guest_sha256 %s; tried:\n  %s\n(pass -wasm <the test binary>)%s%s", file, h.GuestSHA256, strings.Join(tried, "\n  "), mismatch, execSeedAgainLine(file, h))
}

// execZoneCandidates lists the time zone database files to try, in order: for
// a -trimpath trace the current $ZONEINFO or $GOROOT's, then the recorded one
// (as on main). A trace without a time zone database has the one empty entry.
func execZoneCandidates(h host.Header, getenv func(string) string) []string {
	rec := h.Exec["zoneinfo_src"]
	if rec == "" {
		return []string{""}
	}
	var zs []string
	if h.Exec["guest_dir"] != "" {
		// A current $ZONEINFO that execZoneinfo refuses (a readable non-zip
		// file, or a zip time cannot read) is skipped like any other
		// current-environment miss: the recorded database below is still
		// tried, so a replay is never refused because the environment's
		// $ZONEINFO is broken (TestExecZoneCandidates).
		if z, _, _, err := execZoneinfo(getenv); err == nil && z != "" {
			zs = append(zs, z)
		}
	}
	if len(zs) == 0 || zs[0] != rec {
		zs = append(zs, rec)
	}
	return zs
}

// execZoneBeside is the report bundle's time zone database file next to the
// trace file (bundleFiles' zoneinfo row), when the header records one
// (zoneinfo_sha256) and that path is a regular file; else "". A bundle's
// header has zoneinfo_src blanked (hostPathKeys), so replay -wasm on a
// bundle's own trace.txt takes the bundle's database as the first candidate,
// as replay <dir> does; the mount hash still decides, so an edited file is
// refused like any other changed database (TestReplayBundleFileForm). A
// header without zoneinfo_sha256 gets no extra candidate. The path follows
// file's form (TestExecZoneBeside's relative row): only
// resolveExecMountZone hands it on, and that returns the matched path
// absolute, whatever source it was chosen from (TestResolveExecMountZoneAbs).
func execZoneBeside(file string, h host.Header) string {
	if h.Exec["zoneinfo_sha256"] == "" {
		return ""
	}
	z := filepath.Join(filepath.Dir(file), bundleName(roleZone))
	if !regularFile(z) {
		return ""
	}
	return z
}

// resolveExecMount finds the package directory and time zone database whose
// mount hashes to the trace's: it crosses execDirCandidates with
// execZoneCandidates and takes the first combination that matches, so a
// replay that works from the recorded paths is never refused because a
// different checkout or $ZONEINFO is also at hand. If none matches it refuses,
// listing every combination it tried.
func resolveExecMount(file string, h host.Header, getenv func(string) string) (dir, zoneinfo string, mount *execMount, err error) {
	return resolveExecMountZone(file, h, getenv, "", "")
}

// resolveExecMountZone is resolveExecMount with zoneFirst tried ahead of
// execZoneCandidates ("" = execZoneBeside's file, if any; see loadExecRunZone)
// and dirFirst (-dir) as the only package directory candidate when it is
// non-empty (execDirCandidates). The zoneinfo it returns is the matched
// candidate made absolute (zoneAbs): a candidate is relative whenever its
// source is (the current $GOROOT, the recorded zoneinfo_src of a trace
// recorded with a relative one, a bundle given by a relative path: replay
// <dir>'s zoneFirst and execZoneBeside's file), and shrink prints it after a
// cd (TestResolveExecMountZoneAbs). A candidate that cannot be made absolute
// is not offered, like a directory execDirCandidates cannot: it is listed as
// tried, and the next one is matched.
//
// A header whose mount key says module (execMountModule) was recorded with
// the whole module root mounted: each candidate package directory d stands
// for the module around it (moduleAt, whose module path must be the
// recorded one, when the header records one), snapshotted at the guest root
// the header records with pkg_rel taken back off its guest_dir
// (execModuleGuestRoot), or at the candidate's own module root for a trace
// whose binary kept the host paths. A header without the key is a package
// snapshot and is rebuilt as before, so headers recorded before the module
// mount replay unchanged.
func resolveExecMountZone(file string, h host.Header, getenv func(string) string, zoneFirst, dirFirst string) (dir, zoneinfo string, mount *execMount, err error) {
	dirs, looked := execDirCandidates(file, h, dirFirst)
	zones := execZoneCandidates(h, getenv)
	if zoneFirst == "" {
		zoneFirst = execZoneBeside(file, h)
	}
	if zoneFirst != "" {
		zones = append([]string{zoneFirst}, zones...)
	}
	scope, perr := parseMountScope(h.Exec["mount"])
	if perr != nil {
		return "", "", nil, fmt.Errorf("refusing to replay %s: %v", file, perr)
	}
	module := scope == execMountModule
	guestDir := h.Exec["guest_dir"]
	modPath, modKnown, modGuest := "", false, ""
	if module {
		modPath = strings.TrimSuffix(h.Exec["pkg"], "/"+h.Exec["pkg_rel"])
		if h.Exec["pkg_rel"] == "." {
			modPath = h.Exec["pkg"]
		}
		// A binary that kept the host paths records no pkg/pkg_rel: there is
		// no recorded module path to compare, and the mount hash still
		// decides whatever module the candidate names.
		modKnown = h.Exec["pkg"] != "" || h.Exec["pkg_rel"] != ""
		modGuest = execModuleGuestRoot(h)
	}
	want := h.Exec["mount_sha256"]
	short := func(s string) string {
		if len(s) > 12 {
			return s[:12]
		}
		return s
	}
	var tried []string
	var inside []string // candidates whose snapshot holds file itself
	found := false
	for _, d := range dirs {
		if fi, serr := os.Stat(d); serr != nil || !fi.IsDir() {
			tried = append(tried, d+": not a directory")
			continue
		}
		found = true
		hold, gd := d, guestDir
		if module {
			// The candidate names the package; the mount was the module
			// around it. A candidate outside that module (a -dir given in
			// another checkout, a hand-edited header) is not it.
			root, path, ok := moduleAt(d)
			if !ok || (modKnown && path != modPath) {
				if modKnown {
					tried = append(tried, d+": not the recorded module "+modPath)
				} else {
					tried = append(tried, d+": no module around it")
				}
				continue
			}
			hold = root
			gd = modGuest
			if gd == "" {
				// A binary that kept the host paths (no guest_dir): the
				// mount's guest paths are the real ones, so the module root
				// is its own guest root.
				gd = root
			}
		} else if gd == "" {
			gd = d
		}
		if snapshotHolds(hold, file, module) {
			inside = append(inside, hold)
		}
		for _, z := range zones {
			m, serr := snapshotDir(hold, gd, module, d, z, h.Exec["zoneinfo_guest"])
			if serr != nil {
				tried = append(tried, fmt.Sprintf("%s (zoneinfo %q): %v", hold, z, serr))
				continue
			}
			if m.sha == want {
				az, aerr := zoneAbs(z)
				if aerr != nil {
					tried = append(tried, fmt.Sprintf("%s (zoneinfo %q): %v", hold, z, aerr))
					continue
				}
				return d, az, m, nil
			}
			if z != "" {
				tried = append(tried, fmt.Sprintf("%s with zoneinfo %s: mount sha256 %s", hold, z, short(m.sha)))
			} else {
				tried = append(tried, fmt.Sprintf("%s: mount sha256 %s", hold, short(m.sha)))
			}
		}
	}
	list := "\n  " + strings.Join(tried, "\n  ")
	if !found && dirFirst != "" {
		return "", "", nil, fmt.Errorf("refusing to replay %s: -dir %s: not a directory (pass -dir <the package directory the run mounted>; tried:%s)", file, dirs[0], list)
	}
	if !found && guestDir != "" {
		return "", "", nil, fmt.Errorf("refusing to replay %s: package %s is not in the current checkout (run mangosim replay from a checkout of module %s, or pass -dir <the package directory>; looked for %s%s; tried:%s)", file, h.Exec["pkg"], strings.TrimSuffix(h.Exec["pkg"], "/"+h.Exec["pkg_rel"]), h.Exec["pkg_rel"], looked, list)
	}
	if len(inside) > 0 {
		// The trace (a bundle's trace.txt) is part of the mount it is
		// checked against, so no candidate can match while it stays there.
		kind := "the package directory"
		if module {
			kind = "the module root"
		}
		return "", "", nil, fmt.Errorf("refusing to replay %s: it is inside %s %s, which mangosim exec copies onto the simulated disk, so its own files change the mount; move it (a bundle: its whole directory) outside %s or under a mangosim-out directory; tried:%s", file, kind, inside[0], inside[0], list)
	}
	return "", "", nil, fmt.Errorf("refusing to replay %s: the package directory or the time zone database changed since the run, or the simulator's own snapshot files did (a mangosim upgrade changes the files every mount holds; trace has mount sha256 %s); tried:%s%s", file, short(want), list, execSeedAgainLine(file, h))
}

// execModuleGuestRoot is the guest path a mount=module trace's module root
// was mounted at: the recorded guest_dir (where the guest saw the package
// directory) with its pkg_rel taken back off, "." being the module root's
// own. "" when the header has no guest_dir or pkg_rel, or the two do not fit
// together (a hand-edited header): then no candidate is matched and the
// replay is refused, listing what was tried.
func execModuleGuestRoot(h host.Header) string {
	gd, rel := h.Exec["guest_dir"], h.Exec["pkg_rel"]
	if gd == "" || rel == "" {
		return ""
	}
	if rel == "." {
		return gd
	}
	suf := "/" + rel
	if !strings.HasSuffix(gd, suf) {
		return ""
	}
	return strings.TrimSuffix(gd, suf)
}

// moduleAt is the root and module path of the module containing dir, and
// whether there is one.
func moduleAt(dir string) (root, path string, ok bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			r, p := findModule(d)
			return r, p, true
		}
		if filepath.Dir(d) == d {
			return "", "", false
		}
	}
}
