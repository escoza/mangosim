package main

// Fault injection for mangosim exec (spec 14 section 2.4, AC 4): MANGOSIM_FAULTS
// profiles, MANGOSIM_PLAN replays, the faults-off baseline that turns a
// failure into fault-fail, and the fault-surfaced tag.

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// execProfile is one MANGOSIM_FAULTS rate set. Rates apply per op from the
// moment the test's window opens (host.Arm: the testing package's
// "=== RUN " line) until its "--- " result line, not during process init.
type execProfile struct {
	Disk      disk.Mode      // disk fault rates (probabilities, fsync latency); zero = no disk faults
	Net       host.NetConfig // the net model and fault rates (host.NetConfig); zero = no net faults
	ProbeProb float64        // per-guest-accept chance of opening one silent prober in the window (0 to 1); 0 = off
	Doc       string         // one-line description of the profile, shown to the user
	// Stable: the name is in the 0.x promise (docs/compatibility.md,
	// Settings; TestStableFaultProfiles); its rates never are. mangosim exec -h
	// starts the Doc of every other profile with "experimental: ".
	Stable bool
}

var (
	execDiskRates = disk.Mode{EIOProb: 0.01, ENOSPCProb: 0.005, FsyncLat: 2 * time.Millisecond}
	execNetRates  = host.NetConfig{MinLat: time.Millisecond, MaxLat: 10 * time.Millisecond, SlowProb: 0.05, SlowLat: 80 * time.Millisecond,
		DropProb: 0.05, RTO: 200 * time.Millisecond, ResetProb: 0.005, LossProb: 0.002}
)

// execProfiles are the MANGOSIM_FAULTS rate sets. "none" arms nothing.
var execProfiles = map[string]execProfile{
	"none": {Stable: true, Doc: "no faults (the default)"},
	"disk": {Stable: true, Disk: execDiskRates, Doc: "per disk op after the test starts: EIO 1% (a read of data not in the page cache, " +
		"any write whether or not it needs a new block, a fallocate, a truncate, an fsync, an msync or a name op; " +
		"a failed write lands no bytes, unlike an ENOSPC one, and a failed fsync's data is the failed-fsync model's), " +
		"ENOSPC 0.5% (a write or fallocate that needs a new block, a mkdir, a create or a rename under the default filesystem; a growing truncate never takes it; a failed write lands a seeded prefix), fsync latency 2ms mean; " +
		"never on the package files (they are cached). No power loss or torn writes: they need a crash and a restart, which one test process does not have"},
	"net": {Stable: true, Net: execNetRates, Doc: "per segment on host sockets (go.escoza.com/mangosim/simnet) after the test starts: latency 1-10ms, " +
		"5% +80ms, 5% dropped and held until the 200ms retransmit, 0.5% reset, 0.2% lost (reset after RTO); " +
		"applies to go.escoza.com/mangosim/simnet sockets and, in a test binary built with the stdlib net overlay (eval \"$(mangosim env)\"), to " +
		"Go's own net.Listen/net.Dial TCP on loopback; without the overlay Go's in-guest fake network sees no faults"},
	"all":     {Stable: true, Disk: execDiskRates, Net: execNetRates, Doc: "disk and net"},
	"default": {Disk: execDiskRates, Net: execNetRates, Doc: "the same as all"},
	"disk-linux": {Disk: execDiskRatesLinux, Doc: "disk, with Linux failed-fsync semantics (fsyncgate): " +
		"a failed fsync drops the data it was writing, a retry returns OK, and each open file sees the error once"},
	"all-linux": {Disk: execDiskRatesLinux, Net: execNetRates, Doc: "disk-linux and net"},
	"probe": {ProbeProb: 0.5, Doc: "per accepted TCP connection inside the test window (50% chance, at most 1 live per listener and 4 per run): " +
		"opens one silent client connection on loopback that sends nothing, discards writes, and closes with FIN when the server closes or the test ends " +
		"(needs simnet or the stdlib net overlay; no disk or segment faults)"},
}

// execDiskRatesLinux is execDiskRates under disk.FsyncErrLinux.
var execDiskRatesLinux = func() disk.Mode { m := execDiskRates; m.FsyncErr = disk.FsyncErrLinux; return m }()

// execModel is the disk model of a mangosim exec run under profile p and
// filesystem fs (execOpts.fs, MANGOSIM_FS), what its trace header records
// (Header.Disk): the FS profile is the run's host.Config.Disk.FS (no fault
// profile sets one), and the failed-fsync model is the one the profile's arm
// switches in (disk.(*FS).SetMode copies FsyncErr, never FS).
func execModel(p execProfile, fs disk.FSProfile) disk.Model {
	return disk.Model{FS: fs, FsyncErr: p.Disk.FsyncErr}
}

// execFSEnv is the experimental setting that picks the filesystem profile of
// a mangosim exec run's disk (posix, ext4 or xfs: the names of
// disk.ParseFSProfile; unset resolves in resolveFS to execCrashFSDefault for
// a binary that can crash and disk.FSPosix otherwise). Every reader and writer
// names it through host.PlanFSEnv, so a rename is one line (and the docs).
const execFSEnv = host.PlanFSEnv

// execCrashFSDefault is the default filesystem profile of a mangosim exec run
// that can crash (a test binary importing mangosim.crash_arm, hasCrashHelper):
// ext4's writeback timing. Every other exec run keeps disk.FSPosix so its
// traces do not move (an ext4 fsync charges 1 ms of virtual time where posix
// charges none). The posix profile has no in-flight window, so it tears every
// unsynced append at any instant, a state no measured filesystem showed (0 of
// 3,852 crash states across ext4, xfs, btrfs and f2fs); ext4 timing is what a
// crash test sees on a real machine. MANGOSIM_FS=posix keeps the earlier
// behaviour. A plan without a recorded profile (version 3) is not under this
// default: it was recorded under posix, and replays on posix (setFS, planFS).
const execCrashFSDefault = disk.FSExt4

// setFS resolves MANGOSIM_FS (env) into o.fs, after setFaults: an unknown name
// is an error, and an explicit value sets o.fsSet. When unset with no plan,
// o.fs stays posix (zero) and o.fsSet is false until resolveFS applies the
// run kind's default (ext4 for a crash binary, posix otherwise). A
// MANGOSIM_PLAN runs under the filesystem it was recorded under (o.fsSet true),
// and the environment may only repeat it: MANGOSIM_FS=<name> in its args
// (planFS), or posix for a plan without the entry, which a release under the
// posix default wrote.
func (o *execOpts) setFS(env string) error {
	var fs disk.FSProfile
	if env != "" {
		var err error
		if fs, err = disk.ParseFSProfile(env); err != nil {
			return fmt.Errorf("%s=%q: %v", execFSEnv, env, err)
		}
	}
	if o.fullPlan == nil {
		o.fs, o.fsSet = fs, env != ""
		return nil
	}
	pfs, err := planFS(o.fullPlan)
	if err != nil {
		return fmt.Errorf("MANGOSIM_PLAN=%s: %s in its args: %v", o.planFile, execFSEnv, err)
	}
	if env != "" && fs != pfs {
		return fmt.Errorf("%s=%s but the plan %s was recorded under %s; drop %s", execFSEnv, fs, o.planFile, pfs, execFSEnv)
	}
	o.fs, o.fsSet = pfs, true
	return nil
}

// resolveFS sets o.fsDefault for this binary (execCrashFSDefault when it can
// open a crash scope, hasCrashHelper; disk.FSPosix otherwise) and fills o.fs
// from it when neither MANGOSIM_FS nor MANGOSIM_PLAN fixed the profile
// (!o.fsSet). Call it once, in planGuest, before any reader of o.fs or
// faultsLabel (the same pattern as resolveSched).
func (o *execOpts) resolveFS(canCrash bool) {
	if canCrash {
		o.fsDefault = execCrashFSDefault
	} else {
		o.fsDefault = disk.FSPosix
	}
	if !o.fsSet {
		o.fs = o.fsDefault
	}
}

// planFS is the filesystem profile a plan was recorded under: the last
// MANGOSIM_FS=<name> of its Args (as setSched reads MANGOSIM_SCHED), posix
// when it has none, and an error for a name this mangosim does not know.
func planFS(p *host.Plan) (disk.FSProfile, error) {
	fs := disk.FSPosix
	for _, a := range p.Args {
		if v, ok := strings.CutPrefix(a, execFSEnv+"="); ok {
			var err error
			if fs, err = disk.ParseFSProfile(v); err != nil {
				return 0, err
			}
		}
	}
	return fs, nil
}

// fsArgs are the plan Args entry that records the run's MANGOSIM_FS, written
// under every profile (the default and posix too): a replay of the plan then
// runs the recorded disk whatever the environment's MANGOSIM_FS says or the
// release's default is.
func (o *execOpts) fsArgs() []string {
	return []string{execFSEnv + "=" + o.fs.String()}
}

// execLegacyModel is the disk model of an exec trace whose header records
// none (written before WP4 PR2): strict, with the failed-fsync model its
// profile name selected then (only disk-linux and all-linux chose linux).
// It is frozen here rather than read from execProfiles, so a later change of
// a profile's model cannot reinterpret an old trace.
func execLegacyModel(faults string) disk.Model {
	m := disk.Strict
	if faults == "disk-linux" || faults == "all-linux" {
		m.FsyncErr = disk.FsyncErrLinux
	}
	return m
}

// execReplayModel is the disk model a replay or shrink re-run of the exec
// trace h runs: the header's (Header.DiskModel), or execLegacyModel of its
// profile when the header records none. mangosim exec has no model flag, and
// the profile name does not override a recorded model.
func execReplayModel(h host.Header) (disk.Model, error) {
	if h.Disk == "" {
		return execLegacyModel(h.Exec["faults"]), nil
	}
	return h.DiskModel()
}

// profileHelp documents the profiles for execHelp.
func profileHelp() string {
	var b strings.Builder
	for _, k := range []string{"none", "disk", "net", "all", "default", "disk-linux", "all-linux", "probe"} {
		line := fmt.Sprintf("                            %-8s", k)
		if len(k) > 8 {
			b.WriteString(line + "\n")
			line = strings.Repeat(" ", 36)
		}
		doc := execProfiles[k].Doc
		if !execProfiles[k].Stable {
			doc = experimentalFlag + doc
		}
		for _, w := range strings.Fields(doc) {
			if len(line)+1+len(w) > 80 {
				b.WriteString(line + "\n")
				line = strings.Repeat(" ", 36)
			}
			line += " " + w
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// execArmOn is the stdout line that opens the fault window: the testing
// package prints it just before it calls the test function, for a top-level
// test or benchmark and for each subtest, so under MANGOSIM_WHOLE two
// parallel top-level tests are open at once and the window closes with the
// last one's verdict (host.Arm.OffMatch). execArmOffMatch names the lines
// that close a run. execArmOff is the prefix of the lines an unframed run
// offers it (a Go 1.25/1.26 guest's plain -test.v); a framed one offers every
// frame. Child-process stdout, stderr and a frame inside a write (a child's
// stream the guest echoed or teed) never move the window (host.Sim.armCheck).
// All are guest-printed text: the host has no separate signal for the start
// of a test, so a guest that prints such a line itself (from init or
// TestMain) moves the window.
const (
	execArmOn  = "=== RUN "
	execArmOff = "--- "
)

// execArmOffMatch reports whether line ends the run whose "=== RUN " line
// (armedLine) opened it: the testing package's verdict for its name ("--- PASS:
// ", "--- FAIL: " or "--- SKIP: ", then the name up to a space; a subtest's
// verdict names the subtest's own run, never its parent's), or "PASS" or
// "FAIL", the binary's final verdict, which ends every open run before
// TestMain's teardown. A benchmark's "=== RUN " line carries no -cpu count
// while the "--- FAIL: " line processBench prints for it does
// (BenchmarkX-2), so the name may end in "-" and digits. "--- BENCH: " is no
// verdict: processBench prints one per -cpu x -count iteration, and the next
// iteration's body runs with no "=== RUN " of its own, so a passing benchmark
// ends at the final verdict.
func execArmOffMatch(armedLine, line []byte) bool {
	if len(line) == 4 && (string(line) == "PASS" || string(line) == "FAIL") {
		return true
	}
	name := bytes.TrimSpace(bytes.TrimPrefix(armedLine, []byte(execArmOn)))
	if len(name) == 0 {
		return false
	}
	var rest []byte
	switch {
	case bytes.HasPrefix(line, []byte("--- PASS: ")):
		rest = line[len("--- PASS: "):]
	case bytes.HasPrefix(line, []byte("--- FAIL: ")):
		rest = line[len("--- FAIL: "):]
	case bytes.HasPrefix(line, []byte("--- SKIP: ")):
		rest = line[len("--- SKIP: "):]
	default:
		return false
	}
	if i := bytes.IndexByte(rest, ' '); i >= 0 {
		rest = rest[:i]
	}
	if len(rest) > len(name)+1 && rest[len(name)] == '-' && bytes.HasPrefix(rest, name) && digits(rest[len(name)+1:]) {
		rest = rest[:len(name)]
	}
	return bytes.Equal(rest, name)
}

// digits reports whether s is one or more decimal digits.
func digits(s []byte) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0
}

// faultTune is MANGOSIM_FAULT_RATE and MANGOSIM_FAULTS_MIN: the rate multiplier
// (Rate, as written; "" is 1, unset) and the at-least-one-fault mode. Both
// are recorded in a plan's Args and a trace's exec header, and replays use
// them: the multiplier moves the slow-latency draws, which no plan lists.
// Close is MANGOSIM_NETCLOSE (host.NetConfig.Close, D10), recorded and replayed
// the same way; it is a model of the network, not a fault, so it applies to
// the whole run (and to the faults-off baseline) and needs no profile.
type faultTune struct {
	// Rate is MANGOSIM_FAULT_RATE in parseRate's 'g' form (a plan's or header's
	// as recorded).
	Rate  string         // "" means 1 (unset)
	Min   bool           // false: MANGOSIM_FAULTS_MIN unset or 0; true: at-least-one-fault mode
	Close host.CloseMode // MANGOSIM_NETCLOSE; zero (ClosePosixSim) = posix
}

// execFaultRates are the rates a seed draws among when the run draws
// (drawsRate): rate 1, then 0.3, then 0.1, one third each.
// The order is pinned: TestExecFaultRateDrawTable pins the draw of
// seeds 1:12, so a change of the set or the order is a visible change for
// users, never a silent one.
var execFaultRates = [3]float64{1, 0.3, 0.1}

// execFaultRateDraw is what an unset MANGOSIM_FAULT_RATE means under a fault
// profile other than none and without MANGOSIM_PLAN: each seed runs at its
// own rate, drawn from execFaultRates one third each (drawnFaultRate).
// Absent means 1, for ever, independently of this default, exactly as
// execSchedDefault's comment says for the scheduler: every plan and trace
// header written before the draw, and every seed whose draw gave 1 (which
// records nothing), carries no MANGOSIM_FAULT_RATE in its args or header,
// and the readers take an absent rate as 1 (planTune, loadExecRunZone's
// headerTune) — an old plan or trace replays at rate 1 whatever its seed
// would draw. A change here changes only what a fresh unset run resolves to;
// MANGOSIM_FAULT_RATE=1 pins the old run.

// drawnFaultRate is the rate seed runs at when the run draws: one of
// execFaultRates, a pure function of the seed (mixSeed). It draws from no
// seeded stream the run uses — the guest's draws, the clock, the scheduler
// never see it — so a seed that drew 1 gets the exact host.Config it got
// before the draw existed, and its trace is byte for byte the trace of
// origin/main (TestExecFaultsRate1Unchanged, hashcheck).
func drawnFaultRate(seed uint64) float64 {
	return execFaultRates[mixSeed(seed)%uint64(len(execFaultRates))]
}

// mixSeed mixes one seed for the rate draw: splitmix64's finalizer over the
// seed xored with a constant of its own. Host-side arithmetic on the seed
// alone; it consumes and reseeds nothing.
func mixSeed(seed uint64) uint64 {
	z := (seed ^ 0x9E3779B97F4A7C15) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 31)) * 0x94D049BB133111EB
	return z ^ (z >> 30)
}

// rateText is the one spelling a rate takes in a plan's args, a header's
// fault_rate and a record's fault_rate: parseRate's 'g' form of the float,
// and "" for 1 (a seed that drew 1 records nothing, so an absent rate reads
// as 1 for ever).
func rateText(v float64) string {
	if v == 1 {
		return ""
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// drawsRate reports whether this run's seeds draw their own fault rate: a
// MANGOSIM_FAULTS profile other than none, no plan (a plan replay runs the
// rate it was recorded under), and MANGOSIM_FAULT_RATE unset (an explicit
// rate, 1 included, applies to every seed as before). "" is the zero
// execOpts's no-profile, what setFaults writes as "none"; a hand-built opts
// must not count as drawing.
func (o *execOpts) drawsRate() bool {
	return o.fullPlan == nil && o.faults != "" && o.faults != "none" && o.tune.Rate == ""
}

// seedTune is the fault tune of seed's run: o.tune, with the seed's drawn
// rate in it when the run draws (drawsRate). The drawn rate is recorded
// where an explicit one is (opPlan's args, the header's fault_rate), and a
// seed that drew 1 records nothing (rateText), so its files do not change.
func (o *execOpts) seedTune(seed uint64) faultTune {
	if !o.drawsRate() {
		return o.tune
	}
	t := o.tune
	t.Rate = rateText(drawnFaultRate(seed))
	return t
}

// seedArm is the host.Arm of seed's run: o.arm when the seed drew 1 (the
// unset run's own arm, unchanged), and o.arm rebuilt at the seed's drawn rate
// otherwise. host.Arm is a read-only config, so equal fields draw identically.
func (o *execOpts) seedArm(seed uint64) *host.Arm {
	if !o.drawsRate() {
		return o.arm
	}
	if t := o.seedTune(seed); t.Rate != "" {
		return mustArm(o.profile, t, nil)
	}
	return o.arm
}

// parseRate parses a MANGOSIM_FAULT_RATE value: a finite number >= 0.
func parseRate(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, fmt.Errorf("MANGOSIM_FAULT_RATE=%q: want a number >= 0", s)
	}
	return v, nil
}

// scaleProb is p times rate, clamped to a valid probability.
func scaleProb(p, rate float64) float64 { return math.Min(1, math.Max(0, p*rate)) }

// scaled is profile p with every probability multiplied by rate (clamped to
// [0, 1]); latencies and the RTO are not rates and stay.
func (p execProfile) scaled(rate float64) execProfile {
	if rate == 1 {
		return p
	}
	d, n := &p.Disk, &p.Net
	d.EIOProb, d.ENOSPCProb, d.LostFsyncProb = scaleProb(d.EIOProb, rate), scaleProb(d.ENOSPCProb, rate), scaleProb(d.LostFsyncProb, rate)
	n.SlowProb, n.DropProb, n.ResetProb, n.LossProb = scaleProb(n.SlowProb, rate), scaleProb(n.DropProb, rate), scaleProb(n.ResetProb, rate), scaleProb(n.LossProb, rate)
	n.UDPReorderProb, n.UDPDupProb = scaleProb(n.UDPReorderProb, rate), scaleProb(n.UDPDupProb, rate)
	p.ProbeProb = scaleProb(p.ProbeProb, rate)
	return p
}

// args are the plan Args entries of t (none when both are unset).
func (t faultTune) args() []string {
	var a []string
	if t.Rate != "" {
		a = append(a, "MANGOSIM_FAULT_RATE="+t.Rate)
	}
	if t.Min {
		a = append(a, "MANGOSIM_FAULTS_MIN=1")
	}
	if t.Close != host.ClosePosixSim {
		a = append(a, "MANGOSIM_NETCLOSE="+t.Close.String())
	}
	return a
}

// newArm is the host.Arm of profile p under t with op faults ops (nil: draw).
func newArm(p execProfile, t faultTune, ops []host.FaultEvent) (*host.Arm, error) {
	rate := 1.0
	if t.Rate != "" {
		var err error
		if rate, err = parseRate(t.Rate); err != nil {
			return nil, err
		}
	}
	q := p.scaled(rate)
	a := &host.Arm{On: execArmOn, Off: execArmOff, OffMatch: execArmOffMatch, Disk: q.Disk, Net: q.Net, Ops: ops, ProbeProb: q.ProbeProb}
	// The forced fault goes to a stream the profile (not the scaled rates)
	// has: MANGOSIM_FAULT_RATE=0 MANGOSIM_FAULTS_MIN=1 is "exactly one fault".
	// ProbeProb has deliberately no entry in MinDisk/MinNet: MANGOSIM_FAULTS_MIN
	// is defined on disk ops and TCP segments, never on accepts or silent probers.
	a.MinDisk = t.Min && (p.Disk.EIOProb > 0 || p.Disk.ENOSPCProb > 0)
	a.MinNet = t.Min && (p.Net.DropProb > 0 || p.Net.ResetProb > 0 || p.Net.LossProb > 0)
	return a, nil
}

// mustArm is newArm for a tune already validated.
func mustArm(p execProfile, t faultTune, ops []host.FaultEvent) *host.Arm {
	a, err := newArm(p, t, ops)
	if err != nil {
		panic(err)
	}
	return a
}

// splitPlan splits a plan into its op faults (for host.Arm.Ops) and the
// rest, a time-based D2 plan (for host.Config.Plan; nil when it has none).
func splitPlan(p *host.Plan) (ops []host.FaultEvent, timed *host.Plan) {
	ops = []host.FaultEvent{}
	q := p.Clone()
	q.Faults = nil
	for _, e := range p.Faults {
		if host.IsOpFault(e.Kind) {
			ops = append(ops, e)
		} else {
			q.Faults = append(q.Faults, e)
		}
	}
	if len(q.Faults) == 0 && q.Gen == nil {
		return ops, nil
	}
	return ops, q
}

// planArm is splitPlan for a run of plan p: its Arm (the profile's and the
// tune's, with the plan's op faults) and its time-based rest. The Arm carries
// the plan's version (host.Arm.OpsVersion, which the host refuses unset with
// Ops): a version 2 plan decides no SYN or FIN drop, and replays as recorded.
func planArm(p *host.Plan, pr execProfile, pt faultTune) (*host.Arm, *host.Plan) {
	ops, timed := splitPlan(p)
	arm := mustArm(pr, pt, ops)
	arm.OpsVersion = p.Version
	return arm, timed
}

// planProfile is the MANGOSIM_FAULTS profile a plan was recorded under (its
// Args); "none" when it names none.
func planProfile(p *host.Plan) string {
	for _, a := range p.Args {
		if v, ok := strings.CutPrefix(a, "MANGOSIM_FAULTS="); ok {
			return v
		}
	}
	return "none"
}

// planTune is the MANGOSIM_FAULT_RATE, MANGOSIM_FAULTS_MIN and MANGOSIM_NETCLOSE a
// plan was recorded under (its Args). An unknown MANGOSIM_NETCLOSE is left to
// planCloseErr.
func planTune(p *host.Plan) (t faultTune) {
	for _, a := range p.Args {
		if v, ok := strings.CutPrefix(a, "MANGOSIM_FAULT_RATE="); ok {
			t.Rate = v
		}
		if a == "MANGOSIM_FAULTS_MIN=1" {
			t.Min = true
		}
		if v, ok := strings.CutPrefix(a, "MANGOSIM_NETCLOSE="); ok {
			t.Close, _ = host.ParseClose(v)
		}
	}
	return t
}

// planCloseErr rejects a plan whose MANGOSIM_NETCLOSE this mangosim does not know.
func planCloseErr(p *host.Plan) error {
	for _, a := range p.Args {
		if v, ok := strings.CutPrefix(a, "MANGOSIM_NETCLOSE="); ok {
			if _, err := host.ParseClose(v); err != nil {
				return fmt.Errorf("MANGOSIM_NETCLOSE in its args: %w", err)
			}
		}
	}
	return nil
}

// parseNetClose parses MANGOSIM_NETCLOSE ("" is posix).
func parseNetClose(s string) (host.CloseMode, error) {
	if s == "" {
		return host.ClosePosixSim, nil
	}
	m, err := host.ParseClose(s)
	if err != nil {
		return 0, fmt.Errorf("MANGOSIM_NETCLOSE=%q: want posix or linux", s)
	}
	return m, nil
}

// sameRate reports whether two MANGOSIM_FAULT_RATE strings are the same number
// ("" is 1).
func sameRate(a, b string) bool {
	f := func(s string) float64 {
		if s == "" {
			return 1
		}
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
	return f(a) == f(b)
}

// tuneFromEnv reads MANGOSIM_FAULT_RATE, MANGOSIM_FAULTS_MIN and MANGOSIM_NETCLOSE.
func tuneFromEnv(rate, min, netclose string) (faultTune, error) {
	t := faultTune{Rate: rate}
	var err error
	if t.Close, err = parseNetClose(netclose); err != nil {
		return t, err
	}
	if rate != "" {
		v, err := parseRate(rate)
		if err != nil {
			return t, err
		}
		t.Rate = strconv.FormatFloat(v, 'g', -1, 64)
	}
	switch min {
	case "", "0":
	case "1":
		t.Min = true
	default:
		return t, fmt.Errorf("MANGOSIM_FAULTS_MIN=%q: want 1 (or 0/unset)", min)
	}
	return t, nil
}

// setFaults resolves MANGOSIM_FAULTS, MANGOSIM_FAULT_RATE, MANGOSIM_FAULTS_MIN and
// MANGOSIM_PLAN into o. A plan file given as MANGOSIM_FAULTS is MANGOSIM_PLAN (the
// earlier form). A plan carries the rate and min it was recorded under; the
// environment may only repeat them. MANGOSIM_NETCLOSE (netclose) is the same,
// and needs no profile.
func (o *execOpts) setFaults(faults, planFile string, seedsSet bool, rate, min, netclose string) error {
	if faults == "" {
		faults = "none"
	}
	tune, err := tuneFromEnv(rate, min, netclose)
	if err != nil {
		return err
	}
	if _, ok := execProfiles[faults]; !ok && planFile == "" {
		planFile, faults = faults, ""
	}
	if planFile == "" {
		if faults == "none" && (tune.Rate != "" || tune.Min) {
			return fmt.Errorf("MANGOSIM_FAULT_RATE and MANGOSIM_FAULTS_MIN need a MANGOSIM_FAULTS profile (it is none)")
		}
		o.faults, o.profile, o.tune = faults, execProfiles[faults], tune
		if faults != "none" {
			if o.arm, err = newArm(o.profile, tune, nil); err != nil {
				return err
			}
		}
		return nil
	}
	b, err := os.ReadFile(planFile)
	if err != nil {
		return fmt.Errorf("MANGOSIM_PLAN: %w (MANGOSIM_FAULTS is none|disk|net|all|default|disk-linux|all-linux|probe)", err)
	}
	p, note, err := host.ParsePlan(b)
	if err != nil {
		return fmt.Errorf("MANGOSIM_PLAN=%s: %w", planFile, err)
	}
	if sc, ok := strings.CutPrefix(p.Target, "sim:"); ok {
		return fmt.Errorf("MANGOSIM_PLAN=%s: the plan of the sim.Run scenario %q, which mangosim exec does not run; run it with go test on the scenario's package", planFile, sc)
	}
	o.planNote = note // execPrepare prints it (this method has no writer)
	if err := p.Validate(1); err != nil {
		return fmt.Errorf("MANGOSIM_PLAN=%s: %w", planFile, err)
	}
	prof := planProfile(p)
	if faults != "" && faults != "none" && faults != prof {
		return fmt.Errorf("MANGOSIM_FAULTS=%s but the plan %s was recorded under %s; drop MANGOSIM_FAULTS", faults, planFile, prof)
	}
	pr, ok := execProfiles[prof]
	if !ok {
		return fmt.Errorf("MANGOSIM_PLAN=%s: unknown profile %q in its args", planFile, prof)
	}
	pt := planTune(p)
	if _, err := newArm(pr, pt, nil); err != nil {
		return fmt.Errorf("MANGOSIM_PLAN=%s: %w", planFile, err)
	}
	if err := planCloseErr(p); err != nil {
		return fmt.Errorf("MANGOSIM_PLAN=%s: %w", planFile, err)
	}
	if tune.Close != host.ClosePosixSim && tune.Close != pt.Close {
		return fmt.Errorf("MANGOSIM_NETCLOSE=%v differs from the plan %s (%v); drop it", tune.Close, planFile, pt.Close)
	}
	if (tune.Rate != "" && !sameRate(tune.Rate, pt.Rate)) || (tune.Min && !pt.Min) {
		return fmt.Errorf("MANGOSIM_FAULT_RATE/MANGOSIM_FAULTS_MIN differ from the plan %s (rate %q, min %v); drop them", planFile, pt.Rate, pt.Min)
	}
	if abs, err := filepath.Abs(planFile); err == nil {
		planFile = abs
	}
	o.faults, o.profile, o.planFile, o.tune = prof, pr, planFile, pt
	o.fullPlan = p
	o.arm, o.plan = planArm(p, pr, pt)
	if !seedsSet {
		o.lo, o.hi = p.Seed, p.Seed
	}
	return nil
}

// execSchedDefault is the goroutine order a fresh run of a binary with the
// sched set uses when MANGOSIM_SCHED is unset: random (Andrey, 2026-12-11).
// Absent means random, for ever, independently of this default: every
// recording and plan without a sched entry ran under random, so the readers
// take an absent entry as random, and a change here changes only what a fresh
// run resolves to.
const execSchedDefault = host.SchedRandom

// resolveSched fills o.sched for a binary with the sched set when neither the
// environment nor a plan named a mode: a fresh run gets execSchedDefault, and
// a MANGOSIM_PLAN with no MANGOSIM_SCHED entry was recorded under random.
// Call it once, after setSched and before the first reader of o.sched.
func (o *execOpts) resolveSched() {
	if o.sched == "" {
		if o.fullPlan != nil {
			o.sched = host.SchedRandom
		} else {
			o.sched = execSchedDefault
		}
	}
}

// setSched resolves MANGOSIM_SCHED (env) into o.sched, after setFaults: a
// MANGOSIM_PLAN recorded under a non-default mode (MANGOSIM_SCHED=<mode> in its
// args) runs under that mode, and the environment may only repeat it.
// "" and "random" are the same mode.
func (o *execOpts) setSched(env string) error {
	if _, err := host.ParseSched(env); err != nil {
		return fmt.Errorf("MANGOSIM_SCHED: %v", err)
	}
	o.sched = env
	if o.fullPlan == nil {
		return nil
	}
	ps := ""
	for _, a := range o.fullPlan.Args {
		if v, ok := strings.CutPrefix(a, "MANGOSIM_SCHED="); ok {
			ps = v
		}
	}
	if _, err := host.ParseSched(ps); err != nil {
		return fmt.Errorf("MANGOSIM_PLAN=%s: MANGOSIM_SCHED in its args: %v", o.planFile, err)
	}
	canon := func(s string) string {
		if s == "" {
			return host.SchedRandom
		}
		return s
	}
	if env != "" && canon(env) != canon(ps) {
		return fmt.Errorf("MANGOSIM_SCHED=%s differs from the plan %s (%s); drop it", env, o.planFile, canon(ps))
	}
	if env == "" {
		o.sched = ps
	}
	return nil
}

// schedArgs are the plan Args entry of a non-default MANGOSIM_SCHED.
func (o *execOpts) schedArgs() []string {
	if o.sched == "" || o.sched == host.SchedRandom {
		return nil
	}
	return []string{"MANGOSIM_SCHED=" + o.sched}
}

// faultsLabel is the report's faults field.
func (o *execOpts) faultsLabel() string {
	s := o.faults
	if o.planFile != "" {
		s += " (plan " + o.planFile + ")"
	}
	if o.fs != o.fsDefault {
		s += " [" + execFSEnv + "=" + o.fs.String() + "]"
	}
	return s
}

// opPlan is the replayable fault plan of one faulted run: every op fault it
// injected plus the time-based faults it ran with. A run that replayed an
// older plan (MANGOSIM_PLAN, o.fullPlan) records at host.RecordVersion of
// the plan's version, so the record replays as the run went: a version 1 or
// 2 plan decides no SYN or FIN drop, the run dropped them as its seed drew
// them, unrecorded, and a version 3 record of it would decide "no SYN or FIN
// drop" (TestExecPlanV2KeepsSYNDrop). A version 1 plan's record is version
// 2, the same run without the 0.1.x note on its replay. Every other record,
// a run with no plan or one of host.PlanVersion or later, writes
// host.FSPlanVersion with MANGOSIM_FS=<name> in Args (fsArgs), under the
// default profile or MANGOSIM_FS=posix, ext4 or xfs alike: the plan names the
// disk the run had, so a replay under another MANGOSIM_FS, or on a release
// with another default, is refused as newer or as a contradiction instead of
// running another disk. A record of a version 1 or 2 plan keeps
// host.RecordVersion of the plan's version, below FSPlanVersion, and carries
// no entry: that plan has none, so the run was posix, and versions 1 to 3
// may not carry one. A run under MANGOSIM_KNOBS pins the knob values it
// resolved in the args (knobsEnv), so a re-run of the plan resolves them
// without drawing; a run that resolved none pins "off", and a run without the
// variable carries no argument. The tune's rate is the seed's drawn one when
// the run draws (seedTune): a seed that drew 1 writes the plan with no
// MANGOSIM_FAULT_RATE entry, which every reader takes as 1, for ever.
func opPlan(o *execOpts, test string, seed uint64, r *host.Result) *host.Plan {
	v := host.FSPlanVersion // every plan that records its profile (fsArgs)
	if o.fullPlan != nil && o.fullPlan.Version < host.PlanVersion {
		v = host.RecordVersion(o.fullPlan.Version)
	}
	args := append(append([]string{"MANGOSIM_FAULTS=" + o.faults}, o.seedTune(seed).args()...), o.schedArgs()...)
	if v >= host.FSPlanVersion {
		args = append(args, o.fsArgs()...)
	}
	// Under MANGOSIM_KNOBS the plan pins the values the run resolved, so a
	// re-run does not depend on where the knob draw sits in the guest's
	// random stream; a run that resolved no knob says so with "off". With the
	// variable unset the plan carries no argument, so plan files written
	// without knobs stay byte-identical.
	if o.knobs != "" {
		k := knobsOf(r.Trace)
		switch {
		case len(k) == 0:
			args = append(args, knobsEnv+"=off")
		case pinnable(k):
			args = append(args, knobsEnv+"="+knobList(k, ","))
		}
	}
	p := &host.Plan{Format: host.PlanFormat, Version: v, Target: "exec:" + displayName(test), Seed: seed,
		Args: args}
	if o.plan != nil {
		p.Faults = append(p.Faults, o.plan.Clone().Faults...)
	}
	n := len(p.Faults)
	for i, e := range r.OpFaults {
		e.ID = n + i
		p.Faults = append(p.Faults, e)
	}
	return p
}

// injectedText is how an injected fault reads in a guest error message
// (wasip1's syscall error strings, and the net package's).
// FNetProbe has deliberately no entry: a silent prober sends nothing and
// injects no syscall error, so a probed failure (such as a shutdown hang)
// is never tagged fault-surfaced.
var injectedText = map[string][]string{
	host.FDiskEIO:    {"I/O error", "input/output error"},
	host.FDiskENOSPC: {"No space left on device", "no space left on device"},
	host.FNetReset:   {"Connection reset by peer", "connection reset", "broken pipe"},
	host.FNetLoss:    {"Connection reset by peer", "connection reset", "broken pipe"},
}

// faultSurfaced reports whether a failure is only the test's own error
// check reporting an injected error: no panic, and every error block of the
// test, subtests and every -test.count iteration included, names an error
// the run injected, and every failed iteration has one, including one the
// run ended inside (log.Fatal, os.Exit: no verdict frame), which has none,
// so such a run is never tagged (iterFrames). eb says what a
// block is: under ruleMarks a span testing marked as a t.Error or t.Fatal
// message (readErrBlocks), under rulePlain a block errorBlocks finds in out,
// the plain lines; under ruleUnread nothing is tagged. It is a triage aid
// (the class stays fault-fail): an untagged fault-fail failed in some other
// way under faults (wrong data, a panic, a hang), or the injected error was
// only logged or not named by the test's message, so untagged is not proof
// of corrupted state.
func faultSurfaced(test string, out []string, eb errBlocks, faults []host.FaultEvent) bool {
	kinds := map[string]bool{}
	for _, f := range faults {
		kinds[f.Kind] = true
	}
	for _, l := range out {
		l = strings.TrimPrefix(strings.TrimLeft(l, " "), execVerdictMarker)
		if strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ") {
			return false
		}
	}
	var iters [][][]string
	switch eb.rule {
	case ruleMarks:
		iters = eb.iters
	case rulePlain:
		iters = plainIters(test, out)
	default:
		return false
	}
	// Every iteration (-test.count > 1) is judged, not only the first: a
	// later one can fail on the state an earlier one's injected error left.
	// A failed iteration with no error block (t.FailNow with no message,
	// or an iteration the run ended inside: iterFrames.done) surfaced
	// nothing, and a run with no block at all (log.Fatal) neither:
	// untagged.
	for _, it := range iters {
		if len(it) == 0 {
			return false
		}
		for _, b := range it {
			if !namesInjected(b, kinds) {
				return false
			}
		}
	}
	return len(iters) > 0
}

// plainIters is the plain rule's iterations of a run: out split at the
// test's own --- FAIL lines, each part's errorBlocks (iterFrames).
func plainIters(test string, out []string) [][][]string {
	var iters [][][]string
	from := 0
	w := iterFrames{test: test}
	for i, l := range out {
		if w.frame(strings.TrimPrefix(l, execVerdictMarker)) {
			iters = append(iters, errorBlocks(out[from:i]))
			from = i + 1
		}
	}
	return w.done(iters, errorBlocks(out[from:]))
}

// errorBlocks splits a test's own output (one iteration, plainIters), as a
// guest without error marks prints it, into its error blocks, in print
// order. A block is a header plus its continuation lines. testing indents
// every line of a test's output by at least four spaces (go1.27.3
// testing.go indent, writeLine), so a header is a testLogLine indented by
// four spaces or more, or a joinedLogLine with four spaces or more before
// the file name (a test's error after guest output printed without a
// newline: the block starts at the file.go:N: part, so the guest text before
// it is not the block's). A line with fewer (std log's "2026/12/05 10:00:00
// wal.go:88: ..." under Lshortfile, an unindented file.go:N: line) is no
// header. A continuation line is indented by at least the header's indent
// plus 4 spaces, which is how testing indents the further lines of a
// message (8 spaces under a top-level test, 4 more per subtest level) and
// where testify puts "Error:" and the error. A line indented less (an
// unindented guest line, a tab-indented one) ends the block and belongs to
// no block; so does a === or --- line, and a line that is a header starts
// the next block. A ^V in front of a line is skipped. The shape
// cannot tell a guest line indented like testing from a test's (a known
// limit of this rule; readErrBlocks has none).
func errorBlocks(out []string) [][]string {
	var blocks [][]string
	for i := 0; i < len(out); i++ {
		head, indent := blockHeader(out[i])
		if head == "" {
			continue
		}
		block := []string{head}
		for i+1 < len(out) {
			c := strings.TrimPrefix(out[i+1], execVerdictMarker)
			t := strings.TrimLeft(c, " \t")
			if spaces(c) < indent+4 || testLogLine.MatchString(c) || strings.HasPrefix(t, "=== ") || strings.HasPrefix(t, "--- ") {
				break
			}
			block = append(block, c)
			i++
		}
		blocks = append(blocks, block)
	}
	return blocks
}

// blockHeader returns the text of the error header a line starts or carries
// ("" when it is none) and the header's indent in spaces: testing's indent,
// four spaces or more (errorBlocks).
func blockHeader(l string) (string, int) {
	if testLogLine.MatchString(l) {
		if spaces(l) < 4 {
			return "", 0
		}
		return l, spaces(l)
	}
	if loc := joinedLogLine.FindStringIndex(l); loc != nil {
		at := loc[0] + 1 // the file name; the spaces before it are testing's indent
		k := at
		for k > 0 && l[k-1] == ' ' {
			k--
		}
		if at-k < 4 {
			return "", 0
		}
		return l[at:], at - k
	}
	return "", 0
}

// spaces is the number of leading spaces of l.
func spaces(l string) int {
	return len(l) - len(strings.TrimLeft(l, " "))
}

// namesInjected reports whether any line of one error block names an error
// of a kind the run injected.
func namesInjected(block []string, kinds map[string]bool) bool {
	for _, bl := range block {
		for k := range kinds {
			for _, t := range injectedText[k] {
				if strings.Contains(bl, t) {
					return true
				}
			}
		}
	}
	return false
}

// faultSummary is "2 disk-eio, 1 net-reset" for a record.
func faultSummary(fs []host.FaultEvent) string {
	c := map[string]int{}
	for _, f := range fs {
		c[f.Kind]++
	}
	var ks []string
	for k := range c {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var parts []string
	for _, k := range ks {
		parts = append(parts, fmt.Sprintf("%d %s", c[k], k))
	}
	return strings.Join(parts, ", ")
}

// attribute decides a failing or virtually hanging faulted (test, seed)
// against its faults-off baseline: fault-fail when the baseline passes, a
// plain fail (or timeout, for a hang) otherwise (the failure is not the
// faults', or could not be checked). A hang is never tagged fault-surfaced:
// its own failure is the timeout, not an error the test's check reported. It
// never turns a failure into a pass.
func attribute(rec *execRecord, test string, out []string, eb errBlocks, faults []host.FaultEvent, base outcome) {
	rec.Baseline = base.Class
	hang := rec.Class == clsTimeout
	switch base.Class {
	case clsPass:
		rec.Class = clsFaultFail
		if hang {
			// rec.Reason is the faulted run's own timeout reason (the caller
			// keeps it in faultReason before the baseline runs); a virtual
			// timeout is deterministic per seed, so the baseline decides it.
			rec.Reason = fmt.Sprintf("hangs under faults (%s injected): %s; passes with faults off at this seed", faultSummary(faults), rec.Reason)
		} else {
			rec.Reason = fmt.Sprintf("fails under faults (%s injected), passes with faults off at this seed", faultSummary(faults))
			if faultSurfaced(test, out, eb, faults) {
				rec.Tag = tagFaultSurfaced
			}
		}
	case clsFail:
		if hang {
			rec.Reason = "times out under faults; fails with faults off too: " + base.Reason
		} else {
			rec.Reason = "fails with faults off too: " + base.Reason
		}
	default:
		rec.Reason = fmt.Sprintf("fails under faults (%s injected); the faults-off baseline was %s (%s), so the failure is not attributed to the faults", faultSummary(faults), base.Class, base.Reason)
	}
}

// writePlanFile writes a record's fault plan next to its trace.
func writePlanFile(dir string, p *host.Plan) (string, error) {
	f := filepath.Join(dir, "faults.json")
	return f, os.WriteFile(f, p.Marshal(), 0o644)
}

// shellQuote quotes s for a POSIX shell when it needs it. An s a terminal
// would act on (termSafe(s) != s) is ANSI-C quoted instead (shellANSIC), so a
// printed command holds no such byte raw and still runs the same argv (RR4):
// shrink -exec's replay hint and report's PlanReplay print guest arguments,
// the guest's own text, through this.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:,+@^") == "" {
		return s
	}
	if termSafe(s) != s {
		return shellANSIC(s)
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellQuotePath quotes a path mangosim prints as the positional argument of a
// command line meant to be pasted (a fork's replay line, the -from refusal, a
// view hint). A path whose first byte is `-` is relative, and gets "./" in
// front, so the pasted command takes it for the argument and not for a flag;
// then it goes through shellQuote. A path mangosim exec prints is absolute
// (execOutDir refuses a relative MANGOSIM_OUT), so its replay line and its view
// line need shellQuote only, as does a value that is a flag's own (-exec TRACE,
// NAME=value).
func shellQuotePath(p string) string {
	if strings.HasPrefix(p, "-") {
		p = "./" + p
	}
	return shellQuote(p)
}

func shellJoin(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = shellQuote(s)
	}
	return strings.Join(q, " ")
}
