package diskkeep

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// kernelLen is the length of the directory path as the kernel counts it
// against PATH_MAX: with every symbolic link resolved (macOS TMPDIR is under
// /var, a link to /private/var, 8 bytes longer). dir must exist. It sizes the
// tests' trees; the product does its own count.
func kernelLen(t *testing.T, dir string) int {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return max(len(dir), len(r))
}

// TestPathMaxThroughLink: the host path cap counts DIR symlink-resolved when
// that is longer than DIR as given, and as given when that is longer. keep is
// reached through a link; cap-1 and cap are written, cap+1 is refused with
// nothing of the entry made.
func TestPathMaxThroughLink(t *testing.T) {
	for _, shape := range []struct {
		name       string
		real, link string // the target directory's name, the link's name
		linkLonger bool
	}{
		{"target longer", "t" + strings.Repeat("r", 120), "l", false},
		{"link longer", "t", "l" + strings.Repeat("k", 120), true},
	} {
		for _, c := range []struct {
			name    string
			over    int
			refused bool
		}{{"cap-1", -1, false}, {"cap", 0, false}, {"cap+1", 1, true}} {
			t.Run(shape.name+" "+c.name, func(t *testing.T) {
				base, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(base, shape.real)
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(base, shape.link)
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				keep := filepath.Join(link, "keep")
				s := openSink(t, keep, "")
				long := len(filepath.Join(target, "keep"))
				if shape.linkLonger {
					long = len(keep)
				}
				if got := kernelLen(t, keep); got != long {
					t.Fatalf("setup: longest spelling is %d bytes, want %d", got, long)
				}
				tree := nested(maxPathLen-(long+1+len(capDir)+1)+c.over, true)
				s.PowerLoss(2, "n2", 1, tree)
				last := tree[len(tree)-1].path
				if !c.refused {
					if s.err != nil {
						t.Fatalf("a host path of %d bytes was refused: %v", maxPathLen+c.over, s.err)
					}
					if _, err := s.Close(traceSHA, true); err != nil {
						t.Fatal(err)
					}
					return
				}
				want := fmt.Sprintf("host path would be %d bytes, over %d", maxPathLen+1, maxPathLen)
				if s.err == nil || !strings.Contains(s.err.Error(), strconv.Quote(last)) || !strings.Contains(s.err.Error(), want) {
					t.Fatalf("err = %v; want %q and %q", s.err, last, want)
				}
				for _, p := range listDir(t, filepath.Join(target, "keep")) {
					if p == capDir+"/"+last {
						t.Errorf("the crossing entry, %d bytes long, exists", len(last))
					}
				}
			})
		}
	}
}

// TestOpenUnresolvable: a DIR the symlink resolution cannot follow is refused
// at Open (fail closed), and the request stays unused.
func TestOpenUnresolvable(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	req, err := Parse(keep, "", "-keep-disk")
	if err != nil {
		t.Fatal(err)
	}
	if err := req.Check(); err != nil {
		t.Fatal(err)
	}
	evalSymlinks = func(string) (string, error) { return "", errors.New("boom") }
	defer func() { evalSymlinks = filepath.EvalSymlinks }()
	if _, err := req.Open(RunInfo{Target: "raft", Seed: 7}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Open = %v; want the resolution error", err)
	}
	if req.Used() {
		t.Error("a refused Open marked the request used")
	}
}
