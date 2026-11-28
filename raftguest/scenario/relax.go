package scenario

import (
	"fmt"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/sim"
)

// The relax check (swarm campaign 2026-11-02): the one disk model that goes
// beyond what real filesystems do is the posix torn rule, a torn crash under
// -tornprofile posix on the strict -fs posix (D7: a torn append can leave a
// zero tail or a zero hole before later appended data). Real ext4, XFS and
// btrfs persist appends as an in-order prefix
// (the research notes, gap 2, claims C43-C45, C48,
// C55, C128). Under -fs ext4 or xfs (ext4 is the commands' default,
// disk.DefaultModel) the disk already turns -tornprofile posix into the
// profile's ordered rule (disk.Mode.EffectiveTornProfile), so nothing is
// beyond real there and the check is n/a. A violation under the posix rule
// is tagged by whether it survives -tornprofile ordered. The tags are metadata: they never change a trace, a
// run id or a verdict.
//
// The tag is not a causal A/B: the relaxed run draws different torn outcomes,
// so its trajectory differs from the strict run's. "strict-only" is therefore
// a likely model artefact, to be confirmed with a causal A/B (the finding
// confirmation standard), not a verdict.
const (
	// RelaxSurvives: the relaxed run still violates (or could not show it clean).
	RelaxSurvives = "survives"
	// RelaxStrictOnly: the relaxed run is clean. The violation needs the
	// beyond-real torn rule in this trajectory: a likely model artefact,
	// confirm with a causal A/B.
	RelaxStrictOnly = "strict-only"
	// RelaxNA: no beyond-real model was drawn, so there is nothing to relax.
	RelaxNA = "n/a"
)

// Relax returns o with every beyond-real model replaced by the realistic one,
// and the models it replaced (nil if none, and then the result is o). o must
// be resolved (Swarm off, see Resolve).
//
// Only one model is beyond real: D7's posix torn rule, a torn crash whose
// effective profile (disk.Mode.EffectiveTornProfile, the rule disk.New
// applies) is posix, which today is -tornprofile posix under -fs posix. It
// is relaxed to -tornprofile ordered (ext4 data=ordered, XFS, btrfs; memo
// gap 2). Under -fs ext4 or xfs -tornprofile posix already runs as the
// profile's ordered rule, so it is not beyond real. Torn off is not beyond
// real (no torn crash), and -tornprofile ordered and writeback are real
// filesystem behaviour (writeback is ext4 data=writeback, C44, C47, C129).
//
// Everything else is left as drawn. D6 -fsyncerr linux (and its alias btrfs) is the real
// ext4/XFS/btrfs fsyncgate behaviour (memo gap 1; posix is the idealised
// model), and D10 -netclose linux is real Linux close (posix is the idealised
// one), so relaxing them would remove real behaviour. -ext4 off (file fsync
// does not persist a new dentry, memo gap 4) is also strict, but it is the
// default, ext4 only (XFS is inference, C78), and a namespace rule rather than
// a data rule; it is not relaxed.
// Gap 5 (rename-over leaving an empty file) is part of the posix rule: the
// ordered profile carries the renamed file's data (disk.TornOrdered), so it
// is relaxed with it.
func Relax(o sim.RaftOptions) (sim.RaftOptions, []string) {
	var beyond []string
	m := disk.Mode{Torn: o.Torn, TornProfile: o.TornProfile, FS: o.FS} // as Config builds it
	if o.Torn && m.EffectiveTornProfile() == disk.TornPosix {
		beyond = append(beyond, "tornprofile=posix")
		o.TornProfile = disk.TornOrdered
	}
	return o, beyond
}

// RelaxResult is the relax check of one violating run.
type RelaxResult struct {
	Tag     string   `json:"tag"`                    // RelaxSurvives, RelaxStrictOnly or RelaxNA
	Beyond  []string `json:"beyond_real,omitempty"`  // the beyond-real models the run used (Relax)
	Summary string   `json:"summary,omitempty"`      // the relaxed run's checker summary; "" for n/a
	Trace   string   `json:"trace_sha256,omitempty"` // the relaxed run's trace hash; "" for n/a
}

// RelaxCheck replays seed under o once with the realistic modes (Relax) and
// tags the result (a hint, not a causal A/B; see above). o is the options the violating run was given (a swarm o is
// resolved here, with the same Resolve every other caller uses). The relaxed
// run uses the violating run's own fault plan: o.Plan if set, otherwise
// PlanFor(seed, o, GuestOf(wasm)), so the faults are those of the strict run and
// only the models differ. A -branch run is not relaxed (n/a). It costs at most
// one run, and none for n/a.
func RelaxCheck(wasm []byte, seed uint64, o sim.RaftOptions) (*RelaxResult, error) {
	g := GuestOf(wasm)
	ro, _, err := Resolve(seed, o, g)
	if err != nil {
		return nil, err
	}
	rel, strict := Relax(ro)
	if len(strict) == 0 || ro.Branch != nil {
		return &RelaxResult{Tag: RelaxNA}, nil
	}
	if rel.Plan == nil {
		if rel.Plan, err = PlanFor(seed, ro, g); err != nil {
			return nil, err
		}
	}
	out, err := Run(wasm, seed, rel)
	if err != nil {
		return nil, fmt.Errorf("relaxed run: %w", err)
	}
	tag := RelaxStrictOnly
	if out.Bad() || len(out.Report.Inconclusive()) > 0 {
		tag = RelaxSurvives // not shown clean: the violation is not discounted
	}
	return &RelaxResult{Tag: tag, Beyond: strict, Summary: out.Report.Summary(), Trace: out.Result.TraceHash}, nil
}
