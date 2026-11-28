package disk

import (
	"bytes"
	"slices"
	"testing"
)

// TestOneSectorWriteOutcomes pins what docs/grounding.md ("What a power loss
// does") and docs/concepts.md ("Torn crashes") say of a write that crosses
// the durable size inside one sector. Under posix and writeback the size and
// the sector draw separate coins, so the write comes back whole, not at all,
// with the new size over the old bytes, or cut at the old size (its first
// part new, the rest gone): a half-written record that needed no sector
// boundary. Each profile, 200 seeds; the draws are seeded, so the counts do
// not move.
func TestOneSectorWriteOutcomes(t *testing.T) {
	a, b := bytes.Repeat([]byte{'A'}, 10), bytes.Repeat([]byte{'B'}, 20)
	named := []string{"cut at the old size", "new", "old", "size new, sector old"}
	for _, prof := range []TornProfileMode{TornPosix, TornWriteback} {
		outcomes := map[string]int{}
		for seed := uint64(0); seed < 200; seed++ {
			fs := newFS(Mode{Torn: true, TornProfile: prof}, seed)
			in := mustOpen(t, fs, "a", create)
			fs.WriteAt(in, bytes.Repeat([]byte{'A'}, 100), 0)
			fs.Fsync(in)
			fs.Fsync(fs.Root())
			fs.WriteAt(in, b, 90) // [90, 110): all inside sector 0, past the durable size 100
			fs.Crash()
			outcomes[oneSectorOutcome([]byte(fs.Dump()["a"]), a, b, prof)]++
		}
		t.Logf("profile %v: %v", prof, outcomes)
		for _, k := range named {
			if outcomes[k] == 0 {
				t.Errorf("profile %v: %q never came up in 200 seeds (got %v)", prof, k, outcomes)
			}
		}
		for k, n := range outcomes {
			if n > 0 && !slices.Contains(named, k) {
				t.Errorf("profile %v: outcome %q (%d seeds) is one the docs do not name", prof, k, n)
			}
		}
	}
}

// oneSectorOutcome names the file's durable content after the crash, over all
// of its bytes: the 90 bytes before the write are the A's, the size is the old
// one (100 bytes) or the new one (110), and the 10 bytes the write overwrote
// below the old size are the old A's or the write's first 10 B's. With the new
// size, the 10 appended bytes are all the write's last B's (sector kept), or,
// when the sector was lost, all zeros under posix and all non-zero stale bytes
// under writeback. Anything else, a split inside the write included, is
// "other".
func oneSectorOutcome(got, a, b []byte, prof TornProfileMode) string {
	if len(got) < 100 || !bytes.Equal(got[:90], bytes.Repeat([]byte{'A'}, 90)) {
		return "other"
	}
	switch {
	case len(got) == 100 && bytes.Equal(got[90:], a):
		return "old"
	case len(got) == 100 && bytes.Equal(got[90:], b[:10]):
		return "cut at the old size" // the size coin lost, the sector's won
	case len(got) == 110 && bytes.Equal(got[90:], b):
		return "new"
	case len(got) == 110 && bytes.Equal(got[90:100], a) && lostTail(got[100:], prof):
		return "size new, sector old"
	}
	return "other"
}

// lostTail reports whether the appended bytes of a lost sector read as the
// profile says: zeros under posix, never-zero stale bytes under writeback.
func lostTail(tail []byte, prof TornProfileMode) bool {
	for _, c := range tail {
		if (c == 0) != (prof == TornPosix) {
			return false
		}
	}
	return true
}
