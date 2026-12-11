// Package harness holds what the badger adapter's scenario test packages share
// (the root package and canary/, stop/, recovery/ are split so that `go test
// ./...` runs them in parallel binaries): the guest build in TestMain, the
// scenario options and one run through the host and the check. Its verdict
// helpers are WantUndecided and Clean (unit-tested in harness_test.go); every
// other test reads the Outcome and the Report itself.
package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"

	"badgeradapter/check"
)

var wasm []byte

// moduleRoot is the directory of the badgeradapter go.mod above the working
// directory of the test binary (the package directory, at any depth).
func moduleRoot() (string, error) {
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(d, "go.mod")); err == nil && strings.HasPrefix(string(b), "module badgeradapter\n") {
			return d, nil
		}
		p := filepath.Dir(d)
		if p == d {
			return "", fmt.Errorf("no badgeradapter go.mod above %s", d)
		}
		d = p
	}
}

// Main is a package's TestMain: it builds the guest and runs the tests.
func Main(m *testing.M) {
	dir, err := os.MkdirTemp("", "badger")
	if err != nil {
		panic(err)
	}
	root, err := moduleRoot()
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "badger.wasm")
	// The guest is built by mangosim build, which applies the ristretto/v2 compat
	// entry (a plain go build gives a guest whose mmap returns ENOSYS).
	mangosim := filepath.Join(dir, "mangosim")
	//lint:ignore SA1019 internal/goenv is not importable from this module's path; since Go 1.19 the go running this test is on the test binary's PATH
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", mangosim, "./cmd/mangosim")
	cmd.Dir = filepath.Join(root, "..", "..")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building mangosim: %v\n%s", err, b)
		os.Exit(1)
	}
	cmd = exec.Command(mangosim, "build", "-o", out, "./guest")
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building badger guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// Opts is the one-server scenario options with faults faults and, if mix is
// set, that fault mix on the ordered torn-write profile.
func Opts(t *testing.T, faults int, mix string) sim.RaftOptions {
	o := sim.Defaults()
	o.Servers, o.Faults = 1, faults
	// These tests were recorded under the strict disk model, the default
	// before the ext4+linux flip: pin it so their seeds keep their traces.
	o.FS, o.FsyncErr = disk.FSPosix, disk.FsyncErrPosix
	if mix != "" {
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			t.Fatal(err)
		}
		o.MixSpec = mix
		o.Torn, o.TornProfile = true, disk.TornOrdered
	}
	return o
}

// Deadline is a wall deadline of d for a run with o, taken after the guest is
// compiled for o: the first host.Run of a process compiles it, a minute or
// more under -race on a loaded box (host/watchdog_test.go warmCtx). It is
// exported because the recovery tests, a package of their own, share it.
// Precompile is a pool hit once warm; o.Ctx is set on the warm copy only to
// give the compile the context-done checks the run has (they are part of the
// compiled module).
func Deadline(t *testing.T, d time.Duration, o sim.RaftOptions) (context.Context, context.CancelFunc) {
	t.Helper()
	wc, stop := context.WithCancel(context.Background())
	defer stop()
	o.Ctx = wc
	if err := host.Precompile(wasm, scenario.Config(1, o)); err != nil {
		t.Fatal(err)
	}
	return context.WithTimeout(context.Background(), d)
}

// Run runs the guest under seed and o and checks its trace.
func Run(t *testing.T, seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report) {
	t.Helper()
	out, rep, err := RunE(seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out, rep
}

// RunE is Run without the testing.T: the run's error is returned instead of
// going to t.Fatal, so a worker goroutine (which must not call t.Fatal) can
// run a seed and the test goroutine reports after every worker finishes.
func RunE(seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report, error) {
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		return nil, nil, err
	}
	return out, check.Check(out.Result.Trace, check.Config{Servers: 1, FsyncErr: o.FsyncErr}), nil
}

// WantUndecided asserts the kit verdict is bad and its one ack violation is the
// open dump-undecided marker.
func WantUndecided(t *testing.T, what string, out *scenario.Outcome) {
	t.Helper()
	if msg := undecidedProblem(out); msg != "" {
		t.Fatalf("%s: %s", what, msg)
	}
}

// undecidedProblem is what is wrong with out as the verdict of a run that
// stopped before the dump decided ("" if nothing).
func undecidedProblem(out *scenario.Outcome) string {
	if !out.Bad() {
		return fmt.Sprintf("kit verdict is ok though the dump never decided: %v", checker.Texts(out.Report.Violations))
	}
	n := 0
	for _, v := range out.Report.Violations {
		if v.Class() == "ack-without-effect" {
			n++
			if !strings.Contains(v.Text(), `"dump-undecided" (scope "harness")`) {
				return fmt.Sprintf("ack violation is not the dump-undecided marker: %s", v.Text())
			}
		}
	}
	if n != 1 {
		return fmt.Sprintf("%d ack-without-effect in the kit verdict, want 1 (dump-undecided): %v", n, out.Report.Violations)
	}
	return ""
}

// Clean reports whether a run reads clean: the kit report names no violation
// and no inconclusive reason (checker.Report.Inconclusive: a host bound, an
// unreadable line, a vacuous run, a kit warning), and the adapter report names
// no violation and carries no warning. A run inconclusive on either side was
// not fully checked, so it is not a pass; every test that wants a clean run,
// the canary's rate tally included, reads it through here.
func Clean(out *scenario.Outcome, r *check.Report) bool {
	return !out.Bad() && len(out.Report.Inconclusive()) == 0 && r.OK() && !r.Inconclusive()
}

// EvAt is the virtual time of the first trace line containing s.
func EvAt(t *testing.T, trace []byte, s string) time.Duration {
	t.Helper()
	for _, ln := range strings.Split(string(trace), "\n") {
		if strings.Contains(ln, s) {
			f, err := strconv.ParseFloat(strings.Fields(ln)[0], 64)
			if err != nil {
				t.Fatalf("bad time on %q: %v", ln, err)
			}
			return time.Duration(f * float64(time.Second))
		}
	}
	t.Fatalf("no trace line contains %q", s)
	return 0
}
