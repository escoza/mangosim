package pebble

// Recorder for the real traces under testdata/ that check/real_test.go reads.
// It does nothing unless PEBBLE_RECORD=1:
//
//	PEBBLE_RECORD=1 go test -run TestRecordTestdata .
//
// Each trace is filtered to the lines the checker reads (the guest's output,
// its events, the host's disk fault, kill, spawn and exit lines) and gzipped.

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func writeFiltered(t *testing.T, name string, trace []byte) {
	t.Helper()
	var keep bytes.Buffer
	for _, l := range bytes.Split(trace, []byte("\n")) {
		if bytes.Contains(l, []byte(" | ")) || bytes.Contains(l, []byte("  disk: ")) ||
			bytes.Contains(l, []byte("  exit ")) || bytes.Contains(l, []byte("  KILL")) ||
			bytes.Contains(l, []byte("  spawn")) || bytes.Contains(l, []byte(" sim   plan ")) {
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

// recordRow is one trace TestRecordTestdata regenerates: its file, arm and seed.
type recordRow struct {
	file, arm string
	seed      uint64
}

// heldRecords are rows a file the public export leaves out adds.
var heldRecords []recordRow

func TestRecordTestdata(t *testing.T) {
	if os.Getenv("PEBBLE_RECORD") == "" {
		t.Skip("set PEBBLE_RECORD=1 to regenerate testdata/")
	}
	os.MkdirAll("testdata", 0o755)
	for _, c := range append([]recordRow{
		{"clean-faults0-seed1.txt.gz", "faults0", 1},        // fault-free, all acked writes found
		{"canary-nosync-seed1.txt.gz", "canary", 1},         // -bug nosync: acked writes lost at a power loss
		{"rotatewal-panic-eio-seed15.txt.gz", "c5-eio", 15}, // EIO at a WAL rotation: pebble's panic, then unlock of unlocked mutex
		// The sweep arm's recorded seeds (job sweep-pebble-1111), recorded
		// before the guest stopped tagging the fatal path's fail-stop
		// restart-failed-eio (guest/main.go): regeneration post-fix gives the
		// same verdicts with that one ack line fewer.
		{"read-before-sync-seed173.txt.gz", "sweep", 173}, // a get read a pending Sync put a power loss dropped (pebble commit.go:174-178)
		{"read-before-sync-seed329.txt.gz", "sweep", 329}, // the same shape as 173
		{"late-wal-eio-seed2478.txt.gz", "sweep", 2478},   // the fatal commit error 68ms after the WAL write's EIO
	}, heldRecords...) {
		out, _ := run(t, c.seed, arm(t, c.arm))
		writeFiltered(t, c.file, out.Result.Trace)
	}
}
