package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/nightly"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/raft"
)

var (
	busyOnce sync.Once
	busyWasm []byte
	busyErr  error
)

// busyGuest builds testdata/nightlybusy: the night fixture, whose -spin mode
// (an extra guest arg) hangs in one step without ever yielding; the scenario
// passes the raft guest's flags too, which a flag-parsing guest would exit on
// instead of hanging.
func busyGuest(t testing.TB) []byte {
	t.Helper()
	busyOnce.Do(func() {
		out := filepath.Join(t.TempDir(), "nightlybusy.wasm")
		cmd := exec.Command("go", "build", "-o", out, "./testdata/nightlybusy")
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			busyErr = errors.New(err.Error() + "\n" + string(b))
			return
		}
		busyWasm, busyErr = os.ReadFile(out)
	})
	if busyErr != nil {
		t.Fatalf("building testdata/nightlybusy: %v", busyErr)
	}
	return busyWasm
}

// A run the D4 watchdog stops is an error with the "watchdog:" prefix, naming
// the armed bound and (through the wrapped *host.WatchdogError) the stuck node
// and step; a run that only hits the wall limit keeps the "timeout:" prefix.
// Both go through the real path: raft.RunBounded -> scenario.Run -> host.Run of the
// busy guest, exactly as the night's seed and case targets drive it.
func TestRunLimitedWatchdog(t *testing.T) {
	wasm := busyGuest(t)
	opts := sim.Defaults()
	// The run is the guest's own spinning; no random faults.
	opts.Faults = 0
	opts.ExtraArgs = []string{"-spin"}
	t.Run("watchdog stop", func(t *testing.T) {
		_, err := raft.RunBounded(nightBounds(30*time.Second, time.Second), context.Background(), wasm, 1, opts)
		if err == nil || !strings.HasPrefix(err.Error(), "watchdog:") {
			t.Fatalf("err %v, want the watchdog: prefix", err)
		}
		var wd *host.WatchdogError
		if !errors.As(err, &wd) {
			t.Fatalf("err %v, want a *host.WatchdogError in the chain", err)
		}
		// The message names the bound, the node and the stuck step (the last
		// two via the wrapped WatchdogError).
		for _, want := range []string{"bound 1s", "node " + wd.Node, fmt.Sprintf("step %d", wd.Step)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q lacks %q", err, want)
			}
		}
		if code := milestoneCode.FindString(err.Error()); code != "" {
			t.Errorf("err %q names the watchdog with the milestone code %q, want plain words", err, code)
		}
	})
	t.Run("plain wall timeout", func(t *testing.T) {
		_, err := raft.RunBounded(nightBounds(10*time.Millisecond, 0), context.Background(), wasm, 1, opts)
		if err == nil || !strings.HasPrefix(err.Error(), "timeout:") {
			t.Fatalf("err %v, want the timeout: prefix", err)
		}
		if strings.HasPrefix(err.Error(), "watchdog:") {
			t.Fatalf("err %v: the watchdog is off (0) and must not fire", err)
		}
	})
}

// A shard record whose error carries the "watchdog:" prefix is filed as a
// QWatchdog quarantine, a "timeout:" one as QTimeout, an unmarked one as
// QError; a clean seed and a violating one (what the shard counts in Bad, the
// only seeds hits are replayed from) are not quarantined at all. The
// Errors-versus-Bad split this asserts at record level, the night test below
// drives end to end.
func TestQuarantineRecordsWatchdogKind(t *testing.T) {
	n := &nightlyRun{rep: &nightly.RunReport{}}
	n.quarantineRecords([]shard.Record{
		{Seed: 1, Error: "watchdog: seed 1 stopped by the D4 watchdog (bound 2s): no yield for 2s on node n0 at virtual 1s (step 7)"},
		{Seed: 2, Error: "timeout: seed 2 did not finish within 3m0s of wall time"},
		{Seed: 3, Error: "boom"},
		{Seed: 4, OK: true},
		{Seed: 5, OK: false, Violations: 2},
	})
	want := []struct {
		seed uint64
		kind string
	}{{1, "watchdog"}, {2, "timeout"}, {3, "error"}}
	if len(n.rep.Quarantine) != len(want) {
		t.Fatalf("quarantine %+v, want %d records", n.rep.Quarantine, len(want))
	}
	for i, w := range want {
		q := n.rep.Quarantine[i]
		if q.Seed != w.seed || q.Kind != w.kind {
			t.Errorf("record %d: seed %d kind %q, want seed %d kind %q", i, q.Seed, q.Kind, w.seed, w.kind)
		}
		if q.Reason == "" {
			t.Errorf("record %d: the reason must be kept", i)
		}
	}
	// A violating seed is never quarantined: it is Bad, a replay candidate,
	// not "needs harness work".
	for _, q := range n.rep.Quarantine {
		if q.Seed == 5 {
			t.Errorf("violating seed 5 quarantined: %+v", q)
		}
	}
}

// One night with `watchdog:` armed, through the whole night path (config ->
// controls -> seedTarget -> shard -> report). Every spinning seed is stopped
// by the watchdog, quarantined under its own kind word, and counted in
// Seeds.Errors — never Bad, never a hit, no class filed — so the night fails
// loudly. The honest controls pass under the same armed watchdog, and a
// control that spins is invalidated (not frozen) with the watchdog detail.
func TestNightlyWatchdogIsQuarantined(t *testing.T) {
	wasmPath := filepath.Join(t.TempDir(), "nightlybusy.wasm")
	if err := os.WriteFile(wasmPath, busyGuest(t), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, out := t.TempDir(), t.TempDir()
	common := []string{"-root", "../..", "-out", out, "-wasm", wasmPath, "-j", "1", "-cache", nightlyCache()}
	// The watchdog bound (1s) is far below seed_timeout (45s), so a seed the
	// watchdog misses burns the wall limit and is filed "timeout", not
	// "watchdog": the kind assertion below tells the two apart.
	const base = `
target: demo
harness_version: 1
upstream: {repo: https://example.invalid/raft, ref: main, module: github.com/hashicorp/raft}
build: {base_modfile: go.mod}
seed_timeout: 45s
watchdog: 1s
max_new_classes: 50
shrink_budget: 0
`
	writeCfg := func(name, scenario, controls string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(base+"scenario: {args: ["+scenario+"]}\nseeds: {from: 1, budget: 3, shard_size: 3}\n"+controls), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Night 1: the seed budget spins (-args -spin), the controls are honest
	// and must pass with the watchdog armed over them too.
	p1 := writeCfg("n1.yaml", `"-faults", "0", "-args", "-spin"`, `controls:
  - {name: busy-calibration, seed: 1, args: ["-faults", "0", "-bug", "nosync"], expect: violates}
  - {name: clean-control, seed: 1, args: ["-faults", "0"], expect: clean}
`)
	rc, so, se := runNightly(append(common, "-config", p1, "-run-id", "n1")...)
	r := loadRun(t, out, "n1")
	if r.Seeds.Run != 3 || r.Seeds.Errors != 3 || r.Seeds.Bad != 0 || r.Seeds.Clean != 0 {
		t.Fatalf("seeds: %+v, want 3 run, all errored (watchdog stops), none bad or clean", r.Seeds)
	}
	if len(r.Quarantine) != 3 || len(r.Hits) != 0 || r.NewClasses != 0 {
		t.Fatalf("quarantine %d hits %d new classes %d, want 3, 0, 0", len(r.Quarantine), len(r.Hits), r.NewClasses)
	}
	for _, q := range r.Quarantine {
		// The literal word, not nightly.QWatchdog: the kind written to
		// run.json is an on-disk contract (see TestQuarantineKindWords).
		if q.Kind != "watchdog" {
			t.Errorf("quarantine %+v, want kind \"watchdog\"", q)
		}
		if !strings.HasPrefix(q.Reason, "watchdog:") {
			t.Errorf("quarantine %+v, want a watchdog: reason", q)
		}
	}
	if n := len(loadClasses(t, out).Entries); n != 0 {
		t.Fatalf("%d classes filed from watchdog quarantines", n)
	}
	if len(r.Controls) != 2 || r.Controls[0].Status != nightly.StatusFired || r.Controls[1].Status != nightly.StatusClean {
		t.Fatalf("controls under an armed watchdog: %+v", r.Controls)
	}
	raw, err := os.ReadFile(filepath.Join(out, "demo", "n1", "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	// As written to disk: the kind word run.json carries is "watchdog".
	if !strings.Contains(string(raw), `"kind": "watchdog"`) {
		t.Errorf("run.json lacks a \"kind\": \"watchdog\" record:\n%s", raw)
	}
	if rc != 1 || !strings.Contains(so, "FAILED NIGHT") {
		t.Fatalf("all seeds quarantined must fail the night: rc=%d\n%s\n%s", rc, so, se)
	}

	// Night 2, the case cell: a control that spins under the watchdog gets
	// the watchdog detail and invalidates the night (it is not a freeze:
	// nothing was proved, so nothing carries over).
	p2 := writeCfg("n2.yaml", `"-faults", "0"`, `controls:
  - {name: busy-calibration, seed: 1, args: ["-faults", "0", "-bug", "nosync"], expect: violates}
  - {name: clean-control, seed: 1, args: ["-faults", "0"], expect: clean}
  - {name: spin-control, seed: 1, args: ["-faults", "0", "-args", "-spin"], expect: clean}
`)
	rc, so, se = runNightly(append(common, "-config", p2, "-run-id", "n2")...)
	r2 := loadRun(t, out, "n2")
	if len(r2.Controls) != 3 || r2.Controls[2].Name != "spin-control" {
		t.Fatalf("controls: %+v", r2.Controls)
	}
	spin := r2.Controls[2]
	if spin.Observed != nightly.ObsError || !strings.HasPrefix(spin.Detail, "watchdog:") {
		t.Fatalf("spinning control: observed %s detail %q, want error and a watchdog: detail", spin.Observed, spin.Detail)
	}
	if rc != 1 || !r2.Invalid || r2.Frozen || r2.Seeds.Run != 0 || len(r2.Hits) != 0 || !strings.Contains(so, "INVALID NIGHT") {
		t.Fatalf("a control stopped by the watchdog invalidates the night: rc=%d invalid=%v frozen=%v run=%d\n%s\n%s", rc, r2.Invalid, r2.Frozen, r2.Seeds.Run, so, se)
	}
	if st, _ := nightly.LoadState(filepath.Join(out, "demo")); st.Frozen {
		t.Fatalf("an invalid night must not freeze the target: %+v", st)
	}
}
