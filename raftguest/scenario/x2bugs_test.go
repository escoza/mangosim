package scenario

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/sim"
)

var (
	x2Once sync.Once
	x2Wasm []byte
	x2Err  error
)

// buildX2 builds the mangosim_x2 raft guest (the build.sh recipe: the compat
// overlay of targets/raft/modfiles/raft-x2.mod plus -tags mangosim_x2) once per test binary.
func buildX2(t *testing.T) []byte {
	t.Helper()
	x2Once.Do(func() {
		dir, err := os.MkdirTemp("", "raftguestx2")
		if err != nil {
			x2Err = err
			return
		}
		defer os.RemoveAll(dir)
		gocmd, err := goenv.Tool()
		if err != nil {
			x2Err = err
			return
		}
		// WriteGuest and trimArgs, as the sweep's build: the guest's bytes,
		// and so the seeds TestCalibrationNoSyncX2Stores relies on, do not
		// depend on the checkout path or on dir.
		bd, err := compat.WriteGuest(gocmd, "../..", "targets/raft/modfiles/raft-x2.mod", filepath.Join(dir, "ov"), false)
		if err != nil {
			x2Err = err
			return
		}
		out := filepath.Join(dir, "x2.wasm")
		args := append([]string{"build", "-modfile=" + bd.Modfile, "-overlay=" + bd.Overlay, "-tags", "mangosim_x2", "-o", out}, trimArgs...)
		cmd := exec.Command(gocmd, append(args, "./raftguest")...)
		cmd.Dir = "../.."
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			x2Err = &buildError{err, string(b)}
			return
		}
		x2Wasm, x2Err = os.ReadFile(out)
	})
	if x2Err != nil {
		t.Fatalf("building the mangosim_x2 guest: %v", x2Err)
	}
	return x2Wasm
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + "\n" + e.out }

// Every store of the mangosim_x2 build prints an APPEND line per stored entry,
// the lines the checker's log-matching and amnesia rules read: a store that
// stored entries silently would leave those rules nothing to check. One clean
// run per store: every node prints well-formed APPEND lines, and the stored
// set reaches past the first configuration entry.
func TestX2StoresPrintAppend(t *testing.T) {
	w := buildX2(t)
	line := regexp.MustCompile(`^\S+ (n\d+)\.\d+ +\| APPEND (\d+) \d+ \d+ [0-9a-f]{8}$`)
	for _, store := range []string{"file", "bolt", "wal"} {
		o := sim.Defaults()
		o.Faults = 0
		o.StopAt = 6 * time.Second
		o.ExtraArgs = []string{"-store", store}
		out, err := Run(w, 1, o)
		if err != nil {
			t.Fatal(err)
		}
		if out.Bad() {
			t.Errorf("-store %s: clean run flagged: %v", store, checker.Texts(out.Report.Violations))
		}
		perNode := map[string]int{}
		var maxIdx uint64
		for _, l := range strings.Split(string(out.Result.Trace), "\n") {
			if !strings.Contains(l, "| APPEND") {
				continue
			}
			m := line.FindStringSubmatch(l)
			if m == nil {
				t.Errorf("-store %s: malformed APPEND line %q", store, l)
				continue
			}
			perNode[m[1]]++
			if i, _ := strconv.ParseUint(m[2], 10, 64); i > maxIdx {
				maxIdx = i
			}
		}
		for n := 0; n < o.Servers; n++ {
			if perNode[fmt.Sprintf("n%d", n)] == 0 {
				t.Errorf("-store %s: node n%d printed no APPEND line (per node: %v)", store, n, perNode)
			}
		}
		if maxIdx < 2 {
			t.Errorf("-store %s: highest APPEND index %d, want entries past the first", store, maxIdx)
		}
		t.Logf("-store %s: APPEND lines per node %v, highest index %d", store, perNode, maxIdx)
	}
}

// A planted bug the store cannot plant must make the run bad, not a clean run
// with no history (the checker's "guest fatal" rule), whichever way it is run:
// the guest refuses it at first boot (raftguest.checkStoreBugs). Controls: the
// file store plants both, and bolt and wal plant nosync, and those runs are
// clean.
func TestX2StoreBugRefusalIsBad(t *testing.T) {
	w := buildX2(t)
	run := func(bug, store string) *Outcome {
		o := sim.Defaults()
		o.Faults = 0
		o.StopAt = 6 * time.Second
		o.Bugs = bug
		o.ExtraArgs = []string{"-store", store}
		out, err := Run(w, 1, o)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, bug := range []string{"nostablesync", "nodirsync"} {
		for _, store := range []string{"bolt", "wal"} {
			out := run(bug, store)
			if !out.Bad() {
				t.Errorf("-bug %s -store %s was not flagged: %s", bug, store, out.Report.Summary())
				continue
			}
			if v := strings.Join(checker.Texts(out.Report.Violations), "\n"); !strings.Contains(v, "guest fatal: n") || !strings.Contains(v, "needs -store file") {
				t.Errorf("-bug %s -store %s: violations lack the refusal: %q", bug, store, checker.Texts(out.Report.Violations))
			}
		}
	}
	// An unknown store fails at first boot the same way.
	if out := run("", "nosuchstore"); !out.Bad() || !strings.Contains(strings.Join(checker.Texts(out.Report.Violations), "\n"), "guest fatal") {
		t.Errorf("-store nosuchstore was not flagged: %s", out.Report.Summary())
	}
	for _, c := range [][2]string{{"nostablesync", "file"}, {"nodirsync", "file"}, {"nosync", "bolt"}, {"nosync", "wal"}, {"", "bolt"}, {"", "wal"}} {
		if out := run(c[0], c[1]); out.Bad() {
			t.Errorf("control -bug %q -store %s flagged: %v", c[0], c[1], checker.Texts(out.Report.Violations))
		}
	}
}

// x2NoSyncSeeds are the seeds TestCalibrationNoSyncX2Stores sweeps per store,
// as TestCalibrationNoSync's. A scan of seeds 1-8 at the trimmed build (step
// 18 P1, review 3125) found nosync on all 8 for file and bolt and on 1, 2, 3,
// 6 and 8 for wal, every control clean, with the same hashes at checkout
// path lengths about 60 and 190.
var x2NoSyncSeeds = []uint64{1, 2, 3, 4}

// Calibration per store of the mangosim_x2 build, like TestCalibrationNoSync:
// for each of -store file, bolt and wal, the planted nosync bug (the store
// acks before fsync) is found by a short sweep with whole-cluster power
// losses, and the same sweep without it reports no violation. A store whose
// option wiring drops -bug nosync (raftguest.openStore) runs clean on every
// seed and fails here, one row per store kind. The scenario package runs in
// CI's full suite, and buildX2 builds the mangosim_x2 guest inside it, so this
// test needs no build tag.
func TestCalibrationNoSyncX2Stores(t *testing.T) {
	w := buildX2(t)
	for _, store := range []string{"file", "bolt", "wal"} {
		o := sim.Defaults()
		o.Faults = 3
		o.Mix = host.FaultMix{PowerLossAll: 1}
		o.MixSpec = "powerall=1"
		o.ExtraArgs = []string{"-precheck", "-store", store}
		bug := o
		bug.Bugs = "nosync"
		found := sweepWasm(t, w, x2NoSyncSeeds, bug)
		ctl := sweepWasm(t, w, x2NoSyncSeeds, o)
		// Each run opened the store it asked for: the STORE line names the
		// kind (x2store.Open), and the file store's has no kind.
		want := "| STORE kind=" + store + " "
		if store == "file" {
			want = "| STORE records="
		}
		var bad []uint64
		for _, s := range x2NoSyncSeeds {
			for _, r := range []*Outcome{found[s], ctl[s]} {
				if !strings.Contains(string(r.Result.Trace), want) {
					t.Errorf("-store %s seed %d: trace lacks %q", store, s, want)
				}
			}
			t.Logf("-store %s seed %d: nosync bad=%v %s; control bad=%v %s", store, s, found[s].Bad(), found[s].Result.TraceHash[:12], ctl[s].Bad(), ctl[s].Result.TraceHash[:12])
			if found[s].Bad() {
				bad = append(bad, s)
			}
			if ctl[s].Bad() {
				t.Errorf("-store %s: control seed %d (no planted bug) flagged: %v", store, s, checker.Texts(ctl[s].Report.Violations))
			}
		}
		if len(bad) == 0 {
			t.Errorf("-store %s: planted nosync bug not found on seeds %v", store, x2NoSyncSeeds)
			continue
		}
		t.Logf("-store %s nosync: %d/%d seeds bad %v; seed %d: %s", store, len(bad), len(x2NoSyncSeeds), bad, bad[0], found[bad[0]].Report.Summary())
	}
}
