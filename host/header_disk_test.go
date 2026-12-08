package host

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// headerLine is a trace file whose header is the JSON object j, with the
// body's trace_sha256 added as the first key when j is an object (every
// writer records it; ReadTraceFile refuses a header without it).
func headerLine(j string) []byte {
	const body = "0.000000000 sim x\n"
	if strings.HasPrefix(j, "{") {
		sum := sha256.Sum256([]byte(body))
		j = `{"trace_sha256":"` + hex.EncodeToString(sum[:]) + `",` + j[1:]
	}
	return []byte(headerPrefix + j + "\n" + body)
}

// A trace with no "disk" field (written before WP4 PR2) reads as the strict
// model, never as disk.DefaultModel: the run started from the zero model.
// It is read for view: a rerun refuses a header without the streams key
// (layout 1, CheckStreams) before the disk model matters.
func TestHeaderAbsentModelIsStrict(t *testing.T) {
	if disk.DefaultModel() == disk.Strict {
		t.Fatal("DefaultModel is Strict: this test cannot tell absent=strict from absent=default")
	}
	h, _, err := ReadTraceFile(headerLine(`{"guest_sha256":"g","host":"h","go":"go1","seed":1,"args":["-seed","1"]}`), TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Disk != "" {
		t.Fatalf("absent disk field parsed as %q, want it left absent (only DiskModel reads it)", h.Disk)
	}
	m, err := h.DiskModel()
	if err != nil || m != disk.Strict {
		t.Fatalf("absent disk field: DiskModel = %v, %v; want %v (strict), not the default %v", m, err, disk.Strict, disk.DefaultModel())
	}
	if l := h.Marshal(nil); strings.Contains(string(l), `"disk"`) {
		t.Fatalf("re-marshalling an old header added a disk field: %s", l)
	}
}

// Every writer states its model, the strict one included, and it survives a
// trace file round trip.
func TestHeaderDiskRoundTrip(t *testing.T) {
	body := []byte("0.000000000 sim x\n")
	for _, m := range []disk.Model{disk.Strict, disk.Linux, {FS: disk.FSXFS, FsyncErr: disk.FsyncErrPosix}} {
		b := NewHeader([]byte("w"), 3, nil, m).Marshal(body)
		if want := `"disk":"` + m.String() + `"`; !strings.Contains(string(b), want) {
			t.Fatalf("%v: header lacks %s: %s", m, want, b)
		}
		h, _, err := ReadTraceFile(b, TraceForRerun)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := h.DiskModel(); err != nil || got != m {
			t.Fatalf("round trip of %v gave %v, %v", m, got, err)
		}
		f := NewForkHeader([]byte("w"), 1, 0, 0, 3, nil, m)
		if f.Disk != m.String() {
			t.Fatalf("fork header disk %q, want %q", f.Disk, m)
		}
	}
}

// A model name this mangosim does not know refuses the file (fail closed): the
// replay could not run the recorded model.
func TestHeaderBadDiskRefused(t *testing.T) {
	for _, d := range []string{"zfs+linux", "ext4", "ext4+", "+linux", "EXT4+LINUX", " ext4+linux", "ext4+linux+x"} {
		_, _, err := ReadTraceFile(headerLine(`{"guest_sha256":"g","host":"h","go":"go1","seed":1,"args":null,"disk":"`+d+`"}`), TraceForRerun)
		if err == nil {
			t.Errorf("disk %q: parsed, want an error", d)
		}
	}
}

// Diff and DiffSplit flag a recorded model that differs from the replay's as
// a hard difference; an absent one is not compared (an old trace's model is
// strict plus its Args, which the replay parses as the run did).
func TestHeaderDiffDisk(t *testing.T) {
	w := []byte("w")
	rec := NewHeader(w, 1, nil, disk.Linux)
	for _, got := range []disk.Model{disk.Strict, {FS: disk.FSExt4}, {FsyncErr: disk.FsyncErrLinux}} {
		g := NewHeader(w, 1, nil, got)
		want := "disk: trace has ext4+linux, this run has " + got.String()
		if d := rec.Diff(g); len(d) != 1 || d[0] != want {
			t.Errorf("Diff(%v) = %q, want [%q]", got, d, want)
		}
		if hard, soft := rec.DiffSplit(g); len(hard) != 1 || hard[0] != want || len(soft) != 0 {
			t.Errorf("DiffSplit(%v) = %q, %q; want hard [%q]", got, hard, soft, want)
		}
	}
	same := NewHeader(w, 1, nil, disk.Linux)
	if d := rec.Diff(same); len(d) != 0 {
		t.Errorf("same model: Diff = %q", d)
	}
	if hard, _ := rec.DiffSplit(same); len(hard) != 0 {
		t.Errorf("same model: DiffSplit hard = %q", hard)
	}
	old := rec
	old.Disk = ""
	for _, got := range []disk.Model{disk.Strict, disk.Linux, {FsyncErr: disk.FsyncErrLinux}} {
		if d := old.Diff(NewHeader(w, 1, nil, got)); len(d) != 0 {
			t.Errorf("absent model vs %v: Diff = %q, want none", got, d)
		}
		if hard, _ := old.DiffSplit(NewHeader(w, 1, nil, got)); len(hard) != 0 {
			t.Errorf("absent model vs %v: DiffSplit hard = %q, want none", got, hard)
		}
	}
}
