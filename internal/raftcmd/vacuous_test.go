package raftcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// The sweep line lists errored and vacuous seeds, and is unchanged for a
// sweep that had neither.
func TestErroredSummary(t *testing.T) {
	if got := erroredSummary(nil, nil); got != "" {
		t.Errorf("none: %q, want empty", got)
	}
	if got, want := erroredSummary([]uint64{4}, []uint64{1, 2}), " errored=1 [4] vacuous=2 [1 2]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := erroredSummary(nil, []uint64{7}), " errored=0 [] vacuous=1 [7]"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// goBuild builds pkg (relative to mangosim/) to dir/name; wasm builds the
// guest. Extra go flags (for example -trimpath -buildvcs=false, the way the
// pre-flip fixtures' guests were built) come before -o.
func goBuild(t *testing.T, dir, name, pkg string, wasm bool, goflags ...string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	args := append([]string{"build"}, goflags...)
	args = append(args, "-o", out, pkg)
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, args...)
	cmd.Dir = "../.."
	cmd.Env = os.Environ()
	if wasm {
		cmd.Env = append(cmd.Env, "GOOS=wasip1", "GOARCH=wasm")
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", pkg, err, b)
	}
	return out
}

// Through the binary and the real raft guest: a sweep whose seeds run no
// workload (it stops at 1s, before the client starts at 2s: ops=0; or every
// node rejects a flag) prints the WARNING first, counts them as vacuous on
// the sweep line and exits 2; a sweep with a workload exits 0 with the line
// as before. A single vacuous run prints ERRORED and exits 2.
func TestSweepVacuousExit2(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	run := func(args ...string) (int, string) {
		b, err := exec.Command(bin, append([]string{"raftsim", "-wasm", wasm, "-faults", "0"}, args...)...).CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(b)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(b)
	}
	for _, args := range [][]string{{"-stop", "1s"}, {"-stop", "6s", "-args", "-no-such-flag"}} {
		rc, out := run(append(args, "-sweep", "1:2", "-j", "2")...)
		lines := strings.Split(out, "\n")
		i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "sweep 1:2 ") })
		if rc != 2 || i < 1 || !strings.HasPrefix(lines[i-1], "WARNING: 2 of 2 seeds errored") ||
			!strings.HasSuffix(lines[i], " errored=0 [] vacuous=2 [1 2]") || strings.Count(out, "ERRORED seed=") != 2 {
			t.Fatalf("%v: rc=%d, want 2 with the WARNING before the sweep line and vacuous=2\n%s", args, rc, out)
		}
	}
	rc, out := run("-stop", "1s", "-seed", "1")
	if rc != 2 || !strings.Contains(out, "warning vacuous: the client completed 0 ops") || !strings.Contains(out, "  ERRORED: the run is vacuous") {
		t.Fatalf("single vacuous run: rc=%d, want 2 and ERRORED\n%s", rc, out)
	}
	rc, out = run("-stop", "6s", "-sweep", "1:2", "-j", "2")
	if rc != 0 || strings.Contains(out, "WARNING") || strings.Contains(out, "vacuous=") || !strings.Contains(out, "sweep 1:2 runs=2 bad=0 []") {
		t.Fatalf("sweep with a workload: rc=%d, want 0 and the old line\n%s", rc, out)
	}
}

// The sweep's no-verdict exit (nerr > 0, "errored or vacuous seeds have no
// verdict: the sweep is not a pass") holds at the first bad count, not only
// from two: the hashcheck floor and the gates read 2 as "no verdict", so a
// sweep with exactly one vacuous seed must already exit 2. Rows at nerr = 0
// (a clean sweep), 1 and 2 vacuous seeds, each pinning its exit code.
func TestSweepNoVerdictExitBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	run := func(args ...string) (int, string) {
		b, err := exec.Command(bin, append([]string{"raftsim", "-wasm", wasm, "-faults", "0"}, args...)...).CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(b)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(b)
	}
	cases := []struct {
		name string
		nerr int
		args []string
		code int
	}{
		{"clean sweep", 0, []string{"-stop", "6s", "-sweep", "1:2", "-j", "2"}, 0},
		{"one vacuous seed", 1, []string{"-stop", "1s", "-sweep", "1:1", "-j", "1"}, 2},
		{"two vacuous seeds", 2, []string{"-stop", "1s", "-sweep", "1:2", "-j", "2"}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rc, out := run(c.args...)
			if rc != c.code {
				t.Fatalf("%v: rc=%d, want %d\n%s", c.args, rc, c.code, out)
			}
		})
	}
}

// A vacuous seed that also has violations is BAD, not ERRORED (the bad branch
// comes before the vacuous one in the sweep): the raft guest given
// -storefault bogus prints FATAL and exits 2 at boot, so the run is vacuous
// and has guest-fatal violations. The sweep line lists it as bad, with no
// vacuous count, and no ERRORED line is printed.
func TestSweepVacuousAndBadIsBad(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	b, err := exec.Command(bin, "raftsim", "-wasm", wasm, "-faults", "0", "-stop", "6s", "-args", "-storefault bogus", "-sweep", "1:2", "-j", "2").CombinedOutput()
	out := string(b)
	if _, ok := err.(*exec.ExitError); !ok && err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "BAD seed=") != 2 || strings.Contains(out, "ERRORED seed=") || strings.Contains(out, "vacuous=") ||
		!strings.Contains(out, "sweep 1:2 runs=2 bad=2 [1 2]") || !strings.Contains(out, "guest fatal") {
		t.Fatalf("want both seeds BAD with guest fatal violations and no ERRORED/vacuous=\n%s", out)
	}
}
