package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/stdoverlay"
)

// A refusal of an unknown toolchain is followed by one line naming the Go
// versions the overlays know (hunt-fix I3); no other error, and no error, gets one.
func TestUnknownToolchainNote(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"sentinel", stdoverlay.ErrUnknownToolchain, true},
		{"wrapped", fmt.Errorf("go1.99: %w", stdoverlay.ErrUnknownToolchain), true},
		{"nil", nil, false},
		{"other", errors.New("go1.99: open x: permission denied"), false},
		{"not-exist", fs.ErrNotExist, false},
		{"text-only", errors.New(stdoverlay.UnknownVersionPhrase), false},
	} {
		got := unknownToolchainNote(c.err)
		if (got != "") != c.want {
			t.Errorf("%s: note %q, want a note: %v", c.name, got, c.want)
		}
		if c.want && (strings.Contains(got, "\n") || !strings.HasPrefix(got, "mangosim env: ")) {
			t.Errorf("%s: note %q is not one mangosim env line", c.name, got)
		}
		for _, v := range stdoverlay.KnownGoVersions() {
			if c.want && !strings.Contains(got, v) {
				t.Errorf("%s: note %q lacks %s", c.name, got, v)
			}
		}
	}
	if len(stdoverlay.KnownGoVersions()) == 0 {
		t.Error("no known Go versions")
	}
}

// mangosim env prints the note on stderr right after the refusal of an unknown
// toolchain, and no note after any other refusal (hunt-fix I3). A fake go
// reports a GOROOT lacking a pinned file, or having a directory in its place.
func TestEnvPrintsUnknownToolchainNote(t *testing.T) {
	rel := stdoverlay.Fastpath.Files[0].Rel
	for _, c := range []struct {
		name string
		prep func(p string) error // p is the pinned file in the fake GOROOT
		note bool
	}{
		{"file-missing", func(p string) error { return nil }, true},
		{"is-a-directory", func(p string) error { return os.MkdirAll(p, 0o755) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			goroot := t.TempDir()
			if err := c.prep(filepath.Join(goroot, "src", filepath.FromSlash(rel))); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			fake := fmt.Sprintf("#!/bin/sh\necho '{\"GOROOT\":%q,\"GOMODCACHE\":%q,\"GOVERSION\":\"go1.99\"}'\n", goroot, t.TempDir())
			if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			rc, _, se := runEnv(t, t.TempDir(), "-std", "fastpath", "-compat", "none")
			lines := strings.Split(strings.TrimSpace(se), "\n")
			if rc != 2 || !strings.HasPrefix(lines[0], "mangosim env: go1.99: ") {
				t.Fatalf("rc %d, stderr %q: want rc 2 and a go1.99 refusal first", rc, se)
			}
			want := []string{lines[0]}
			if c.note {
				want = append(want, unknownToolchainNote(stdoverlay.ErrUnknownToolchain))
			}
			if strings.Join(lines, "\n") != strings.Join(want, "\n") {
				t.Errorf("stderr lines %q, want %q", lines, want)
			}
		})
	}
}
