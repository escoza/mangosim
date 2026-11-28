package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/host"
)

// compilerFor is memoized per directory: every command that names the same
// -cache dir shares one host.Compiler, so a nightly's sweep, replays and
// shrinks compile the guest once (before, each replay swapped the global
// default for a fresh Compiler and recompiled the same wasm).
func TestCompilerForMemoized(t *testing.T) {
	if c, err := compilerFor(""); c != nil || err != nil {
		t.Fatalf(`compilerFor("") = %v, %v; want the default (nil)`, c, err)
	}
	dir := t.TempDir()
	a, err := compilerFor(dir)
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	b, err := compilerFor(filepath.Join(dir, "sub", ".."))
	if err != nil || b != a {
		t.Fatalf("same dir, different spelling: %p vs %p (err %v)", a, b, err)
	}
	c, err := compilerFor(t.TempDir())
	if err != nil || c == a {
		t.Fatalf("a different dir shares a Compiler: %p vs %p (err %v)", a, c, err)
	}
}

// compilerFor does not hand back a Compiler whose dir was deleted: its
// compiles of a module not in memory would fail with ENOENT. The next call
// makes a new Compiler, which makes the dir again, and a non-Fast
// Precompile through it succeeds. Review 313 of PR #220.
func TestCompilerForDeletedDir(t *testing.T) {
	_, wasm := buildRaft(t)
	dir := filepath.Join(t.TempDir(), "cache")
	a, err := compilerFor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	b, err := compilerFor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Precompile(wasm, host.Config{Harness: host.Harness{Compiler: b}}); err != nil { // the bug itself: ENOENT under the deleted dir
		t.Fatalf("non-Fast Precompile after the dir was deleted: %v", err)
	}
	if b == a {
		t.Fatal("compilerFor returned the Compiler whose dir was deleted")
	}
	if c, err := compilerFor(dir); err != nil || c != b {
		t.Fatalf("an intact dir got a new Compiler: %p vs %p (err %v)", c, b, err)
	}
}

// Replaying twice with the same -cache dir (what a nightly confirm of two hits
// does) compiles the guest once, not once per replay.
func TestReplayTwiceSameCacheCompilesOnce(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	p := cleanTrace(t, wasm)
	cache := t.TempDir()
	comp, err := compilerFor(cache)
	if err != nil {
		t.Fatal(err)
	}
	var after [2]int
	for i := range after {
		var so, se bytes.Buffer
		if rc := replayCmd([]string{"-wasm", wasmPath, "-cache", cache, p}, &so, &se); rc != 0 {
			t.Fatalf("replay %d: rc=%d\n%s\n%s", i, rc, so.String(), se.String())
		}
		after[i] = comp.Compiles()
	}
	if after[0] < 1 {
		t.Fatalf("first replay did not compile through the -cache Compiler (Compiles=%d)", after[0])
	}
	if after[1] != after[0] {
		t.Fatalf("second replay recompiled: Compiles %d -> %d", after[0], after[1])
	}
}
