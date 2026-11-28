// Package goenv finds the go command running this code and the facts about
// it that the deprecated runtime.GOROOT used to give (Go 1.24): the command
// on PATH (exec.LookPath) and its GOROOT (`go env GOROOT`). Since Go 1.19,
// `go test` (and `go run`) puts $GOROOT/bin first on the child's PATH, so in
// a test or a `go run` child, Tool is the same toolchain that built it. The
// answers are cached per process from the first caller's environment, so a
// test that changes PATH or GOROOT must not be the first caller of this
// package.
package goenv

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// lookPath is the seam for exec.LookPath; only this package's tests swap it.
var lookPath = exec.LookPath

// goEnv is the seam for running `<tool> env GOROOT`; only this package's
// tests swap it. It returns the command's stdout.
var goEnv = func(tool string) ([]byte, error) {
	return exec.Command(tool, "env", "GOROOT").Output()
}

var (
	toolOnce   sync.Once // guards the pair below, run at most once per process
	toolCached string    // the go command Tool found ("" until toolOnce ran)
	toolErr    error     // why Tool failed (nil once toolCached is set)

	gorootOnce   sync.Once // guards the pair below, run at most once per process
	gorootCached string    // the GOROOT GOROOT found ("" until gorootOnce ran)
	gorootErr    error     // why GOROOT failed (nil once gorootCached is set)
)

// Tool is the go command on PATH, which in a `go test` or `go run` child is
// the toolchain that built this binary. The lookup runs once per process
// and the answer is cached: PATH does not change inside one process.
func Tool() (string, error) {
	toolOnce.Do(func() {
		p, err := lookPath("go")
		if err != nil {
			toolErr = fmt.Errorf("goenv: finding go on PATH: %w", err)
			return
		}
		toolCached = p
	})
	return toolCached, toolErr
}

// GOROOT is the GOROOT of the go command Tool finds, by running
// `<tool> env GOROOT` once per process and caching the answer. The command
// runs with the environment it inherits. An answer that is empty, spans
// more than one line or is not an absolute path is an error, so a caller is
// never handed "" to join paths onto.
func GOROOT() (string, error) {
	gorootOnce.Do(func() {
		tool, err := Tool()
		if err != nil {
			gorootErr = err
			return
		}
		b, err := goEnv(tool)
		if err != nil {
			gorootErr = cmdErr(tool, err)
			return
		}
		root := strings.TrimSpace(string(b))
		if root == "" || strings.ContainsAny(root, "\n\r") || !filepath.IsAbs(root) {
			gorootErr = fmt.Errorf("goenv: %s env GOROOT: not one absolute path: %q", tool, string(b))
			return
		}
		gorootCached = root
	})
	return gorootCached, gorootErr
}

// cmdErr names the command that failed and carries its stderr when it has
// any, so the caller sees why `go env GOROOT` did not answer.
func cmdErr(tool string, err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return fmt.Errorf("goenv: %s env GOROOT: %v: %s", tool, err, ee.Stderr)
	}
	return fmt.Errorf("goenv: %s env GOROOT: %w", tool, err)
}
