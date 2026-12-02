package sim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// withModel is a Tune that sets the run's disk model (host.Config.Disk's FS
// and FsyncErr).
func withModel(m disk.Model) func(*host.Config) {
	return func(c *host.Config) { c.Disk.FS, c.Disk.FsyncErr = m.FS, m.FsyncErr }
}

// A sim sweep records its scenario's disk model in each fail trace's header
// (target.Artifacts), the replay of that trace under the same scenario is
// identical (replayStatus derives the same model), and a replay whose
// scenario now runs another model, in either half, is refused (status 2)
// with the header's disk line.
func TestReplayRecordedDiskModel(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	out := env(t, "1:40")
	rec := disk.Model{FS: disk.FSExt4, FsyncErr: disk.FsyncErrLinux}
	s := kv(false)
	s.Name, s.Tune = "kv-model", withModel(rec)
	r := &recorder{name: "TestKV/model"}
	Run(r, s)
	if len(r.errs) != 1 {
		t.Fatalf("want one Errorf from the buggy sweep, got %d: %q", len(r.errs), r.errs)
	}
	ents, err := os.ReadDir(filepath.Join(out, "kv-model", "fail"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no fail/ dir: %v", err)
	}
	trace := filepath.Join(out, "kv-model", "fail", ents[0].Name(), "trace.txt")
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Disk != rec.String() {
		t.Fatalf("fail trace header disk %q, want the scenario's %s", h.Disk, rec)
	}
	status := filepath.Join(t.TempDir(), "status")
	t.Setenv("MANGOSIM_REPLAY_STATUS", status)
	t.Setenv("MANGOSIM_REPLAY", trace)
	replay := func(m disk.Model) (*recorder, string) {
		t.Helper()
		os.Remove(status)
		sc := s
		sc.Tune = withModel(m)
		rr := &recorder{name: "TestKV/model"}
		Run(rr, sc)
		b, _ := os.ReadFile(status)
		return rr, string(b)
	}
	if rr, st := replay(rec); st != "1 identical-violating\n" {
		t.Fatalf("replay under the recorded %s: status %q, want identical-violating\nerrs %q", rec, st, rr.errs)
	}
	for _, m := range []disk.Model{disk.Strict, {FS: disk.FSExt4}, {FsyncErr: disk.FsyncErrLinux}, {FS: disk.FSXFS, FsyncErr: disk.FsyncErrLinux}} {
		rr, st := replay(m)
		if st != "2 refused\n" || len(rr.errs) != 1 || !strings.Contains(rr.errs[0], "disk: trace has "+rec.String()+", this run has "+m.String()) {
			t.Fatalf("replay under %s of a %s trace: status %q, want refused with the disk line\nerrs %q", m, rec, st, rr.errs)
		}
	}
}
