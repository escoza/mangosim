package stdoverlay

import (
	"fmt"
	"go/version"
	"regexp"
	"slices"
	"testing"
)

// The releases mangosim env names as known. The pins are the source
// (KnownGoVersions derives from them); this list pins the result, so a pin
// edit that retires or adds a release for every set shows up here, in review.
// TestPinsGoroots ties each named release to a real GOROOT of it.
func TestKnownGoVersions(t *testing.T) {
	want := []string{"go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"}
	if got := KnownGoVersions(); !slices.Equal(got, want) {
		t.Errorf("KnownGoVersions() = %v, want %v", got, want)
	}
}

// release is the only shape a pin's release may have: a full go1.N.M release
// name, no pre-release, no spaces or comments.
var release = regexp.MustCompile(`^go1\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// pinsErr is the first malformed pin of f: a pin that names no release, a
// release not of the release shape, a pin's releases not oldest first or
// repeated, or a release two pins of f name (a file has one content per
// release).
func pinsErr(f File) error {
	seen := map[string]string{}
	for _, p := range f.Pins {
		if len(p.Go) == 0 {
			return fmt.Errorf("%s: pin %s names no release", f.Rel, p.SHA256)
		}
		for i, v := range p.Go {
			if !release.MatchString(v) {
				return fmt.Errorf("%s: pin %s: %q is not a release name", f.Rel, p.SHA256, v)
			}
			if i > 0 && version.Compare(p.Go[i-1], v) >= 0 {
				return fmt.Errorf("%s: pin %s: %s is not after %s", f.Rel, p.SHA256, v, p.Go[i-1])
			}
			if h, ok := seen[v]; ok {
				return fmt.Errorf("%s: %s is named by pins %s and %s", f.Rel, v, h, p.SHA256)
			}
			seen[v] = p.SHA256
		}
	}
	return nil
}

func TestPinsWellFormed(t *testing.T) {
	for _, s := range Sets {
		if len(s.pinned()) == 0 {
			t.Errorf("set %s pins no file", s.Name)
		}
		for _, f := range s.pinned() {
			if err := pinsErr(f); err != nil {
				t.Errorf("set %s: %v", s.Name, err)
			}
		}
	}
	h := "aa"
	for _, c := range []struct {
		name string
		pins []Pin
		ok   bool
	}{
		{"one", []Pin{pin(h, "go1.24.4")}, true},
		{"two pins", []Pin{pin(h, "go1.24.4"), pin("bb", "go1.25.0", "go1.26.10")}, true},
		{"no release", []Pin{pin(h)}, false},
		{"empty", []Pin{pin(h, "")}, false},
		{"minor only", []Pin{pin(h, "go1.24")}, false},
		{"pre-release", []Pin{pin(h, "go1.24rc1")}, false},
		{"extension", []Pin{pin(h, "go1.24.4.1")}, false},
		{"prefix", []Pin{pin(h, "go1.24.")}, false},
		{"no go", []Pin{pin(h, "1.24.4")}, false},
		{"leading zero", []Pin{pin(h, "go1.24.04")}, false},
		{"trailing space", []Pin{pin(h, "go1.24.4 ")}, false},
		{"crlf", []Pin{pin(h, "go1.24.4\r")}, false},
		{"comment", []Pin{pin(h, "go1.24.4 # x")}, false},
		{"two words", []Pin{pin(h, "go1.24.4 go1.25.0")}, false},
		{"repeated in a pin", []Pin{pin(h, "go1.24.4", "go1.24.4")}, false},
		{"newest first", []Pin{pin(h, "go1.26.10", "go1.26.7")}, false},
		{"numeric order", []Pin{pin(h, "go1.26.7", "go1.26.10")}, true},
		{"two pins one release", []Pin{pin(h, "go1.24.4"), pin("bb", "go1.24.4")}, false},
	} {
		if err := pinsErr(File{Rel: "x.go", Pins: c.pins}); (err == nil) != c.ok {
			t.Errorf("%s: pinsErr = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// knownGoVersions is the intersection over sets of the releases every pinned
// file (Files that are not added, then Deps) of a set names on some pin,
// oldest first by release number.
func TestKnownGoVersionsDerivation(t *testing.T) {
	f := func(rel string, pins ...Pin) File { return File{Rel: rel, Pins: pins} }
	set := func(files []File, deps ...File) Set { return Set{Name: "s", Files: files, Deps: deps} }
	a, b, c := "go1.24.4", "go1.25.0", "go1.26.10"
	all := pin("aa", a, b, c)
	for _, tc := range []struct {
		name string
		sets []Set
		want []string
	}{
		{"no sets", nil, nil},
		{"one set", []Set{set([]File{f("x", all)})}, []string{a, b, c}},
		{"pins of a file unite", []Set{set([]File{f("x", pin("aa", a), pin("bb", b, c))})}, []string{a, b, c}},
		{"files of a set intersect, first lacks", []Set{set([]File{f("x", pin("aa", b, c)), f("y", all), f("z", all)})}, []string{b, c}},
		{"files of a set intersect, middle lacks", []Set{set([]File{f("x", all), f("y", pin("aa", a, c)), f("z", all)})}, []string{a, c}},
		{"files of a set intersect, last lacks", []Set{set([]File{f("x", all), f("y", all), f("z", pin("aa", a, b))})}, []string{a, b}},
		{"deps count", []Set{set([]File{f("x", all)}, f("d", pin("aa", c)))}, []string{c}},
		{"added file ignored", []Set{set([]File{{Rel: "new.go"}, f("x", all)})}, []string{a, b, c}},
		{"sets intersect, first lacks", []Set{set([]File{f("x", pin("aa", a))}), set([]File{f("x", all)}), set([]File{f("x", all)})}, []string{a}},
		{"sets intersect, middle lacks", []Set{set([]File{f("x", all)}), set([]File{f("x", pin("aa", b))}), set([]File{f("x", all)})}, []string{b}},
		{"sets intersect, last lacks", []Set{set([]File{f("x", all)}), set([]File{f("x", all)}), set([]File{f("x", pin("aa", c))})}, []string{c}},
		{"disjoint", []Set{set([]File{f("x", pin("aa", a))}), set([]File{f("x", pin("aa", b))})}, nil},
		{"numeric order", []Set{set([]File{f("x", pin("aa", "go1.26.10"), pin("bb", "go1.9.0"), pin("cc", "go1.26.7"))})},
			[]string{"go1.9.0", "go1.26.7", "go1.26.10"}},
	} {
		if got := knownGoVersions(tc.sets); !slices.Equal(got, tc.want) {
			t.Errorf("%s: knownGoVersions = %v, want %v", tc.name, got, tc.want)
		}
	}
}
