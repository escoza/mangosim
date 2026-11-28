// Package bboltadapter is the mangosim adapter for bbolt v1.5.0, the embedded
// key-value store, with tests of its checker over kills, power loss and
// restarts.
package bboltadapter

// Scenario tests: build the guest with `mangosim build` (it applies the compat
// overlay for go.etcd.io/bbolt; a plain wasip1 go build does not) and run it
// under the host (one bbolt server, one client node, -servers 1).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"

	"bboltadapter/check"
)

var wasm []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "bbolt")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "bbolt.wasm")
	cmd := exec.Command("bash", "./build.sh", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building bbolt guest: %v\n%s", err, b)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func opts(t *testing.T, faults int, mix string) sim.RaftOptions {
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

func run(t *testing.T, seed uint64, o sim.RaftOptions) (*scenario.Outcome, *check.Report) {
	t.Helper()
	out, err := scenario.Run(wasm, seed, o)
	if err != nil {
		t.Fatal(err)
	}
	return out, check.Check(out.Result.Trace, check.Config{Servers: 1})
}

// readsClean reads a run's two reports as a clean run: the kit's (out) names
// no violation and no inconclusive reason (checker.Report.Inconclusive: a host
// bound, an unreadable line, a vacuous run, a kit warning), and the adapter's
// (r) names no violation and carries no warning. A run inconclusive on either
// side was not fully checked, so it is not a pass; every test that wants a
// clean run reads it through here.
func readsClean(out *scenario.Outcome, r *check.Report) bool {
	return !out.Bad() && len(out.Report.Inconclusive()) == 0 && r.OK() && !r.Inconclusive()
}

// Fault-free: the workload really runs (puts acked, the dump reopen finds them
// all, the client reaches CLIENT DONE) and nothing is flagged.
func TestFaultFreeClean(t *testing.T) {
	out, r := run(t, 1, opts(t, 0, ""))
	t.Log(r.Summary())
	if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("fault-free seed 1 not clean: %s / %v", r.Summary(), out.Report.Violations)
	}
	s := r.Stats
	if !s.Done || !s.Dumped || s.Acked == 0 || s.Puts == 0 || s.Effects < s.Acked {
		t.Fatalf("vacuous or incomplete run: %s", r.Summary())
	}
}
