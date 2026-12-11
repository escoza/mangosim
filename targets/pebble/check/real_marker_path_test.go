package check

import (
	"strings"
	"testing"
)

// Seed 1134's Marker.Move fail-stop (TestRealMarkerMovePanicIsFailStop) with
// its host fault line rewritten into the path= forms: an fsync EIO with a path
// still excuses the panic, whatever the path spells (ENOSPC, " fsync "); a
// lost fsync, a write EIO whose quoted path holds " fsync ", and an ENOSPC
// fsync whose path holds EIO excuse nothing. The pathless row is the control
// (the unedited fault).
func TestRealMarkerMovePathForms(t *testing.T) {
	base := load(t, "marker-move-eio-seed1134.txt.gz")
	const fault = "n0.1  disk: EIO fsync ino=2"
	if !strings.Contains(string(base), fault+"\n") {
		t.Fatalf("fixture lacks %q as a whole line", fault)
	}
	for _, c := range []struct {
		text    string // the host fault text that replaces the fixture's
		excused bool   // the Marker.Move panic is an excused fail-stop
	}{
		{"disk: EIO fsync ino=2", true},
		{"disk: EIO fsync ino=2 path=data", true},
		{"disk: EIO fsync ino=2 path=data/ENOSPC.log", true},
		{`disk: EIO fsync ino=2 path="tmp/a fsync b"`, true},
		{"disk: fsync ino=2 EIO (pending errseq) path=data/ENOSPC.log", true},
		{"disk: fsync ino=2 LOST path=data/EIO.sst", false},
		{`disk: EIO write ino=2 off=0 path="tmp/a fsync b"`, false},
		{"disk: ENOSPC fsync ino=2 path=data/EIO.sst", false},
		{"disk: EROFS fsync ino=2 path=data/EIO.sst", false},
	} {
		r := Check(mutate(base, func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{at(l) + " n0.1  " + c.text}
			}
			return []string{l}
		}), Config{Servers: 1})
		got := r.OK() && r.Stats.FailStops == 1
		if got != c.excused {
			t.Errorf("%q: excused %v, want %v: %s %v", c.text, got, c.excused, r.Summary(), r.Violations)
		}
	}
}
