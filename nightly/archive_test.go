package nightly

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const vElection = "election safety: term 3 won by n0.0 and n1.0"

func readDBFile(t *testing.T, p string) *DB {
	t.Helper()
	db, err := readDB(p)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// A harness-version round trip (bump, revert, bump again, e.g. a reverted
// commit) keeps every database and the statuses a human set in it: the
// revert gets the harness-1 database back, not an empty one, and the second
// bump does not overwrite classes.h1.json (bug hunt 2026-11-03, repro
// TestBughuntLoadDBArchiveOverwritten).
func TestDBHarnessRoundTripKeepsTriage(t *testing.T) {
	dir := t.TempDir()
	db, err := LoadDB(dir, "raft", 1)
	if err != nil {
		t.Fatal(err)
	}
	slots := 1
	db.File(Hit{Run: "n1", Seed: 7, Violations: []string{vElection}}, &slots)
	db.Entries[0].Status = "verified" // a human's triage
	if err := db.Save(dir); err != nil {
		t.Fatal(err)
	}
	wantEntries := map[int]string{1: "verified", 2: "false-alarm"}
	for step, h := range []int{2, 1, 2} { // bump, revert, bump again
		d, err := LoadDB(dir, "raft", h)
		if err != nil {
			t.Fatal(err)
		}
		if d.Harness != h || d.Target != "raft" {
			t.Fatalf("step %d: loaded harness %d target %q, want %d raft", step, d.Harness, d.Target, h)
		}
		switch {
		case step == 0: // first sight of harness 2: empty
			if len(d.Entries) != 0 {
				t.Fatalf("harness 2 starts with %d entries", len(d.Entries))
			}
			s := 1
			d.File(Hit{Run: "n2", Seed: 9, Violations: []string{vElection}, FaultKinds: []string{"kill"}}, &s)
			d.Entries[0].Status = "false-alarm"
		case len(d.Entries) != 1 || d.Entries[0].Status != wantEntries[h]:
			t.Fatalf("step %d (harness %d): %d entries %+v, want the one %s entry of harness %d", step, h, len(d.Entries), d.Entries, wantEntries[h], h)
		}
		if err := d.Save(dir); err != nil {
			t.Fatal(err)
		}
	}
	// Read the archive the way a human would.
	b := readDBFile(t, filepath.Join(dir, "classes.h1.json"))
	if len(b.Entries) != 1 || b.Entries[0].Status != "verified" {
		t.Errorf("classes.h1.json after h1->h2->h1->h2: %d entries %+v; the verified class of harness 1 is lost", len(b.Entries), b.Entries)
	}
	if got, want := dirNames(t, dir), []string{"classes.h1.json", "classes.json"}; !slices.Equal(got, want) {
		t.Errorf("files %v, want %v", got, want)
	}
	back, err := LoadDB(dir, "raft", 1)
	if err != nil || len(back.Entries) != 1 || back.Entries[0].Status != "verified" {
		t.Errorf("revert again: %v %+v", err, back)
	}
	if h2 := readDBFile(t, filepath.Join(dir, "classes.h2.json")); len(h2.Entries) != 1 || h2.Entries[0].Status != "false-alarm" {
		t.Errorf("classes.h2.json: %+v", h2.Entries)
	}
}

// Archiving never overwrites an archive that is already there: the database
// goes to the next free name and both are kept.
func TestDBArchiveNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	old := &DB{Target: "raft", Harness: 1, Entries: []Entry{{Signature: Signature{ID: "sig-old"}, Status: "verified"}}}
	if err := old.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "classes.json"), filepath.Join(dir, "classes.h1.json")); err != nil {
		t.Fatal(err)
	}
	cur := &DB{Target: "raft", Harness: 1, Entries: []Entry{{Signature: Signature{ID: "sig-cur"}, Status: "disclosed"}}}
	if err := cur.Save(dir); err != nil {
		t.Fatal(err)
	}
	d, err := LoadDB(dir, "raft", 2)
	if err != nil || len(d.Entries) != 0 || d.Harness != 2 {
		t.Fatalf("bump: %v %+v", err, d)
	}
	if a := readDBFile(t, filepath.Join(dir, "classes.h1.json")); len(a.Entries) != 1 || a.Entries[0].ID != "sig-old" {
		t.Errorf("classes.h1.json overwritten: %+v", a.Entries)
	}
	if a := readDBFile(t, filepath.Join(dir, "classes.h1.1.json")); len(a.Entries) != 1 || a.Entries[0].ID != "sig-cur" || a.Entries[0].Status != "disclosed" {
		t.Errorf("classes.h1.1.json: %+v", a.Entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "classes.json")); err == nil {
		t.Error("classes.json still there after the bump")
	}
}

// A missing classes.json with an archive of the harness version restores it
// (a run that stopped between archiving one database and saving the next).
func TestDBRestoresArchiveWithoutClassesJSON(t *testing.T) {
	dir := t.TempDir()
	a := &DB{Target: "raft", Harness: 3, Entries: []Entry{{Signature: Signature{ID: "sig-a"}, Status: "verified"}}}
	if err := a.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "classes.json"), filepath.Join(dir, "classes.h3.json")); err != nil {
		t.Fatal(err)
	}
	if d, err := LoadDB(dir, "raft", 4); err != nil || len(d.Entries) != 0 {
		t.Fatalf("other harness: %v %+v", err, d)
	}
	if _, err := os.Stat(filepath.Join(dir, "classes.h3.json")); err != nil {
		t.Fatal("another harness version's archive was touched:", err)
	}
	d, err := LoadDB(dir, "raft", 3)
	if err != nil || len(d.Entries) != 1 || d.Entries[0].Status != "verified" {
		t.Fatalf("restore: %v %+v", err, d)
	}
	if got, want := dirNames(t, dir), []string{"classes.json"}; !slices.Equal(got, want) {
		t.Errorf("files %v, want %v", got, want)
	}
}

// Loading fails closed: a malformed archive, or one whose harness version is
// not its name's, is an error, not an empty database (which the next Save
// would turn into a lost one).
func TestDBArchiveFailsClosed(t *testing.T) {
	for name, body := range map[string]string{
		"malformed":     "{not json",
		"wrong harness": `{"target":"raft","harness_version":5,"classes":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "classes.h2.json"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			d, err := LoadDB(dir, "raft", 2)
			if err == nil {
				t.Fatalf("loaded %+v, want an error", d)
			}
			// The error says how to recover: which file to move aside.
			if !strings.Contains(err.Error(), "to recover") || !strings.Contains(err.Error(), "move classes.h2.json aside") {
				t.Errorf("no recovery hint in %q", err)
			}
			if _, err := os.Stat(filepath.Join(dir, "classes.h2.json")); err != nil {
				t.Error("the bad archive was moved:", err)
			}
		})
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "classes.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := LoadDB(dir, "raft", 2)
	if err == nil {
		t.Fatalf("malformed classes.json loaded as %+v", d)
	}
	if !strings.Contains(err.Error(), "to recover") || !strings.Contains(err.Error(), "move classes.json aside") {
		t.Errorf("no recovery hint in %q", err)
	}
}

// A hit with per-class kinds signs each class with its own kinds; a class
// missing from ClassKinds signs with FaultKinds.
func TestHitClassKinds(t *testing.T) {
	h := Hit{Violations: []string{v695a, vElection}, FaultKinds: []string{"partition"},
		ClassKinds: map[string][]string{"election safety": {"kill"}}}
	sigs := h.Signatures()
	if len(sigs) != 2 {
		t.Fatalf("%d signatures", len(sigs))
	}
	if sigs[0].ID != SignatureOf(v695a, []string{"partition"}).ID {
		t.Errorf("log matching signed %+v", sigs[0])
	}
	if sigs[1].ID != SignatureOf(vElection, []string{"kill"}).ID {
		t.Errorf("election safety signed %+v, want kill", sigs[1])
	}
	db := &DB{}
	slots := 2
	db.File(h, &slots)
	if e := db.Find(SignatureOf(vElection, []string{"kill"}).ID); e == nil || e.Example != vElection {
		t.Errorf("entries %+v", db.Entries)
	}
}
