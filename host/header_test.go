package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// D1: the header is outside the hashed body; a trace replays only against the
// build that wrote it, and a mismatch names the differing field.
func TestHeaderMismatch(t *testing.T) {
	r := run(t, cfg(5, false, false))
	args := []string{"-seed", "5"}
	file := NewHeader(guestWasm, 5, args, disk.Strict).Marshal(r.Trace)

	got, body, err := ReadTraceFile(file, TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, r.Trace) {
		t.Fatal("body changed by the header round trip")
	}
	s := sha256.Sum256(body)
	if hex.EncodeToString(s[:]) != r.TraceHash || got.TraceSHA256 != r.TraceHash {
		t.Fatalf("body-only hash differs: %x vs %s (header says %s)", s, r.TraceHash, got.TraceSHA256)
	}
	if got.Seed != 5 || strings.Join(got.Args, " ") != "-seed 5" || got.Go == "" || got.Host == "" {
		t.Fatalf("header fields missing: %+v", got)
	}
	if d := got.Diff(NewHeader(guestWasm, 5, args, disk.Strict)); len(d) != 0 {
		t.Fatalf("same build reported as different: %v", d)
	}

	// A different guest build is refused, and only the guest field differs.
	other := NewHeader(append(append([]byte{}, guestWasm...), 0), 5, args, disk.Strict)
	d := got.Diff(other)
	if len(d) != 1 || !strings.HasPrefix(d[0], "guest_sha256: trace has "+got.GuestSHA256) {
		t.Fatalf("guest mismatch diff = %q", d)
	}
	// Host and Go toolchain mismatches are reported too.
	other = got
	other.Host, other.Go = "deadbeef", "go0.0"
	if d := got.Diff(other); len(d) != 2 {
		t.Fatalf("host/go mismatch diff = %q", d)
	}
	// DiffSplit: the guest and the fork are hard, the host and Go soft.
	hard, soft := got.DiffSplit(other)
	if len(hard) != 0 || len(soft) != 2 {
		t.Fatalf("DiffSplit host/go = %q %q", hard, soft)
	}
	if c := got.HostChange(other); !strings.Contains(c, "host changed from "+got.Host+" to deadbeef") || !strings.Contains(c, "Go toolchain changed from "+got.Go+" to go0.0") {
		t.Fatalf("HostChange = %q", c)
	}
	if c := got.HostChange(got); c != "" {
		t.Fatalf("HostChange of the same build = %q", c)
	}
	g2 := NewHeader(append(append([]byte{}, guestWasm...), 0), 5, args, disk.Strict)
	if hard, soft := got.DiffSplit(g2); len(hard) != 1 || len(soft) != 0 {
		t.Fatalf("DiffSplit guest = %q %q", hard, soft)
	}
	// A pre-D1 trace with no header cannot be checked.
	if _, _, err := ReadTraceFile(r.Trace, TraceForRerun); err == nil {
		t.Fatal("headerless trace accepted")
	}
}
