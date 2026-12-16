package compat

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// dirReplaced resolves a replacement the go command names by a relative path
// with no directory of its own (Dir empty) against the module's directory:
// the directory is found, checked as any other and overlaid in place.
func TestDirReplacedResolvesRelativePath(t *testing.T) {
	body := "package lib\n\nconst L = 1\n"
	sum := sha256.Sum256([]byte(body))
	saved := Modules
	t.Cleanup(func() { Modules = saved })
	Modules = []Module{{Path: "example.com/lib", Version: "v1.0.0", Kind: "stub", Note: "test entry", Census: []string{"example/lib"},
		Replace: map[string]string{"lock.go": hex.EncodeToString(sum[:])}}}
	root := t.TempDir()
	for name, content := range map[string]string{"lib/go.mod": "module example.com/lib\n\ngo 1.24\n", "lib/lock.go": body} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := filepath.Join(root, "app") // the module the directive is in; ../lib is relative to it
	e, rDir, why := dirReplaced("go", app, &listed{Path: "example.com/lib", Version: "v1.0.0", Replace: &listed{Path: "../lib"}}, Settings{})
	want := filepath.Join(root, "lib")
	if e == nil || why != "" || rDir != want || e.dir == nil || e.dir.dir != want || e.dir.target != "../lib" || e.required != "v1.0.0" {
		t.Fatalf("dirReplaced: entry %v, dir %q, why %q; want the v1.0.0 entry in place on %q", e, rDir, why, want)
	}
}
