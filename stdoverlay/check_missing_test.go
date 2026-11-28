package stdoverlay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A pinned file that does not exist under GOROOT/src is a toolchain mangosim
// does not know, so Check's error wraps ErrUnknownToolchain and carries
// UnknownVersionPhrase (hunt-fix I3). Any other read error keeps its own text.
func TestCheckMissingPinnedFileIsUnknownToolchain(t *testing.T) {
	first := Fastpath.pinned()[0]
	for _, c := range []struct {
		name    string
		prep    func(g, p string) error // g is the GOROOT, p the first pinned file in it
		unknown bool
		text    string // want in the error text
	}{
		{"intact", func(g, p string) error { return nil }, false, ""},
		{"file-missing", func(g, p string) error { return os.Remove(p) }, true, first.Rel},
		{"src-missing", func(g, p string) error { return os.RemoveAll(filepath.Join(g, "src")) }, true, first.Rel},
		{"wrong-content", func(g, p string) error { return os.WriteFile(p, []byte("x"), 0o644) }, true, first.Rel},
		{"is-a-directory", func(g, p string) error {
			return errors.Join(os.Remove(p), os.Mkdir(p, 0o755))
		}, false, "is a directory"},
		{"parent-is-a-file", func(g, p string) error {
			d := filepath.Dir(p)
			return errors.Join(os.RemoveAll(d), os.WriteFile(d, []byte("x"), 0o644))
		}, false, "not a directory"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := fakeGoroot(t, Fastpath)
			if err := c.prep(g, filepath.Join(g, "src", filepath.FromSlash(first.Rel))); err != nil {
				t.Fatal(err)
			}
			err := Check(g, "go1.99", Fastpath)
			if c.name == "intact" {
				if err != nil {
					t.Fatalf("Check on an intact GOROOT: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Check returned nil")
			}
			if got := errors.Is(err, ErrUnknownToolchain); got != c.unknown {
				t.Errorf("errors.Is(err, ErrUnknownToolchain) = %v, want %v: %v", got, c.unknown, err)
			}
			if got := strings.Contains(err.Error(), UnknownVersionPhrase); got != c.unknown {
				t.Errorf("error has UnknownVersionPhrase = %v, want %v: %v", got, c.unknown, err)
			}
			for _, w := range []string{c.text, "go1.99", "build without the " + Fastpath.Desc} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}
