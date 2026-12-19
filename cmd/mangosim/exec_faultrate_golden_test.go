package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// goldenFile pins the fault fixtures' records (class, faults, trace sha256)
// for every MANGOSIM_FAULTS profile at seeds 1:6, captured on origin/main
// before MANGOSIM_FAULT_RATE and MANGOSIM_FAULTS_MIN existed. At
// MANGOSIM_FAULT_RATE=1 (which the collection pins; unset now draws a rate
// per seed) the records must be unchanged, except all|disk/TestIgnoresWriteErrors/5,
// re-recorded for the ENOSPC block rule: seed 5's drawn ENOSPC lands on
// round 0's last write (off=9000 of a 10000-byte file written in 1000-byte
// chunks), which stays inside the file's last partly-filled block and so no
// longer takes ENOSPC; the run passes with the clean trace. Every pass
// hash was re-recorded once more when the runner switched the guest to
// -test.v=test2json (test-json PR C): the trace body holds the guest's
// stdout, which now carries test2json's framing bytes (^V before each
// === RUN and --- FAIL line, ^O/^N around a t.Error line) and one more
// "=== NAME" line, so every hash moved while each record's class, fault
// count, fault kinds and every event that is not guest output stayed the
// same. The hashes depend on the Go toolchain that builds the guest, so the file records it
// and a different toolchain skips the comparison (MANGOSIM_UPDATE_GOLDEN=1
// rewrites the file).
const goldenFile = "testdata/exec/faults-profiles.golden.json"

type goldenRecs struct {
	Go   string            `json:"go"`
	Recs map[string]string `json:"recs"`
}

func collectProfileRecs(t *testing.T, wasm string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, profile := range []string{"none", "disk", "net", "all"} {
		// Rate 1 pins the pre-draw run for the profiles that arm; a rate is
		// refused with none, which armed nothing anyway. The disk-call
		// latencies are off (MANGOSIM_WRITE_LAT, MANGOSIM_OP_LAT): the pin is
		// the fault-rate hashes, origin/main's, where the latencies did not
		// exist (TestNoIO's frozen-disk run).
		env := map[string]string{"MANGOSIM_FAULTS": profile, "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "4", "MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}
		if profile != "none" {
			env["MANGOSIM_FAULT_RATE"] = "1"
		}
		_, _, rep := runExec(t, faultsDir, wasm, env,
			"-test.run=^Test(WriteFsyncRead|IgnoresWriteErrors|NoIO|TCPEcho)$")
		for _, tt := range rep.Tests {
			for _, s := range tt.Seeds {
				// A failing run's trace holds the package directory's absolute
				// path (the failure output), so its hash moves with the
				// checkout; pass hashes do not.
				h := s.TraceSHA256
				if s.Class != clsPass {
					h = "(path-dependent)"
				}
				m[fmt.Sprintf("%s/%s/%d", profile, tt.Name, s.Seed)] = fmt.Sprintf("%s %d %s %s", s.Class, s.FaultsInjected, s.FaultKinds, h)
			}
		}
	}
	return m
}

// TestExecFaultsRate1Unchanged: at MANGOSIM_FAULT_RATE=1 (and
// MANGOSIM_FAULTS_MIN unset) the exec fixtures' trace hashes equal
// origin/main's, where the rate did not exist and the same runs left
// MANGOSIM_FAULT_RATE unset. A seed that draws 1 under the unset default
// therefore has the hash origin/main gave it (TestExecFaultRateDrawMatchesExplicit
// equates the two), and an old trace replays as it was recorded.
func TestExecFaultsRate1Unchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the fixtures under four profiles")
	}
	wasm := faultsFixture(t)
	got := goldenRecs{Go: goVersion(), Recs: collectProfileRecs(t, wasm)}
	path := filepath.Join(testWd, goldenFile)
	if os.Getenv("MANGOSIM_UPDATE_GOLDEN") == "1" {
		b, _ := json.MarshalIndent(got, "", " ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want goldenRecs
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if want.Go != got.Go {
		t.Skipf("golden recorded with %s, this toolchain is %s: guest hashes differ", want.Go, got.Go)
	}
	if len(got.Recs) != len(want.Recs) || len(got.Recs) < 4*4*5 {
		t.Errorf("%d records, golden has %d", len(got.Recs), len(want.Recs))
	}
	var keys []string
	for k := range want.Recs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if got.Recs[k] != want.Recs[k] {
			t.Errorf("%s: got %q, origin/main had %q", k, got.Recs[k], want.Recs[k])
		}
	}
}
