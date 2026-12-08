package diskkeep

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestDelegatedRequest: the half of a request whose replay runs in a child
// (a sim: trace's go test). Delegate marks it used without opening DIR;
// MaxMiB hands the bound on in whole MiB; ReadSummary of the tree the child
// wrote gives the counts Close gave the child (Charged aside), and refuses a
// tree of another run, of another trace, or none.
func TestDelegatedRequest(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	s := openSink(t, keep, "3")
	s.PowerLoss(1, "n1", 1000, fakeTree{eDir("data"), eFile("data/wal", []byte("12345"))})
	s.End([]string{"n0", "n1"}, 2000, []Tree{fakeTree{}, fakeTree{eFile("x", []byte("ab"))}})
	sum, err := s.Close(traceSHA, true)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := Parse(keep, "3", "-keep-disk")
	if err != nil {
		t.Fatal(err)
	}
	if parent.Used() || parent.MaxMiB() != 3 {
		t.Fatalf("before Delegate: used %v, MaxMiB %d; want false, 3", parent.Used(), parent.MaxMiB())
	}
	parent.Delegate()
	if !parent.Used() {
		t.Error("Delegate did not mark the request used")
	}
	got, err := parent.ReadSummary(RunInfo{Target: "raft", Seed: 7}, traceSHA)
	sum.Charged = 0
	if err != nil || got != sum || got.Captures != 3 || got.Files != 2 || got.Bytes != 7 {
		t.Errorf("ReadSummary = %+v, %v; want Close's %+v (3 captures, 2 files, 7 bytes)", got, err, sum)
	}
	for _, c := range []struct {
		run  RunInfo
		sha  string
		want string
	}{
		{RunInfo{Target: "raft", Seed: 8}, traceSHA, "is of raft seed 7, not raft seed 8"},
		{RunInfo{Target: "sim:x", Seed: 7}, traceSHA, "is of raft seed 7, not sim:x seed 7"},
		{RunInfo{Target: "raft", Seed: 7}, strings.Repeat("f", 64), "has trace sha256 " + traceSHA},
	} {
		if _, err := parent.ReadSummary(c.run, c.sha); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("ReadSummary(%+v, %.8s): %v, want %q", c.run, c.sha, err, c.want)
		}
	}
	none, _ := Parse(t.TempDir(), "", "-keep-disk")
	if _, err := none.ReadSummary(RunInfo{Target: "raft", Seed: 7}, traceSHA); err == nil || !strings.Contains(err.Error(), "MANIFEST.json") {
		t.Errorf("ReadSummary of a DIR with no manifest: %v", err)
	}
	var off *Request
	if off.MaxMiB() != 0 || !off.Used() {
		t.Error("a nil request: MaxMiB not 0 or not used")
	}
	off.Delegate()
	if _, err := off.ReadSummary(RunInfo{}, ""); err == nil {
		t.Error("ReadSummary on a nil request succeeded")
	}
}
