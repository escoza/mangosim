package raftcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Through the binary and the real raft guest: the profile writers are
// flushed on every return after they start. A clean run (0), a violating
// run (1) and an error after the profilers started (2, a -faultsout that
// cannot be written) each leave a non-empty -cpuprofile file and print the
// -guestprof table once; the -prof report prints once on 0 and 1 (the
// violation prints it itself) and not on 2. The order is pinned too: on a
// clean return the deferred flush prints the guest table first, then the
// -prof report; a violation prints the report itself, so the guest table
// comes after it; an error prints the guest table only.
func TestProfileFlushOnEveryExit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	cases := []struct {
		name    string
		args    []string
		code    int
		reports int    // -prof reports on stdout
		first   string // which table prints first: "guest", "report" or "" (no report)
	}{
		{"clean", []string{"-seed", "1"}, 0, 1, "guest"},
		{"violation", []string{"-seed", "1", "-args", "-storefault bogus"}, 1, 1, "report"},
		{"error", []string{"-seed", "1", "-faultsout", filepath.Join(dir, "nodir", "f.json")}, 2, 0, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cpu := filepath.Join(dir, c.name+".prof")
			args := append([]string{"-wasm", wasm, "-faults", "0", "-stop", "6s", "-prof", "-guestprof", "1ms", "-cpuprofile", cpu}, c.args...)
			cmd := exec.Command(bin, append([]string{"raftsim"}, args...)...)
			var so strings.Builder
			cmd.Stdout = &so
			err := cmd.Run()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			out := so.String()
			st, serr := os.Stat(cpu)
			guest, report := strings.Index(out, "guest samples: "), strings.Index(out, "| category | total | per run | share |")
			ok := code == c.code && serr == nil && st.Size() > 0
			if reports := strings.Count(out, "| category | total | per run | share |"); reports != c.reports {
				ok = false
			}
			if tables := strings.Count(out, "guest samples: "); tables != 1 {
				ok = false
			}
			switch c.first {
			case "guest":
				ok = ok && guest >= 0 && report >= 0 && guest < report
			case "report":
				ok = ok && guest >= 0 && report >= 0 && report < guest
			default:
				ok = ok && guest >= 0 && report < 0
			}
			if !ok {
				t.Fatalf("%v: rc=%d (want %d), cpu profile %v (want non-empty), guest tables %d (want 1), -prof reports %d (want %d), first table %q (guest at %d, report at %d)\n%s",
					c.args, code, c.code, st, strings.Count(out, "guest samples: "), strings.Count(out, "| category | total | per run | share |"), c.reports, c.first, guest, report, out)
			}
		})
	}
}
