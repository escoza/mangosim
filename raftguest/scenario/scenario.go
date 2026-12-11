// Package scenario builds host configs for the hashicorp/raft guest: N raft
// servers plus one client node (never faulted), seeded random faults, and
// runs the checker on the trace. It is host-side code.
package scenario

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// Guest is what a swarm draw needs to know about the guest it will run on:
// whether the guest was built with the stdoverlay sched set. A guest without
// it cannot honour a drawn run order, so on it a sched draw is not applied
// (the run is fifo) and the drawn args, plan and replay command carry no
// -schedmode. Every function that materialises a swarm draw (ApplySwarm,
// Resolve, SwarmHeaderArgs, PlanFor, ReplayCommand) takes a Guest, so a
// caller cannot write a swarm run's flags without naming the guest. Build
// one with GuestOf; the zero Guest is refused under -swarm.
type Guest struct {
	known    bool // true if built by GuestOf or GuestWithSched; the zero Guest is refused under -swarm
	schedSet bool // true if the guest was built with the stdoverlay sched set
	yieldSet bool // true if the guest was built with the stdoverlay yield set (GuestOf only)
}

// GuestOf is the Guest of the guest module wasm.
func GuestOf(wasm []byte) Guest {
	return Guest{known: true, schedSet: host.SchedMode(wasm) != "", yieldSet: host.YieldSet(wasm)}
}

// GuestWithSched is a Guest with or without the sched set, for callers that
// know it without the module at hand.
func GuestWithSched(set bool) Guest { return Guest{known: true, schedSet: set} }

// SchedSet reports whether the guest was built with the stdoverlay sched set.
func (g Guest) SchedSet() bool { return g.schedSet }

var errGuestUnknown = fmt.Errorf("scenario: -swarm needs the guest (scenario.GuestOf) to resolve its draw")

// ApplySwarm returns o with the drawn choice c applied: the rates and
// latency c drew (a rate it did not draw keeps o's value), the modes c
// enabled, Servers, Faults, the Mix (with its -mix spelling) and the client
// count (replacing any -clients in ExtraArgs). The result has Swarm off, so
// sim.Args of it is the explicit flag set that reproduces the run. A sched
// draw is applied only on a guest g with the sched set. It panics on the
// zero Guest.
func ApplySwarm(c host.SwarmChoice, o sim.RaftOptions, g Guest) sim.RaftOptions {
	if !g.known {
		panic(errGuestUnknown)
	}
	o.Swarm, o.SwarmModes = false, nil
	if c.EIO > 0 {
		o.EIO = c.EIO
	}
	if c.ENOSPC > 0 {
		o.ENOSPC = c.ENOSPC
	}
	if c.LostFsync > 0 {
		o.LostFsync = c.LostFsync
	}
	if c.Drop > 0 {
		o.Drop = c.Drop
	}
	if c.FsyncLat > 0 {
		o.FsyncLat = c.FsyncLat
	}
	if c.Has(host.SwarmModeFsyncErr) {
		o.FsyncErr = c.FsyncErr
	}
	if c.Has(host.SwarmModeTornProfile) {
		o.TornProfile = c.TornProfile
	}
	if c.Has(host.SwarmModeSched) && g.schedSet {
		// A drawn default is stored as "": the args omit it, so the options
		// then round-trip through them unchanged. On a guest without the
		// sched set the draw is not applied: o.Sched stays as it was and the
		// run is fifo.
		o.Sched = ""
		if schedNonDefault(c.Sched) {
			o.Sched = c.Sched
		}
	}
	o.Servers, o.Faults = c.Servers, c.Faults
	o.Mix, o.MixSpec = c.Mix, c.Mix.Spec()
	o.ExtraArgs = append(dropValueFlag(o.ExtraArgs, "clients"), "-clients", fmt.Sprint(c.Clients))
	return o
}

// schedNonDefault reports whether v names a run-queue order other than the
// default (uniform random): "" and "random" are the default, so a default run
// writes no -schedmode and keeps every existing run id, plan and header.
func schedNonDefault(v string) bool { return v != "" && v != host.SchedRandom }

// flagName is the flag a command-line token names ("" for a non-flag),
// and whether the token carries its own value ("-name=v").
func flagName(tok string) (name string, hasValue bool) {
	if !strings.HasPrefix(tok, "-") {
		return "", false
	}
	n, _, hv := strings.Cut(strings.TrimLeft(tok, "-"), "=")
	return n, hv
}

// dropValueFlag removes every "-name v", "--name v" and "-name=v" from args.
func dropValueFlag(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		n, hasV := flagName(args[i])
		if n != name {
			out = append(out, args[i])
		} else if !hasV {
			i++ // the value
		}
	}
	return out
}

// Resolve is the options a run of seed under o actually uses: o itself, or,
// with o.Swarm, o with the seed's swarm draw applied, plus the choice. It
// refuses Swarm with a Plan (the plan already holds the configuration) or a
// Branch (the prefix and the re-seeded run would draw differently), and the
// zero Guest under o.Swarm. g is the guest the run is for (ApplySwarm).
func Resolve(seed uint64, o sim.RaftOptions, g Guest) (sim.RaftOptions, *host.SwarmChoice, error) {
	if !o.Swarm {
		return o, nil, nil
	}
	if !g.known {
		return o, nil, errGuestUnknown
	}
	if o.Plan != nil {
		return o, nil, fmt.Errorf("-swarm does not combine with -plan: a plan's args already hold the drawn configuration")
	}
	if o.Branch != nil {
		return o, nil, fmt.Errorf("-swarm does not combine with -branch")
	}
	c := host.SwarmDraw(seed, o.SwarmSpace())
	return ApplySwarm(c, o, g), &c, nil
}

// SwarmHeaderArgs is args (a command line) as a trace header records it.
// With o.Swarm, -swarm and -swarm-modes are dropped and the drawn
// configuration is appended as explicit flags (which win over earlier
// ones), so raftsim <result> -seed reproduces the run on a host that has no
// swarm mode. The drawn choice is returned for Header.Swarm. Without
// o.Swarm, args come back unchanged and the choice is nil. g is the guest
// the run is for.
func SwarmHeaderArgs(seed uint64, args []string, o sim.RaftOptions, g Guest) ([]string, *host.SwarmChoice, error) {
	if !o.Swarm {
		return args, nil, nil
	}
	ro, c, err := Resolve(seed, o, g)
	if err != nil {
		return nil, nil, err
	}
	var kept []string
	for i := 0; i < len(args); i++ {
		switch n, hasV := flagName(args[i]); n {
		case "swarm": // a bool flag: no separate value
		case "swarm-modes":
			if !hasV {
				i++
			}
		default:
			kept = append(kept, args[i])
		}
	}
	return append(kept, sim.Args(ro)...), c, nil
}

// PlanFor materialises the fault plan of seed under o without running it:
// Run(wasm, seed, o) and Run(wasm, seed, o with Plan) give the same trace.
// Args are the raftsim flags that set o. g is the guest the plan is for.
func PlanFor(seed uint64, o sim.RaftOptions, g Guest) (*host.Plan, error) {
	if o.Branch != nil {
		return nil, fmt.Errorf("fault plans do not support -branch")
	}
	o, _, err := Resolve(seed, o, g) // Plan.Args are the drawn flags, without -swarm
	if err != nil {
		return nil, err
	}
	p, err := host.GeneratePlan(Config(seed, o))
	if err != nil {
		return nil, err
	}
	p.Target, p.Args = "raft", sim.Args(o)
	return p, nil
}

// ApplyModel sets o's FS and FsyncErr to m. A replay seeds the trace
// header's model (host.Header.DiskModel) with it before it parses the
// recorded args, so a model flag in the args still wins (R4).
func ApplyModel(o *sim.RaftOptions, m disk.Model) { o.FS, o.FsyncErr = m.FS, m.FsyncErr }

// Config is the host config of seed under o (sim.HostConfig, which panics
// on an unresolved -swarm o: Resolve it first with the guest).
func Config(seed uint64, o sim.RaftOptions) host.Config { return sim.HostConfig(seed, o) }

type Outcome struct {
	Seed   uint64          // the seed that was run
	Result *host.Result    // host result of the run (trace, hash, final state)
	Report *checker.Report // checker report on the trace
	// Options are the options the run used: o itself, or, under o.Swarm,
	// o with the seed's draw applied (Swarm off), so sim.Args(Options) are
	// the exact flags that replay the seed. Swarm is the drawn choice, nil
	// without -swarm.
	Options sim.RaftOptions
	Swarm   *host.SwarmChoice // the draw applied to Options; nil without -swarm
}

func (o *Outcome) Bad() bool { return !o.Report.OK() }

// ModelTags is the D9 label of a run, as printed on raftsim's BAD line:
// model="<disk models>" tags=<strictness tags, comma-separated, or none>
// (host.Result.DiskModel, StrictTags). A tag names a strict-model event the
// run's crashes exposed; it is a hint for whoever reads the violation, never
// a verdict (Bad ignores it).
func (o *Outcome) ModelTags() string {
	tags := "none"
	if len(o.Result.StrictTags) > 0 {
		tags = strings.Join(o.Result.StrictTags, ",")
	}
	return fmt.Sprintf("model=%q tags=%s", o.Result.DiskModel, tags)
}

func Run(wasm []byte, seed uint64, o sim.RaftOptions) (*Outcome, error) {
	g := GuestOf(wasm)
	ro, choice, err := Resolve(seed, o, g)
	if err != nil {
		return nil, err
	}
	if err := checkSched(g, ro, choice); err != nil {
		return nil, err
	}
	cfg := Config(seed, ro)
	if o.Branch != nil {
		b := *o.Branch
		b.Seed = seed
		cfg.Seed, cfg.Branch = o.BaseSeed, &b
	}
	r, err := host.Run(wasm, cfg)
	if err != nil {
		return nil, err
	}
	out := check(cfg, seed, r, o)
	out.Options, out.Swarm = ro, choice
	return out, nil
}

var schedWarn sync.Once

// checkSched refuses an explicit -schedmode that the guest cannot honour (it
// was built without the stdoverlay sched set, so it never asks for a sched
// seed and the flag would silently do nothing). A mode a swarm draw chose is
// not applied on such a guest (ApplySwarm): the run is fifo and one warning
// says so, so a swarm corpus stays valid across guests.
func checkSched(g Guest, o sim.RaftOptions, c *host.SwarmChoice) error {
	if c != nil && !g.schedSet && c.Has(host.SwarmModeSched) {
		schedWarn.Do(func() {
			fmt.Fprintf(os.Stderr, "sched: guest has no sched set; swarm sched draw %q not applied (fifo)\n", c.Sched)
		})
	}
	if o.Yield > 0 && !g.yieldSet {
		return fmt.Errorf("-yield %d: the guest has no yield set (build it with the stdoverlay yield set), so the flag would do nothing", o.Yield)
	}
	if !schedNonDefault(o.Sched) || g.schedSet {
		return nil
	}
	return fmt.Errorf("-schedmode %s: the guest has no sched set (build it with the stdoverlay sched set), so the flag would do nothing", o.Sched)
}

// Snapshot runs the BaseSeed prefix up to o.Branch.At once.
func Snapshot(wasm []byte, o sim.RaftOptions) (*host.Snapshot, error) {
	if o.Swarm {
		return nil, fmt.Errorf("-swarm does not combine with -branch")
	}
	cfg := Config(o.BaseSeed, o)
	b := *o.Branch
	cfg.Branch = &b
	return host.TakeSnapshot(wasm, cfg)
}

// BranchWaitNote says that a host wait moved a branch point, as the commands
// that take a snapshot (mangosim replay -from, raftsim's sweep -fork) print
// it after their own lead ("-at D: " or "-branch D: "): "<wait>; using the
// next branch point with no node in a host wait, <point> (<moved> later)",
// moved counted from the first scheduler point the branch point waited at
// (Snapshot.Waited.From). "" when nothing moved: no snapshot (the run ended
// before the point), no host wait deferred the point, or the wait ended in
// the instant it was recorded.
func BranchWaitNote(sn *host.Snapshot) string {
	if sn == nil || sn.Waited == nil || sn.At == sn.Waited.From {
		return ""
	}
	return fmt.Sprintf("%s; using the next branch point with no node in a host wait, %v (%v later)", sn.Waited.Wait(), sn.At, sn.At-sn.Waited.From)
}

// RunFork forks seed from a snapshot taken with Snapshot(wasm, o).
func RunFork(sn *host.Snapshot, seed uint64, o sim.RaftOptions) (*Outcome, error) {
	return RunForkWith(sn, seed, o, nil)
}

// RunForkWith is RunFork with adjust applied to the forked run's host config
// (host.Snapshot.ForkWith).
func RunForkWith(sn *host.Snapshot, seed uint64, o sim.RaftOptions, adjust func(*host.Config)) (*Outcome, error) {
	if o.Swarm {
		return nil, fmt.Errorf("-swarm does not combine with -branch")
	}
	r, err := sn.ForkWith(seed, o.Prof, adjust)
	if err != nil {
		return nil, err
	}
	return check(Config(seed, o), seed, r, o), nil
}

func check(cfg host.Config, seed uint64, r *host.Result, o sim.RaftOptions) *Outcome {
	tc := time.Now()
	rep := checker.CheckWith(r.Trace, cfg.Servers, checker.KitConfig{FsyncErr: o.FsyncErr})
	rep.HostBound = shard.MemCapReasons(r.MemCapHit) // a host bound killed a guest: never clean, for every Inconclusive() reader
	if o.Prof != nil {
		o.Prof.AddCheck(time.Since(tc))
	}
	return &Outcome{Seed: seed, Result: r, Report: rep, Options: o}
}

// ReplayCommand is the CLI line that replays a seed on the guest g. When the
// draw cannot be resolved (Resolve fails, for instance the zero Guest under
// -swarm), the unresolved line is appended with
// " # replay flags unresolved: <err>": it is visibly not trustworthy instead
// of a wrong command printed as if right. A resolved line carries no marker.
func ReplayCommand(seed uint64, o sim.RaftOptions, g Guest) string {
	unresolved := ""
	if ro, _, err := Resolve(seed, o, g); err == nil {
		o = ro // a swarm seed replays from its drawn flags, without -swarm
	} else {
		unresolved = " # replay flags unresolved: " + err.Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "go run ./cmd/mangosim raftsim -wasm raft.wasm -seed %d -servers %d -faults %d", seed, o.Servers, o.Faults)
	if o.Bugs != "" {
		fmt.Fprintf(&b, " -bug %s", o.Bugs)
	}
	if !o.Torn {
		b.WriteString(" -torn=false")
	}
	if o.LostFsync > 0 {
		fmt.Fprintf(&b, " -lostfsync %g", o.LostFsync)
	}
	if o.EIO > 0 {
		fmt.Fprintf(&b, " -eio %g", o.EIO)
	}
	if o.ENOSPC > 0 {
		fmt.Fprintf(&b, " -enospc %g", o.ENOSPC)
	}
	if o.FsyncLat > 0 {
		fmt.Fprintf(&b, " -fsynclat %v", o.FsyncLat)
	}
	fmt.Fprintf(&b, " -fsyncerr %v", o.FsyncErr) // always: the line names its disk model
	if o.TornProfile != disk.TornPosix {
		fmt.Fprintf(&b, " -tornprofile %v", o.TornProfile)
	}
	fmt.Fprintf(&b, " -fs %v", o.FS)
	if o.Drop > 0 {
		fmt.Fprintf(&b, " -drop %g", o.Drop)
	}
	if o.PartDrops {
		b.WriteString(" -partdrop")
	}
	if o.SYNReturn {
		b.WriteString(" -synreturn")
	}
	if o.NetClose != host.ClosePosixSim {
		fmt.Fprintf(&b, " -netclose %v", o.NetClose)
	}
	if o.PowerLoss != host.PowerLossReset {
		fmt.Fprintf(&b, " -netpower %v", o.PowerLoss)
	}
	if o.KeepAlive != 0 {
		fmt.Fprintf(&b, " -keepalive %v", o.KeepAlive)
	}
	if o.ClockCharge > 0 {
		fmt.Fprintf(&b, " -clockcharge %v", o.ClockCharge)
	}
	if o.ClockPhase != host.ClockPhaseNone {
		fmt.Fprintf(&b, " -clockphase %v", o.ClockPhase)
	}
	if o.SpinYield > 0 {
		fmt.Fprintf(&b, " -spinyield %v", o.SpinYield)
	}
	if schedNonDefault(o.Sched) {
		fmt.Fprintf(&b, " -schedmode %s", o.Sched)
	}
	if o.Yield > 0 {
		fmt.Fprintf(&b, " -yield %d", o.Yield)
	}
	if o.GetPut {
		b.WriteString(" -getput")
	}
	if o.ReadMode != "mix" && o.ReadMode != "" {
		fmt.Fprintf(&b, " -read %s", o.ReadMode)
	}
	if o.MixSpec != "" {
		fmt.Fprintf(&b, " -mix %s", o.MixSpec)
	}
	if len(o.ExtraArgs) > 0 {
		fmt.Fprintf(&b, " -args '%s'", strings.Join(o.ExtraArgs, " "))
	}
	if o.GOGC != "" {
		fmt.Fprintf(&b, " -gogc %s", o.GOGC)
	}
	if o.MemMiB > 0 {
		fmt.Fprintf(&b, " -mem %d", o.MemMiB)
	}
	if o.StopAt != 20*time.Second {
		fmt.Fprintf(&b, " -stop %v", o.StopAt)
	}
	if o.Liveness {
		b.WriteString(" -liveness")
		if o.LivenessAt > 0 {
			fmt.Fprintf(&b, " -liveness-at %v", o.LivenessAt)
		}
		if o.LivenessBound > 0 {
			fmt.Fprintf(&b, " -liveness-bound %v", o.LivenessBound)
		}
	}
	if o.RestartOnExit {
		b.WriteString(" -restart-on-exit")
		if o.RestartDelay > 0 {
			fmt.Fprintf(&b, " -restart-delay %v", o.RestartDelay)
		}
		if o.RestartMax > 0 {
			fmt.Fprintf(&b, " -restart-max %d", o.RestartMax)
		}
		if o.RestartInterval > 0 {
			fmt.Fprintf(&b, " -restart-interval %v", o.RestartInterval)
		}
	}
	if o.Branch != nil {
		fmt.Fprintf(&b, " -fast -branch %v -base %d", o.Branch.At, o.BaseSeed)
	}
	b.WriteString(" -trace t.txt")
	b.WriteString(unresolved)
	return b.String()
}
