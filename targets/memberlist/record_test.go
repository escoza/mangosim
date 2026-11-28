package memberlist

// Recorder for the real traces under testdata/ that check/check_test.go
// uses for its both-side and mutation evidence. It does nothing unless
// MEMBERLIST_RECORD=1:
//
//	MEMBERLIST_RECORD=1 go test -run TestRecordTestdata .
//
// Each trace is filtered to the lines the checker reads (guest lines, the
// host's fault plan, spawn, KILL and exit lines; the kill spellings are
// matched through the trace package's kill helpers, so a kill that found
// the process in a disk wait keeps both its lines) and gzipped.

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/trace"
)

// keepLine reports whether the recorder keeps trace line l: guest lines,
// the host's fault plan, spawn, KILL and exit lines. The kill lines are
// matched through the trace package's kill helpers (trace.FmtKill,
// trace.KillDeferred, trace.KillAfter; host/plan.go FaultLines is the
// pattern for the split), so a new wait's spelling reaches this filter at
// once.
func keepLine(l []byte) bool {
	ln := trace.Parse(string(l))
	return bytes.Contains(l, []byte("  | ")) || bytes.Contains(l, []byte(" sim   ")) ||
		bytes.HasSuffix(l, []byte("  spawn")) || bytes.Contains(l, []byte("  exit ")) ||
		(ln.Kind == trace.Host && (ln.Msg == trace.FmtKill || trace.IsKillDeferred(ln.Msg) || trace.IsKillAfter(ln.Msg)))
}

func writeFiltered(t *testing.T, name string, trace []byte) {
	t.Helper()
	var keep bytes.Buffer
	for _, l := range bytes.Split(trace, []byte("\n")) {
		if keepLine(l) {
			keep.Write(l)
			keep.WriteByte('\n')
		}
	}
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	w.Write(keep.Bytes())
	w.Close()
	if err := os.WriteFile(filepath.Join("testdata", name), gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d bytes of trace, %d gzipped", name, keep.Len(), gz.Len())
}

func TestRecordTestdata(t *testing.T) {
	if os.Getenv("MEMBERLIST_RECORD") == "" {
		t.Skip("set MEMBERLIST_RECORD=1 to regenerate testdata/")
	}
	os.MkdirAll("testdata", 0o755)
	for _, c := range []struct {
		name   string
		seed   uint64
		faults int
		bug    string
	}{
		{"clean-seed1-faults0.txt.gz", 1, 0, ""},
		{"nosuspect-seed1-faults0.txt.gz", 1, 0, "nosuspect"},
		// a suspicion timer that fires on a node after its own leave and Shutdown
		{"afterleave-seed28-faults4.txt.gz", 28, 4, ""},
		// node3 is cut off while node4 leaves and learns it ~31 s after the heal
		{"missedleave-seed41-faults4.txt.gz", 41, 4, ""},
		// n3's failure declaration of node4 reaches n0 and n2 after node4's
		// LEAVE start, then node4's refutation and its leave (sweep-memberlist-1106)
		{"deadleave-seed2795-faults4.txt.gz", 2795, 4, ""},
		// n2 marks node3 failed with one confirmation that is n1's partition-caused
		// suspicion, relayed by push/pull (sweep 1119)
		{"confirmed-seed116354-faults4.txt.gz", 116354, 4, ""},
	} {
		out, r := run(t, c.seed, opts(t, c.faults, sweepMix, c.bug))
		t.Logf("%s: %s", c.name, r.Summary())
		writeFiltered(t, c.name, out.Result.Trace)
	}
}

// keepLine's rows: the host lines as the recorded traces print them (every
// kill spelling built from the trace package's constants, so this table
// follows a message drift with them; testdata/ holds the plain-KILL shape),
// and the malformed shapes a real trace never holds. A spelling that is not
// one of the lists' (a power loss, or a mangled word) is dropped.
func TestKeepLine(t *testing.T) {
	for _, c := range []struct {
		line string
		keep bool
	}{
		{"4.680008496 n0.0  " + trace.FmtKill, true},
		{"4.680008496 n0.0  " + trace.FmtKillDeferredFsync, true},
		{"4.780008496 n0.0  " + trace.FmtKillAfterFsync, true},
		{"4.680008496 n0.0  " + trace.FmtKillDeferredDiskOp, true}, // a later spelling reaches this filter at once
		{"4.780008496 n0.0  " + trace.FmtKillAfterDiskOp, true},
		{"4.680008496 n0.0  | memberlist node saying KILL", true}, // a guest line
		{"0.000000000 sim   plan kill n0 at 4.680008496s restart 5.817500402s", true},
		{"60.000000000 sim   stop", true},
		{"0.000000000 n0.0  spawn", true},
		{"60.000000000 n0.1  exit 137", true},
		{"4.680008496 n0.0  " + trace.FmtKillPowerLoss, false}, // not one of the filter's kill spellings
		{"4.680008496 n0.0  PAUSE until 5.000000000s", false},
		{"1.000000000 n0.0  xx | " + trace.FmtKillAfterFsync, false}, // a refused line whose text after " | " is a kill spelling: not a host line
		{"", false},                         // empty
		{"4.680008496 n0.0  KILL\r", false}, // CRLF
		{"4.680008496 n0.0  " + trace.FmtKill + " ", false},          // trailing space
		{"4.680008496 n0.0  " + trace.FmtKill + " # comment", false}, // trailing comment
		{"4.680008496 n0.0  KIL", false},                             // a prefix of the word
		{"4.680008496 n0.0  KILLS", false},                           // an extension of the word
		{"4.680008496 n0.0  KILL KILL", false},                       // two words
		{"4.680008496 n0.0 KILL", false},                             // a pad of the wrong width
	} {
		if got := keepLine([]byte(c.line)); got != c.keep {
			t.Errorf("%q: keep %v, want %v", c.line, got, c.keep)
		}
	}
	// The recorded corpus pins the filter's decisions: keepLine keeps and
	// drops exactly what the suffix-literal filter it replaced did, on
	// every line ever recorded under testdata/ — the lines it kept (guest,
	// sim, spawn, exit, plain KILL) and the host lines it dropped (udp
	// lines from an older filter shape among them) alike. The corpus holds
	// no deferred kill line (it was recorded with the latency knobs off),
	// so a later message drift cannot make the two disagree on it.
	oldKeepLine := func(l []byte) bool {
		return bytes.Contains(l, []byte("  | ")) || bytes.Contains(l, []byte(" sim   ")) ||
			bytes.HasSuffix(l, []byte("  spawn")) || bytes.Contains(l, []byte("  exit ")) ||
			bytes.HasSuffix(l, []byte("  KILL")) || bytes.HasSuffix(l, []byte("  KILL (deferred: fsync in progress)")) ||
			bytes.HasSuffix(l, []byte("  KILL (after fsync)"))
	}
	files, err := filepath.Glob("testdata/*.txt.gz")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no testdata traces")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(f, err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(f, err)
		}
		txt, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(f, err)
		}
		for i, l := range bytes.Split(txt, []byte("\n")) {
			if len(l) == 0 {
				continue
			}
			if keepLine(l) != oldKeepLine(l) {
				t.Errorf("%s line %d: the filter changed its mind on a recorded line: %q", f, i, l)
			}
		}
	}
}
