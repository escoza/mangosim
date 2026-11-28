package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"go.escoza.com/mangosim/host"
)

// keepWasmExec is a go test -exec wrapper: it copies the test binary to
// $KEEP_WASM, then runs $MANGOSIM_BIN exec on it.
const keepWasmExec = "#!/bin/sh\ncp \"$1\" \"$KEEP_WASM\" || exit 9\nexec \"$MANGOSIM_BIN\" exec \"$@\"\n"

// goTestExec runs `go test -json -count=1 -exec <wrapper> . -args args` in
// dir, as a user does, with bin as the mangosim command. It returns go
// test's exit code, the final action of each test ("" is the package), and
// the test binary go test built (the wrapper's copy).
func goTestExec(t *testing.T, bin, dir string, args ...string) (int, map[string]string, string) {
	t.Helper()
	tmp := t.TempDir()
	wrap, keep := filepath.Join(tmp, "keepwasm"), filepath.Join(tmp, "kept.wasm")
	if err := os.WriteFile(wrap, []byte(keepWasmExec), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", append([]string{"test", "-json", "-count=1", "-exec", wrap, ".", "-args"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "MANGOSIM_SEEDS=1:1", "MANGOSIM_OUT="+t.TempDir(),
		"MANGOSIM_BIN="+bin, "KEEP_WASM="+keep)
	b, err := cmd.Output()
	rc := 0
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("go test -exec: %v", err)
	}
	actions := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		var ev struct{ Action, Test string }
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("not a test2json event: %q: %v", sc.Text(), err)
		}
		if ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip" {
			actions[ev.Test] = ev.Action
		}
	}
	if rc != 0 && rc != 1 {
		t.Logf("go test -exec %v: exit %d\n%s", args, rc, b)
	}
	return rc, actions, keep
}

// hasNameSection reports whether wasm has a custom section named "name"
// (a section walk; a module that does not parse fails the test).
func hasNameSection(t *testing.T, wasm []byte) bool {
	t.Helper()
	uleb := func(p *int) int {
		v := 0
		for s := 0; *p < len(wasm); s += 7 {
			c := wasm[*p]
			*p++
			v |= int(c&0x7f) << s
			if c < 0x80 {
				return v
			}
		}
		t.Fatalf("wasm: a ULEB runs past the end")
		return 0
	}
	for p := 8; p < len(wasm); {
		id := wasm[p]
		p++
		n := uleb(&p)
		if n > len(wasm)-p {
			t.Fatalf("wasm: section %d of %d bytes runs past the end", id, n)
		}
		if id == 0 {
			q := p
			if l := uleb(&q); l <= p+n-q && string(wasm[q:q+l]) == "name" {
				return true
			}
		}
		p += n
	}
	return false
}

// TestExecFuncTableModes (C4 round 2): through real `go test -exec`, which
// links with -s -w so the module has no wasm name section (asserted: the
// premise of reading the Go function table), exec runs the declared tests
// only. TestMain printing a word that is no test (the review's probe: in the
// list run, or only when -test.list is ^$) changes nothing, and a real
// failing test fails the package. The declared names are the same in every
// build mode (go test -exec, -c, -c -ldflags=-s), and TestInl, inlined
// everywhere, is in the function name table only as an inlined callee,
// never a function of the table.
func TestExecFuncTableModes(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("builds mangosim and runs go test -exec")
	}
	bin := buildMangosim(t)
	dir := filepath.Join(testWd, testmainDir, "where")
	var kept string
	for _, c := range []struct {
		args    []string
		rc      int
		actions map[string]string
	}{
		{[]string{"-where=list", "-word=TestGhost"}, 0, map[string]string{"TestA": "pass", "TestB": "pass", "": "pass"}},
		{[]string{"-where=empty", "-word=TestGhost"}, 0, map[string]string{"TestA": "pass", "TestB": "pass", "": "pass"}},
		{[]string{"-where=empty", "-word=TestA", "-fail"}, 1, map[string]string{"TestA": "fail", "TestB": "pass", "": "fail"}},
		{[]string{"-where=both", "-word=TestA.func1,TestInl", "-fail"}, 1, map[string]string{"TestA": "fail", "TestB": "pass", "": "fail"}},
	} {
		rc, actions, keep := goTestExec(t, bin, dir, c.args...)
		if rc != c.rc || !maps.Equal(actions, c.actions) {
			t.Errorf("go test -exec %v: exit %d, actions %v; want exit %d, %v", c.args, rc, actions, c.rc, c.actions)
		}
		kept = keep
	}
	pkg := "go.escoza.com/mangosim/cmd/mangosim/" + testmainDir + "/where"
	for _, m := range []struct {
		name     string
		wasm     string
		nameSect bool
	}{
		{"go test -exec", kept, false},
		{"go test -c", buildTestWasm(t, filepath.Join(testmainDir, "where")), true},
		{"go test -c -ldflags=-s", buildTestWasm(t, filepath.Join(testmainDir, "where"), "-ldflags=-s"), false},
	} {
		b, err := os.ReadFile(m.wasm)
		if err != nil {
			t.Fatalf("%s: %v", m.name, err)
		}
		if got := hasNameSection(t, b); got != m.nameSect {
			t.Errorf("%s: name section %v, want %v", m.name, got, m.nameSect)
		}
		names, err := host.FuncTableNames(b)
		if err != nil {
			t.Fatalf("%s: FuncTableNames: %v", m.name, err)
		}
		inTab, inNames := slices.Contains(names, pkg+".TestInl"), bytes.Contains(b, []byte(pkg+".TestInl\x00"))
		if inTab || !inNames {
			t.Errorf("%s: TestInl in the functab %v, in funcnametab %v; want only in funcnametab", m.name, inTab, inNames)
		}
		d, err := testFuncs(b)
		if err != nil {
			t.Fatalf("%s: testFuncs: %v", m.name, err)
		}
		if got := slices.Sorted(maps.Keys(d.tests)); fmt.Sprint(got) != "[TestA TestB TestMain]" {
			t.Errorf("%s: declared tests %v, want [TestA TestB TestMain]", m.name, got)
		}
	}
}
