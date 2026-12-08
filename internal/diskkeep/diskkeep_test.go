package diskkeep

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// entry is one entry of a fakeTree. With comps nil the path is path split
// at "/"; comps lets a component hold a "/" or be empty, which the disk
// model cannot store but a defence-in-depth check must refuse. hook runs
// just before the sink is handed the entry, to plant something on the host.
type entry struct {
	comps []string
	path  string
	dir   bool
	data  []byte
	hook  func()
}

func (e entry) split() []string {
	if e.comps != nil {
		return e.comps
	}
	return strings.Split(e.path, "/")
}

// fakeTree is a Tree over a fixed list of entries, handed to the sink in order.
type fakeTree []entry

func (f fakeTree) Walk(fn func([]string, bool, []byte) error) error {
	for _, e := range f {
		if e.hook != nil {
			e.hook()
		}
		if err := fn(e.split(), e.dir, e.data); err != nil {
			return err
		}
	}
	return nil
}

// brokenTree fails its walk itself, before any entry.
type brokenTree struct{ err error }

func (b brokenTree) Walk(func([]string, bool, []byte) error) error { return b.err }

func eFile(path string, data []byte) entry { return entry{path: path, data: data} }
func eDir(path string) entry               { return entry{path: path, dir: true} }
func eComps(comps ...string) entry         { return entry{comps: comps} }

// empties returns n empty entries named <prefix><i>, files or directories.
func empties(n int, prefix string, isDir bool) []entry {
	var out []entry
	for i := 0; i < n; i++ {
		out = append(out, entry{path: fmt.Sprintf("%s%03d", prefix, i), dir: isDir})
	}
	return out
}

const traceSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// openSink parses, checks and opens a sink at dir with the given bound.
func openSink(t *testing.T, dir, maxMB string) *Sink {
	t.Helper()
	req, err := Parse(dir, maxMB, "-keep-disk")
	if err != nil {
		t.Fatalf("Parse(%q, %q): %v", dir, maxMB, err)
	}
	if err := req.Check(); err != nil {
		t.Fatalf("Check(%q): %v", dir, err)
	}
	s, err := req.Open(RunInfo{Target: "raft", Seed: 7})
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	return s
}

// walkList returns every entry under dir, directories and symbolic links
// included, as slash paths relative to dir, sorted.
func walkList(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// listDir is walkList, fatal on error.
func listDir(t *testing.T, dir string) []string {
	t.Helper()
	out, err := walkList(dir)
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

func manifestExists(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, manifestName))
	return err == nil
}

// inside reports whether every entry of dir is cap itself or below it, and
// lists the ones that are not.
func inside(t *testing.T, dir, cap string) (bool, []string) {
	t.Helper()
	var out []string
	for _, p := range listDir(t, dir) {
		if p != cap && !strings.HasPrefix(p, cap+"/") {
			out = append(out, p)
		}
	}
	return len(out) == 0, out
}

// openCheckedOwner is the test whose useOpenChecked call is in effect, nil
// between tests.
var openCheckedOwner testing.TB

// useOpenChecked makes f run inside Open, after Check passed and before
// DIR's parent is opened, for the rest of the test, and restores the
// previous hook after it (R7: the one helper that owns the hook). A call
// made while another test's hook is set fails the call instead.
func useOpenChecked(t testing.TB, f func()) {
	t.Helper()
	if openCheckedOwner != nil {
		t.Fatalf("useOpenChecked: openChecked is already %s's (a second or nested call)", openCheckedOwner.Name())
	}
	openCheckedOwner = t
	old := openChecked
	openChecked = func(*Request) { f() }
	t.Cleanup(func() { openChecked, openCheckedOwner = old, nil })
}

func TestRequestParse(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		dir, maxMB, origin string
		wantNil            bool   // a nil request: the setting is off
		wantBytes          int64  // the bound; 0 when nil or refused
		wantMaxName        string // the size-bound companion's name
		wantErr            string // "" when accepted
	}{
		{dir: "", maxMB: "", origin: "-keep-disk", wantNil: true},
		{dir: "d", maxMB: "", origin: "-keep-disk", wantBytes: 1 << 30, wantMaxName: "-keep-disk-max-mb"},
		{dir: "d", maxMB: "", origin: "MANGOSIM_KEEP_DISK", wantBytes: 1 << 30, wantMaxName: "MANGOSIM_KEEP_DISK_MAX_MB"},
		{dir: "", maxMB: "5", origin: "-keep-disk", wantErr: "-keep-disk-max-mb without -keep-disk"},
		{dir: "", maxMB: "5", origin: "MANGOSIM_KEEP_DISK", wantErr: "MANGOSIM_KEEP_DISK_MAX_MB without MANGOSIM_KEEP_DISK"},
		{dir: "d", maxMB: "1", origin: "-keep-disk", wantBytes: 1 << 20, wantMaxName: "-keep-disk-max-mb"},
		{dir: "d", maxMB: "010", origin: "-keep-disk", wantBytes: 10 << 20, wantMaxName: "-keep-disk-max-mb"},
		{dir: "d", maxMB: "8796093022207", origin: "-keep-disk", wantBytes: int64(maxMiB) << 20, wantMaxName: "-keep-disk-max-mb"},
		{dir: "d", maxMB: "8796093022206", origin: "-keep-disk", wantBytes: (int64(maxMiB) - 1) << 20, wantMaxName: "-keep-disk-max-mb"},
		{dir: "d", maxMB: "8796093022208", origin: "-keep-disk", wantErr: "-keep-disk-max-mb \"8796093022208\": must be a whole number of MiB from 1 to 8796093022207"},
		{dir: "d", maxMB: "18446744073709551616", origin: "-keep-disk", wantErr: "must be a whole number of MiB"},
		// Malformed shapes of the number: each is refused, never read as 1 or as a default.
		{dir: "d", maxMB: "0", origin: "-keep-disk", wantErr: "must be a whole number of MiB"},
		{dir: "d", maxMB: "-1", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "+1", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: " 1", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1 ", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1\n", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1\r\n", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1.0", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1_0", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "0x1", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1e3", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1 # comment", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1 2", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "1\t2", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "max", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "Mi", origin: "-keep-disk", wantErr: "decimal digits"},
		{dir: "d", maxMB: "١", origin: "-keep-disk", wantErr: "decimal digits"},
	}
	for _, c := range cases {
		r, err := Parse(c.dir, c.maxMB, c.origin)
		switch {
		case c.wantErr != "":
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("Parse(%q, %q, %q) = %v, want an error containing %q", c.dir, c.maxMB, c.origin, err, c.wantErr)
			}
			if r != nil {
				t.Errorf("Parse(%q, %q, %q) returned a request with an error", c.dir, c.maxMB, c.origin)
			}
			continue
		case err != nil:
			t.Errorf("Parse(%q, %q, %q): %v", c.dir, c.maxMB, c.origin, err)
			continue
		}
		if c.wantNil {
			if r != nil {
				t.Fatalf("Parse(%q, %q) = %v, want nil", c.dir, c.maxMB, r)
			}
			if !r.Used() || r.Check() != nil {
				t.Errorf("a nil request is used and passes Check; got Used=%v Check=%v", r.Used(), r.Check())
			}
			if s, err := r.Open(RunInfo{}); s != nil || err == nil {
				t.Errorf("Open on a nil request = %v, %v; want nil, error", s, err)
			}
			continue
		}
		if r == nil {
			t.Fatalf("Parse(%q, %q) = nil, want a request", c.dir, c.maxMB)
		}
		if r.maxBytes != c.wantBytes {
			t.Errorf("Parse(%q, %q).maxBytes = %d, want %d", c.dir, c.maxMB, r.maxBytes, c.wantBytes)
		}
		if r.maxName != c.wantMaxName {
			t.Errorf("Parse(%q, %q).maxName = %q, want %q", c.dir, c.maxMB, r.maxName, c.wantMaxName)
		}
		if r.Used() {
			t.Errorf("a fresh request is not used")
		}
	}
	// A relative dir is made absolute.
	r, err := Parse("rel/keep", "", "-keep-disk")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(wd, "rel", "keep"); r.dir != want {
		t.Errorf("relative dir: got %q, want %q", r.dir, want)
	}
}

func TestRequestOpenOnce(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	r, err := Parse(keep, "", "-keep-disk")
	if err != nil {
		t.Fatal(err)
	}
	if r.Used() {
		t.Fatal("a fresh request reports Used")
	}
	s1, err := r.Open(RunInfo{})
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if !r.Used() {
		t.Fatal("after Open the request reports !Used")
	}
	if s2, err := r.Open(RunInfo{}); err == nil || s2 != nil || !strings.Contains(err.Error(), "opened twice") {
		t.Errorf("second Open = %v, %v; want nil and an error naming it", s2, err)
	}
	if _, err := s1.Close(traceSHA, true); err != nil {
		t.Errorf("Close after a refused second Open: %v", err)
	}
	// A failed Open leaves the request unused, so a guard still catches a replay that never applied it.
	bad := filepath.Join(t.TempDir(), "keep")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r2, _ := Parse(bad, "", "-keep-disk")
	if s, err := r2.Open(RunInfo{}); err == nil || s != nil {
		t.Errorf("Open on a non-empty DIR = %v, %v; want an error", s, err)
	}
	if r2.Used() {
		t.Error("a refused Open marked the request used")
	}
}

func TestCloseNotReproduced(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	s := openSink(t, keep, "")
	s.PowerLoss(2, "n2", 100, fakeTree{eFile("a", []byte("x"))})
	sum, err := s.Close(traceSHA, false)
	if err == nil || !strings.Contains(err.Error(), "did not reproduce") {
		t.Errorf("Close(reproduced=false) = %v, %v; want an error saying it", sum, err)
	}
	if manifestExists(keep) {
		t.Error("Close(reproduced=false) wrote a manifest")
	}
	if got := listDir(t, keep); !reflect.DeepEqual(got, []string{"crash-0001-n2", "crash-0001-n2/a"}) {
		t.Errorf("tree after Close(false) = %v; the capture stays, without a manifest", got)
	}
	// After Close the sink takes no capture, and a second Close is an error.
	s.PowerLoss(0, "n0", 200, fakeTree{eFile("b", nil)})
	if got := listDir(t, keep); len(got) != 2 {
		t.Errorf("a capture after Close wrote %v", got)
	}
	if _, err := s.Close(traceSHA, true); err == nil {
		t.Error("a second Close succeeded")
	}
}

// TestAfterClose pins the two fail-closed errors of a closed sink, each on
// a sink that closed clean, so no earlier sticky error masks it: a capture
// after Close (every entry point) and a second Close.
func TestAfterClose(t *testing.T) {
	const closedTwice = "Close called twice; the tree was already ended"
	t.Run("a capture after Close", func(t *testing.T) {
		tree := fakeTree{eFile("a", []byte("1"))}
		for _, c := range []struct {
			name string
			take func(s *Sink)
			want string
		}{
			{"PowerLoss", func(s *Sink) { s.PowerLoss(0, "n0", 1, tree) }, "crash-0001-n0: a capture after Close"},
			{"End", func(s *Sink) { s.End([]string{"n0"}, 1, []Tree{tree}) }, "end-n0: a capture after Close"},
			{"ErrorLine error mark", func(s *Sink) { s.ErrorLine(0, "n0", 1, 1, ErrorMark, tree) }, "fail-n0: a capture after Close"},
			{"ErrorLine hidden mark", func(s *Sink) { s.ErrorLine(0, "n0", 1, 1, HiddenMark, tree) }, "hidden-n0: a capture after Close"},
		} {
			t.Run(c.name, func(t *testing.T) {
				keep := filepath.Join(t.TempDir(), "keep")
				s := openSink(t, keep, "")
				if _, err := s.Close(traceSHA, true); err != nil {
					t.Fatal(err)
				}
				c.take(s)
				if s.err == nil || s.err.Error() != c.want {
					t.Errorf("after Close: err = %v; want exactly %q", s.err, c.want)
				}
				if got := listDir(t, keep); !reflect.DeepEqual(got, []string{manifestName}) {
					t.Errorf("a capture after Close left %v; want only the manifest", got)
				}
				if sum, err := s.Close(traceSHA, true); err != s.err || sum != (Summary{}) {
					t.Errorf("Close after the refused capture = %+v, %v; want no counts and the sticky error", sum, err)
				}
			})
		}
	})
	t.Run("Close twice", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "")
		s.PowerLoss(0, "n0", 1, fakeTree{eFile("a", []byte("1"))})
		if _, err := s.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
		before, charged := listDir(t, keep), s.charged
		for _, reproduced := range []bool{true, false} {
			sum, err := s.Close(traceSHA, reproduced)
			if err == nil || err.Error() != closedTwice || sum != (Summary{}) {
				t.Errorf("a second Close(reproduced=%v) = %+v, %v; want no counts and exactly %q", reproduced, sum, err, closedTwice)
			}
			if s.charged != charged {
				t.Errorf("a second Close(reproduced=%v) charged %d bytes more", reproduced, s.charged-charged)
			}
			if got := listDir(t, keep); !reflect.DeepEqual(got, before) {
				t.Errorf("a second Close(reproduced=%v) changed the tree: %v", reproduced, got)
			}
		}
	})
}

func TestEndMismatch(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	s := openSink(t, keep, "")
	s.End([]string{"n0", "n1"}, 5, []Tree{fakeTree{}})
	if s.err == nil || !strings.Contains(s.err.Error(), "2 node names for 1 disks") {
		t.Errorf("End with a name/disk mismatch: err = %v", s.err)
	}
	if got := listDir(t, keep); len(got) != 0 {
		t.Errorf("a mismatched End wrote %v", got)
	}
	if _, err := s.Close(traceSHA, true); err == nil {
		t.Error("Close after a mismatched End succeeded")
	}
	// Equal counts are one capture per node, in order.
	keep2 := filepath.Join(t.TempDir(), "keep")
	s2 := openSink(t, keep2, "")
	s2.End([]string{"a", "b"}, 5, []Tree{fakeTree{eFile("x", []byte("1"))}, fakeTree{eFile("y", []byte("2"))}})
	if _, err := s2.Close(traceSHA, true); err != nil {
		t.Fatal(err)
	}
	want := []string{"MANIFEST.json", "end-n0", "end-n0/x", "end-n1", "end-n1/y"}
	if got := listDir(t, keep2); !reflect.DeepEqual(got, want) {
		t.Errorf("End tree = %v, want %v", got, want)
	}
}

// TestEndStopsAtFirstRefusal: a refused node makes End's error sticky inside
// its own loop, so no later end-n<node> directory is made. One row per way
// a capture is refused: a name check, the walk itself, an entry planted on
// the host.
func TestEndStopsAtFirstRefusal(t *testing.T) {
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, keep string)
		first Tree
		want  []string // each in the error
		keep  []string // all DIR may hold afterwards
	}{
		{"a hostile name", nil, fakeTree{eFile("..", []byte("x"))}, []string{`end-n0 "..": name is ".."`}, []string{"end-n0"}},
		{"a walk error", nil, brokenTree{errors.New("boom")}, []string{"end-n0: walk: boom"}, []string{"end-n0"}},
		{"a planted capture directory", func(t *testing.T, keep string) {
			if err := os.Mkdir(filepath.Join(keep, "end-n0"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, fakeTree{eFile("a", nil)}, []string{"end-n0: ", "file exists"}, []string{"end-n0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			keep := filepath.Join(t.TempDir(), "keep")
			s := openSink(t, keep, "")
			if c.plant != nil {
				c.plant(t, keep)
			}
			s.End([]string{"n0", "n1", "n2"}, 5, []Tree{c.first, fakeTree{eFile("one", []byte("1"))}, fakeTree{eFile("two", []byte("2"))}})
			if s.err == nil {
				t.Fatal("End: want the first node refused")
			}
			for _, w := range c.want {
				if !strings.Contains(s.err.Error(), w) {
					t.Errorf("End: err = %v; want it to contain %q", s.err, w)
				}
			}
			if got := listDir(t, keep); !reflect.DeepEqual(got, c.keep) {
				t.Errorf("after the refused first node DIR holds %v; want %v, so no later end-n directory was made", got, c.keep)
			}
			for _, n := range []string{"end-n1", "end-n2"} {
				if _, err := os.Lstat(filepath.Join(keep, n)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s exists on disk after the sticky error (%v)", n, err)
				}
			}
			if sum, err := s.Close(traceSHA, true); err != s.err || sum != (Summary{}) || manifestExists(keep) {
				t.Errorf("Close = %+v, %v, manifest=%v; want the sticky error, no counts and no manifest", sum, err, manifestExists(keep))
			}
		})
	}
}

func TestWalkErrorIsSticky(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "keep")
	s := openSink(t, keep, "")
	s.PowerLoss(1, "n1", 1, brokenTree{errors.New("boom")})
	if s.err == nil || !strings.Contains(s.err.Error(), `crash-0001-n1: walk: boom`) {
		t.Errorf("a walk's own error: got %v", s.err)
	}
	s.PowerLoss(1, "n1", 2, fakeTree{eFile("a", nil)})
	if got := listDir(t, keep); !reflect.DeepEqual(got, []string{"crash-0001-n1"}) {
		t.Errorf("after a sticky error a later capture wrote %v", got)
	}
	if _, err := s.Close(traceSHA, true); err == nil {
		t.Error("Close after a walk error succeeded")
	}
}

func TestErrorLineCapture(t *testing.T) {
	db := fakeTree{eDir("tmp"), eFile("tmp/test.db", []byte("db-bytes"))}
	t.Run("one error mark then end", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "")
		s.ErrorLine(0, "test", 2000, 12, ErrorMark, db)
		s.End([]string{"test"}, 3000, []Tree{fakeTree{}})
		sum, err := s.Close(traceSHA, true)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"MANIFEST.json", "end-n0", "fail-n0", "fail-n0/tmp", "fail-n0/tmp/test.db"}
		if got := listDir(t, keep); !reflect.DeepEqual(got, want) {
			t.Fatalf("tree = %v, want %v", got, want)
		}
		if sum.Captures != 2 || sum.Files != 1 || sum.Bytes != 8 {
			t.Errorf("summary = %+v; want 2 captures, 1 file, 8 bytes", sum)
		}
		m := readManifest(t, keep)
		if len(m.Captures) != 2 {
			t.Fatalf("manifest has %d captures", len(m.Captures))
		}
		f, e := m.Captures[0], m.Captures[1]
		if f.Dir != "fail-n0" || f.Point != "error-line" || f.View != "cache" || f.Node != 0 || f.NodeName != "test" || f.VirtNS != 2000 || f.Line != 12 || f.Trigger != ErrorMark {
			t.Errorf("fail-n0 entry = %+v", f)
		}
		if e.Dir != "end-n0" || e.Point != "end" || e.Line != 0 || e.Trigger != "" {
			t.Errorf("end-n0 entry = %+v", e)
		}
		if len(f.Files) != 1 || f.Files[0].Path != "tmp/test.db" || f.Files[0].Size != 8 || f.Files[0].SHA256 != fmt.Sprintf("%x", sha256Of("db-bytes")) {
			t.Errorf("fail-n0 files = %+v", f.Files)
		}
	})
	t.Run("hidden then error mark", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "")
		s.ErrorLine(0, "test", 1000, 5, HiddenMark, fakeTree{eFile("h", []byte("1"))})
		s.ErrorLine(0, "test", 1500, 9, ErrorMark, db)
		if _, err := s.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
		m := readManifest(t, keep)
		if len(m.Captures) != 2 || m.Captures[0].Dir != "hidden-n0" || m.Captures[0].Line != 5 || m.Captures[0].Trigger != HiddenMark || m.Captures[1].Dir != "fail-n0" || m.Captures[1].Line != 9 || m.Captures[1].Trigger != ErrorMark {
			t.Fatalf("manifest captures = %+v; want hidden-n0 at line 5 then fail-n0 at line 9", m.Captures)
		}
		if got := listDir(t, keep); !reflect.DeepEqual(got, []string{"MANIFEST.json", "fail-n0", "fail-n0/tmp", "fail-n0/tmp/test.db", "hidden-n0", "hidden-n0/h"}) {
			t.Errorf("tree = %v", got)
		}
	})
	t.Run("second of a kind is an error", func(t *testing.T) {
		for _, tr := range []string{ErrorMark, HiddenMark} {
			keep := filepath.Join(t.TempDir(), "keep")
			s := openSink(t, keep, "")
			s.ErrorLine(0, "test", 1000, 5, tr, fakeTree{eFile("one", nil)})
			s.ErrorLine(0, "test", 1100, 6, tr, fakeTree{eFile("two", nil)})
			if s.err == nil || !strings.Contains(s.err.Error(), "a second "+tr+" capture at line 6") {
				t.Errorf("%s: a second call: err = %v", tr, s.err)
			}
			dir := "fail-n0"
			if tr == HiddenMark {
				dir = "hidden-n0"
			}
			if got := listDir(t, keep); !reflect.DeepEqual(got, []string{dir, dir + "/one"}) {
				t.Errorf("%s: tree = %v; the second capture wrote nothing", tr, got)
			}
			s.End([]string{"test"}, 1200, []Tree{fakeTree{}})
			if _, err := s.Close(traceSHA, true); err == nil || manifestExists(keep) {
				t.Errorf("%s: Close = %v, manifest=%v; want the sticky error and no manifest", tr, err, manifestExists(keep))
			}
		}
	})
	t.Run("line and trigger are checked", func(t *testing.T) {
		cases := []struct {
			line    int
			trigger string
			want    string
		}{{1, "error-mark", ""}, {0, ErrorMark, "fail-n0: line number 0 is below 1"}, {-1, HiddenMark, "below 1"}, {3, "", `unknown trigger ""`}, {3, "--- FAIL", `unknown trigger "--- FAIL"`}, {3, "Error-Mark", `unknown trigger "Error-Mark"`}}
		for _, c := range cases {
			keep := filepath.Join(t.TempDir(), "keep")
			s := openSink(t, keep, "")
			s.ErrorLine(0, "test", 1, c.line, c.trigger, fakeTree{eFile("a", nil)})
			if c.want == "" {
				if s.err != nil {
					t.Errorf("line %d trigger %q: err = %v", c.line, c.trigger, s.err)
				}
				if _, err := s.Close(traceSHA, true); err != nil {
					t.Errorf("line %d trigger %q: Close: %v", c.line, c.trigger, err)
				}
				continue
			}
			if s.err == nil || !strings.Contains(s.err.Error(), c.want) {
				t.Errorf("line %d trigger %q: err = %v, want it to contain %q", c.line, c.trigger, s.err, c.want)
			}
			if got := listDir(t, keep); len(got) != 0 {
				t.Errorf("line %d trigger %q: wrote %v", c.line, c.trigger, got)
			}
		}
	})
}

func TestChargeOverflow(t *testing.T) {
	// Near the top of int64, where a bound written as charged + cost > maxBytes would wrap: the subtraction form refuses.
	s := &Sink{maxBytes: math.MaxInt64, maxName: "-keep-disk-max-mb"}
	s.charged = math.MaxInt64 - 1000
	if err := s.charge(entryCost); err == nil || s.charged != math.MaxInt64-1000 {
		t.Errorf("charge near the top of int64: err = %v, charged = %d; want a refusal and no change", err, s.charged)
	}
	if err := s.charge(1000); err != nil || s.charged != math.MaxInt64 {
		t.Errorf("the exact fit at the top: err = %v, charged = %d; want it taken", err, s.charged)
	}
	if err := s.charge(1); err == nil || s.charged != math.MaxInt64 {
		t.Errorf("one over at the top: err = %v, charged = %d", err, s.charged)
	}
	// The exact fit and one over at an ordinary bound.
	s = &Sink{maxBytes: 1 << 20, maxName: "-keep-disk-max-mb"}
	s.charged = (1 << 20) - entryCost
	if err := s.charge(entryCost); err != nil || s.charged != 1<<20 {
		t.Errorf("exact fit: err = %v, charged = %d", err, s.charged)
	}
	if err := s.charge(1); err == nil || s.charged != 1<<20 {
		t.Errorf("one over: err = %v, charged = %d", err, s.charged)
	}
}

func TestOutputDirRules(t *testing.T) {
	t.Run("absent is created", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		s := openSink(t, keep, "")
		if fi, err := os.Lstat(keep); err != nil || !fi.IsDir() {
			t.Fatalf("DIR after Open: %v, %v", fi, err)
		}
		if _, err := s.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("empty is used", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		if err := os.Mkdir(keep, 0o755); err != nil {
			t.Fatal(err)
		}
		s := openSink(t, keep, "")
		if _, err := s.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
	})
	refused := func(t *testing.T, name, dir, want string, plant func()) {
		t.Helper()
		if plant != nil {
			plant()
		}
		r, err := Parse(dir, "", "-keep-disk")
		if err != nil {
			t.Fatal(err)
		}
		err = r.Check()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: Check = %v, want an error containing %q", name, err, want)
		}
		if s, err := r.Open(RunInfo{}); err == nil || s != nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: Open = %v, %v; want nil and the same refusal", name, s, err)
		}
	}
	t.Run("non-empty is refused", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		refused(t, "non-empty", keep, "is not empty (1 entries)", func() {
			if err := os.Mkdir(keep, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(keep, "x"), []byte("keep me"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
		if b, err := os.ReadFile(filepath.Join(keep, "x")); err != nil || string(b) != "keep me" {
			t.Errorf("the existing file changed: %q, %v", b, err)
		}
		if got := listDir(t, keep); !reflect.DeepEqual(got, []string{"x"}) {
			t.Errorf("DIR = %v; nothing was added", got)
		}
	})
	t.Run("a file is refused", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		refused(t, "file", keep, "is not a directory", func() {
			if err := os.WriteFile(keep, []byte("f"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("a symlink to an empty directory is refused", func(t *testing.T) {
		base := t.TempDir()
		keep, target := filepath.Join(base, "keep"), filepath.Join(base, "target")
		refused(t, "symlink", keep, "is a symbolic link", func() {
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, keep); err != nil {
				t.Fatal(err)
			}
		})
		if got := listDir(t, target); len(got) != 0 {
			t.Errorf("the symlink's target = %v; want it empty", got)
		}
	})
	t.Run("a missing parent is refused", func(t *testing.T) {
		refused(t, "parent", filepath.Join(t.TempDir(), "missing", "keep"), "parent directory", nil)
	})
	t.Run("a tree and its parent are refused", func(t *testing.T) {
		base := t.TempDir()
		keep := filepath.Join(base, "keep")
		s := openSink(t, keep, "")
		s.PowerLoss(0, "n0", 1, fakeTree{eFile("a", nil)})
		if _, err := s.Close(traceSHA, true); err != nil {
			t.Fatal(err)
		}
		refused(t, "tree again", keep, "is not empty (2 entries)", nil)
		refused(t, "tree's parent", base, "is not empty (1 entries)", nil)
	})
	t.Run("swapped for a symlink between Check and Open", func(t *testing.T) {
		base := t.TempDir()
		keep, target := filepath.Join(base, "keep"), filepath.Join(base, "target")
		r, err := Parse(keep, "", "-keep-disk")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Check(); err != nil {
			t.Fatalf("Check before the swap: %v", err)
		}
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, keep); err != nil {
			t.Fatal(err)
		}
		if s, err := r.Open(RunInfo{}); err == nil || s != nil || !strings.Contains(err.Error(), "is a symbolic link") {
			t.Errorf("Open after the swap = %v, %v; want nil and the symlink refusal", s, err)
		}
		if got := listDir(t, target); len(got) != 0 {
			t.Errorf("the swapped symlink's target = %v; want it empty", got)
		}
		if r.Used() {
			t.Error("a refused Open marked the request used")
		}
	})
	t.Run("swapped for a file between Check and Open", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		r, _ := Parse(keep, "", "-keep-disk")
		if err := r.Check(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keep, []byte("f"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Open(RunInfo{}); err == nil || !strings.Contains(err.Error(), "is not a directory") {
			t.Errorf("Open after the swap = %v; want the not-a-directory refusal", err)
		}
	})
	t.Run("swapped for a non-empty directory between Check and Open", func(t *testing.T) {
		keep := filepath.Join(t.TempDir(), "keep")
		r, _ := Parse(keep, "", "-keep-disk")
		if err := r.Check(); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(keep, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keep, "x"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Open(RunInfo{}); err == nil || !strings.Contains(err.Error(), "is not empty (1 entries)") {
			t.Errorf("Open after the swap = %v; want the non-empty refusal", err)
		}
	})
	// Open's two layers, each alone. Open runs Check, then reaches DIR
	// through an os.Root on its parent (Lstat, checkDir, OpenRoot); most
	// inputs are refused by both with one text, so a row for one layer
	// must be refused by that layer only.
	t.Run("the root layer alone: swapped in after Check, inside Open", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			plant   func(t *testing.T, keep, target string)
			refusal string // checkDir's text for DIR
			intact  func(t *testing.T, keep, target string)
		}{
			{"a symlink", func(t *testing.T, keep, target string) {
				if err := os.Symlink(target, keep); err != nil {
					t.Fatal(err)
				}
			}, "is a symbolic link; name a directory that does not exist or is empty", func(t *testing.T, keep, target string) {
				if got := listDir(t, target); len(got) != 0 {
					t.Errorf("the symlink's target = %v; want it empty", got)
				}
			}},
			{"a file", func(t *testing.T, keep, _ string) {
				if err := os.WriteFile(keep, []byte("f"), 0o644); err != nil {
					t.Fatal(err)
				}
			}, "is not a directory; name a directory that does not exist or is empty", func(t *testing.T, keep, _ string) {
				if b, err := os.ReadFile(keep); err != nil || string(b) != "f" {
					t.Errorf("the file = %q, %v; want it untouched", b, err)
				}
			}},
			{"a non-empty directory", func(t *testing.T, keep, _ string) {
				if err := os.Mkdir(keep, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(keep, "x"), []byte("keep me"), 0o644); err != nil {
					t.Fatal(err)
				}
			}, "is not empty (1 entries); an existing tree is never merged into", func(t *testing.T, keep, _ string) {
				if got := listDir(t, keep); !reflect.DeepEqual(got, []string{"x"}) {
					t.Errorf("DIR = %v; nothing was added", got)
				}
				if b, err := os.ReadFile(filepath.Join(keep, "x")); err != nil || string(b) != "keep me" {
					t.Errorf("the existing file = %q, %v; want it untouched", b, err)
				}
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				base := t.TempDir()
				keep, target := filepath.Join(base, "keep"), filepath.Join(base, "target")
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				useOpenChecked(t, func() { c.plant(t, keep, target) })
				r, err := Parse(keep, "", "-keep-disk")
				if err != nil {
					t.Fatal(err)
				}
				if err := r.Check(); err != nil {
					t.Fatalf("Check before the swap: %v", err)
				}
				want := fmt.Sprintf("-keep-disk %q %s", keep, c.refusal)
				if s, err := r.Open(RunInfo{}); err == nil || s != nil || err.Error() != want {
					t.Errorf("Open after the swap = %v, %v; want nil and exactly %q", s, err, want)
				}
				c.intact(t, keep, target)
				if r.Used() {
					t.Error("a refused Open marked the request used")
				}
			})
		}
	})
	t.Run("the Check layer alone: DIR's parent swapped in before Open", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			swap    func(parent string) error
			refusal func(parent string) string // Check's text, after the "%s %q: " prefix
		}{
			{"a file", func(parent string) error {
				if err := os.Remove(parent); err != nil {
					return err
				}
				return os.WriteFile(parent, []byte("f"), 0o644)
			}, func(parent string) string { return fmt.Sprintf("parent %q is not a directory", parent) }},
			{"missing", func(parent string) error { return os.Remove(parent) },
				func(parent string) string {
					return fmt.Sprintf("parent directory: stat %s: no such file or directory", parent)
				}},
		} {
			t.Run(c.name, func(t *testing.T) {
				base := t.TempDir()
				parent, keep := filepath.Join(base, "p"), filepath.Join(base, "p", "keep")
				if err := os.Mkdir(parent, 0o755); err != nil {
					t.Fatal(err)
				}
				r, err := Parse(keep, "", "-keep-disk")
				if err != nil {
					t.Fatal(err)
				}
				if err := r.Check(); err != nil {
					t.Fatalf("Check before the swap: %v", err)
				}
				if err := c.swap(parent); err != nil {
					t.Fatal(err)
				}
				want := fmt.Sprintf("-keep-disk %q: %s", keep, c.refusal(parent))
				if err := r.Check(); err == nil || err.Error() != want {
					t.Errorf("Check after the swap = %v; want exactly %q", err, want)
				}
				// The root layer refuses the same parent with its own text (OpenRoot's error), so only Check gives this one.
				if s, err := r.Open(RunInfo{}); err == nil || s != nil || err.Error() != want {
					t.Errorf("Open after the swap = %v, %v; want nil and Check's text %q", s, err, want)
				}
				if r.Used() {
					t.Error("a refused Open marked the request used")
				}
			})
		}
	})
}

// TestRequestOriginDir pins the two accessors a caller's messages use: the
// setting's name as typed and the absolute directory, and "" for a nil
// request.
func TestRequestOriginDir(t *testing.T) {
	var nilReq *Request
	if nilReq.Origin() != "" || nilReq.Dir() != "" {
		t.Errorf("nil request: Origin=%q Dir=%q, want both empty", nilReq.Origin(), nilReq.Dir())
	}
	r, err := Parse("rel/tree", "", "MANGOSIM_KEEP_DISK")
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("rel/tree")
	if r.Origin() != "MANGOSIM_KEEP_DISK" || r.Dir() != abs {
		t.Errorf("Origin=%q Dir=%q, want MANGOSIM_KEEP_DISK and %q", r.Origin(), r.Dir(), abs)
	}
}
