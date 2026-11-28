package shard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/host"
)

// Identity is stamped on every record: results from different identities are
// never compared with each other.
type Identity struct {
	Image       string `json:"image"`        // image digest (the --shard value)
	GuestSHA256 string `json:"guest_sha256"` // sha256 of the guest wasm
	Host        string `json:"host"`         // host build (vcs revision or exe digest)
	Go          string `json:"go"`           // Go toolchain that built the host
}

// Outcome is what a Target reports for one seed.
type Outcome struct {
	TraceSHA256 string              // sha256 of the trace body (run identity)
	Bad         bool                // a violation was found
	Violations  []checker.Violation // the seed's violations; empty = none
	// Inconclusive lists why the checks could not decide this seed (a
	// checker ran out of time, an event was malformed). A seed with reasons
	// and no violation is neither clean nor violating: it is counted as
	// inconclusive and its artifacts are kept. With violations, the seed is
	// just bad and the reasons are recorded alongside.
	Inconclusive []string
	Summary      string        // one-line checker summary
	Steps        int64         // simulator scheduler steps of the run
	VirtEnd      time.Duration // virtual time at the end of the run, ns
	Trace        []byte        // kept only for failing seeds
	// Faults are the fault kinds the run exercised (FaultKinds); nil only
	// before the run's target sets them (FillFaults), a non-nil
	// empty slice for "none".
	Faults []string
	// WorkFrom and WorkTo are the workload window of the run (see Analyze), if HasWork.
	WorkFrom, WorkTo time.Duration
	HasWork          bool // true if WorkFrom/WorkTo are set (the guest printed something)
	// Swarm is the configuration the seed drew under -swarm (Q6), as the
	// target's JSON; nil for a target or run without it.
	Swarm json.RawMessage
	// Relax is the relax-check tag of a violating seed (metadata only: it
	// changes no trace and no run id): "survives", "strict-only" or "n/a";
	// "" if the target did not check (or the check is off). RelaxInfo is the
	// target's JSON detail of the check, for the seed's artifacts.
	Relax     string
	RelaxInfo json.RawMessage // JSON detail of the relax check; nil = none
	// DiskModel and StrictTags label a violating seed with the disk models
	// it ran under and the strictness tags its crashes raised (D9,
	// disk.Models and disk.StrictTags). Metadata only, like Relax: they
	// change no trace, run id or verdict. Empty for a clean seed or a target
	// without disks.
	DiskModel  string
	StrictTags []string // sorted strictness tags; nil = none (or a clean seed)
	// Cover is the run's coverage (Q2, coverage.Analyze of its trace); nil
	// if the target does not report it. Records carry its counts and the
	// shard's meta the counts of the union over its seeds.
	Cover coverage.Set
	// Known lists the knownbug ids that together explain every violation
	// (registry order), set by a target that judges; nil = not judged or not
	// all explained. Bad stays true: a known seed is a bad seed.
	Known []string
	// ClientOps counts the completed client ops of the run
	// (checker.Report.ClientOps: raft history ops with an outcome plus the
	// kit's client ops; for a driver target, Target.Ops' value). 0 = no
	// workload ran (a vacuous run, or the run errored before any op): the
	// sweep readers fail closed on a clean record with it.
	ClientOps int
	// AmnesiaTagged counts the run's violations with the node-amnesia tag
	// (checker.Report: the checker's own count over every violation, not
	// the 3 the summary lists). 0 without amnesia, and 0 for a checker
	// that does not tag (the registry targets' own checkers).
	AmnesiaTagged int
	// AmnesiaUntagged counts the run's violations without the node-amnesia
	// tag (the checker's own count, same population as AmnesiaTagged's).
	// 0 for a checker that does not tag; 0 with every violation tagged
	// (amnesia-only).
	AmnesiaUntagged int
	// LivenessDamaged is true when a liveness violation of the run carries
	// the core-damaged-before-at tag (checker/liveness.go: the core was
	// wedged by its own injected fault). False = none does, or the checker
	// does not tag.
	LivenessDamaged bool
	// hostBound lists why a host bound ended a guest of the run
	// (MemCapReasons of host.Result.MemCapHit), set by FromRun only; the
	// runner adds each to Inconclusive (seal). nil = none, or a literal
	// Outcome.
	hostBound []string
}

// FromRun is the Outcome of host run res, the one way a target builds it:
// the run's identity and counts, the coverage of its trace, and its host
// bounds (MemCapHit), which the runner adds to Inconclusive whatever the
// target sets there afterwards (seal). A capped run keeps its trace.
func FromRun(res *host.Result) *Outcome {
	o := &Outcome{TraceSHA256: res.TraceHash, Steps: int64(res.Steps), VirtEnd: res.VirtEnd,
		Cover: coverage.Analyze(res.Trace), hostBound: MemCapReasons(res.MemCapHit)}
	if len(o.hostBound) > 0 {
		o.Trace = res.Trace // a capped seed keeps its artifacts, as an inconclusive one
	}
	return o
}

// seal adds each host-bound reason of o that Inconclusive does not hold yet,
// after the target's own: a host bound ended a guest, so the seed is never
// clean (with a violation it stays bad, the reasons alongside).
func seal(o *Outcome) { // a function, not a method: Outcome stays a plain data record (B1)
	for _, r := range o.hostBound {
		if !slices.Contains(o.Inconclusive, r) {
			o.Inconclusive = append(o.Inconclusive, r)
		}
	}
}

// Target runs one seed of one system under test. Run must be safe to call
// from several goroutines.
type Target interface {
	Name() string
	// Options is the canonical JSON of every setting that can change a
	// seed's result (not -j, not -fast). It is part of the run ID and is
	// stamped on every record.
	Options() json.RawMessage
	Run(seed uint64) (*Outcome, error)
	// Artifacts returns the files to store for a failing seed, keyed by file
	// name (at least "trace.txt" and "faults.json").
	Artifacts(seed uint64, o *Outcome) map[string][]byte
}

// Record is one line of summary.jsonl.
type Record struct {
	Seed        uint64 `json:"seed"`                   // the seed
	OK          bool   `json:"ok"`                     // true if the seed had no violation and no inconclusive reason
	TraceSHA256 string `json:"trace_sha256,omitempty"` // sha256 of the trace body; "" if the run errored
	Violations  int    `json:"violations"`             // number of violation lines; 0 = none
	// Inconclusive is why the checks could not decide the seed, if so.
	Inconclusive []string `json:"inconclusive,omitempty"`
	Summary      string   `json:"summary,omitempty"`  // one-line checker summary
	Steps        int64    `json:"steps,omitempty"`    // simulator scheduler steps of the run
	VirtEnd      string   `json:"virt_end,omitempty"` // virtual time at the end of the run, as a duration string
	Error        string   `json:"error,omitempty"`    // error Target.Run returned; "" = none
	// Faults are the fault kinds the seed exercised (see FaultKinds).
	Faults []string `json:"faults,omitempty"`
	// WorkNs is the workload window [from, to] in ns, when known.
	WorkNs []int64 `json:"work_ns,omitempty"`
	// Swarm is the configuration this seed drew under -swarm (Q6): the
	// rates, mix, fault count, servers and clients. Absent without -swarm.
	// Options says the shard is a swarm shard; this says what each seed drew.
	Swarm json.RawMessage `json:"swarm,omitempty"`
	// Relax tags a violating seed by whether it survives the realistic
	// models: survives, strict-only or n/a (see Outcome.Relax). Absent for
	// a clean seed or when the check is off.
	Relax string `json:"relax,omitempty"`
	// DiskModel and StrictTags label a violating seed (see Outcome): the
	// disk models, e.g. "fsync=posix torn=posix", and the strictness tags
	// its crashes raised. Absent for a clean seed; strict_tags is absent
	// when no tag fired.
	DiskModel  string   `json:"disk_model,omitempty"`
	StrictTags []string `json:"strict_tags,omitempty"` // sorted strictness tags; nil = none
	// Classes are the distinct violation classes of the seed (checker.Class
	// of each Violation line), sorted; nil = none (a clean, inconclusive or
	// errored seed has no class).
	Classes []string `json:"classes,omitempty"`
	// Buckets maps each of Classes to the distinct sweep-report row labels
	// of its violations (checker.Bucket: "-" or "[amnesia]", or a liveness
	// subclass with an optional " [damaged]"), each list sorted; nil = no
	// violation. The report files a class under every label it has, so a
	// seed's tagged and untagged violations land in rows of their own (the
	// tag counts below are per seed).
	Buckets map[string][]string `json:"buckets,omitempty"`
	// Coverage counts what the seed reached (Q2, coverage.Counts); absent
	// for a target that does not report coverage.
	Coverage *coverage.Counts `json:"coverage,omitempty"`
	// Known lists the knownbug ids that together explain every violation
	// (registry order), set by a target that judges; nil = not judged or not
	// all explained. Bad stays true: a known seed is a bad seed.
	Known []string `json:"known,omitempty"`
	// ClientOps is the run's completed client-op count: a driver target's
	// Target.Ops value (natsim's publish attempts, paxisim's client ops) and,
	// since refactor step 15 PR-4, the mangosim sweep's checker.Report.ClientOps
	// (raft history ops with an outcome plus the kit's client ops); absent
	// for 0. A clean record without it, or with 0, is vacuous to the sweep
	// scripts (no workload ran).
	ClientOps int `json:"client_ops,omitempty"`
	// AmnesiaTagged counts the seed's violations with the node-amnesia tag
	// (checker/amnesia.go), over every violation, not the 3 the summary
	// lists. Always written (no omitempty): a record without it is from a
	// shard before refactor step 15 PR-4, and the sweep readers fail closed
	// on it. 0 for a checker that does not tag (the registry targets' own
	// checkers).
	AmnesiaTagged int `json:"amnesia_tagged"`
	// AmnesiaUntagged counts the seed's violations without the node-amnesia
	// tag (the checker's own count, same population as AmnesiaTagged's).
	// Always written (no omitempty), for the same pre-PR-4 reason. 0 for a
	// checker that does not tag; 0 with every violation tagged
	// (amnesia-only).
	AmnesiaUntagged int `json:"amnesia_untagged"`
	// LivenessDamaged is true when a liveness violation of the seed carries
	// the core-damaged-before-at tag (checker/liveness.go). False = none
	// does, or the checker does not tag.
	LivenessDamaged bool   `json:"liveness_damaged"`
	Target          string `json:"target"` // target name (Target.Name)
	Identity
	Options json.RawMessage `json:"options"` // canonical JSON of the target's Options
	// Fork is set on a record of a forked run (P5: mangosim replay -branch),
	// which is not a seed: every consumer that counts or hashes seeds skips
	// it (SeedRecords).
	Fork *host.ForkInfo `json:"fork,omitempty"`
}

// WallStopPrefixes are the error classes of a seed a wall-time bound
// stopped before it finished: "wall limit:" (mangosim sweep -seed-timeout,
// checked at scheduler steps) and "timeout:" (the same limit under
// -seed-timeout-preempt, and the nightly's seed_timeout). Both are errors,
// not verdicts.
var WallStopPrefixes = []string{"wall limit:", "timeout:"}

// WallStopped reports whether a Record.Error is a wall-time bound's stop
// (WallStopPrefixes).
func WallStopped(err string) bool {
	for _, p := range WallStopPrefixes {
		if strings.HasPrefix(err, p) {
			return true
		}
	}
	return false
}

// MemCapPrefix starts the inconclusive reason of a seed whose guest the
// -mem cap refused memory: "memory cap: n0.3" names the incarnation
// (host.Result.MemCapHit). The guest then died of a host bound, not of the
// system under test, so the seed is never clean; with a violation it is
// bad and the reason is recorded alongside.
const MemCapPrefix = "memory cap: "

// MemCapReasons are the inconclusive reasons for a run's MemCapHit, one
// per incarnation, in its order; nil when the cap refused nothing.
func MemCapReasons(hit []string) []string {
	var out []string
	for _, n := range hit {
		out = append(out, MemCapPrefix+n)
	}
	return out
}

// MemCapped reports whether reasons hold a MemCapPrefix reason.
func MemCapped(reasons []string) bool {
	for _, r := range reasons {
		if strings.HasPrefix(r, MemCapPrefix) {
			return true
		}
	}
	return false
}

// ErroredWarnMin is the fraction of errored seeds above which a sweep's
// summary starts with ErroredWarning.
const ErroredWarnMin = 0.01

// ErroredWarning is the line a sweep prints first when more than
// ErroredWarnMin of its runs seeds errored (a run error, or a vacuous run
// such as a guest that rejected a flag), or when no seed ran: such a sweep
// is no evidence, whatever its bad count. wallLimit of the errored seeds
// were stopped by a wall-time bound (Meta.WallLimit); the line names them.
// "" otherwise.
func ErroredWarning(errored, wallLimit, runs int) string {
	if runs <= 0 {
		return "WARNING: no seed ran; this sweep is no evidence"
	}
	if float64(errored) <= ErroredWarnMin*float64(runs) {
		return ""
	}
	wall := ""
	if wallLimit > 0 {
		wall = fmt.Sprintf(" (%d of them stopped by the wall limit: runaway seeds, or a -seed-timeout too short for this target)", wallLimit)
	}
	return fmt.Sprintf("WARNING: %d of %d seeds errored (%.1f%%, over %g%%)%s: no verdict for them; this sweep is no evidence until the errors are fixed",
		errored, runs, 100*float64(errored)/float64(runs), 100*ErroredWarnMin, wall)
}

// SeedRecords returns recs without the forks, and how many forks it dropped.
// A fork shares its prefix with another seed, so it must never pad a seed
// count, a hash list or a coverage figure.
func SeedRecords(recs []Record) (seeds []Record, forks int) {
	for _, r := range recs {
		if r.Fork != nil {
			forks++
			continue
		}
		seeds = append(seeds, r)
	}
	return seeds, forks
}

// Spec is one shard: a seed range of a target, run under an identity.
type Spec struct {
	Target   Target   // system under test
	Identity Identity // build identity stamped on every record
	A, B     uint64   // inclusive seed range
	Jobs     int      // seeds run in parallel; < 1 means 1
}

// RunID is a hash of everything that determines the shard's results: image
// digest, guest sha, normalized options and seed range. Two shards with the
// same RunID are the same computation; any other difference gets a different
// key, so results from different configurations can never share a directory.
func (s Spec) RunID() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n%d:%d\n", s.Identity.Image, s.Identity.GuestSHA256, s.Target.Options(), s.A, s.B)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ShardID names the shard's directory: <a>-<b>-<run id>.
func (s Spec) ShardID() string { return fmt.Sprintf("%d-%d-%s", s.A, s.B, s.RunID()) }

// ErrShardExists is returned by Run when the shard's key already holds a
// completed shard (a shard.json). A finished shard is never overwritten or
// merged into.
var ErrShardExists = errors.New("shard: a completed shard already exists at this key")

// Prefix is the key prefix of this shard's results:
// <target>/<image-digest>/<shard-id>/ (the layout of plan 3.10).
func (s Spec) Prefix() string {
	img := strings.NewReplacer(":", "-", "/", "_").Replace(s.Identity.Image)
	return s.Target.Name() + "/" + img + "/" + s.ShardID() + "/"
}

// Meta is shard.json, written last: its presence means the shard completed.
type Meta struct {
	Target string   `json:"target"`      // target name (Target.Name)
	Shard  string   `json:"shard"`       // shard directory name <a>-<b>-<run id>
	From   uint64   `json:"seed_from"`   // first seed, inclusive
	To     uint64   `json:"seed_to"`     // last seed, inclusive
	Runs   int      `json:"runs"`        // seeds with a record; 0 = none ran
	Bad    []uint64 `json:"bad_seeds"`   // seeds with a violation, ascending
	Errors []uint64 `json:"error_seeds"` // seeds whose Target.Run returned an error, ascending
	// WallLimit lists the errored seeds a wall-time bound stopped (their
	// error starts with a WallStopPrefixes entry), ascending: a subset of
	// Errors, never ok, never a verdict. Absent when none.
	WallLimit []uint64 `json:"wall_limit_seeds,omitempty"`
	// MemCap lists the seeds whose guest the -mem cap refused memory (a
	// MemCapPrefix reason; inconclusive or bad), ascending. Absent when none.
	MemCap []uint64 `json:"mem_cap_seeds,omitempty"`
	// Inconclusive seeds had no violation but a check could not decide
	// (see Outcome.Inconclusive). Never counted as clean.
	Inconclusive []uint64 `json:"inconclusive_seeds"`
	WallSecs     float64  `json:"wall_seconds"` // wall-clock seconds the shard took
	// FaultRuns is the number of seeds whose target reports fault kinds,
	// FaultSeeds the number of those that exercised each kind (see
	// FaultCoverage). Absent when no seed reports (every registry target
	// reports, via FillFaults).
	FaultRuns  int            `json:"fault_runs,omitempty"`
	FaultSeeds map[string]int `json:"fault_seeds,omitempty"` // seeds that exercised each fault kind, by kind; nil = no seed reports
	// Work summarizes the seeds' workload windows (see Analyze).
	Work *WorkWindow `json:"work_window,omitempty"`
	// Swarm is true when the seeds drew their configurations (Q6: every
	// record has a swarm choice); absent otherwise.
	Swarm bool `json:"swarm,omitempty"`
	// Coverage counts the union of the seeds' coverage keys (Q2): distinct
	// over the whole shard, not a sum. Absent when no seed reports it.
	Coverage *coverage.Counts `json:"coverage,omitempty"`
	// Known lists the bad seeds whose every violation a knownbug row
	// explains (their record has Known; the ids are in summary.jsonl),
	// ascending. A subset of Bad, never instead of it: a known seed is a bad
	// seed. Absent when none.
	Known []uint64 `json:"known_seeds,omitempty"`
	RunID string   `json:"run_id"` // Spec.RunID: 16 hex chars identifying the computation
	Identity
	Options json.RawMessage `json:"options"` // canonical JSON of the target's Options
}

// Run first clears any leftovers of an unfinished earlier attempt at the same
// key (no shard.json), so results are never merged; it refuses a key that
// holds a finished shard. Then it runs every seed of the shard on Jobs goroutines and writes the results
// to be. Failing seeds' artifacts are written as they are found; summary.jsonl
// (sorted by seed) and then shard.json are written at the end. A seed whose
// run errors gets a record with Error set and counts in Meta.Errors; the call
// still returns nil so the caller can decide (see Meta).
func Run(ctx context.Context, s Spec, be Backend) (*Meta, error) {
	if s.B < s.A {
		return nil, fmt.Errorf("shard: empty seed range %d:%d", s.A, s.B)
	}
	if s.Identity.Image == "" || s.Identity.GuestSHA256 == "" {
		return nil, fmt.Errorf("shard: identity needs an image digest and a guest sha")
	}
	jobs := max(s.Jobs, 1)
	prefix := s.Prefix()
	if _, err := be.Get(ctx, prefix+"shard.json"); err == nil {
		return nil, fmt.Errorf("%w: %s %s", ErrShardExists, be, prefix)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err := be.DeletePrefix(ctx, prefix); err != nil {
		return nil, err
	}
	opts := s.Target.Options()
	t0 := time.Now()
	var next atomic.Uint64
	next.Store(s.A)
	var mu sync.Mutex
	var recs []Record
	var firstErr error
	var faultRuns atomic.Int64
	var cover coverage.Set // union of the seeds' coverage; nil = none reported
	var wg sync.WaitGroup
	for w := 0; w < jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				seed := next.Add(1) - 1
				if seed > s.B || seed < s.A { // seed < s.A: wrapped
					return
				}
				rec := Record{Seed: seed, Target: s.Target.Name(), Identity: s.Identity, Options: opts}
				out, err := s.Target.Run(seed)
				if err != nil {
					rec.Error = err.Error()
				} else {
					seal(out) // before anything reads the verdict
					rec.OK = !out.Bad && len(out.Inconclusive) == 0
					rec.Inconclusive = out.Inconclusive
					rec.Classes = violationClasses(out.Violations)
					rec.Buckets = violationBuckets(out.Violations)
					rec.TraceSHA256, rec.Violations, rec.Summary, rec.Known = out.TraceSHA256, len(out.Violations), out.Summary, out.Known
					// The PR-4 record fields, the checker's own counts (computed once
					// in checker.countTags): the sweep readers read them instead of the
					// summary string.
					rec.ClientOps, rec.AmnesiaTagged, rec.AmnesiaUntagged, rec.LivenessDamaged =
						out.ClientOps, out.AmnesiaTagged, out.AmnesiaUntagged, out.LivenessDamaged
					rec.Steps, rec.VirtEnd = out.Steps, out.VirtEnd.String()
					rec.Swarm = out.Swarm
					rec.Relax = out.Relax
					rec.DiskModel, rec.StrictTags = out.DiskModel, out.StrictTags
					if out.Cover != nil {
						c := out.Cover.Counts()
						rec.Coverage = &c
					}
					if out.Faults != nil {
						rec.Faults = out.Faults
						if out.HasWork {
							rec.WorkNs = []int64{int64(out.WorkFrom), int64(out.WorkTo)}
						}
						faultRuns.Add(1)
					}
					if !rec.OK {
						for name, data := range s.Target.Artifacts(seed, out) {
							key := fmt.Sprintf("%sfail/%d/%s", prefix, seed, name)
							if perr := be.Put(ctx, key, data); perr != nil {
								mu.Lock()
								if firstErr == nil {
									firstErr = perr
								}
								mu.Unlock()
							}
						}
					}
				}
				mu.Lock()
				recs = append(recs, rec)
				if err == nil && out.Cover != nil {
					if cover == nil {
						cover = coverage.Set{}
					}
					cover.Add(out.Cover)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if firstErr != nil {
		return nil, firstErr
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Seed < recs[j].Seed })
	meta := &Meta{Target: s.Target.Name(), Shard: s.ShardID(), From: s.A, To: s.B, Runs: len(recs), Identity: s.Identity, RunID: s.RunID(), Options: opts,
		Bad: []uint64{}, Errors: []uint64{}, Inconclusive: []uint64{}}
	if cover != nil {
		c := cover.Counts()
		meta.Coverage = &c
	}
	if n := int(faultRuns.Load()); n > 0 {
		meta.FaultRuns, meta.FaultSeeds = n, map[string]int{}
	}
	if err := be.Put(ctx, prefix+"summary.jsonl", tally(meta, recs)); err != nil {
		return nil, err
	}
	meta.WallSecs = time.Since(t0).Seconds()
	mj, _ := json.MarshalIndent(meta, "", "  ")
	if err := be.Put(ctx, prefix+"shard.json", append(mj, '\n')); err != nil {
		return nil, err
	}
	return meta, nil
}

// tally folds the shard's records into meta — the Swarm flag, the per-fault
// seed counts (FaultSeeds is already allocated when a record carries faults),
// the work window, the memcap list and the Bad/Errors/Inconclusive/Known seed
// lists — and returns the summary.jsonl bytes. Run calls it once, after the
// records are sorted by seed.
func tally(meta *Meta, recs []Record) []byte {
	var sum bytes.Buffer
	enc := json.NewEncoder(&sum)
	for _, r := range recs {
		enc.Encode(r)
		if r.Swarm != nil {
			meta.Swarm = true
		}
		for _, k := range r.Faults {
			meta.FaultSeeds[k]++
		}
		if len(r.WorkNs) == 2 {
			if meta.Work == nil {
				meta.Work = &WorkWindow{}
			}
			meta.Work.add(time.Duration(r.WorkNs[0]), time.Duration(r.WorkNs[1]))
		}
		if MemCapped(r.Inconclusive) {
			meta.MemCap = append(meta.MemCap, r.Seed)
		}
		switch {
		case r.Error != "":
			meta.Errors = append(meta.Errors, r.Seed)
			if WallStopped(r.Error) {
				meta.WallLimit = append(meta.WallLimit, r.Seed)
			}
		case !r.OK && len(r.Inconclusive) > 0 && r.Violations == 0:
			meta.Inconclusive = append(meta.Inconclusive, r.Seed)
		case !r.OK:
			if len(r.Known) > 0 { // a known seed is still bad: both lists carry it
				meta.Known = append(meta.Known, r.Seed)
			}
			meta.Bad = append(meta.Bad, r.Seed)
		}
	}
	return sum.Bytes()
}

// Hashes renders records as 'seed trace_sha256' lines, the format of
// raftsim -hashes, for comparing a sharded run to a single process.
func Hashes(recs []Record) string {
	var b strings.Builder
	for _, r := range recs {
		fmt.Fprintf(&b, "%d %s\n", r.Seed, r.TraceSHA256)
	}
	return b.String()
}

// Verdicts renders records as HashRows (the per-target hash file of
// scripts/targethash.sh). The verdict is the record's own precedence, as
// Run's meta switch: errored over everything, then violating, then
// inconclusive, else ok.
func Verdicts(recs []Record) string {
	rows := make([]HashRow, len(recs))
	for i, r := range recs {
		v := "ok"
		switch {
		case r.Error != "":
			v = "errored"
		case r.Violations > 0:
			v = "violating"
		case len(r.Inconclusive) > 0:
			v = "inconclusive"
		}
		rows[i] = HashRow{Seed: r.Seed, SHA: r.TraceSHA256, Verdict: v, Classes: r.Classes}
	}
	return HashRows(rows)
}

// violationClasses are the distinct classes of vs, sorted; nil when vs is
// empty.
func violationClasses(vs []checker.Violation) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Class())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// violationBuckets maps each distinct class of vs to the sorted distinct
// checker.Bucket labels of its violations (Record.Buckets); nil for none.
func violationBuckets(vs []checker.Violation) map[string][]string {
	if len(vs) == 0 {
		return nil
	}
	m := make(map[string][]string)
	for _, v := range vs {
		m[v.Class()] = append(m[v.Class()], checker.Bucket(v))
	}
	for _, c := range violationClasses(vs) {
		slices.Sort(m[c])
		m[c] = slices.Compact(m[c])
	}
	return m
}

// ReadSummary parses a summary.jsonl.
func ReadSummary(data []byte) ([]Record, error) {
	var recs []Record
	dec := json.NewDecoder(bytes.NewReader(data))
	for dec.More() {
		var r Record
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		recs = append(recs, r)
	}
	return recs, nil
}
