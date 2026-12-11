package compat

import (
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Settings are the parts of a build's command line that compat reads when it
// decides which files the go command compiles and which overlays a cache entry
// may be reused for: the -tags in effect, the -mod in effect, and GOFLAGS as
// the go command sees it. One value, so that a caller computing a cache key
// covers all of them (a bare -tags string threaded by hand was left out of the
// key once, and a warm run then reused an overlay a cold run with other tags
// refused).
type Settings struct {
	Tags    string // the -tags in effect: the caller's own, else GOFLAGS'
	Mod     string // the -mod in effect: "mod", "vendor", "readonly", or "" when unset
	GOFLAGS string // GOFLAGS as the go command sees it
}

// Guard is the AnyVersion check of an entry on the module directory dir of
// the version the build list resolved to, for a build with these settings (the
// go command reads the -tags when it picks the files of a package, so the
// guard must see the same ones). It returns why the overlay does not apply
// there, "" when it does.
type Guard func(moduleDir string, s Settings) (reason string)

// guard runs m's Guard on the module directory dir: why the entry must not be
// applied there, or "". An AnyVersion entry without a guard is never applied.
func (m *Module) guard(dir string, s Settings) string {
	if !m.AnyVersion {
		return ""
	}
	if m.Guard == nil {
		return "guard: the any-version entry has no guard"
	}
	return m.Guard(dir, s)
}

// NoWasip1Files is a Guard for an entry that adds the wasip1 files of the
// package in the module's subdirectory sub ("unix" for golang.org/x/sys),
// and so relies on upstream having none. It fails, naming the file, if the
// go command would build a Go file of sub for GOOS=wasip1 GOARCH=wasm (name
// suffix and //go:build or // +build lines evaluated by go/build, cgo off,
// the release tags of this binary's Go), unless the file's base name is in
// allow; if go/build cannot read or parse a file (the guard fails closed);
// and if sub is not a directory. It reads only the directory and the files'
// headers.
//
// allow lists upstream files that build for wasip1 but declare nothing the
// overlay does. x/sys/unix has had one since 2024 (v0.31.0 through v0.49.0):
// vgetrandom_unsupported.go, "!linux || !go1.24", whose one unexported
// function the overlay must not declare. A file that is not in allow and
// builds for wasip1, for instance a future "!linux" one, makes the entry
// skipped, with its name in the note, instead of a build that fails on a
// duplicate declaration.
func NoWasip1Files(sub string, allow ...string) Guard {
	return func(moduleDir string, s Settings) string {
		d := filepath.Join(moduleDir, filepath.FromSlash(sub))
		ents, err := os.ReadDir(d)
		if err != nil {
			return fmt.Sprintf("guard: no %s/ directory in the module (%v)", sub, err)
		}
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "wasip1", "wasm", false
		ctx.BuildTags = buildTags(s.Tags)
		for _, e := range ents {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") {
				continue
			}
			rel := sub + "/" + name
			ok, err := ctx.MatchFile(d, name)
			if err != nil {
				return fmt.Sprintf("guard: cannot tell whether upstream %s builds for wasip1: %v", rel, err)
			}
			if ok && !slices.Contains(allow, name) {
				return fmt.Sprintf("guard: upstream %s builds for wasip1; the overlay assumes %s/ has no such file", rel, sub)
			}
		}
		return ""
	}
}
