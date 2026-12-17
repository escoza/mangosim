package compat

// The second way of reading a build list, when `go list -m all` cannot: from
// the packages the build needs. Offline, the cache of a build and its tests
// often has the go.mod of no module that only the module graph names, although
// the build needs none of them (the go command reads none of an imported
// go 1.17+ dependency's requirements that nothing imports; go list -m all
// reads all of them). What a needed package comes from is what the build can
// be about: a module that no needed package comes from cannot matter to it.

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// pkgTemplate is the one line listPkgs reads per package: the import path,
// then the module the go command places it in (path, version, directory,
// main), then the replacement (path, version, directory) when the build list
// replaces that module, then the load error when there is one. A package of
// no module (standard library, or one the go command cannot place) has empty
// module fields; the line is then three fields long.
const pkgTemplate = "{{.ImportPath}}\t{{if .Module}}{{.Module.Path}}\t{{.Module.Version}}\t{{.Module.Dir}}\t{{.Module.Main}}{{if .Module.Replace}}\t{{.Module.Replace.Path}}\t{{.Module.Replace.Version}}\t{{.Module.Replace.Dir}}{{end}}{{end}}\t{{if .Error}}{{.Error.Err}}{{end}}"

// listPkgs reads the build list the second way: `go list -deps -test -e` over
// the patterns of sc (./... when it has none), for wasip1 and for the platform
// the go command picks itself, with the same -modfile, -tags and environment
// the build uses (env carries GOWORK=off when the workspace is set aside). It
// returns what listAll returns, in listAll's order (the main module first,
// then the others in path order).
//
// The listing of the wasip1 build decides whether the way can be trusted at
// all: a package of that build that does not read and whose module the go
// command cannot place in a downloaded module (the module is not in the
// cache, or the module graph is broken, as for a replaced directory with no
// go.mod) is an error, because the overlay would be written from an
// incomplete view of the build. A package that does not read but whose
// module is on disk (upstream's files do not build for wasip1, which is what
// the overlay is for) is what the way exists for. The native listing only
// adds modules: a package there that does not read is left out, so a
// package of the build that is broken on the native platform alone does not
// cost the wasip1 build its overlay.
func listPkgs(goCmd, dir, modfile string, sc Scope, env []string) ([]listed, []dirRepl, error) {
	base := []string{"list", "-deps", "-test", "-e", "-f", pkgTemplate}
	if modfile != "" {
		base = append(base, "-modfile="+modfile)
	}
	if sc.Tags != "" {
		base = append(base, "-tags="+sc.Tags)
	}
	base = append(base, sc.patterns()...)
	mods := map[string]listed{}
	for _, plat := range []struct {
		goos, goarch string // the platform to list for; empty = the go command's own
		fatal        bool   // a package whose module does not read fails the whole way
	}{
		{"wasip1", "wasm", true},
		{"", "", false},
	} {
		cmd := exec.Command(goCmd, base...)
		cmd.Dir = dir
		cmd.Env = dirEnv(dir, "GOOS="+plat.goos, "GOARCH="+plat.goarch, "GOFLAGS=-mod=mod")
		cmd.Env = append(cmd.Env, env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, nil, fmt.Errorf("go list -deps: %v: %s", err, firstLine(stderr.String()))
		}
		if err := readPkgs(out, plat.fatal, mods); err != nil {
			return nil, nil, err
		}
	}
	ms := make([]listed, 0, len(mods))
	var dirs []dirRepl
	for _, m := range mods {
		if r := m.Replace; r != nil && r.Version == "" && filepath.IsAbs(r.Path) && !m.Main {
			d := r.Dir
			if d == "" {
				d = r.Path
			}
			dirs = append(dirs, dirRepl{Path: m.Path, Version: m.Version, Dir: d})
		}
		ms = append(ms, m)
	}
	// the order listAll's output has: the main module first, then the build
	// list in path order
	sort.Slice(ms, func(i, j int) bool {
		if ms[i].Main != ms[j].Main {
			return ms[i].Main
		}
		return ms[i].Path < ms[j].Path
	})
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Path < dirs[j].Path })
	return ms, dirs, nil
}

// PkgMod is one module of the build list the second way read, as a cache key
// names it: its path and version, and the replacement's path and version when
// the build list replaces the module. No directory: a module cache or checkout
// path is absolute, and the same build list must name the same key on every
// machine. The zero value is not a module; callers take a listing's slice.
type PkgMod struct {
	Path           string // the module path the listing placed the package in
	Version        string // the version in the build list; "" for the main module
	ReplacePath    string // the replacement's path, "" when nothing replaces the module
	ReplaceVersion string // the replacement's version, "" for a directory replacement
}

// PkgsMods reads the build list as resolve does, for a caller that keys a
// cache on it: nil when `go list -m all` reads it, else the modules the second
// way (listPkgs) finds, the main module first and the others in path order.
// Those are the ones the build's imports need, which no other key input
// covers, and the two ways can find different modules, so a result of one way
// must not stand in for the other's. The error, when neither way reads the
// build list, is the one Prepare puts in its Note. env is the caller's extra
// environment (GOWORK=off when the workspace is set aside); the platforms of
// the listings are listPkgs' own. A vendored build has no build list to read:
// Prepare takes its modules from vendor/modules.txt.
func PkgsMods(goCmd, dir, modfile string, sc Scope, env ...string) ([]PkgMod, error) {
	_, _, _, err := listAll(goCmd, dir, modfile, append(dirEnv(dir, "GOOS=", "GOARCH=", "GOFLAGS=-mod=mod"), env...))
	if err == nil {
		return nil, nil
	}
	ms, _, perr := listPkgs(goCmd, dir, modfile, sc, env)
	if perr != nil {
		return nil, bothWaysFail(err, perr)
	}
	mods := make([]PkgMod, len(ms))
	for i, m := range ms {
		mods[i] = PkgMod{Path: m.Path, Version: m.Version}
		if m.Replace != nil {
			mods[i].ReplacePath, mods[i].ReplaceVersion = m.Replace.Path, m.Replace.Version
		}
	}
	return mods, nil
}

// readPkgs folds one platform's listing into mods, keyed by module path. A
// module listed twice with two different sources is an error: the build list
// gives a module one version and one directory, and a key or an overlay made
// from a disagreement would be for neither.
func readPkgs(out []byte, fatal bool, mods map[string]listed) error {
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 3 && len(f) != 6 && len(f) != 9 {
			return fmt.Errorf("go list -deps: unexpected line %q", line)
		}
		pkg, why := f[0], f[len(f)-1]
		if why != "" && fatal && (f[1] == "" || f[3] == "") {
			return fmt.Errorf("go list -deps: the build needs %s, whose module the go command does not read (%s)", pkg, why)
		}
		if f[1] == "" {
			continue
		}
		m := listed{Path: f[1], Version: f[2], Dir: f[3], Main: f[4] == "true"}
		if len(f) == 9 {
			m.Replace = &listed{Path: f[5], Version: f[6], Dir: f[7]}
		}
		if old, ok := mods[m.Path]; ok && !sameListed(old, m) {
			return fmt.Errorf("go list -deps: %s is listed twice with different sources: %s and %s", m.Path, source(old), source(m))
		}
		mods[m.Path] = m
	}
	return nil
}

// sameListed reports whether a and b name the same module source: the same
// version, replacement and directory. One module of one build list cannot
// have two.
func sameListed(a, b listed) bool {
	return a.Version == b.Version && a.Dir == b.Dir && a.Main == b.Main &&
		((a.Replace == nil) == (b.Replace == nil)) &&
		(a.Replace == nil || (a.Replace.Path == b.Replace.Path && a.Replace.Version == b.Replace.Version && a.Replace.Dir == b.Replace.Dir))
}

// firstLine is the first line of s, for an error message that names one thing:
// a go command's stderr starts with the first thing that went wrong.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return s
}

// firstReason is the first line of a failed go command's stderr, or of the
// error when there is none (the command did not start): one line, for the
// note and the error that say which of the two ways failed and why.
func firstReason(stderr string, err error) string {
	if s := firstLine(stderr); s != "" {
		return s
	}
	return firstLine(err.Error())
}

// bothWaysFail is the error when a build list cannot be read either way: the
// first line of each failure and the way out. The build the overlay was for
// goes on without it, as with any other Note of Prepare.
func bothWaysFail(err1, err2 error) error {
	return fmt.Errorf("%s; the packages the build needs do not read either: %s; run go mod download (or go mod vendor) once where there is a network and eval again",
		firstLine(err1.Error()), firstLine(err2.Error()))
}

// pkgsNote is the one-line note that says the second way was used and why.
const pkgsNote = "read the modules from the packages the build needs, because go list -m all failed: "
