package compat

import (
	"regexp"
	"testing"
	"testing/fstest"
)

// SourcesHash and KeyFormat are cache-key parts (cmd/mangosim/env_compat.go): a
// hash that stays put when an overlay file or an entry changes would serve a
// stale overlay. SPEC.md invariant 10 names these tests.

func TestKeyFormat(t *testing.T) {
	// Bumped by hand when the writer code changes; a test cannot know when,
	// but it can refuse an empty or unversioned value, which would make every
	// cache key equal across writer changes.
	if !regexp.MustCompile(`^compat-[0-9]+$`).MatchString(KeyFormat) {
		t.Fatalf("KeyFormat = %q, want compat-<n>", KeyFormat)
	}
}

func TestSourcesHashStable(t *testing.T) {
	a, b := SourcesHash(), SourcesHash()
	if a != b {
		t.Fatalf("two calls differ: %s %s", a, b)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(a) {
		t.Fatalf("not a sha256 hex: %q", a)
	}
}

// The same extra overlay files give the same hash; a changed byte, an added
// file or a renamed file gives another. Each hash is taken in its own subtest
// so WithOverlayFiles is undone before the next case: overrides must not stack.
func TestSourcesHashTracksOverlay(t *testing.T) {
	const p = "_overlay/example.com/m@v1.0.0/x.go"
	src := []byte("package m\n")
	hash := func(extra fstest.MapFS) (h string) {
		t.Run("hash", func(t *testing.T) {
			WithOverlayFiles(t, extra)
			h = SourcesHash()
		})
		return h
	}
	base := hash(fstest.MapFS{p: {Data: src}})
	if again := hash(fstest.MapFS{p: {Data: src}}); again != base {
		t.Fatalf("same overlay source, different hash: %s %s", base, again)
	}
	cases := []struct {
		name  string
		extra fstest.MapFS
	}{
		{"changed byte", fstest.MapFS{p: {Data: []byte("package n\n")}}},
		{"appended byte", fstest.MapFS{p: {Data: []byte("package m\n\n")}}},
		{"added file", fstest.MapFS{p: {Data: src}, p + "2": {Data: src}}},
		{"renamed file", fstest.MapFS{"_overlay/example.com/m@v1.0.0/y.go": {Data: src}}},
		{"empty overlay", fstest.MapFS{}},
		{"other module", fstest.MapFS{"_overlay/example.com/o@v1.0.0/x.go": {Data: src}}},
		{"other directory", fstest.MapFS{"_overlay/example.com/m@v1.0.1/x.go": {Data: src}}},
	}
	for _, c := range cases {
		if got := hash(c.extra); got == base {
			t.Errorf("%s: hash did not change", c.name)
		}
	}
}

// The embedded tree is part of the hash even when extra files are present: an
// extra file adds to it rather than replacing it.
func TestSourcesHashSeesEmbeddedWithExtra(t *testing.T) {
	var none, withExtra string
	t.Run("none", func(t *testing.T) {
		WithOverlayFiles(t, fstest.MapFS{})
		none = SourcesHash()
	})
	t.Run("extra", func(t *testing.T) {
		WithOverlayFiles(t, fstest.MapFS{"_overlay/example.com/m@v1.0.0/x.go": {Data: []byte("package m\n")}})
		withExtra = SourcesHash()
	})
	if none == withExtra {
		t.Fatal("an extra file did not change the hash")
	}
	if none != SourcesHash() {
		t.Fatal("hash with an empty extra differs from the hash with none: cleanup leaked")
	}
}

// A change to an entry of Modules (a pin, a version, a kind) changes the hash,
// and putting it back restores it.
func TestSourcesHashTracksEntries(t *testing.T) {
	if len(Modules) == 0 {
		t.Skip("no entries")
	}
	orig := SourcesHash()
	m := &Modules[0]
	for name, mut := range map[string]func(){
		"version": func() { m.Version += "x" },
		"kind":    func() { m.Kind += "x" },
		"share":   func() { m.Share += "x" },
		"any":     func() { m.AnyVersion = !m.AnyVersion },
	} {
		saved := *m
		mut()
		if got := SourcesHash(); got == orig {
			t.Errorf("%s: hash did not change", name)
		}
		*m = saved
		if got := SourcesHash(); got != orig {
			t.Errorf("%s: hash not restored after undoing the change", name)
		}
	}
}
