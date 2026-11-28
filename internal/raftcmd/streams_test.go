package raftcmd

import (
	"os/exec"
	"strings"
	"testing"
)

// The stdout/stderr routing of the prints raftsim's consumers parse: the
// single-run report line (seed=… trace_sha256=…), the sweep line and the
// verdict lines go to stdout, and stderr stays empty on every run that does
// not fail before it reports; the sweep worker's per-seed error line (seed N
// <err>, printed under mu) goes to stderr, never to stdout. CombinedOutput
// cannot see a stream swap (TestRaftsimSame compares two runs of the same
// body), and pingate reads stdout (`raftsim exit N`) while sweep parsers read
// the stderr errors, so the streams are pinned separately here. The errored
// seed needs no fault injection: -swarm with -branch is refused per seed by
// scenario.Resolve, so the sweep worker reports seed 1 as errored.
func TestRaftsimStreams(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	cases := []struct {
		name   string
		args   []string
		code   int
		stdout string // a marker that must be on stdout
		stderr string // a marker that must be on stderr ("" = stderr stays empty)
	}{
		{"clean run", []string{"-seed", "1", "-stop", "6s"}, 0, "seed=1 trace_sha256=", ""},
		{"violation", []string{"-seed", "1", "-stop", "6s", "-args", "-storefault bogus"}, 1, "VIOLATION", ""},
		{"clean sweep", []string{"-sweep", "1:2", "-j", "2", "-stop", "6s"}, 0, "sweep 1:2 runs=2 bad=0 []", ""},
		{"vacuous run", []string{"-seed", "1", "-stop", "1s"}, 2, "ERRORED: the run is vacuous", ""},
		{"errored sweep seed", []string{"-swarm", "-branch", "1ms", "-sweep", "1:1", "-j", "1"}, 2, "sweep 1:1 runs=0", "seed 1 "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(bin, append([]string{"raftsim", "-wasm", wasm, "-faults", "0"}, c.args...)...)
			var so, se strings.Builder
			cmd.Stdout, cmd.Stderr = &so, &se
			err := cmd.Run()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			sout, serr := so.String(), se.String()
			if code != c.code || !strings.Contains(sout, c.stdout) || !strings.Contains(serr, c.stderr) ||
				(c.stderr == "" && serr != "") {
				t.Fatalf("%v: rc=%d, want %d with stdout holding %q and stderr holding %q\nstdout:\n%s\nstderr:\n%s",
					c.args, code, c.code, c.stdout, c.stderr, sout, serr)
			}
		})
	}
}
