package sim

import (
	"bytes"
	"encoding/json"
	"regexp"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// A seed with no violations keeps the JSON bytes of the []string this record
// held before the Violation type: faults.json writes "violations": null, not
// [], because Texts(nil) is nil.
func TestFaultsJSONViolationsNullWithoutViolations(t *testing.T) {
	t.Setenv("MANGOSIM_CACHE", "off") // config() builds no on-disk compile cache
	s := kv(false)
	s.Name = "kv-null-violations"
	// The scenario never ran, so the target's Module is Load of no bytes:
	// Artifacts writes trace.txt's header through it (host.NewModuleHeader
	// panics on a nil Module), and that is the header host.NewHeader(nil)
	// wrote for this target before.
	tg := &runTarget{s: s, mod: host.Load(nil), dir: t.TempDir()}
	a := tg.Artifacts(7, &shard.Outcome{Inconclusive: []string{"porcupine gave up on the history"}})
	fj := a["faults.json"]
	if !bytes.Contains(fj, []byte(`"violations": null`)) {
		t.Fatalf(`faults.json of an inconclusive seed with no violations lacks "violations": null: %s`, fj)
	}
	if bytes.Contains(fj, []byte(`"violations": []`)) {
		t.Fatalf("faults.json wrote an empty list where there were no violations: %s", fj)
	}
}

// TestFaultsJSONNote: the note says what the file is in a reader's words (the
// fault options and the traced plan lines; a record, not a fault plan) and
// names no internal code, which a reader could not look up. The text is
// pinned, and the code-name check reads the file's own note, so a later edit
// of both still fails on a code name or on a note that calls the file a plan.
func TestFaultsJSONNote(t *testing.T) {
	t.Setenv("MANGOSIM_CACHE", "off")
	tg := &runTarget{s: kv(false), mod: host.Load(nil), dir: t.TempDir()} // a scenario that never ran: no bytes, as above
	var fj struct {
		Note string   `json:"note"`
		Plan []string `json:"plan"`
	}
	if err := json.Unmarshal(tg.Artifacts(3, &shard.Outcome{})["faults.json"], &fj); err != nil {
		t.Fatal(err)
	}
	const want = "the options that generate the faults plus the plan lines the host traced; this file is a record, not a replayable fault plan (shrink the failing run with mangosim shrink -sim on the trace.txt beside it)"
	if fj.Note != want {
		t.Errorf("note = %q, want %q", fj.Note, want)
	}
	if code := regexp.MustCompile(`\b(?:pre-)?[DXQPFW]\d+[a-z]?\b`).FindString(fj.Note); code != "" {
		t.Errorf("the note names an internal code %q: %q", code, fj.Note)
	}
}
