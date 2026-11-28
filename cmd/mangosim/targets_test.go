package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
	"go.escoza.com/mangosim/targets/targetstest"
)

// The default form is exactly targets.Names(), one per line: shell for-able.
func TestTargetsDefaultIsNames(t *testing.T) {
	var so, se bytes.Buffer
	if rc := targetsCmd(nil, &so, &se); rc != 0 || se.Len() != 0 {
		t.Fatalf("mangosim targets: rc=%d stderr=%q, want rc=0 and no stderr", rc, se.String())
	}
	if want := strings.Join(targets.Names(), "\n") + "\n"; so.String() != want {
		t.Fatalf("mangosim targets stdout:\n%q\nwant:\n%q", so.String(), want)
	}
}

// -json is exactly json.MarshalIndent of one {"name": ...} object per
// registry entry, so its names are targets.Names(), in order.
func TestTargetsJSONIsRegistry(t *testing.T) {
	var so, se bytes.Buffer
	if rc := targetsCmd([]string{"-json"}, &so, &se); rc != 0 || se.Len() != 0 {
		t.Fatalf("mangosim targets -json: rc=%d stderr=%q, want rc=0 and no stderr", rc, se.String())
	}
	reg := make([]targetJSON, len(targets.All))
	for i, tg := range targets.All {
		reg[i] = targetJSON{Name: tg.Name}
	}
	want, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if got := so.String(); got != string(want)+"\n" {
		t.Fatalf("mangosim targets -json stdout:\n%s\nwant:\n%s", got, want)
	}
	// The document's start is also checked against a literal (not against
	// a re-marshalled targetJSON), so the key PR-2's scripts parse is
	// exactly "name" whatever the struct tag says: two-space indented
	// objects in All order, comma-separated.
	if len(targets.All) < 2 {
		t.Fatalf("registry has %d targets, the literal check needs 2", len(targets.All))
	}
	lit := fmt.Sprintf("[\n  {\n    \"name\": %q\n  },\n  {\n    \"name\": %q\n  }",
		targets.All[0].Name, targets.All[1].Name)
	if !strings.HasPrefix(so.String(), lit) {
		t.Errorf("mangosim targets -json starts with:\n%q\nwant the literal:\n%q", so.String(), lit)
	}
}

// A target registered through targetstest.With (R7) is the last line and
// the last -json entry: the command reads the registry, not a copy of it.
func TestTargetsSeesRegisteredTarget(t *testing.T) {
	targetstest.With(t, sim.Target{Name: "zz-targets", Summary: "targets_test entry", Guest: "./zz-targets", WASM: "zz.wasm"})
	var so, se bytes.Buffer
	if rc := targetsCmd(nil, &so, &se); rc != 0 || !strings.HasSuffix(so.String(), "zz-targets\n") {
		t.Fatalf("mangosim targets: rc=%d stdout=%q, want rc=0 with zz-targets as the last line", rc, so.String())
	}
	so.Reset()
	if rc := targetsCmd([]string{"-json"}, &so, &se); rc != 0 {
		t.Fatalf("mangosim targets -json: rc=%d stderr=%q", rc, se.String())
	}
	var got []targetJSON
	if err := json.Unmarshal(so.Bytes(), &got); err != nil {
		t.Fatalf("mangosim targets -json is not JSON: %v\n%s", err, so.String())
	}
	if got[len(got)-1].Name != "zz-targets" {
		t.Fatalf("-json last entry %q, want zz-targets", got[len(got)-1].Name)
	}
}

// Bad flags and extra args exit 2 with a usage line; -h exits 0. No row
// writes anything to stdout: an error or help path never gives a partial
// answer (t.Errorf, so one bad row does not hide the rest).
func TestTargetsRefusesBadInput(t *testing.T) {
	for _, tc := range []struct {
		name, stderr string
		args         []string
		rc           int
	}{
		{"bad flag", "flag provided but not defined", []string{"-nope"}, 2},
		{"one extra arg", "usage: mangosim targets [-json]", []string{"foo"}, 2},
		{"help", "Usage of targets:", []string{"-h"}, 0},
	} {
		var so, se bytes.Buffer
		if rc := targetsCmd(tc.args, &so, &se); rc != tc.rc || !strings.Contains(se.String(), tc.stderr) {
			t.Errorf("mangosim targets %v (%s): rc=%d stderr=%q, want rc=%d with %q on stderr", tc.args, tc.name, rc, se.String(), tc.rc, tc.stderr)
		}
		if so.Len() != 0 {
			t.Errorf("mangosim targets %v (%s): stdout=%q, want none", tc.args, tc.name, so.String())
		}
	}
}
