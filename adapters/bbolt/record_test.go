package bboltadapter

// Recorder for the real traces under testdata/ that check/real_test.go uses
// for its mutation evidence. It does nothing unless BBOLT_RECORD=1:
//
//	BBOLT_RECORD=1 go test -run TestRecordTestdata .
//
// Each trace is filtered to the lines the checker reads (events, client and
// server lines, exits, the fault plan) and gzipped. TestRecordStartupEIO
// writes one whole trace into the shared corpus (testdata/corpus/traces):
//
//	BBOLT_RECORD=1 go test -run TestRecordStartupEIO .

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func writeFiltered(t *testing.T, name string, trace []byte) {
	t.Helper()
	var keep bytes.Buffer
	for _, l := range bytes.Split(trace, []byte("\n")) {
		if bytes.Contains(l, []byte(" | EV ")) || bytes.Contains(l, []byte(" | CLIENT")) ||
			bytes.Contains(l, []byte(" | SERVER")) || bytes.Contains(l, []byte(" | CHECK")) ||
			bytes.Contains(l, []byte(" sim   plan ")) || bytes.Contains(l, []byte("  exit ")) ||
			bytes.Contains(l, []byte("  KILL")) {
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
	if os.Getenv("BBOLT_RECORD") == "" {
		t.Skip("set BBOLT_RECORD=1 to regenerate testdata/")
	}
	os.MkdirAll("testdata", 0o755)
	out, _ := run(t, 1, opts(t, 0, ""))
	writeFiltered(t, "clean-seed1-faults0.txt.gz", out.Result.Trace)
	o := opts(t, 4, fullMix)
	o.EIO = 0.0002
	out, _ = run(t, 6, o)
	writeFiltered(t, "posix-lost-seed6.txt.gz", out.Result.Trace)
}

// TestRecordStartupEIO records the whole trace of TestStartupEIOIsRestartFailedNotDataLoss's
// seed288-sync case (every restart from that case's op of node 0 fails with an
// EIO) as testdata/corpus/traces/bbolt-startupeio-s288.trace.gz: the real input
// of the checker's restart-failed backing tests (checker/restart_backing_test.go).
// The committed trace predates the 4096-byte DB pages (op 894, 64 KiB pages;
// testdata/corpus/README.md); a re-record now picks op 1081.
func TestRecordStartupEIO(t *testing.T) {
	if os.Getenv("BBOLT_RECORD") == "" {
		t.Skip("set BBOLT_RECORD=1 to regenerate the corpus trace")
	}
	tc := startupEIOCases[1]
	o := sweepOpts(t)
	o.Picks = tc.picks(t, failSpan, "eio")
	out, _ := run(t, tc.seed, o)
	tc.firedEIO(t, out)
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	w.Write(out.Result.Trace)
	w.Close()
	name := filepath.Join("..", "..", "testdata", "corpus", "traces", "bbolt-startupeio-s288.trace.gz")
	if err := os.WriteFile(name, gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d bytes of trace, %d gzipped, trace_sha256 %x, summary %s", name, len(out.Result.Trace), gz.Len(),
		sha256.Sum256(out.Result.Trace), out.Report.Summary())
}
