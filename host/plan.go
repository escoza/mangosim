package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// A Plan is an explicit fault plan (D2): an ordered list of fault events in
// virtual time, plus the seed that drives everything a plan does not list
// (scheduling, latencies, the per-op disk and packet rates of the options).
// It is the substrate for shrinking (Q1) and for regression runs across
// guest builds: a seed is a replay key for one guest build only, but a plan
// applies the same faults at the same virtual times and targets to any build.
//
// Running a plan instead of the seeded random faults (Config.Plan) changes no
// random stream: the seeded draw that Gen describes is on its own stream
// (faultPlanStream), which a plan run does not draw from, so an unedited plan
// reproduces its seed's trace byte for byte, and removing a fault from a plan
// leaves every random stream as it was. A version 1 plan (mangosim 0.1.x)
// applies its faults as written; its host drew the plan from the message
// delays' stream, so the delays around them are this release's (PlanNoteV1).
// A version 2 plan applies its faults as written, and decides no SYN or FIN
// drop: those stay its seed's draws, as in the run it was recorded in
// (ctlPlanVersion).
type Plan struct {
	Format  string `json:"format"`  // PlanFormat
	Version int    `json:"version"` // PlanVersion (3) for a plan that records no filesystem profile, FSPlanVersion (4) for one that does (every plan mangosim exec writes); ParsePlan reads 1 to maxPlanVersion; RecordVersion for a record of a run that replayed a plan
	// Target is the registry name of the target that wrote the plan ("raft",
	// "nsq", or "exec:<test>" from the exec writer); shrink looks it up in the
	// target registry. Empty in a plan written before the writers set it, or a
	// hand-built one.
	Target string `json:"target,omitempty"`
	// Seed is the run's seed the plan was generated from.
	Seed uint64 `json:"seed"`
	// Args are the target CLI flags (raftsim's) that set the run's options;
	// `raftsim -plan` applies them before its own command line.
	Args []string `json:"args,omitempty"`
	// Gen is the seeded draw the plan was generated from: provenance only. A
	// run of the plan draws nothing from it (planRandom); nil means no draw
	// (a hand-written plan on a run with no random faults).
	Gen *PlanGen `json:"generator,omitempty"`
	// Lifted marks a plan that lists the run's legacy random partitions and
	// kills (Net.RandPartitions, RandKills) as events too, with IDs before the
	// generator's (LiftPlan): a run of it skips that draw, whatever the counts
	// on the Config say. false: a run of the plan draws them, as GeneratePlan
	// leaves them out.
	Lifted bool `json:"lifted,omitempty"`
	// Derived marks a plan that is not a subset of the run it came from:
	// the shrinker merged faults or moved them in time. Note says how.
	Derived bool         `json:"derived,omitempty"`
	Note    string       `json:"note,omitempty"` // with Derived: how the shrinker derived it; else a free-form note
	Faults  []FaultEvent `json:"faults"`         // the plan's faults, applied in ID order
	// Liveness is the run's liveness phase with its core pinned (K5); nil =
	// none. A run of the plan uses it over Config.Liveness.
	Liveness *LivenessSpec `json:"liveness,omitempty"`
	// Supervisor is the run's supervisor restart policy; nil = none. A run
	// of the plan uses it over Config.Supervisor.
	Supervisor *SupervisorSpec `json:"supervisor,omitempty"`
}

const (
	PlanFormat = "mangosim-fault-plan"
	// PlanVersion is the plan version of a plan that records no filesystem
	// profile: GeneratePlan (raft, nsq and sim.Run plans carry none), and a
	// record of a run that replayed a version 3 plan (RecordVersion, which
	// records a version 1 or 2 plan at version 2). A
	// mangosim exec plan of this version was written by a release whose
	// default profile was posix, and replays on posix. ParsePlan reads versions
	// 1 to maxPlanVersion.
	PlanVersion = 3
	// FSPlanVersion is the plan version written for a plan that records its
	// filesystem profile (PlanFSEnv in Args): every plan mangosim exec writes
	// (under the ext4 default for crash runs, the posix default for non-crash
	// runs, or an explicit MANGOSIM_FS=posix, ext4 or xfs). A release that
	// reads plans only up to PlanVersion refuses it with the higher-version
	// error, and one that read version 4 but paired it with a non-posix entry
	// alone refuses a posix one by its own rule: neither runs such a plan
	// under another profile than the recorded one.
	FSPlanVersion = 4
	// maxPlanVersion is the highest plan version this host reads: ParsePlan,
	// and the plan a trace header embeds (CheckTraceVersion). Never below
	// FSPlanVersion. A version 1 plan comes with a note (PlanNote); a version
	// 2 plan replays as recorded (ctlPlanVersion); a version 4 plan carries a
	// PlanFSEnv argument naming a profile this release knows (FSPlanVersion).
	maxPlanVersion = 4
	// ctlPlanVersion is the first plan version whose op faults (Arm.Ops)
	// decide SYN and FIN drops (FSYNDrop, FFINDrop). A plan older than it
	// holds no such event, and the run it was recorded in dropped a SYN or
	// FIN as its seed drew it, unrecorded; its replay does the same
	// (armCtl), so the trace is the recorded one.
	ctlPlanVersion = 3
	// PlanFSEnv is the plan Args key for the recorded filesystem profile
	// ("MANGOSIM_FS=<name>"). Only a version FSPlanVersion plan may carry it,
	// and every version FSPlanVersion plan must carry exactly one valid value.
	PlanFSEnv = "MANGOSIM_FS"
)

// PlanGen describes the seeded random fault draw (planRandom).
type PlanGen struct {
	Faults   int      `json:"faults"`  // fault count the draw makes
	Servers  int      `json:"servers"` // nodes the draw targets, >= 1 (Config.Servers resolved; Validate refuses 0)
	From, To Dur      `json:"-"`       // virtual window the fault times draw in, [From, To)
	Mix      FaultMix `json:"mix"`     // kind weights the draw uses
}

type planGenJSON struct {
	Faults  int      `json:"faults"`  // wire form of PlanGen.Faults
	Servers int      `json:"servers"` // wire form of PlanGen.Servers
	From    Dur      `json:"from"`    // wire form of PlanGen.From
	To      Dur      `json:"to"`      // wire form of PlanGen.To
	Mix     FaultMix `json:"mix"`     // wire form of PlanGen.Mix
}

func (g PlanGen) MarshalJSON() ([]byte, error) {
	return json.Marshal(planGenJSON{g.Faults, g.Servers, g.From, g.To, g.Mix})
}

func (g *PlanGen) UnmarshalJSON(b []byte) error {
	var j planGenJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*g = PlanGen{j.Faults, j.Servers, j.From, j.To, j.Mix}
	return nil
}

// Fault kinds. One faultKinds row each (faultkinds.go), in this order: the
// table is the draw order genFaults walks, and it is append-only.
const (
	FPartition    = "partition"      // Nodes cut off from the rest for Dur
	FOneWay       = "oneway"         // traffic from Nodes[0] to the rest dropped/held for Dur
	FIsolate      = "isolate-leader" // the leader at At (from its LEADER line) cut off for Dur; OneWay
	FKill         = "kill"           // kill -9 Nodes[0]; restart after Dur (0: stay dead)
	FPowerLoss    = "power-loss"     // kill plus disk crash; restart after Dur (0: stay dead)
	FPowerLossAll = "power-loss-all" // power loss of every node in Nodes at once; restart Nodes[i] after Durs[i]
	FPause        = "pause"          // Nodes[0] not scheduled for Dur
	FClockStep    = "clock-step"     // Nodes[0]'s monotonic clock +Mono, realtime clock +Real
	FSlowDisk     = "slow-disk"      // Nodes[0]'s fsync latency x Factor for Dur

	// Persistent disk fault states (DiskFault, disk/states.go) on each disk
	// of Nodes, for Dur (0: until the run ends; read-only and shutdown also
	// end at a power loss, which remounts). Research claims are rows of
	// the research notes.
	FDiskFull   = "disk-full"   // allocating writes (they land the allocated-block prefix), mkdir, and create (posix, xfs) or rename (posix): ENOSPC
	FBadRange   = "bad-range"   // bytes [From, To) of Path (To 0: to EOF; Path "": the largest file): uncached reads EIO, fsync with dirty data there EIO (C115)
	FFSReadonly = "fs-readonly" // ext4 remount-ro after a journal fault: every mutating op EROFS (C14, C136)
	FFSShutdown = "fs-shutdown" // XFS shutdown after a journal fault: every op EIO, reads included (C34)

	FSlowIO = "slow-io" // Nodes[0]'s read, write and metadata-call latency (ReadLat, WriteLat, OpLat) x Factor for Dur; fsync keeps slow-disk

	FCrossFile = "cross-file" // a point event: Nodes[0]'s next torn crash loses Path's unsynced data and keeps Path2's latest journal op and data (disk.FS.SetCrashPick; "": resolved when it fires)
)

// IsDiskState reports whether kind is a persistent disk fault kind: the
// faultKinds rows flagged disk (faultkinds.go).
func IsDiskState(kind string) bool {
	fk := kindRow(kind)
	return fk != nil && fk.disk
}

// IsTimed reports whether kind is a faultKinds row: a fault planned at a
// time, whose time, window and node guided search may edit, not one fired
// at an op index (IsOpFault) or a disk pick (FDiskPick).
func IsTimed(kind string) bool { return kindRow(kind) != nil }

// IsWindow reports whether kind is a faultKinds row flagged window: one
// window on its Nodes, which shrink merges with another on the same nodes.
func IsWindow(kind string) bool {
	fk := kindRow(kind)
	return fk != nil && fk.window
}

// TimedKinds lists the faultKinds rows' kinds in draw order (a fresh slice):
// the kinds IsTimed reports, for tests that every reader covers each row.
func TimedKinds() []string {
	out := make([]string, len(faultKinds))
	for i, fk := range faultKinds {
		out[i] = fk.kind
	}
	return out
}

// FaultEvent is one fault in a plan. ID is its position in the seeded draw:
// events are applied (and traced) in ID order, stable for equal IDs, so an
// unedited plan matches its seed exactly; the file lists them by time.
type FaultEvent struct {
	ID     int    `json:"id"`               // position in the seeded draw; events apply in this order
	At     Dur    `json:"at"`               // virtual ns the fault fires at
	Kind   string `json:"kind"`             // fault kind, an F* constant (faultkinds.go)
	Nodes  []int  `json:"nodes,omitempty"`  // targeted nodes; empty = resolved at run time (isolate-leader)
	Dur    Dur    `json:"dur,omitempty"`    // virtual ns the fault lasts (kill, power-loss: restart delay; 0 = stay dead)
	Durs   []Dur  `json:"durs,omitempty"`   // per-node restart delays (power-loss-all), parallel to Nodes
	OneWay bool   `json:"oneway,omitempty"` // isolate-leader: true drops only traffic out of the leader
	Mono   Dur    `json:"mono,omitempty"`   // clock step: monotonic clock jump, virtual ns (>= 0)
	Real   Dur    `json:"real,omitempty"`   // clock step: wall-clock jump, virtual ns (either sign)
	Factor int    `json:"factor,omitempty"` // slow-disk, slow-io: I/O slowdown multiplier (x)
	// Op is the op index of an op fault (arm.go: FDiskEIO etc.).
	Op int `json:"op,omitempty"`
	// Path, From and To name a bad range (FBadRange): the file, resolved
	// when the fault fires, and its bytes [From, To).
	Path string `json:"path,omitempty"`
	From int64  `json:"from,omitempty"` // bad range's first byte (FBadRange)
	To   int64  `json:"to,omitempty"`   // bad range's end byte, exclusive (FBadRange)
	// Path2 is a cross-file pick's b (FCrossFile; Path is its a): the
	// file whose latest journal op and unsynced data the crash keeps; "" =
	// resolved when the event fires (disk.FS.CrossFileB), and for every
	// other kind.
	Path2 string `json:"path2,omitempty"`
}

// Dur is a time.Duration that is a string ("1.234567891s") in JSON. Go's
// Duration.String and ParseDuration round-trip exactly.
type Dur time.Duration

func (d Dur) D() time.Duration { return time.Duration(d) }
func (d Dur) String() string   { return time.Duration(d).String() }

func (d Dur) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Dur) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		var ns int64
		if err2 := json.Unmarshal(b, &ns); err2 != nil {
			return fmt.Errorf("duration %s: want a string like \"1.5s\" or integer nanoseconds", b)
		}
		*d = Dur(ns)
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Dur(v)
	return nil
}

// PlanNote is what ParsePlan tells a caller about the plan it read: "" when
// there is nothing to say, else one sentence on what a run of the plan here
// does and how to replay that run. Every caller prints the note before it
// runs the plan (TestParsePlanNoteHandled).
type PlanNote string

// PlanNoteV1 is the note for a version 1 plan read by a host that writes a
// later version (planNote). The sentence says what the run does (the faults
// as written, under this release's message delays, so not the 0.1.x run)
// and the one thing a user can act on: this file never replays the 0.1.x
// run here, and a record of this run replays this run. A record this host
// writes of the run is never a version 1 plan (RecordVersion), so the note
// is printed for the 0.1.x file alone, never for this host's own record.
const PlanNoteV1 PlanNote = "fault plan version 1 (mangosim 0.1.x): its faults apply as written with this release's message delays, so the run is not the 0.1.x one; to replay this run, replay a record of it (faults.json, the trace header), not this file"

// planNote is the note for a plan of version version read by a host that
// writes version written (PlanVersion): PlanNoteV1 for a version 1 plan
// under a host that writes a later version; "" for the version the host
// writes (the run is the recorded one), for every later version, which the
// newer refusal turns away first, and for the versions below 1, refused
// first. written is a parameter so that TestPlanNote can walk the host's
// version too: this host writes 1, where every note is "".
func planNote(version, written int) PlanNote {
	if version == 1 && version < written {
		return PlanNoteV1
	}
	return ""
}

// RecordVersion is the plan version of a record this host writes of a run
// that replayed a plan of version v (mangosim exec's faults.json and trace
// header, raftsim's -faultsout file and trace header): the record's version
// is whatever lets the record replay to the trace it was written from, and
// of those versions the lowest one that is not a 0.1.x plan. A version 1
// plan runs here as this release's run: its faults as written, the SYN and
// FIN drops its seed drew (every version below ctlPlanVersion, oldPlan), so
// its record at version 1 or 2 replays that run, and at the versions from
// ctlPlanVersion decides those drops from its op list, which holds none of
// them (they went unrecorded), and gives another trace
// (TestExecPlanV2KeepsSYNDrop). Version 1 is set aside because
// its replay prints PlanNoteV1, about a record this release wrote
// (TestRaftsimPlanV1Record); so the record is version 2. A plan of version 2
// or later is recorded at its own version: its run is the recorded one. ctl
// is a parameter so that TestRecordVersion can walk it: under a host where
// version 2 already decides the drops, only version 1 replays the run, and
// the record keeps it.
func RecordVersion(v int) int { return recordVersion(v, ctlPlanVersion) }

func recordVersion(v, ctl int) int {
	if v < 2 && 2 < ctl {
		return 2
	}
	return v
}

// ParsePlan decodes and checks a plan file of a version this host reads, 1
// to maxPlanVersion. Unknown fields are an error, so a typo cannot silently
// drop a fault. A plan of this format with a version above maxPlanVersion is
// refused as written by a newer mangosim before the strict decode, so its
// new keys are not reported as unknown fields. A version FSPlanVersion (4)
// plan must carry exactly one valid PlanFSEnv argument (posix included), and
// an older plan (versions 1 to 3) must not carry PlanFSEnv. The note
// (PlanNote) is "" except for a plan older than PlanVersion.
func ParsePlan(b []byte) (*Plan, PlanNote, error) {
	return parsePlan(b, maxPlanVersion)
}

// parsePlan is ParsePlan with an explicit upper version bound maxVer, so tests
// can exercise the version-3 reader path directly against a version-4 plan.
func parsePlan(b []byte, maxVer int) (*Plan, PlanNote, error) {
	var v struct {
		Format  string `json:"format"`  // Plan.Format; "" if absent
		Version int    `json:"version"` // Plan.Version; 0, null or absent is not newer; the strict decode below refuses it
	}
	if json.Unmarshal(b, &v) == nil && v.Format == PlanFormat && v.Version > maxVer {
		return nil, "", fmt.Errorf("fault plan: written by a newer mangosim (plan version %d, this one reads up to %d); run it with the release that wrote it", v.Version, maxVer)
	}
	var p Plan
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, "", fmt.Errorf("fault plan: %w", err)
	}
	if p.Format != PlanFormat {
		return nil, "", fmt.Errorf("fault plan: format %q, want %q", p.Format, PlanFormat)
	}
	if p.Version < 1 || p.Version > maxVer {
		return nil, "", fmt.Errorf("fault plan: version %d, this host reads versions 1 to %d", p.Version, maxVer)
	}
	if err := checkPlanFS(p.Version, p.Args); err != nil {
		return nil, "", err
	}
	return &p, planNote(p.Version, PlanVersion), nil
}

// checkPlanFS is the rule that ties a plan's version to its filesystem
// argument, the PlanFSEnv entry (MANGOSIM_FS=<name>) mangosim exec writes for
// every run, whatever its profile. No correct writer produces any other
// pairing, and a reader that guessed would run another disk than the run was
// recorded under, so both readers of a plan refuse them (ParsePlan;
// ReadTraceFile for the plan a trace header embeds):
//
//   - version FSPlanVersion or later: exactly one PlanFSEnv entry, naming a
//     profile this release knows, posix included (a run that asked for posix
//     records it, since the default is another profile). A release that reads
//     plans only up to PlanVersion has already refused the file as newer,
//     which is the point of the version: it ran such a plan under posix
//     without saying so;
//   - an older version: no PlanFSEnv entry. Such a plan was written by a
//     release under the posix default, replays on posix, and no release wrote
//     the entry at version PlanVersion, so the file was edited.
//
// An argument that only starts like the entry (MANGOSIM_FS alone,
// MANGOSIM_FSX=..., X=MANGOSIM_FS=ext4) is not one, as nowhere reads it.
func checkPlanFS(version int, args []string) error {
	var entries []string // every PlanFSEnv entry, as written
	for _, a := range args {
		if strings.HasPrefix(a, PlanFSEnv+"=") {
			entries = append(entries, a)
		}
	}
	if version < FSPlanVersion {
		if len(entries) > 0 {
			return fmt.Errorf("fault plan: version %d carries %s; filesystem plans require version %d", version, PlanFSEnv, FSPlanVersion)
		}
		return nil
	}
	if len(entries) != 1 {
		return fmt.Errorf("fault plan: version %d requires %s in args, have %d", version, PlanFSEnv, len(entries))
	}
	name := strings.TrimPrefix(entries[0], PlanFSEnv+"=")
	if _, err := disk.ParseFSProfile(name); err != nil {
		return fmt.Errorf("fault plan: version %d %s=%q: %w", version, PlanFSEnv, name, err)
	}
	return nil
}

// Marshal is the plan file: indented JSON, faults sorted by time.
func (p *Plan) Marshal() []byte {
	q := p.Clone()
	q.Sort()
	if q.Faults == nil {
		q.Faults = []FaultEvent{}
	}
	j, _ := json.MarshalIndent(q, "", "  ")
	return append(j, '\n')
}

// DropFaults empties the timed fault list and keeps the generator: the
// timed-faults-off control in one step, what writing the plan (-faultsout),
// editing its faults to [] and running it (-plan) does by hand, and what
// -dropfaults runs. Every random stream stays as it was, the per-message
// network delays included, because the plan draws from a stream of its own
// (faultPlanStream); a -faults 0 run is the same control. It changes
// nothing else: Args (the per-op faults -eio, -enospc, -lostfsync, -drop and
// -faultpick picks) stay, because each of those draws only while its
// probability is above 0, so zeroing one removes draws and shifts the disk
// or network stream: that run is not this one's control.
func (p *Plan) DropFaults() { p.Faults = []FaultEvent{} }

// Clone deep-copies the plan.
func (p *Plan) Clone() *Plan {
	q := *p
	q.Args = append([]string(nil), p.Args...)
	if p.Gen != nil {
		g := *p.Gen
		q.Gen = &g
	}
	q.Faults = make([]FaultEvent, len(p.Faults))
	for i, e := range p.Faults {
		e.Nodes = append([]int(nil), e.Nodes...)
		e.Durs = append([]Dur(nil), e.Durs...)
		q.Faults[i] = e
	}
	if p.Liveness != nil {
		l := *p.Liveness
		l.Core = append([]int(nil), p.Liveness.Core...)
		q.Liveness = &l
	}
	if p.Supervisor != nil {
		sp := *p.Supervisor
		q.Supervisor = &sp
	}
	return &q
}

// Sort orders the faults by virtual time (then ID).
func (p *Plan) Sort() {
	sort.SliceStable(p.Faults, func(i, j int) bool {
		a, b := p.Faults[i], p.Faults[j]
		if a.At != b.At {
			return a.At < b.At
		}
		return a.ID < b.ID
	})
}

// Validate checks every event against a cluster of servers fault targets.
func (p *Plan) Validate(servers int) error {
	var errs []error
	if g := p.Gen; g != nil && g.Faults > 0 {
		// replayed for its draws only, but an empty window, mix or server
		// range panics in genFaults
		if g.Servers < 1 {
			errs = append(errs, fmt.Errorf("generator: want servers >= 1, have %d", g.Servers))
		}
		if g.From < 0 || g.To <= g.From {
			errs = append(errs, fmt.Errorf("generator: want 0 <= from < to, have [%v, %v)", g.From, g.To))
		}
		if g.Mix.total() <= 0 {
			errs = append(errs, errors.New("generator: the mix has no weight"))
		}
	}
	ids := map[int]bool{}
	for i, e := range p.Faults {
		if ids[e.ID] {
			errs = append(errs, fmt.Errorf("fault %d (%s at %v): duplicate id %d (ids fix the order faults apply in)", i, e.Kind, e.At, e.ID))
		}
		ids[e.ID] = true
		bad := func(f string, a ...any) {
			errs = append(errs, fmt.Errorf("fault %d (%s at %v): %s", i, e.Kind, e.At, fmt.Sprintf(f, a...)))
		}
		if e.At < 0 {
			bad("negative time")
		}
		for _, n := range e.Nodes {
			if n < 0 || n >= servers {
				bad("node %d is not a server (0..%d)", n, servers-1)
			}
		}
		if fk := kindRow(e.Kind); fk != nil {
			fk.validate(e, bad)
		} else {
			validateOpFault(e, bad)
		}
		if e.Kind == FBadRange {
			if e.From < 0 || (e.To > 0 && e.To <= e.From) {
				bad("want 0 <= from < to, or to 0 for the end of the file")
			}
		} else if (e.Path != "" && e.Kind != FDiskPick && e.Kind != FCrossFile) || e.From != 0 || e.To != 0 {
			bad("path, from and to are for bad-range only (path also holds a disk-pick's outcome)")
		}
		if e.Path2 != "" && e.Kind != FCrossFile {
			bad("path2 is for cross-file only")
		}
	}
	if p.Supervisor != nil {
		if err := checkSupervisorSpec(p.Supervisor); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// GeneratePlan materialises the seeded random faults cfg would draw, without
// running anything: Run with cfg.Plan set to it equals Run of cfg. The kv
// harness's legacy draws (Net.RandPartitions, RandKills) are left out: a run
// of the plan draws them itself. LiftPlan is the plan that lists them.
func GeneratePlan(cfg Config) (*Plan, error) {
	if cfg.Plan != nil {
		return cfg.Plan.Clone(), nil
	}
	p, _, err := genPlan(cfg)
	return p, err
}

// LiftPlan is GeneratePlan plus the legacy draws: the random partitions
// (Net.RandPartitions) and kills (RandKills) planFaults draws at t=0, as
// partition and kill events with IDs before the timed draw's, so a run of
// the plan applies every fault in the order the seed run does, and Lifted is
// set. A run of the plan, its JSON file read back (ParsePlan) and the
// Config's counts left as they were, is cfg's run byte for byte:
// planFaults skips the legacy draw under a lifted plan, and the events'
// apply writes the lists and trace lines the draw wrote. The explicit
// partitions and kills (Net.Partitions, Kills) stay the Config's. A cfg with
// a Plan is refused: a lift reads a seed run's draws.
func LiftPlan(cfg Config) (*Plan, error) {
	if cfg.Plan != nil {
		return nil, errors.New("host: LiftPlan: Config.Plan is set; a lift reads a seed run's draws, so Plan stays nil")
	}
	p, legacy, err := genPlan(cfg)
	if err != nil {
		return nil, err
	}
	for i := range p.Faults {
		p.Faults[i].ID += len(legacy)
	}
	p.Faults = append(legacy, p.Faults...)
	p.Lifted = true
	p.Sort()
	return p, nil
}

// genPlan is the body GeneratePlan and LiftPlan share: the plan of the timed
// draw (sorted by time), and the legacy draws it was made after, which
// planFaults makes first, as a run does. The checks run before any draw:
// planFaults would panic where checkFaults refuses (RandKills on one server).
func genPlan(cfg Config) (*Plan, []FaultEvent, error) {
	if cfg.Branch != nil && !cfg.Branch.Keep {
		return nil, nil, errors.New("fault plans do not support a branch re-seed (-branch)")
	}
	if cfg.Nodes == 0 {
		cfg.Nodes = 3
	}
	if cfg.Servers == 0 {
		cfg.Servers = cfg.Nodes
	}
	if err := cfg.checkFaults(); err != nil {
		return nil, nil, err
	}
	s := &Sim{cfg: cfg, pcg: map[*rand.Rand]*rand.PCG{}}
	s.initStreams()
	s.planFaults() // the kv harness's legacy random faults draw first, as in run
	p := &Plan{Format: PlanFormat, Version: PlanVersion, Seed: cfg.Seed}
	if g, ok := s.planGen(); ok {
		p.Gen = &g
		p.Faults = genFaults(s.planRng, g)
	}
	p.Liveness = ResolveLiveness(cfg) // the core pinned, so the plan replays without the draw
	p.Supervisor = ResolveSupervisor(cfg)
	p.Sort()
	return p, legacyEvents(s, len(cfg.Net.Partitions), len(cfg.Kills)), nil
}

// legacyEvents is the legacy draws planFaults made on s, as plan events with
// IDs from 0 in draw order: the random partitions, s.parts past its first
// parts (the explicit ones), then the random kills, s.cfg.Kills past its
// first kills (the explicit ones). Each holds what its faultKinds row's
// apply reads (a partition on its side for its window; a kill whose Dur is
// its restart delay), so applying the events writes the list entries and the
// trace lines the draw wrote.
func legacyEvents(s *Sim, parts, kills int) []FaultEvent {
	var evs []FaultEvent
	for _, p := range s.parts[parts:] {
		evs = append(evs, FaultEvent{ID: len(evs), At: Dur(p.From), Kind: FPartition, Nodes: p.Side, Dur: Dur(p.To - p.From)})
	}
	for _, k := range s.cfg.Kills[kills:] {
		evs = append(evs, FaultEvent{ID: len(evs), At: Dur(k.At), Kind: FKill, Nodes: []int{k.Node}, Dur: Dur(k.RestartAt - k.At)})
	}
	return evs
}

// planGen resolves the seeded draw for the current virtual time; false if
// there is nothing to draw.
func (s *Sim) planGen() (PlanGen, bool) {
	c := &s.cfg
	if c.RandFaults == 0 {
		return PlanGen{}, false
	}
	mix := c.FaultMix
	if mix.total() == 0 {
		mix = DefaultMix
	}
	from, to := c.faultWindow()
	if now := time.Duration(s.now); from < now { // planned at a branch point
		from = now
		if to <= from {
			return PlanGen{}, false
		}
	}
	return PlanGen{Faults: c.RandFaults, Servers: c.Servers, From: Dur(from), To: Dur(to), Mix: mix}, true
}

// faultWindow is the span seeded random faults are drawn in: [FaultFrom,
// FaultTo), or [500ms, StopAt/2) when that is empty.
func (c *Config) faultWindow() (from, to time.Duration) {
	from, to = c.FaultFrom, c.FaultTo
	if to <= from {
		from, to = 500*time.Millisecond, c.StopAt/2
	}
	return from, to
}

// checkFaults refuses seeded random faults with an empty window (the
// default one with a StopAt of 1s or less): the draw has no time to pick.
// It refuses a Servers outside 0 (all nodes) .. Nodes first: the draws
// index nodes that do not exist (a partition of a phantom node) or panic
// (IntN of a negative), and the same hole is in the RandFaults mix's
// IntN(Servers). It also refuses RandKills when fewer than two nodes are
// fault targets: the draw is 1 + IntN(Servers-1) (Servers defaulting to
// Nodes), which has no server besides node 0 to pick and panics on
// IntN(0) — so Nodes < 2 and Servers < 2 each refuse, before any side
// effect. A negative RandKills is refused too (sim refuses a negative
// Scenario.Kills before this; a negative count can still arrive from a
// Tune): the kill loop would silently draw nothing. The check runs before
// the Plan early return because planFaults draws the legacy random kills
// under a plan too.
func (cfg Config) checkFaults() error {
	if cfg.RandKills < 0 {
		return fmt.Errorf("host: RandKills=%d: negative kill count; set RandKills to 0 or more", cfg.RandKills)
	}
	if cfg.Servers < 0 || cfg.Servers > cfg.Nodes {
		return fmt.Errorf("host: Servers=%d but Nodes=%d: random faults need 0 (all nodes) <= Servers <= Nodes; set Servers to the number of nodes they may target", cfg.Servers, cfg.Nodes)
	}
	srv := cfg.Servers
	if srv == 0 {
		srv = cfg.Nodes
	}
	if cfg.RandKills > 0 && cfg.Nodes < 2 {
		return fmt.Errorf("host: RandKills=%d has no follower to kill on %d node(s): need at least 2 nodes", cfg.RandKills, cfg.Nodes)
	}
	if cfg.RandKills > 0 && srv < 2 {
		return fmt.Errorf("host: RandKills=%d but Servers=%d: no server other than node 0 to kill; set RandKills to 0 or Servers to 2 or more", cfg.RandKills, srv)
	}
	if cfg.RandFaults <= 0 || cfg.Plan != nil {
		return nil
	}
	if from, to := cfg.faultWindow(); to <= from {
		return fmt.Errorf("host: %d random faults with an empty fault window [%v, %v): set FaultFrom < FaultTo, or a StopAt over 1s", cfg.RandFaults, from, to)
	}
	return nil
}

// genFaults draws g.Faults faults from r. The draw order is the pre-D2
// planRandom's, call for call: changing it changes every seed's trace. The
// kind draw walks faultKinds in table order; the last row is the
// fall-through, the old switch's default arm, so its weight is never read.
func genFaults(r *rand.Rand, g PlanGen) []FaultEvent {
	from, to := g.From.D(), g.To.D()
	mix := g.Mix
	dur := func(lo, hi time.Duration) Dur { return Dur(lo + time.Duration(r.Int64N(int64(hi-lo)))) }
	srv := g.Servers
	last := len(faultKinds) - 1
	var evs []FaultEvent
	for i := 0; i < g.Faults; i++ {
		at := dur(from, to)
		k := r.IntN(mix.total())
		node := r.IntN(srv)
		e := FaultEvent{ID: i, At: at}
		for j := range faultKinds {
			if j != last {
				w := *faultKinds[j].weight(&mix)
				if k >= w {
					k -= w // not this kind: its band is below the draw
					continue
				}
			}
			faultKinds[j].gen(r, &e, node, srv, dur)
			break
		}
		evs = append(evs, e)
	}
	return evs
}

// applyFaults turns plan events into the Config's fault lists and traces
// each one, in the given order, with the trace lines planRandom always wrote.
// The faultKinds rows hold each kind's apply; the kinds the table does not
// know (the disk pick, applied when the disks were created; the arm op
// kinds, applied by the arm window) apply nothing here.
func (s *Sim) applyFaults(evs []FaultEvent) {
	c := &s.cfg
	before := len(c.Net.Partitions)
	for _, e := range evs {
		if fk := kindRow(e.Kind); fk != nil {
			fk.apply(s, e)
		}
	}
	// planFaults already copied the explicit partitions; add the new ones.
	s.parts = append(s.parts, c.Net.Partitions[before:]...)
}

// validateOpFault is Plan.Validate's arm of the kinds the seeded draw never
// picks: the op faults (IsOpFault) and the disk pick. Anything else is
// unknown.
func validateOpFault(e FaultEvent, bad func(string, ...any)) {
	switch r := opRow(e.Kind); {
	case r != nil && r.check != nil:
		r.check(e, bad)
	case r != nil:
		if e.Op < 0 {
			bad("negative op index")
		}
	case e.Kind == FDiskPick:
		if len(e.Nodes) != 1 {
			bad("want exactly one node, have %v", e.Nodes)
		}
		if e.Op < 0 {
			bad("negative op index")
		}
		if _, ok := pickErrno(e.Path); !ok {
			bad("path %q: want ok, eio or enospc (the pick's outcome)", e.Path)
		}
	default:
		bad("unknown kind")
	}
}

// byID is the order a plan's events are applied in.
func byID(evs []FaultEvent) []FaultEvent {
	o := append([]FaultEvent(nil), evs...)
	sort.SliceStable(o, func(i, j int) bool { return o[i].ID < o[j].ID })
	return o
}

// nodeStr is the node column of FaultEvent.String: one node as n0, a list
// as [0 1].
func (e FaultEvent) nodeStr() string {
	if len(e.Nodes) == 1 {
		return fmt.Sprintf("n%d", e.Nodes[0])
	}
	return fmt.Sprint(e.Nodes)
}

// restartStr renders a restart delay: 0 stays dead.
func restartStr(d Dur) string {
	if d == 0 {
		return "stays dead"
	}
	return "restart after " + d.String()
}

// restartAt is when a killed node comes back: at+d, or 0 (never; it stays
// dead).
func restartAt(at, d time.Duration) time.Duration {
	if d == 0 {
		return 0
	}
	return at + d
}

// String renders one event for humans, e.g. "2.5s partition [1] for 1.2s".
// The faultKinds rows hold each kind's describe.
func (e FaultEvent) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-14v %-14s", e.At, e.Kind)
	if fk := kindRow(e.Kind); fk != nil {
		fk.describe(e, &b)
	} else {
		e.describeOp(&b)
	}
	return b.String()
}

// describeOp renders the arm kinds the seeded draw never picks: the op
// faults (their opKinds row's noun) and the disk pick.
func (e FaultEvent) describeOp(b *strings.Builder) {
	if r := opRow(e.Kind); r != nil {
		fmt.Fprintf(b, " %s %s #%d", e.nodeStr(), r.noun, e.Op)
	} else if e.Kind == FDiskPick {
		fmt.Fprintf(b, " %s disk op #%d (since boot) returns %s", e.nodeStr(), e.Op, e.Path)
	}
}

// Describe renders the plan for humans, one fault per line in time order.
func (p *Plan) Describe() string {
	q := p.Clone()
	q.Sort()
	var b strings.Builder
	fmt.Fprintf(&b, "fault plan: seed %d, %d fault(s)", p.Seed, len(p.Faults))
	if len(p.Args) > 0 {
		fmt.Fprintf(&b, ", options %s", strings.Join(p.Args, " "))
	}
	b.WriteByte('\n')
	if p.Derived {
		fmt.Fprintf(&b, "  DERIVED, not a subset of the original run: %s\n", p.Note)
	} else if p.Note != "" {
		fmt.Fprintf(&b, "  note: %s\n", p.Note)
	}
	for _, e := range q.Faults {
		fmt.Fprintf(&b, "  %s\n", e)
	}
	return b.String()
}

// FaultLines extracts the fault applications from a trace, normalised so they
// can be compared across guest builds: the plan lines, every kill, restart
// (spawn), pause, clock step, slow-disk and slow-io start and cross-file pick
// (armed, applied or refused) with its virtual time and
// node (a kill deferred past an fsync at its plan instant, as "KILL"), and
// each leader isolation with its time only (the isolated node is
// whoever leads in that run: a run-time target, not a plan target).
//
// Every line is read through trace.Parse, the strict reader of the shapes
// host/sim.go tracef prints (the step-10 port, as shard.Analyze before it):
// a line whose prefix is malformed counts for neither reader arm, so an
// edited trace cannot claim a fault with a guessed time. The time and who
// words are copied as printed (Pre.T is parsed; the comparison keys on the
// printed spelling), and a message is kept as printed after the who field —
// never re-joined from fields. The time token must be copied, not re-formatted
// from Pre.T: ParseTime accepts spellings a re-format would not print, such as
// a leading-zero seconds field ("01.000000000" would come back "1.000000000"). The previous strings.SplitN reader is kept
// as faultLinesFields in faultlines_diff_test.go, and the two must agree on
// every recorded trace (TestFaultLinesMatchesFieldsReaderOnTestdata); where
// they differ by design on a malformed line, TestFaultLinesLineShapes pins
// the shape and the difference.
func FaultLines(tr []byte) []string {
	var out []string
	for _, l := range strings.Split(string(tr), "\n") {
		ln := trace.Parse(l)
		if ln.Kind != trace.Host {
			// A guest line's message follows "| " (so the old split read it
			// as "| ...", which matched no arm below), a spawned child's
			// traced line is refused by name (ParseWho reads node names
			// only) and matched no arm either, and a refused or untimed
			// line is malformed: none of them was a fault line.
			continue
		}
		at, _, _ := strings.Cut(l, " ") // the time as printed; Parse validated its shape
		who, msg := ln.Pre.Who, ln.Msg
		switch {
		case who == "sim" && strings.HasPrefix(msg, "plan "):
		case who == "sim" && strings.HasPrefix(msg, "isolate-leader"):
			msg = "isolate-leader"
		case who == "sim":
			continue
		case trace.IsKillDeferred(msg):
			msg = "KILL" // the kill's instant; whether it found the guest in a disk wait, and which, depends on the build
		case msg == "spawn", msg == "KILL", msg == "KILL (power loss)", msg == "KILL (power loss, process down)",
			strings.HasPrefix(msg, "PAUSE until "), strings.HasPrefix(msg, "CLOCK STEP "), strings.HasPrefix(msg, "SLOW DISK "),
			strings.HasPrefix(msg, "DISK FULL "), strings.HasPrefix(msg, "BAD RANGE "), strings.HasPrefix(msg, "FS READ-ONLY "),
			strings.HasPrefix(msg, "FS SHUTDOWN "), strings.HasPrefix(msg, "SLOW IO "), strings.HasPrefix(msg, trace.CrossFileWord+" "):
		default:
			continue
		}
		out = append(out, at+" "+who+" "+msg)
	}
	return out
}
