package nightly

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
)

// Signature identifies a violation class across seeds, nights and commits:
//
//   - Class: the invariant broken (checker.Class);
//   - Location: where in the state it breaks. For the safety checks that is
//     the relationship that was violated, not the numbers: for log matching
//     whether the two writers of one (index, term) are the same node or
//     different nodes and which entry types collided, or how far below the
//     point where two final logs agree they differ and in which terms. Any
//     other violation falls back to its text with the run-specific numbers
//     (indexes, terms, node ids, hashes, counts) replaced by placeholders;
//   - Kinds: the fault kinds of the plan that shows it (the shrunk plan when
//     the nightly shrank it), because the same invariant broken after a
//     power loss and after a partition is not assumed to be the same bug.
//
// Two seeds that break the same invariant the same way under the same kinds
// of fault share a signature; anything else is a new class.
type Signature struct {
	ID       string   `json:"id"`                    // "sig-" + 12 hex, stable
	Class    string   `json:"class"`                 // invariant broken (checker.Class)
	Location string   `json:"location"`              // where in the state it breaks, run-specific numbers removed (Location)
	Kinds    []string `json:"fault_kinds,omitempty"` // sorted, deduplicated fault kinds of the plan; empty = none
}

var (
	reHash = regexp.MustCompile(`\b[0-9a-f]{8,}\b`)
	reNode = regexp.MustCompile(`\bn\d+\.\d+\b`)
	reNum  = regexp.MustCompile(`\d+`)

	reStored = regexp.MustCompile(`^log matching: entry \(index \d+, term \d+\) stored as type/hash (\d+)/\w+ by (n\d+)\.\d+ and (\d+)/\w+ by (n\d+)\.\d+`)
	reFinal  = regexp.MustCompile(`^log matching: n\d+ and n\d+ agree at index (\d+) \(t(\d+)\) but differ at (\d+): \(t(\d+),\w+\) vs \(t(\d+),\w+\)`)
	reSMS    = regexp.MustCompile(`^state machine safety: index \d+ applied as \(t(\d+),\w+\) by (n\d+)\.\d+ and \(t(\d+),\w+\) by (n\d+)\.\d+`)
)

// Normalize is the generic location: the violation text with the
// run-specific numbers replaced by placeholders.
func Normalize(violation string) string {
	s := reHash.ReplaceAllString(violation, "H")
	s = reNode.ReplaceAllString(s, "nN.N")
	s = reNum.ReplaceAllString(s, "N")
	return strings.Join(strings.Fields(s), " ")
}

func num(s string) int { n, _ := strconv.Atoi(s); return n }

func rel(a, b string) string { // a, b are decimal terms
	switch x, y := num(a), num(b); {
	case x == y:
		return "="
	case x < y:
		return "<"
	}
	return ">"
}

func same(a, b string) string {
	if a == b {
		return "same"
	}
	return "different"
}

// Location is the location part of a signature (see Signature).
func Location(v string) string {
	if m := reStored.FindStringSubmatch(v); m != nil {
		// Two entries stored under one (index, term): by one node (across
		// restarts) or by two; of the same type or not.
		return fmt.Sprintf("one (index, term) holds two entries: %s node, %s entry type", same(m[2], m[4]), same(m[1], m[3]))
	}
	if m := reFinal.FindStringSubmatch(v); m != nil {
		// Final logs agree at index A (term T) but differ at index D: where D
		// lies relative to A, and the terms of the two entries relative to T.
		where := "above"
		if num(m[3]) < num(m[1]) {
			where = "below"
		}
		t1, t2 := rel(m[4], m[2]), rel(m[5], m[2])
		if t1 > t2 {
			t1, t2 = t2, t1
		}
		return fmt.Sprintf("final logs agree at a later index but differ %s it: entry terms (%s,%s) of the agree term, %s term at the difference", where, t1, t2, same(m[4], m[5]))
	}
	if m := reSMS.FindStringSubmatch(v); m != nil {
		return fmt.Sprintf("one index applied twice: %s term, %s node", same(m[1], m[3]), same(m[2], m[4]))
	}
	return Normalize(v)
}

// SignatureOf is the signature of one violation line under the given fault
// kinds (sorted and deduplicated here).
func SignatureOf(violation string, kinds []string) Signature {
	class, loc, ks := checker.Class(violation), Location(violation), cleanKinds(kinds)
	sum := sha256.Sum256([]byte(class + "\x00" + loc + "\x00" + strings.Join(ks, "+")))
	return Signature{ID: "sig-" + hex.EncodeToString(sum[:6]), Class: class, Location: loc, Kinds: ks}
}

func cleanKinds(kinds []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range kinds {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Class statuses. A human moves an entry on from "open" (verified, disclosed,
// fixed, false-alarm) by editing classes.json; the nightly only ever moves an
// entry between deferred and open, and reopens a "fixed" one that is hit again.
const (
	StatusOpen     = "open"     // in the verification queue
	StatusDeferred = "deferred" // seen, but past the night's cap on new classes; waits
	StatusFixed    = "fixed"    // set by a human: upstream fixed it
)

// Hit is a confirmed finding: a failing seed that replayed twice to the same
// trace hash.
type Hit struct {
	Run        string   `json:"run"`          // run id of the night that confirmed the hit
	Commit     string   `json:"commit"`       // upstream commit tested that night
	GuestSHA   string   `json:"guest_sha256"` // sha256 of the guest wasm, hex
	Seed       uint64   `json:"seed"`         // failing seed that was replayed
	TraceSHA   string   `json:"trace_sha256"` // sha256 of the trace both replays produced, hex
	Violations []string `json:"violations"`   // checker violation lines of the seed, in checker order; never empty
	// FaultKinds are the fault kinds of the plan that shows the violations
	// (the shrunk plan of the first class when there is one).
	FaultKinds []string `json:"fault_kinds,omitempty"`
	// ClassKinds are, for a hit that shows more than one class, the fault
	// kinds of each class's own minimal plan (the nightly shrinks once per
	// class), by checker.Class. A class missing here signs with FaultKinds.
	ClassKinds map[string][]string `json:"class_fault_kinds,omitempty"`
	// Seeds are the other seeds of the night grouped with the hit (same
	// violation shape), not replayed.
	Seeds []uint64 `json:"seeds,omitempty"`
}

// Signatures are the distinct signatures of all violations of the hit, in the
// checker's order. A seed that breaks two invariants is a hit on both.
func (h Hit) Signatures() []Signature {
	seen := map[string]bool{}
	var out []Signature
	for _, v := range h.Violations {
		s := SignatureOf(v, h.KindsOf(v))
		if !seen[s.ID] {
			seen[s.ID] = true
			out = append(out, s)
		}
	}
	return out
}

// KindsOf are the fault kinds a violation of the hit is signed with: those of
// its class's own minimal plan (ClassKinds) when there is one, else
// FaultKinds.
func (h Hit) KindsOf(violation string) []string {
	if k, ok := h.ClassKinds[checker.Class(violation)]; ok {
		return k
	}
	return h.FaultKinds
}

// Entry is one class in the database.
type Entry struct {
	Signature
	Status      string   `json:"status"`           // "open", "deferred", "fixed", or a word a human set (verified, disclosed, false-alarm)
	Example     string   `json:"example"`          // the first violation line seen
	FirstRun    string   `json:"first_run"`        // run id of the night that first hit the class
	FirstCommit string   `json:"first_commit"`     // upstream commit tested on that night
	FirstSeed   uint64   `json:"first_seed"`       // failing seed of that first hit
	LastRun     string   `json:"last_run"`         // run id of the latest night that hit the class
	LastCommit  string   `json:"last_commit"`      // upstream commit tested on that night
	Nights      int      `json:"nights"`           // nightly runs that hit it
	SeedCount   int      `json:"seed_count"`       // failing seeds across all nights
	Hits        []HitRef `json:"hits"`             // newest last, capped at maxHitRefs
	Shrunk      string   `json:"shrunk,omitempty"` // path of the minimal plan, if shrinking ran
	// Reopened counts the times a class marked fixed was hit again: a
	// regression of the fix.
	Reopened int       `json:"reopened,omitempty"`
	Updated  time.Time `json:"updated"` // UTC time of the last filing
}

// HitRef is one night's replay-confirmed hit on an entry.
type HitRef struct {
	Run      string `json:"run"`          // run id of the night
	Commit   string `json:"commit"`       // upstream commit tested that night
	Seed     uint64 `json:"seed"`         // failing seed that was replayed
	TraceSHA string `json:"trace_sha256"` // sha256 of the trace both replays produced, hex
	Seeds    int    `json:"seeds"`        // failing seeds the night grouped under this hit, the replayed one included (at least 1)
}

const maxHitRefs = 20

// DB is classes.json: every class the nightly has seen for one target at one
// harness version.
type DB struct {
	Target  string  `json:"target"`          // target name (Config.Target)
	Harness int     `json:"harness_version"` // harness version (Config.HarnessVersion) the entries were filed under
	Entries []Entry `json:"classes"`         // in order of first sight
}

// LoadDB reads dir/classes.json for the target and harness version. A file
// from another harness version is archived, never overwriting an existing
// archive (ArchiveName): hits across harness versions are not compared. Then,
// when classes.json is missing or was just archived, the archive of the
// requested harness version, if any, is moved back to classes.json and
// returned, so a harness round trip (bump, revert, bump again) keeps every
// database and its human-set statuses. With no such archive the database is
// empty. An unreadable file is an error, never an empty database.
func LoadDB(dir, target string, harness int) (*DB, error) {
	p := filepath.Join(dir, "classes.json")
	db, err := readDB(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("%w; to recover, fix the JSON, or move classes.json aside (for example to classes.json.bad): the next night then restores %s if it exists, else starts harness version %d with an empty class database", err, ArchiveName(harness, 0), harness)
	case db.Harness == harness:
		return db, nil
	default:
		dst, err := freeArchiveName(dir, db.Harness)
		if err != nil {
			return nil, err
		}
		if err := os.Rename(p, dst); err != nil {
			return nil, err
		}
	}
	a := filepath.Join(dir, ArchiveName(harness, 0))
	adb, err := readDB(a)
	if errors.Is(err, fs.ErrNotExist) {
		return &DB{Target: target, Harness: harness}, nil
	}
	if err == nil && adb.Harness != harness {
		err = fmt.Errorf("%s: harness_version %d, want %d (the archive of harness version %d)", a, adb.Harness, harness, harness)
	}
	if err != nil {
		return nil, fmt.Errorf("%w; to recover, fix it, or move %s aside (for example to %s.bad): the next night then starts harness version %d with an empty class database", err, ArchiveName(harness, 0), ArchiveName(harness, 0), harness)
	}
	if err := os.Rename(a, p); err != nil {
		return nil, err
	}
	return adb, nil
}

// ArchiveName is the file name of the archived database of a harness
// version: classes.h<version>.json, and classes.h<version>.<n>.json (n >= 1)
// when that name was taken. Only the n = 0 archive is ever restored; the
// others are kept for a human.
func ArchiveName(harness, n int) string {
	if n == 0 {
		return fmt.Sprintf("classes.h%d.json", harness)
	}
	return fmt.Sprintf("classes.h%d.%d.json", harness, n)
}

// freeArchiveName is the path of the first archive name of the harness
// version that is not taken. (The nightly holds its lock, so nothing races
// it for the name.)
func freeArchiveName(dir string, harness int) (string, error) {
	for n := 0; ; n++ {
		p := filepath.Join(dir, ArchiveName(harness, n))
		_, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
		if err != nil {
			return "", err
		}
	}
}

func readDB(p string) (*DB, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var db DB
	if err := json.Unmarshal(b, &db); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return &db, nil
}

// Save writes dir/classes.json atomically.
func (db *DB) Save(dir string) error {
	b, err := json.MarshalIndent(db, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "classes.json"), append(b, '\n'))
}

// Find returns the entry with the signature id, or nil.
func (db *DB) Find(id string) *Entry {
	for i := range db.Entries {
		if db.Entries[i].ID == id {
			return &db.Entries[i]
		}
	}
	return nil
}

// Filing is what File did with a hit for one signature.
type Filing struct {
	Signature
	// Status is the entry's status after filing. (A copy: the database's
	// entries move when it grows.)
	Status string
	// New: first sight of the class. Queued: it entered the verification
	// queue tonight (new within the cap, or a deferred class promoted).
	// Deferred: new or still waiting, past the cap. Reopened: a class marked
	// fixed was hit again, a regression of the fix; it goes straight back
	// into the queue, past the cap.
	New, Queued, Deferred, Reopened bool
}

// File records a hit, once per distinct signature among its violations. A
// class already in the database gets the hit attached to its existing entry
// (never a second entry). A new class is queued while *newSlots > 0 (the
// night's remaining cap) and deferred after that; a deferred class that is hit
// again is promoted when a slot is free. An entry whose status is "fixed" is
// reopened, not attached to: the fix did not hold.
func (db *DB) File(h Hit, newSlots *int) []Filing {
	var out []Filing
	for _, sig := range h.Signatures() {
		out = append(out, db.file(h, sig, newSlots))
	}
	return out
}

func (db *DB) file(h Hit, sig Signature, newSlots *int) Filing {
	ref := HitRef{Run: h.Run, Commit: h.Commit, Seed: h.Seed, TraceSHA: h.TraceSHA, Seeds: max(len(h.Seeds)+1, 1)}
	f := Filing{Signature: sig}
	e := db.Find(sig.ID)
	if e == nil {
		ex := h.Violations[0]
		for _, v := range h.Violations {
			if SignatureOf(v, h.KindsOf(v)).ID == sig.ID {
				ex = v
				break
			}
		}
		db.Entries = append(db.Entries, Entry{Signature: sig, Example: ex, Status: StatusDeferred,
			FirstRun: h.Run, FirstCommit: h.Commit, FirstSeed: h.Seed})
		e = &db.Entries[len(db.Entries)-1]
		f.New = true
	}
	switch {
	case e.Status == StatusFixed:
		e.Status, e.Reopened = StatusOpen, e.Reopened+1
		f.Reopened, f.Queued = true, true
	case e.Status == StatusDeferred && *newSlots > 0:
		e.Status = StatusOpen
		*newSlots--
		f.Queued = true
	}
	f.Status, f.Deferred = e.Status, e.Status == StatusDeferred
	if e.LastRun != h.Run {
		e.Nights++
	}
	e.LastRun, e.LastCommit = h.Run, h.Commit
	e.SeedCount += ref.Seeds
	e.Hits = append(e.Hits, ref)
	if len(e.Hits) > maxHitRefs {
		e.Hits = e.Hits[len(e.Hits)-maxHitRefs:]
	}
	e.Updated = time.Now().UTC()
	return f
}

// SetShrunk records the path of the minimal plan of a class.
func (db *DB) SetShrunk(id, path string) {
	if e := db.Find(id); e != nil {
		e.Shrunk = path
	}
}

// Queue is the number of entries waiting for verification (open).
func (db *DB) Queue() int {
	n := 0
	for _, e := range db.Entries {
		if e.Status == StatusOpen {
			n++
		}
	}
	return n
}

// Sorted returns the entries, open first (reopened regressions at the head),
// then by first sight.
func (db *DB) Sorted() []Entry {
	out := append([]Entry(nil), db.Entries...)
	rank := func(e Entry) int {
		switch {
		case e.Status == StatusOpen && e.Reopened > 0:
			return 0
		case e.Status == StatusOpen:
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
