package goenv

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// reset swaps both seams and clears both caches for one test, and puts the
// real seams and caches back when it ends.
func reset(t *testing.T, look func(string) (string, error), env func(string) ([]byte, error)) {
	t.Helper()
	oldLook, oldEnv := lookPath, goEnv
	lookPath, goEnv = look, env
	clear := func() {
		toolOnce, toolCached, toolErr = sync.Once{}, "", nil
		gorootOnce, gorootCached, gorootErr = sync.Once{}, "", nil
	}
	clear()
	t.Cleanup(func() {
		lookPath, goEnv = oldLook, oldEnv
		clear()
	})
}

func TestTool(t *testing.T) {
	reset(t, func(string) (string, error) { return "/toolchains/go", nil }, nil)
	p, err := Tool()
	if err != nil || p != "/toolchains/go" {
		t.Fatalf("Tool() = %q, %v; want /toolchains/go, nil", p, err)
	}
}

// TestToolNoGoOnPath runs Tool twice: an error answer is cached too, so the
// second call returns the same error without looking again.
func TestToolNoGoOnPath(t *testing.T) {
	lookCalls := 0
	reset(t, func(string) (string, error) {
		lookCalls++
		return "", exec.ErrNotFound
	}, nil)
	var first error
	for i := 0; i < 2; i++ {
		p, err := Tool()
		if err == nil {
			t.Fatalf("Tool() = %q, nil; want an error", p)
		}
		if p != "" {
			t.Fatalf("Tool() = %q with an error; want \"\"", p)
		}
		if !strings.Contains(err.Error(), "finding go on PATH") || !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("error %v lacks the operation or the cause", err)
		}
		if i == 0 {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("second Tool() error %v differs from the first %v; want the cached error", err, first)
		}
	}
	if lookCalls != 1 {
		t.Fatalf("LookPath ran %d times for 2 Tool calls; want 1", lookCalls)
	}
}

// Every answer shape `go env GOROOT` must not produce: empty, blank,
// multi-line, relative or two words all fail closed instead of returning a
// path a caller would join onto.
func TestGOROOTAnswers(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want string
		err  bool
	}{
		{"one line with newline", "/goroot\n", "/goroot", false},
		{"one line without newline", "/goroot", "/goroot", false},
		{"surrounding blanks", " \t /goroot \n ", "/goroot", false},
		{"empty line", "\n", "", true},
		{"only blanks", "   \t\n", "", true},
		{"empty bytes", "", "", true},
		{"two lines", "/goroot\n/other\n", "", true},
		{"relative path", "goroot/src", "", true},
		{"two words", "two words", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reset(t, func(string) (string, error) { return "/toolchains/go", nil },
				func(string) ([]byte, error) { return []byte(c.out), nil })
			root, err := GOROOT()
			if c.err {
				if err == nil {
					t.Fatalf("GOROOT() = %q, nil; want an error", root)
				}
				if root != "" {
					t.Fatalf("GOROOT() = %q with an error; want \"\"", root)
				}
				if !strings.Contains(err.Error(), "/toolchains/go env GOROOT") {
					t.Fatalf("error %v does not name the command", err)
				}
				return
			}
			if err != nil || root != c.want {
				t.Fatalf("GOROOT() = %q, %v; want %q, nil", root, err, c.want)
			}
		})
	}
}

// TestGOROOTCommandFails runs each failing case twice: the error answer is
// cached too, so the second call returns the same error without running the
// command again. A `go env GOROOT` that fails names the command and carries
// its stderr; a failure that is not an ExitError still wraps.
func TestGOROOTCommandFails(t *testing.T) {
	var first error
	// A failing command wraps its cause.
	sentinel := errors.New("no such file")
	envCalls := 0
	reset(t, func(string) (string, error) { return "/toolchains/go", nil },
		func(string) ([]byte, error) {
			envCalls++
			return nil, sentinel
		})
	for i := 0; i < 2; i++ {
		_, err := GOROOT()
		if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "/toolchains/go env GOROOT") {
			t.Fatalf("error %v does not name the command or wrap the cause", err)
		}
		if i == 0 {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("second GOROOT() error %v differs from the first %v; want the cached error", err, first)
		}
	}
	if envCalls != 1 {
		t.Fatalf("go env GOROOT ran %d times for 2 GOROOT calls; want 1", envCalls)
	}

	// An ExitError carries its stderr.
	envCalls = 0
	reset(t, func(string) (string, error) { return "/toolchains/go", nil },
		func(string) ([]byte, error) {
			envCalls++
			return nil, &exec.ExitError{Stderr: []byte("go: boom\n")}
		})
	for i := 0; i < 2; i++ {
		_, err := GOROOT()
		if err == nil || !strings.Contains(err.Error(), "/toolchains/go") || !strings.Contains(err.Error(), "go: boom") {
			t.Fatalf("error %v does not name the command or carry its stderr", err)
		}
		if i == 0 {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("second GOROOT() error %v differs from the first %v; want the cached error", err, first)
		}
	}
	if envCalls != 1 {
		t.Fatalf("go env GOROOT ran %d times for 2 GOROOT calls; want 1", envCalls)
	}
}

// GOROOT without a go on PATH is Tool's error, not an empty answer.
func TestGOROOTNoGoOnPath(t *testing.T) {
	reset(t, func(string) (string, error) { return "", exec.ErrNotFound }, nil)
	root, err := GOROOT()
	if root != "" || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("GOROOT() = %q, %v; want \"\" wrapping ErrNotFound", root, err)
	}
}

// Both lookups run once per process however often they are called.
func TestCachedPerProcess(t *testing.T) {
	lookCalls, envCalls := 0, 0
	reset(t, func(string) (string, error) {
		lookCalls++
		return "/toolchains/go", nil
	}, func(string) ([]byte, error) {
		envCalls++
		return []byte("/goroot\n"), nil
	})
	for i := 0; i < 3; i++ {
		if _, err := Tool(); err != nil {
			t.Fatal(err)
		}
	}
	if lookCalls != 1 {
		t.Fatalf("LookPath ran %d times for 3 Tool calls; want 1", lookCalls)
	}
	for i := 0; i < 3; i++ {
		if _, err := GOROOT(); err != nil {
			t.Fatal(err)
		}
	}
	if envCalls != 1 {
		t.Fatalf("go env GOROOT ran %d times for 3 GOROOT calls; want 1", envCalls)
	}
	if lookCalls != 1 {
		t.Fatalf("GOROOT re-ran Tool: %d LookPath calls; want 1", lookCalls)
	}
}

// defLookPath and defGoEnv are the package's real seams, captured before any
// test swaps them. TestRealGo runs them, so the product's own lookPath and
// goEnv defaults are exercised, not hand-written copies.
var defLookPath, defGoEnv = lookPath, goEnv

// The real path: with the package's own defaults, the go command running
// this test (skipped when there is none) answers Tool with a path ending in
// bin/go that matches what LookPath finds, and its GOROOT holds the runtime
// sources.
func TestRealGo(t *testing.T) {
	want, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go on PATH")
	}
	reset(t, defLookPath, defGoEnv)
	p, err := Tool()
	if err != nil {
		t.Fatalf("Tool() error: %v", err)
	}
	if p != want {
		t.Fatalf("Tool() = %q; want the LookPath answer %q", p, want)
	}
	if base := filepath.Base(p); (base != "go" && base != "go.exe") || filepath.Base(filepath.Dir(p)) != "bin" {
		t.Fatalf("Tool() = %q; want a path ending in bin/go", p)
	}
	root, err := GOROOT()
	if err != nil {
		t.Fatalf("GOROOT() error: %v", err)
	}
	runtimeSrc := filepath.Join(root, "src", "runtime")
	if fi, err := os.Stat(runtimeSrc); err != nil || !fi.IsDir() {
		t.Fatalf("GOROOT() = %q: %s is not a directory (%v)", root, runtimeSrc, err)
	}
}
