package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/targets/raft"
)

// A trace whose header names one of the raft runner's family targets
// (targets/raft.Families: badger, rosedb) replays as the raft target's own
// trace does: the same exit code and the same output for the same run,
// through the family's registry entry, so the guest looked for next to the
// trace is the family's wasm and a fork written from the replay keeps the
// name. The raft name and the empty name (a trace from before the writers
// set the field) replay under raft as before (TestReplayTargetDispatch pins
// their byte identity with each other); every other known target and an
// unknown one are still refused.
func TestReplayFamilyTargetDispatch(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	p := cleanTrace(t, wasm)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	write := func(dir, name, target string) string {
		t.Helper()
		hh := h
		hh.Target = target
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, hh.Marshal(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	control := write(t.TempDir(), "raft.txt", "raft")
	var co, ce bytes.Buffer
	if rc := replayCmd([]string{"-wasm", wasmPath, control}, &co, &ce); rc != 0 || !strings.Contains(co.String(), "trace identical") {
		t.Fatalf("control (raft): rc=%d\n%s\n%s", rc, co.String(), ce.String())
	}
	norm := func(s, path string) string {
		s = strings.ReplaceAll(s, path, "<trace>")
		return regexp.MustCompile(`wall=\S+`).ReplaceAllString(s, "wall=W")
	}
	for _, tg := range raft.Families {
		t.Run(tg.Name, func(t *testing.T) {
			// The dispatch alone: the family's own entry, whose -wasm default is
			// its guest, and the name a fork trace written from it carries.
			rt, err := replayTarget(host.Header{Target: tg.Name})
			if err != nil || rt.Name != tg.Name || rt.WASM != tg.Name+".wasm" {
				t.Fatalf("replayTarget(Target %q) = %+v, %v; want the family entry, no error", tg.Name, rt, err)
			}
			hh := h
			hh.Target = tg.Name
			ho, err := optionsFromHeader(hh, io.Discard)
			if err != nil {
				t.Fatalf("optionsFromHeader(Target %q): %v", tg.Name, err)
			}
			if ho.target != tg.Name {
				t.Fatalf("optionsFromHeader(Target %q): target %q, want the family name", tg.Name, ho.target)
			}

			// No -wasm: the guest is looked for next to the trace, under the
			// family's own name; without it the replay refuses, naming the file.
			dir := t.TempDir()
			trace := write(dir, "trace.txt", tg.Name)
			var so, se bytes.Buffer
			if rc := replayCmd([]string{trace}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), tg.WASM) {
				t.Fatalf("%s without its guest: rc=%d\n%s\n%s", tg.Name, rc, so.String(), se.String())
			}
			if err := os.WriteFile(filepath.Join(dir, tg.WASM), wasm, 0o644); err != nil {
				t.Fatal(err)
			}
			so.Reset()
			se.Reset()
			if rc := replayCmd([]string{trace}, &so, &se); rc != 0 || !strings.Contains(so.String(), "trace identical") {
				t.Fatalf("%s: rc=%d\n%s\n%s", tg.Name, rc, so.String(), se.String())
			}
			if got, want := norm(so.String(), trace), norm(co.String(), control); got != want {
				t.Fatalf("the family name changed the replay output:\n%s:\n%s\nraft:\n%s", tg.Name, got, want)
			}
			// -from resumes it too (the same dispatch, optionsFromHeader).
			if rc, fo, fe := replayArgs(t, wasmPath, "-from", trace, "-at", "1s"); rc != 0 || !strings.Contains(fo, "resumed at ") {
				t.Fatalf("%s -from: rc=%d\n%s\n%s", tg.Name, rc, fo, fe)
			}
		})
	}

	// The refusals stand: a target that is not the default's and not one of
	// its families, and a name the registry does not know.
	for _, tc := range []struct{ target, want string }{
		{"pebble", `the trace's target "pebble" is known but has no mangosim replay`},
		{"nosuchtarget", `unknown target "nosuchtarget"`},
	} {
		trace := write(t.TempDir(), "x.txt", tc.target)
		var so, se bytes.Buffer
		if rc := replayCmd([]string{"-wasm", wasmPath, trace}, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), tc.want) {
			t.Errorf("target %q: rc=%d\n%s\n%s", tc.target, rc, so.String(), se.String())
		}
	}
}
