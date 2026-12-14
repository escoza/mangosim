package compat

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// lastPwd is the last PWD= entry of env, "" when there is none: os/exec keeps
// the last duplicate of a variable, so the entry dirEnv appends is the one a
// go command reads even over a stale inherited PWD.
func lastPwd(env []string) string {
	var pwd string
	for _, e := range env {
		if strings.HasPrefix(e, "PWD=") {
			pwd = e
		}
	}
	return pwd
}

// mustGetwd is the absolute working directory of the test process.
func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

// TestDirEnv exercises dirEnv directly, over every input class: a relative dir
// with the working directory moved (the entry must come out absolute), ".",
// a ".." spelling (cleaned), a symlinked dir (kept under its link spelling,
// not resolved), a stale inherited PWD entry, and extra entries that must stay
// the last ones, in order. It changes the working directory and the
// environment of the process, so no row of it runs in parallel.
func TestDirEnv(t *testing.T) {
	tmp := t.TempDir() // absolute dir the dot-dot row hands over with a ".." in it
	real := filepath.Join(tmp, "real")
	link := filepath.Join(tmp, "link")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cases := []struct {
		name  string                    // subtest label
		dir   string                    // the dir argument dirEnv gets
		setup func(t *testing.T) string // environment or working-directory change before the call; returns the absolute directory the PWD entry must name
		extra []string                  // entries dirEnv appends after the PWD entry; nil = none
	}{
		{
			name: "relative dir",
			dir:  "sub",
			setup: func(t *testing.T) string {
				t.Chdir(t.TempDir())
				return filepath.Join(mustGetwd(t), "sub")
			},
		},
		{
			name: "dot",
			dir:  ".",
			setup: func(t *testing.T) string {
				t.Chdir(t.TempDir())
				return mustGetwd(t)
			},
		},
		{
			name:  "dot-dot cleaned",
			dir:   tmp + "/x/..",
			setup: func(t *testing.T) string { return filepath.Clean(tmp) },
		},
		{
			name: "stale inherited PWD",
			dir:  ".",
			setup: func(t *testing.T) string {
				t.Setenv("PWD", "/stale")
				return mustGetwd(t)
			},
		},
		{
			name: "symlinked dir",
			dir:  link,
			// the link spelling, not real: the go command must report module
			// paths matching overlay keys under a symlinked path
			setup: func(t *testing.T) string { return filepath.Clean(link) },
		},
		{
			name:  "two extra entries",
			dir:   tmp,
			extra: []string{"MANGOSIM_TEST_A=1", "MANGOSIM_TEST_B=2"},
			setup: func(t *testing.T) string { return filepath.Clean(tmp) },
		},
		{
			name:  "no extra",
			dir:   tmp,
			setup: func(t *testing.T) string { return filepath.Clean(tmp) },
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.setup(t)
			base := os.Environ() // what dirEnv must carry over unchanged, before its additions
			env := dirEnv(c.dir, c.extra...)
			if got := lastPwd(env); got != "PWD="+want || !filepath.IsAbs(strings.TrimPrefix(got, "PWD=")) {
				t.Errorf("last PWD entry = %q, want %q (absolute)", got, "PWD="+want)
			}
			tail := append([]string{"PWD=" + want}, c.extra...)
			if len(env) != len(base)+len(tail) {
				t.Fatalf("env len = %d, want %d (os.Environ() %d + tail %d)", len(env), len(base)+len(tail), len(base), len(tail))
			}
			if got := env[:len(base)]; !slices.Equal(got, base) {
				t.Errorf("env prefix = %q, want the inherited environment %q", got, base)
			}
			if got := env[len(env)-len(tail):]; !slices.Equal(got, tail) {
				t.Errorf("env tail = %q, want %q", got, tail)
			}
		})
	}
}
