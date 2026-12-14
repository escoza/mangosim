package compat

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSameSource exercises sameSource and sourceDir directly over every input
// class: identical spellings, symlinks in either argument position, distinct
// directories, dangling symlinks, symlink loops, nonexistent paths, empty
// Replace.Dir fallbacks, and version/missing modules.
func TestSameSource(t *testing.T) {
	tmp := t.TempDir()
	realA := filepath.Join(tmp, "realA")
	realB := filepath.Join(tmp, "realB")
	for _, d := range []string{realA, realB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkA := filepath.Join(tmp, "linkA")
	linkA2 := filepath.Join(tmp, "linkA2")
	linkB := filepath.Join(tmp, "linkB")
	dangling := filepath.Join(tmp, "dangling")
	loopA := filepath.Join(tmp, "loopA")
	loopB := filepath.Join(tmp, "loopB")
	missingA := filepath.Join(tmp, "missingA")
	missingB := filepath.Join(tmp, "missingB")
	for link, target := range map[string]string{
		linkA:    realA,
		linkA2:   realA,
		linkB:    realB,
		dangling: filepath.Join(tmp, "no-such-dir"),
		loopA:    loopB,
		loopB:    loopA,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}

	mainMod := func(dir string) listed { return listed{Path: "example.com/m", Dir: dir, Main: true} }
	replDir := func(dir, path string) listed {
		return listed{Path: "example.com/m", Version: "v0.0.0", Replace: &listed{Path: path, Dir: dir}}
	}
	verMod := func(v string) listed { return listed{Path: "example.com/m", Version: v} }

	cases := []struct {
		name string // subtest label
		a, b listed // modules to compare
		want bool   // expected sameSource(a, b) result
	}{
		{"same spelling", mainMod(realA), mainMod(realA), true},
		{"symlink a to real b", replDir(linkA, "../linkA"), mainMod(realA), true},
		{"real a to symlink b", mainMod(realA), replDir(linkA, "../linkA"), true},
		{"two symlinks to same dir", replDir(linkA, ""), replDir(linkA2, ""), true},
		{"distinct dirs", mainMod(realA), mainMod(realB), false},
		{"symlink to distinct dir", replDir(linkB, ""), mainMod(realA), false},
		{"dangling vs real", replDir(dangling, ""), mainMod(realA), false},
		{"real vs dangling", mainMod(realA), replDir(dangling, ""), false},
		{"loop vs real dir", replDir(loopA, ""), mainMod(realA), false},
		{"real dir vs loop", mainMod(realA), replDir(loopA, ""), false},
		{"loop vs other loop link", replDir(loopA, ""), replDir(loopB, ""), false},
		{"loop vs dangling", replDir(loopA, ""), replDir(dangling, ""), false},
		{"two distinct missing paths", replDir(missingA, ""), replDir(missingB, ""), false},
		{"identical missing path", replDir(missingA, ""), replDir(missingA, ""), true},
		{"empty Dir fallback same Path", replDir("", "../foo"), replDir("", "../foo"), true},
		{"empty Dir fallback different Path", replDir("", "../foo"), replDir("", "../bar"), false},
		{"directory vs version", mainMod(realA), verMod("v1.0.0"), false},
		{"missing module vs directory", listed{}, mainMod(realA), false},
		{"same version", verMod("v1.0.0"), verMod("v1.0.0"), true},
		{"different version", verMod("v1.0.0"), verMod("v1.1.0"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sameSource(c.a, c.b); got != c.want {
				t.Errorf("sameSource(%+v, %+v) = %v, want %v", c.a, c.b, got, c.want)
			}
		})
	}
}
