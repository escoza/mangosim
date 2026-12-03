package diskkeep

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/manifest.golden.json")

const capDir = "crash-0001-n2"

func sha256Of(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// readManifest decodes DIR's manifest.
func readManifest(t *testing.T, dir string) manifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("manifest does not decode: %v", err)
	}
	return m
}

// wantTree lists what a written capture holds: the capture directory, every
// entry at its path, and the manifest.
func wantTree(cap string, tree fakeTree) []string {
	out := []string{manifestName, cap}
	for _, e := range tree {
		out = append(out, cap+"/"+e.path)
	}
	return sortStrings(out)
}

// first returns the first path of a list, or "".
func first(ps []string) string {
	if len(ps) == 0 {
		return ""
	}
	return ps[0]
}

func sortStrings(s []string) []string {
	sort.Strings(s)
	return s
}

// nested returns a chain under which the last entry's slash-joined path is
// exactly n bytes long: directories of 200 bytes, then one of whatever is
// left, a directory (or, when file is set, a one-byte file of the same name).
func nested(n int, file bool) fakeTree {
	var ents []entry
	prefix, rem := "", n
	for rem >= 200+1+4 {
		prefix = prefix + "d" + strings.Repeat("x", 199) + "/"
		ents = append(ents, eDir(strings.TrimSuffix(prefix, "/")))
		rem -= 200 + 1
	}
	last := prefix + "last" + strings.Repeat("z", rem-4)
	if file {
		return fakeTree(append(ents, eFile(last, []byte("x"))))
	}
	return fakeTree(append(ents, eDir(last)))
}

func TestHostileNames(t *testing.T) {
	tree := func(es ...entry) fakeTree { return fakeTree(es) }
	refused := []struct {
		name string
		tree Tree
		want []string // each appears in the error; the os.Root errors read "openat <path>: <reason>"
	}{
		{"dotdot", tree(eFile("..", []byte("x"))), []string{`is ".."`}},
		{"dotdot-dir", tree(eDir("..")), []string{`is ".."`}},
		{"dotdot-deep", tree(eDir("a"), eFile("a/../../x", []byte("x"))), []string{`"a/../../x"`, `is ".."`}},
		{"dot", tree(eFile(".", []byte("x"))), []string{`is "."`}},
		{"dot-deep", tree(eDir("a"), eFile("a/.", nil)), []string{`"a/."`, `is "."`}},
		{"empty", tree(eComps("")), []string{"name is empty"}},
		{"empty-deep", tree(eDir("a"), eComps("a", "")), []string{`"a/"`, "name is empty"}},
		{"slash", tree(eComps("a/b")), []string{`"a/b"`, `name holds "/"`}},
		{"slash-deep", tree(eDir("a"), eComps("a", "b/c")), []string{`"a/b/c"`, `name holds "/"`}},
		{"absolute", tree(eComps("", "etc")), []string{"name is empty"}},
		{"nul", tree(eFile("a\x00b", nil)), []string{`"a\x00b"`, "NUL"}},
		{"long-256", tree(eFile(strings.Repeat("n", 256), nil)), []string{"name is 256 bytes, over 255"}},
		{"long-256-multibyte", tree(eFile(strings.Repeat("é", 128), nil)), []string{"name is 256 bytes, over 255"}},
		{"non-utf8", tree(eFile("\xff\xfe", nil)), []string{"not valid UTF-8"}},
		{"non-utf8-deep", tree(eDir("ok"), eFile("ok/\xff", nil)), []string{`"ok/\xff"`, "not valid UTF-8"}},
		{"dup", tree(eFile("a", []byte("1")), eFile("a", []byte("2"))), []string{`crash-0001-n2 "a": `, "file exists"}},
		{"file-then-child", tree(eFile("a", []byte("1")), eFile("a/b", nil)), []string{`crash-0001-n2 "a/b": `, "not a directory"}},
		// A directory whose parent the tree never visited: Mkdir refuses it, MkdirAll would make the parent.
		{"orphan", tree(eDir("x/y")), []string{`crash-0001-n2 "x/y": `, "no such file or directory"}},
		{"walk-error", brokenTree{errors.New("boom")}, []string{"crash-0001-n2: walk: boom"}},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) { checkRefused(t, c.tree, c.want) })
	}
	written := []struct {
		name string
		tree fakeTree
	}{
		{"long-255", tree(eFile(strings.Repeat("n", 255), []byte("x")))},
		{"long-254", tree(eFile(strings.Repeat("n", 254), []byte("x")))},
		{"long-254-multibyte", tree(eFile(strings.Repeat("é", 127), []byte("x")))},
		{"control", tree(eFile("a\nb", []byte("1")), eFile("\x1b[2J", []byte("2")))},
		{"dash-tilde", tree(eFile("-rf", nil), eFile("~", nil))},
		{"linux-bytes", tree(eFile("a\\b", []byte("1")), eFile("a:b", []byte("2")), eFile("a*b", []byte("3")), eFile("trailing ", []byte("4")), eFile("trailing.", []byte("5")), eFile(" lead", []byte("6")))},
		{"nested-and-empty", tree(eDir("z"), eDir("z/a"), eFile("z/a/f", []byte("f")), eFile("empty", nil), eDir("emptydir"))},
	}
	for _, c := range written {
		t.Run(c.name, func(t *testing.T) { checkWritten(t, c.tree) })
	}
	// Names that differ only in case: legal on Linux, a collision on a
	// case-folding volume (APFS, the default macOS one), where SPEC.md's
	// non-goal has the sink refuse the second name. Which of the two a
	// host does is probed, not assumed from GOOS.
	t.Run("case-fold", func(t *testing.T) {
		tr := tree(eFile("A", []byte("upper")), eFile("a", []byte("lower")))
		if foldsCase(t, t.TempDir()) {
			checkRefused(t, tr, []string{`crash-0001-n2 "a": `, "file exists"})
			return
		}
		checkWritten(t, tr)
	})
	t.Run("planted file is not overwritten", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		planted := filepath.Join(keep, capDir, "a")
		s := openSink(t, keep, "")
		s.PowerLoss(2, "n2", 1, fakeTree{
			eFile("A", []byte("upper")),
			entry{path: "a", data: []byte("lower"), hook: func() {
				if err := os.WriteFile(planted, []byte("planted"), 0o644); err != nil {
					t.Fatal(err)
				}
			}},
		})
		if s.err == nil || !strings.Contains(s.err.Error(), `crash-0001-n2 "a": `) || !strings.Contains(s.err.Error(), "file exists") {
			t.Fatalf("err = %v; want the dup refusal at \"a\"", s.err)
		}
		if b, err := os.ReadFile(planted); err != nil || string(b) != "planted" {
			t.Errorf("planted file = %q, %v; want it untouched", b, err)
		}
	})
	t.Run("planted symlink as the capture directory", func(t *testing.T) {
		base := t.TempDir()
		keep, other := filepath.Join(base, "keep"), filepath.Join(base, "other")
		s := openSink(t, keep, "")
		if err := os.Mkdir(other, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(keep, capDir)); err != nil {
			t.Fatal(err)
		}
		s.PowerLoss(2, "n2", 1, fakeTree{eFile("a", []byte("1"))})
		if s.err == nil || !strings.Contains(s.err.Error(), capDir+": ") || !strings.Contains(s.err.Error(), "file exists") {
			t.Fatalf("err = %v; want the capture directory refused", s.err)
		}
		if got := listDir(t, other); len(got) != 0 {
			t.Errorf("the symlink's target = %v; want it empty", got)
		}
		if _, err := s.Close(traceSHA, true); err == nil || manifestExists(keep) {
			t.Error("Close after a planted capture directory wrote a manifest")
		}
	})
	t.Run("planted symlink inside a capture", func(t *testing.T) {
		base := t.TempDir()
		keep, other := filepath.Join(base, "keep"), filepath.Join(base, "other")
		s := openSink(t, keep, "")
		if err := os.Mkdir(other, 0o755); err != nil {
			t.Fatal(err)
		}
		s.PowerLoss(2, "n2", 1, fakeTree{
			eDir("a"),
			entry{path: "b/c", data: []byte("1"), hook: func() {
				if err := os.Symlink(other, filepath.Join(keep, capDir, "b")); err != nil {
					t.Fatal(err)
				}
			}},
		})
		if s.err == nil || !strings.Contains(s.err.Error(), `crash-0001-n2 "b/c": `) {
			t.Fatalf("err = %v; want the entry through the symlink refused", s.err)
		}
		if got := listDir(t, other); len(got) != 0 {
			t.Errorf("the symlink's target = %v; want it empty", got)
		}
		if got := listDir(t, keep); !reflect.DeepEqual(got, []string{capDir, capDir + "/a", capDir + "/b"}) {
			t.Errorf("tree = %v", got)
		}
	})
	t.Run("planted symlink mid-run", func(t *testing.T) {
		base := t.TempDir()
		keep, other := filepath.Join(base, "keep"), filepath.Join(base, "other")
		s := openSink(t, keep, "")
		s.PowerLoss(2, "n2", 1, fakeTree{eFile("a", []byte("1"))})
		if s.err != nil {
			t.Fatal(s.err)
		}
		if err := os.Mkdir(other, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(keep, "end-n0")); err != nil {
			t.Fatal(err)
		}
		s.End([]string{"test"}, 2, []Tree{fakeTree{eFile("db", []byte("1"))}})
		if s.err == nil || !strings.Contains(s.err.Error(), "end-n0: ") || !strings.Contains(s.err.Error(), "file exists") {
			t.Fatalf("err = %v; want end-n0 refused", s.err)
		}
		if got := listDir(t, other); len(got) != 0 {
			t.Errorf("the symlink's target = %v; want it empty", got)
		}
		if _, err := s.Close(traceSHA, true); err == nil || manifestExists(keep) {
			t.Error("Close after a planted end-n0 wrote a manifest")
		}
	})
	// The host path check is per entry, a file's as much as a directory's:
	// cap-1, cap and cap+1 for each kind of last entry. At the cap the file
	// is read back by its path; at cap+1 nothing of the entry is made.
	t.Run("path-max", func(t *testing.T) {
		for _, kind := range []struct {
			name string
			file bool
		}{{"directory", false}, {"file", true}} {
			for _, c := range []struct {
				name    string
				over    int // bytes over an exact fit
				refused bool
			}{{"cap-1", -1, false}, {"cap", 0, false}, {"cap+1", 1, true}} {
				t.Run(kind.name+" "+c.name, func(t *testing.T) {
					keep := filepath.Join(t.TempDir(), "keep")
					s := openSink(t, keep, "")
					kl := kernelLen(t, keep)
					tree := nested(maxPathLen-(kl+1+len(capDir)+1)+c.over, kind.file)
					s.PowerLoss(2, "n2", 1, tree)
					last := tree[len(tree)-1].path
					if !c.refused {
						if s.err != nil {
							t.Fatalf("a host path of %d bytes was refused: %v", maxPathLen+c.over, s.err)
						}
						if _, err := s.Close(traceSHA, true); err != nil {
							t.Fatal(err)
						}
						if got := listDir(t, keep); len(got) != len(tree)+2 {
							t.Errorf("%d entries, want %d", len(got), len(tree)+2)
						}
						if kind.file {
							if b, err := os.ReadFile(filepath.Join(keep, capDir, filepath.FromSlash(last))); err != nil || string(b) != "x" {
								t.Errorf("the file at a host path of %d bytes: %q, %v; want it readable by path", kl+1+len(capDir)+1+len(last)+1, b, err)
							}
						}
						return
					}
					want := fmt.Sprintf("host path would be %d bytes, over %d", maxPathLen+1, maxPathLen)
					if s.err == nil || !strings.Contains(s.err.Error(), strconv.Quote(last)) || !strings.Contains(s.err.Error(), want) {
						t.Fatalf("err = %v; want %q and %q", s.err, last, want)
					}
					for _, p := range listDir(t, keep) {
						if p == capDir+"/"+last {
							t.Errorf("the crossing entry, %d bytes long, exists", len(last))
						}
					}
					if _, err := os.Lstat(filepath.Join(keep, capDir, filepath.FromSlash(tree[len(tree)-2].path))); err != nil {
						t.Errorf("the entry before the crossing one is missing: %v", err)
					}
					if got := listDir(t, keep); len(got) != len(tree) {
						t.Errorf("%d entries, want %d (the capture directory and the chain before the last)", len(got), len(tree))
					}
				})
			}
		}
	})
}

// checkRefused writes tree through a fresh sink and checks that the sink
// refused it with an error holding every string of want, left nothing outside
// the capture directory, wrote no manifest and keeps the error sticky.
func checkRefused(t *testing.T, tree Tree, want []string) {
	t.Helper()
	base := t.TempDir()
	keep := filepath.Join(base, "keep")
	s := openSink(t, keep, "")
	s.PowerLoss(2, "n2", 1, tree)
	if s.err == nil {
		t.Fatalf("want an error; the tree under DIR is %d entries", len(listDir(t, keep)))
	}
	for _, w := range append([]string{capDir}, want...) {
		if !strings.Contains(s.err.Error(), w) {
			t.Errorf("err = %v; want it to contain %q", s.err, w)
		}
	}
	if ok, outside := inside(t, keep, capDir); !ok {
		t.Errorf("%d entries outside the capture, first %q", len(outside), first(outside))
	}
	if manifestExists(keep) {
		t.Error("a manifest was written for a refused tree")
	}
	if ents, err := os.ReadDir(base); err != nil || len(ents) != 1 || ents[0].Name() != "keep" {
		t.Errorf("DIR's parent holds %v (%v); want only keep, so nothing escaped DIR", ents, err)
	}
	if _, err := s.Close(traceSHA, true); err != s.err {
		t.Errorf("Close = %v; want the sticky error", err)
	}
}

// checkWritten writes tree through a fresh sink and checks that every entry
// is on disk, its file bytes read back, and the manifest lists each file.
func checkWritten(t *testing.T, tree fakeTree) {
	t.Helper()
	keep := filepath.Join(t.TempDir(), "keep")
	s := openSink(t, keep, "")
	s.PowerLoss(2, "n2", 1, tree)
	if s.err != nil {
		t.Fatalf("a legal name was refused: %v", s.err)
	}
	sum, err := s.Close(traceSHA, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := listDir(t, keep); !reflect.DeepEqual(got, wantTree(capDir, tree)) {
		t.Fatalf("tree = %v, want %v", got, wantTree(capDir, tree))
	}
	var files int
	m := readManifest(t, keep)
	for _, e := range tree {
		if e.dir {
			continue
		}
		files++
		b, err := os.ReadFile(filepath.Join(keep, capDir, filepath.FromSlash(e.path)))
		if err != nil || !bytes.Equal(b, e.data) {
			t.Errorf("%s: read back %q, %v; want %q", e.path, b, err, e.data)
		}
		want := fileEntry{Path: e.path, Size: int64(len(e.data)), SHA256: hex.EncodeToString(sha256Bytes(e.data))}
		found := false
		for _, f := range m.Captures[0].Files {
			if f == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: manifest lacks %+v", e.path, want)
		}
	}
	if sum.Files != files {
		t.Errorf("summary files = %d, want %d", sum.Files, files)
	}
}

// foldsCase reports whether the volume under dir folds case: it creates x and
// looks for X.
func foldsCase(t *testing.T, dir string) bool {
	t.Helper()
	probe, err := os.MkdirTemp(dir, "fold")
	if err != nil {
		t.Fatal(err)
	}
	return probeFold(
		func(name string) error { return os.WriteFile(filepath.Join(probe, name), nil, 0o644) },
		func(name string) error { _, err := os.Lstat(filepath.Join(probe, name)); return err },
	)
}

// probeFold is foldsCase's decision over a create and a stat: a volume folds
// case when the upper-case name of a created lower-case one exists.
func probeFold(create, stat func(name string) error) bool {
	if err := create("x"); err != nil {
		return false
	}
	return stat("X") == nil
}

// TestProbeFold runs the probe against a fake case-folding store and a fake
// exact one, so the probe's decision is covered on a Linux volume that does
// not fold. A create that fails is no fold.
func TestProbeFold(t *testing.T) {
	store := func(fold bool) (create, stat func(string) error) {
		have := map[string]bool{}
		key := func(n string) string {
			if fold {
				return strings.ToLower(n)
			}
			return n
		}
		return func(n string) error { have[key(n)] = true; return nil },
			func(n string) error {
				if have[key(n)] {
					return nil
				}
				return os.ErrNotExist
			}
	}
	for _, c := range []struct {
		name string
		fold bool
	}{{"folding", true}, {"exact", false}} {
		create, stat := store(c.fold)
		if got := probeFold(create, stat); got != c.fold {
			t.Errorf("%s store: probeFold = %v, want %v", c.name, got, c.fold)
		}
	}
	if probeFold(func(string) error { return os.ErrPermission }, func(string) error { return nil }) {
		t.Error("probeFold with a failing create = true, want false")
	}
}

func sha256Bytes(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// boundRefused checks a capture refused by the size bound: the error names
// the bound, the capture and the quoted path and says to raise the flag;
// nothing is outside the capture; later captures create nothing; Close
// returns the error and writes no manifest. It returns the error.
func boundRefused(t *testing.T, keep, cap, quotedPath string, earlier []string, s *Sink) error {
	t.Helper()
	if s.err == nil {
		t.Fatalf("capture %s: want the bound's error", cap)
	}
	for _, want := range []string{fmt.Sprintf("size bound of %d bytes reached", s.maxBytes), cap, "raise -keep-disk-max-mb"} {
		if !strings.Contains(s.err.Error(), want) {
			t.Errorf("err = %v; want it to contain %q", s.err, want)
		}
	}
	if quotedPath != "" && !strings.Contains(s.err.Error(), strconv.Quote(quotedPath)) {
		t.Errorf("err = %v; want it to contain the quoted path %s", s.err, strconv.Quote(quotedPath))
	}
	for _, p := range listDir(t, keep) {
		if p == cap || strings.HasPrefix(p, cap+"/") {
			continue
		}
		allowed := false
		for _, e := range earlier {
			allowed = allowed || p == e || strings.HasPrefix(p, e+"/")
		}
		if !allowed {
			t.Errorf("an entry outside %s and the earlier captures %v: %q", cap, earlier, p)
		}
	}
	if manifestExists(keep) {
		t.Error("a manifest exists before Close")
	}
	before := listDir(t, keep)
	s.PowerLoss(0, "n0", 2, fakeTree{eFile("later", nil)})
	s.End([]string{"n0"}, 3, []Tree{fakeTree{eFile("later", nil)}})
	if after := listDir(t, keep); !reflect.DeepEqual(after, before) {
		t.Errorf("after the error later captures wrote %v", after)
	}
	if _, err := s.Close(traceSHA, true); err != s.err || manifestExists(keep) {
		t.Errorf("Close = %v, manifest=%v; want the sticky error and no manifest", err, manifestExists(keep))
	}
	return s.err
}

func TestSizeBound(t *testing.T) {
	E := int64(entryCost)
	const one = int64(1) << 20
	tree := func(es ...entry) fakeTree { return fakeTree(es) }

	t.Run("entries", func(t *testing.T) {
		for _, c := range []struct {
			files    int
			refused  bool
			wantLeft int64
		}{{254, false, E}, {255, false, 0}, {256, true, 0}} {
			t.Run(strconv.Itoa(c.files), func(t *testing.T) {
				keep := filepath.Join(t.TempDir(), "keep")
				s := openSink(t, keep, "1")
				s.PowerLoss(2, "n2", 1, tree(empties(c.files, "f", false)...))
				if c.refused {
					boundRefused(t, keep, capDir, "f255", nil, s)
					if got := listDir(t, keep); len(got) != 1+255 {
						t.Errorf("%d entries under DIR, want the capture directory and 255 files", len(got))
					}
					return
				}
				if s.err != nil || s.charged != one-c.wantLeft {
					t.Fatalf("err = %v, charged = %d; want nil and %d", s.err, s.charged, one-c.wantLeft)
				}
				if got := listDir(t, keep); len(got) != 1+c.files {
					t.Errorf("%d entries under DIR, want %d", len(got), 1+c.files)
				}
			})
		}
	})
	t.Run("directories", func(t *testing.T) {
		for _, c := range []struct {
			dirs     int
			refused  bool
			wantLeft int64
		}{{254, false, E}, {255, false, 0}, {256, true, 0}} {
			t.Run(strconv.Itoa(c.dirs), func(t *testing.T) {
				keep := filepath.Join(t.TempDir(), "keep")
				s := openSink(t, keep, "1")
				s.PowerLoss(2, "n2", 1, tree(empties(c.dirs, "d", true)...))
				if c.refused {
					boundRefused(t, keep, capDir, "d255", nil, s)
					if got := listDir(t, keep); len(got) != 1+255 {
						t.Errorf("%d entries under DIR, want the capture directory and 255 directories", len(got))
					}
					return
				}
				if s.err != nil || s.charged != one-c.wantLeft {
					t.Fatalf("err = %v, charged = %d; want nil and %d", s.err, s.charged, one-c.wantLeft)
				}
			})
		}
	})
	t.Run("capture directory is an entry", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "1")
		s.PowerLoss(2, "n2", 1, tree(empties(255, "f", false)...))
		if s.err != nil || s.charged != one {
			t.Fatalf("first capture: err = %v, charged = %d; want the bound exactly reached", s.err, s.charged)
		}
		s.PowerLoss(0, "n0", 2, tree(eFile("a", nil)))
		boundRefused(t, keep, "crash-0002-n0", "", []string{capDir}, s)
		if _, err := os.Lstat(filepath.Join(keep, "crash-0002-n0")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the second capture directory exists (%v)", err)
		}
	})
	t.Run("across captures", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "1")
		for i := 0; i < 2; i++ {
			s.PowerLoss(1, "n1", int64(i), tree(empties(127, "f", false)...))
			if s.err != nil {
				t.Fatalf("capture %d: %v", i+1, s.err)
			}
		}
		if s.charged != one {
			t.Fatalf("charged = %d after two captures, want %d", s.charged, one)
		}
		s.PowerLoss(1, "n1", 2, tree(eFile("a", nil)))
		boundRefused(t, keep, "crash-0003-n1", "", []string{"crash-0001-n1", "crash-0002-n1"}, s)
	})
	t.Run("bytes", func(t *testing.T) {
		for _, c := range []struct {
			size     int64
			refused  bool
			wantLeft int64
		}{{one - 2*E - 1, false, 1}, {one - 2*E, false, 0}, {one - 2*E + 1, true, 0}} {
			t.Run(strconv.FormatInt(c.size, 10), func(t *testing.T) {
				keep := filepath.Join(t.TempDir(), "keep")
				s := openSink(t, keep, "1")
				s.PowerLoss(2, "n2", 1, tree(eFile("big", bytes.Repeat([]byte{7}, int(c.size)))))
				if c.refused {
					boundRefused(t, keep, capDir, "big", nil, s)
					if _, err := os.Lstat(filepath.Join(keep, capDir, "big")); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("the crossing file exists (%v); it must not be truncated into place", err)
					}
					return
				}
				if s.err != nil || s.charged != one-c.wantLeft {
					t.Fatalf("err = %v, charged = %d; want nil and %d", s.err, s.charged, one-c.wantLeft)
				}
				if fi, err := os.Stat(filepath.Join(keep, capDir, "big")); err != nil || fi.Size() != c.size {
					t.Errorf("file size = %v, %v; want %d", fi, err, c.size)
				}
			})
		}
	})
	t.Run("manifest is charged", func(t *testing.T) {
		// The manifest's own size is measured on the same tree at a bound with as many digits, then the rows leave it exactly, and one byte less.
		measure := filepath.Join(t.TempDir(), "keep")
		ms := openSink(t, measure, "2")
		const probe = int64(1000000)
		ms.PowerLoss(2, "n2", 1, tree(eFile("fill", bytes.Repeat([]byte{7}, int(probe)))))
		if _, err := ms.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
		mb, err := os.ReadFile(filepath.Join(measure, manifestName))
		if err != nil {
			t.Fatal(err)
		}
		if len(strconv.FormatInt(2<<20, 10)) != len(strconv.FormatInt(one, 10)) || len(strconv.FormatInt(probe, 10)) != 7 {
			t.Fatal("the probe's digit counts no longer match the rows'")
		}
		for _, c := range []struct {
			name    string
			delta   int64 // bytes left beyond the manifest's size and its entry charge
			refused bool
		}{{"one-less", -1, true}, {"exact", 0, false}, {"one-more", 1, false}} {
			t.Run(c.name, func(t *testing.T) {
				keep := filepath.Join(t.TempDir(), "keep")
				s := openSink(t, keep, "1")
				fill := one - 2*E - (E + int64(len(mb)) + c.delta)
				s.PowerLoss(2, "n2", 1, tree(eFile("fill", bytes.Repeat([]byte{7}, int(fill)))))
				if s.err != nil {
					t.Fatal(s.err)
				}
				if len(strconv.FormatInt(fill, 10)) != 7 {
					t.Fatalf("fill = %d: its digit count differs from the probe's, so the manifest size differs", fill)
				}
				sum, err := s.Close(traceSHA, true)
				if c.refused {
					if err == nil || !strings.Contains(err.Error(), "size bound of 1048576 bytes reached") || !strings.Contains(err.Error(), manifestName) {
						t.Fatalf("Close = %v; want the bound's error naming %s", err, manifestName)
					}
					if manifestExists(keep) {
						t.Error("a manifest was written over the bound")
					}
					return
				}
				if err != nil {
					t.Fatalf("Close: %v", err)
				}
				if c.delta == 0 && s.charged != one {
					t.Errorf("charged = %d; want the bound exactly", s.charged)
				}
				if got, err := os.ReadFile(filepath.Join(keep, manifestName)); err != nil || len(got) != len(mb) {
					t.Errorf("manifest = %d bytes (%v); want %d as measured", len(got), err, len(mb))
				}
				if sum.Charged != s.charged {
					t.Errorf("summary charged = %d, sink = %d", sum.Charged, s.charged)
				}
			})
		}
	})
	t.Run("reviewer's case, scaled", func(t *testing.T) {
		// Three captures of 100 empty files and 100 empty directories under a bound that holds 2.5 of them.
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "2")
		var one []entry
		one = append(one, empties(100, "d", true)...)
		one = append(one, empties(100, "f", false)...)
		for i := 0; i < 3; i++ {
			s.PowerLoss(1, "n1", int64(i), fakeTree(one))
		}
		boundRefused(t, keep, "crash-0003-n1", "f009", []string{"crash-0001-n1", "crash-0002-n1"}, s)
		if got := listDir(t, keep); len(got) != (2<<20)/entryCost {
			t.Errorf("%d host entries under DIR, want %d = bound / entryCost", len(got), (2<<20)/entryCost)
		}
		if _, err := os.Lstat(filepath.Join(keep, "crash-0003-n1", "f008")); err != nil {
			t.Errorf("the last entry that fits is missing: %v", err)
		}
	})
	t.Run("error-line capture goes through charge", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "1")
		s.ErrorLine(0, "test", 1, 12, ErrorMark, tree(empties(256, "f", false)...))
		boundRefused(t, keep, "fail-n0", "f255", nil, s)
	})
}

// goldenRun is the fixed capture sequence of the golden and determinism tests.
func goldenRun(s *Sink) {
	s.PowerLoss(2, "n2", 1000, fakeTree{eDir("db"), eFile("db/1.log", []byte("log-bytes")), eFile("db/empty", nil)})
	s.ErrorLine(0, "test", 2000, 12, ErrorMark, fakeTree{eDir("tmp"), eFile("tmp/test.db", []byte("db"))})
	s.ErrorLine(0, "test", 2100, 13, HiddenMark, fakeTree{eFile("h", []byte("1"))})
	s.End([]string{"test", "n1"}, 3000, []Tree{fakeTree{eDir("d"), eFile("d/f", []byte{0, 1, 2})}, fakeTree{}})
}

func TestManifestGolden(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	s := openSink(t, keep, "")
	goldenRun(s)
	if s.err != nil {
		t.Fatal(s.err)
	}
	if _, err := s.Close(traceSHA, true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(keep, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	if got[len(got)-1] != '\n' {
		t.Error("the manifest does not end with a newline")
	}
	golden := filepath.Join("testdata", "manifest.golden.json")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("golden: %v (run with -update to write it the first time)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("manifest differs from %s (-update regenerates)\n--- got\n%s\n--- want\n%s", golden, got, want)
	}
	m := readManifest(t, keep)
	if m.Format != 1 || m.Target != "raft" || m.Seed != 7 || m.TraceSHA256 != traceSHA || m.BoundBytes != 1<<30 || len(m.Captures) != 5 {
		t.Errorf("manifest header = %+v", m)
	}
	var dirs []string
	for _, c := range m.Captures {
		dirs = append(dirs, c.Dir)
	}
	if want := []string{"crash-0001-n2", "fail-n0", "hidden-n0", "end-n0", "end-n1"}; !reflect.DeepEqual(dirs, want) {
		t.Errorf("capture order = %v, want %v", dirs, want)
	}
	for _, f := range m.Captures[0].Files {
		b, err := os.ReadFile(filepath.Join(keep, "crash-0001-n2", filepath.FromSlash(f.Path)))
		if err != nil || hex.EncodeToString(sha256Bytes(b)) != f.SHA256 || int64(len(b)) != f.Size {
			t.Errorf("%s: the tree's bytes do not match the manifest entry %+v (%v)", f.Path, f, err)
		}
	}
}

func TestDeterministicTree(t *testing.T) {
	var trees [][]string
	var contents []map[string][]byte
	for i := 0; i < 2; i++ {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "")
		goldenRun(s)
		if _, err := s.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
		trees = append(trees, listDir(t, keep))
		c := map[string][]byte{}
		for _, p := range trees[i] {
			full := filepath.Join(keep, filepath.FromSlash(p))
			fi, err := os.Lstat(full)
			if err != nil {
				t.Fatal(err)
			}
			if !fi.Mode().IsRegular() {
				continue
			}
			if c[p], err = os.ReadFile(full); err != nil {
				t.Fatal(err)
			}
		}
		contents = append(contents, c)
	}
	if !reflect.DeepEqual(trees[0], trees[1]) || !reflect.DeepEqual(contents[0], contents[1]) {
		t.Error("two sinks with the same input wrote different trees")
	}
}
