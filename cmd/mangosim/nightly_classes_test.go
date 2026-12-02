package main

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/shrink"
)

// The two classes of the two-class hit and the fault that causes each in
// twoClassViolations, a stand-in for the guest.
const (
	vTwoA = "log matching: n0 and n1 agree at index 9 (t2) but differ at 4: (t1,aaaaaaaa) vs (t2,bbbbbbbb)" // partition
	vTwoB = "election safety: term 3 won by n0.0 and n1.0"                                                  // kill
)

func twoClassViolations(p *host.Plan) []string {
	var v []string
	for _, k := range []string{host.FPartition, host.FKill} {
		for _, f := range p.Faults {
			if f.Kind == k {
				v = append(v, map[string]string{host.FPartition: vTwoA, host.FKill: vTwoB}[k])
			}
		}
	}
	return v
}

// twoClassRun is a run directory holding one confirmed two-class hit: seed
// 1's plan has a partition (log matching) and a kill (election safety), plus
// a pause neither needs.
func twoClassRun(t *testing.T) (*nightlyRun, *nightly.HitRecord, *host.Plan) {
	t.Helper()
	n := &nightlyRun{runDir: t.TempDir(), runID: "n1"}
	start := &host.Plan{Seed: 1, Faults: []host.FaultEvent{
		{ID: 0, Kind: host.FPartition, At: host.Dur(1e9), Dur: host.Dur(1e9), Nodes: []int{0}},
		{ID: 1, Kind: host.FKill, At: host.Dur(2e9), Dur: host.Dur(1e9), Nodes: []int{1}},
		{ID: 2, Kind: host.FPause, At: host.Dur(3e9), Dur: host.Dur(1e9), Nodes: []int{2}},
	}}
	rec := &nightly.HitRecord{Hit: nightly.Hit{Run: "n1", Seed: 1, Violations: twoClassViolations(start)}, Dir: "hits/seed-1"}
	writePlan(t, n, path.Join(rec.Dir, "faults.json"), start)
	return n, rec, start
}

func writePlan(t *testing.T, n *nightlyRun, rel string, p *host.Plan) {
	t.Helper()
	f := filepath.Join(n.runDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	p = p.Clone()
	p.Format, p.Version = host.PlanFormat, host.PlanVersion
	if err := os.WriteFile(f, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// modelShrinker is a hitShrinker that runs the real shrinker (with -class's
// Options.Class) on the stand-in guest; fail lists classes whose shrink
// fails.
func modelShrinker(t *testing.T, n *nightlyRun, start *host.Plan, calls *[]string, fail ...string) hitShrinker {
	return func(rec *nightly.HitRecord, class, out string) (bool, string) {
		*calls = append(*calls, class+" -> "+out)
		if slices.Contains(fail, class) {
			return false, "shrink exited 2 (see shrink.log): boom"
		}
		test := func(c shrink.Candidate) ([]string, string, error) {
			return (&checker.Report{Violations: violationsOf(twoClassViolations(c.Plan))}).Classes(), "", nil
		}
		res, err := shrink.Shrink(shrink.Candidate{Plan: start}, test, shrink.Options{Class: class, Budget: 30})
		if err != nil {
			t.Fatal(err)
		}
		writePlan(t, n, out, res.Best.Plan)
		return true, ""
	}
}

// soloSignature is the signature a violation gets when it is the only class
// of a hit and is shrunk on its own: what another night would file it under.
func soloSignature(t *testing.T, v string, start *host.Plan) nightly.Signature {
	n := &nightlyRun{runDir: t.TempDir(), runID: "solo"}
	rec := &nightly.HitRecord{Hit: nightly.Hit{Violations: []string{v}}, Dir: "hits/seed-1"}
	writePlan(t, n, path.Join(rec.Dir, "faults.json"), start)
	var calls []string
	signHit(rec, modelShrinker(t, n, start, &calls), n.planKinds)
	return rec.Signatures()[0]
}

// A seed showing two classes, each caused by a different fault, is shrunk
// once per class: each class is signed with the fault kinds of its own
// minimal plan, the signature it gets when it shows alone, and its entry
// points at a plan that shows it (bug hunt 2026-11-03, repro
// TestBughuntShrunkPlanSignsOtherClass: one shrink without -class kept only
// the first class, and its plan signed and was filed for both).
func TestNightlyTwoClassHitSignsEachClass(t *testing.T) {
	n, rec, start := twoClassRun(t)
	var calls []string
	plans := signHit(rec, modelShrinker(t, n, start, &calls), n.planKinds)
	db := &nightly.DB{}
	slots := 5
	fl := fileHit(db, rec, plans, n.runID, &slots)

	if want := []string{"log matching (final logs) -> hits/seed-1/shrunk.json", "election safety -> hits/seed-1/shrunk.2.json"}; !slices.Equal(calls, want) {
		t.Errorf("shrinks %q, want %q", calls, want)
	}
	if rec.Shrunk != "hits/seed-1/shrunk.json" || !slices.Equal(rec.FaultKinds, []string{host.FPartition}) {
		t.Errorf("hit: shrunk %q kinds %v, want the first class's plan and kinds", rec.Shrunk, rec.FaultKinds)
	}
	if len(fl) != 2 || len(db.Entries) != 2 {
		t.Fatalf("filed %d, entries %d, want 2", len(fl), len(db.Entries))
	}
	for _, e := range db.Entries {
		want := soloSignature(t, e.Example, start)
		if e.ID != want.ID || !slices.Equal(e.Kinds, want.Kinds) {
			t.Errorf("class %q filed as %s %v, but alone it signs as %s %v", e.Class, e.ID, e.Kinds, want.ID, want.Kinds)
		}
		if len(e.Kinds) != 1 {
			t.Errorf("class %q signed with kinds %v, want its one causing kind", e.Class, e.Kinds)
		}
		rel, ok := strings.CutPrefix(e.Shrunk, n.runID+"/")
		if !ok {
			t.Fatalf("class %q: shrunk %q not under the run %s", e.Class, e.Shrunk, n.runID)
		}
		b, err := os.ReadFile(filepath.Join(n.runDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := host.ParsePlan(b)
		if err != nil {
			t.Fatal(err)
		}
		if shown := (&checker.Report{Violations: violationsOf(twoClassViolations(p))}).Classes(); !slices.Contains(shown, e.Class) {
			t.Errorf("class %q points at %s, which shows only %v", e.Class, e.Shrunk, shown)
		}
	}
}

// A class whose shrink fails is signed with the seed's own plan and keeps
// whatever minimal plan its entry already had; the other class is unaffected.
func TestNightlyTwoClassHitFailedShrink(t *testing.T) {
	n, rec, start := twoClassRun(t)
	db := &nightly.DB{}
	seedKinds := []string{host.FKill, host.FPartition, host.FPause}
	bSeed := nightly.SignatureOf(vTwoB, seedKinds)
	slots := 5
	db.File(nightly.Hit{Run: "n0", Violations: []string{vTwoB}, FaultKinds: seedKinds}, &slots)
	db.SetShrunk(bSeed.ID, "n0/hits/seed-5/shrunk.json")

	var calls []string
	plans := signHit(rec, modelShrinker(t, n, start, &calls, "election safety"), n.planKinds)
	fileHit(db, rec, plans, n.runID, &slots)
	if e := db.Find(bSeed.ID); e == nil || e.Shrunk != "n0/hits/seed-5/shrunk.json" || e.SeedCount != 2 {
		t.Errorf("unshrunk class: %+v, want the seed-kinds entry, its old plan kept", e)
	}
	if e := db.Find(nightly.SignatureOf(vTwoA, []string{host.FPartition}).ID); e == nil || e.Shrunk != "n1/hits/seed-1/shrunk.json" {
		t.Errorf("shrunk class: %+v", db.Entries)
	}
	if !strings.Contains(rec.ShrinkNote, "election safety: shrink exited 2") {
		t.Errorf("note %q", rec.ShrinkNote)
	}
}

// With shrinking off, every class signs with the seed's own plan and nothing
// is shrunk; a one-class hit gets no per-class kinds.
func TestNightlyHitNoShrink(t *testing.T) {
	n, rec, _ := twoClassRun(t)
	plans := signHit(rec, nil, n.planKinds)
	if len(plans) != 0 || rec.Shrunk != "" || rec.ShrinkNote != "" || len(rec.FaultKinds) != 3 {
		t.Errorf("plans %v, rec %+v", plans, rec)
	}
	for _, s := range rec.Signatures() {
		if len(s.Kinds) != 3 {
			t.Errorf("%s signed %v, want the seed's kinds", s.Class, s.Kinds)
		}
	}
	rec.Violations = []string{vTwoB}
	signHit(rec, nil, n.planKinds)
	if rec.ClassKinds != nil {
		t.Errorf("one-class hit: class kinds %v", rec.ClassKinds)
	}
}
