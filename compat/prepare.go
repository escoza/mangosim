package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Prep is what `mangosim build` does with compat for one module: the overlay it
// applies (if any), and what it could not apply and why. The zero Prep
// applies nothing and explains nothing.
type Prep struct {
	Build   Build     // Overlay and Modfile; empty if nothing is applied
	Applied []*Module // entries in the overlay
	Skipped []Skipped // entries that exist for other versions of a module in the build list
	Note    string    // why no overlay was made, when compat tried and could not
	// Workspace is the go.work that the build sets aside (Env gives
	// GOWORK=off) to apply the overlay, because the module's build list is
	// the same without it (workOff); "" = not in workspace mode, or nothing
	// applied.
	Workspace string
	Warn      []string // lines for the user: an entry not applied that may matter, or the go.work set aside; nil = none
}

// Env is the environment the go command needs with Flags: GOWORK=off when
// the overlay is applied by setting a go.work aside, else nothing.
func (p Prep) Env() []string {
	if p.Workspace == "" || p.Build.Overlay == "" {
		return nil
	}
	return []string{"GOWORK=off"}
}

// Flags are the go build flags that apply the overlay (none if there is none).
// Those of a PrepareGuest are for go build and go list only (see VirtualRoot).
func (p Prep) Flags() []string {
	if p.Build.Overlay == "" {
		return nil
	}
	// -mod=mod: the patched modules are replace targets of a modfile in
	// out, and a stale go.sum in the build must not stop a build that works
	// without us.
	// The price: an untidy go.mod can resolve versions that -compat=false
	// would refuse.
	if p.Build.Modfile == "" { // a vendor tree: the overlay edits its files in place
		return []string{"-overlay=" + p.Build.Overlay}
	}
	return []string{"-modfile=" + p.Build.Modfile, "-overlay=" + p.Build.Overlay, "-mod=mod"}
}

// Prepare resolves the build list of the module in dir (modfile, if not
// empty, instead of go.mod) and writes under out the overlay for every entry
// of Modules that applies to it. It never fails the build: whatever it cannot
// do (a workspace or vendor tree, an upstream file that no longer matches its
// pin, a version without an entry) is left in the Prep, so that the build
// goes on without the overlay and Explain can say why a package still fails.
// It does not touch the module's go.mod or go.sum.
//
// The overlay uses copies under out (see Write), so every go command can use
// the flags, go test and go vet included, and a binary built with them
// depends on out. PrepareGuest is the variant for a guest's go build.
func Prepare(goCmd, dir, modfile, out string) Prep {
	return Scope{}.Prepare(goCmd, dir, modfile, out)
}

// Scope is what the build compiles, as far as Prepare needs it to decide
// whether a go.work may be set aside (workOff): that check lists exactly
// the packages, and with the tags, of the build the flags are for. The zero
// Scope is ./... without -tags. The user's GOFLAGS (-tags included) are not
// part of it: the go command reads them in both the check and the build.
type Scope struct {
	Tags string   // the build's -tags value; "" = no -tags on its command line
	Pkgs []string // the build's package patterns, relative to dir; nil = ./...
}

// Prepare is the package's Prepare for a build of s.
func (s Scope) Prepare(goCmd, dir, modfile, out string) Prep {
	return prepare(goCmd, dir, modfile, Place{Out: out}, copies, s)
}

// PrepareAt is Prepare writing where at says, for a caller that renames
// at.Out to at.Final and at.ModOut to at.ModFinal once it returns: the Prep's
// flags, its overlay and its modfile name the final paths. With at.ModOut
// set and at.ModFinal under dir (the module root), the modfile's replace
// directives are relative to dir ("=> ./<ModFinal, relative>/mod/<module>@<version>"),
// which the go command resolves from the main module's root wherever the
// modfile is. With -trimpath a binary's build info records a replace as it
// is spelled, and the overlay's paths are not recorded, so a test binary
// built with these flags is the same for every checkout path and every
// at.Out, as long as ModFinal is the same path relative to dir. Otherwise
// the replaces are absolute, as Prepare's.
func PrepareAt(goCmd, dir, modfile string, at Place) Prep {
	return prepare(goCmd, dir, modfile, at, copies, Scope{})
}

// PrepareGuest is Prepare for a guest's `go build -trimpath` (mangosim build
// -o), in the layout of WriteGuest: the guest's bytes do not depend on out,
// on the checkout path or on the module cache location, and a module that
// the build list replaces with a directory by absolute path gets an overlay
// even when compat has no entry for any module. Only go build and go list
// can use its flags (see VirtualRoot).
func PrepareGuest(goCmd, dir, modfile, out string) Prep {
	return Scope{}.PrepareGuest(goCmd, dir, modfile, out)
}

// PrepareGuest is the package's PrepareGuest for a build of s.
func (s Scope) PrepareGuest(goCmd, dir, modfile, out string) Prep {
	return prepare(goCmd, dir, modfile, Place{Out: out}, virtual, s)
}

func prepare(goCmd, dir, modfile string, at Place, l layout, sc Scope) Prep {
	var p Prep
	var err error
	out := at.Out
	if dir, err = filepath.Abs(dir); err != nil {
		p.Note = err.Error()
		return p
	}
	if modfile == "" {
		modfile = filepath.Join(dir, "go.mod")
	} else if !filepath.IsAbs(modfile) {
		modfile = filepath.Join(dir, modfile)
	}
	goflags, gowork := goEnv(goCmd, dir)
	if vendorMode(dir, goflags) {
		return prepareVendor(goCmd, dir, at)
	}
	work := gowork != "" && gowork != "off"
	if work {
		p.Note = "workspace mode (" + gowork + "), which -modfile cannot be combined with"
	}
	// Work on copies: go list -m with -mod=mod may rewrite go.mod and go.sum.
	if err := os.MkdirAll(out, 0o755); err != nil {
		p.Note = err.Error()
		return p
	}
	base := filepath.Join(out, "base.mod")
	if err := copyFile(modfile, base); err != nil {
		p.Note = err.Error()
		return p
	}
	if err := copyFile(strings.TrimSuffix(modfile, ".mod")+".sum", filepath.Join(out, "base.sum")); err != nil && !os.IsNotExist(err) {
		p.Note = err.Error()
		return p
	}
	var env []string // for the go commands of resolve and writeFound
	if work {
		why, known, err := workOff(goCmd, dir, base, goflags, sc)
		if err != nil {
			why = err.Error()
		}
		if why != "" {
			p.Note += "; not set aside with GOWORK=off: " + why
			if known || err != nil {
				p.Warn = append(p.Warn, "compat: WARNING: overlays not applied: "+p.Note)
			}
			return p
		}
		env = []string{"GOWORK=off"}
	}
	found, skipped, dirs, err := resolve(goCmd, dir, base, false, env...)
	p.Skipped = skipped
	p.Warn = append(p.Warn, replaceWarnings(skipped)...)
	if err != nil {
		p.Note = err.Error()
		return p
	}
	// With no supported module, an absolute directory replace still gets a
	// guest overlay: its path would otherwise be in the binary (see
	// VirtualRoot). The copies layout leaves it as it is.
	if len(found) == 0 && (l != virtual || len(dirs) == 0) {
		return p
	}
	bd, err := writeFound(goCmd, dir, base, at, false, found, dirs, l)
	if err != nil {
		p.Note = err.Error()
		return p
	}
	p.Build = bd
	for m := range found {
		p.Applied = append(p.Applied, m)
	}
	sort.Slice(p.Applied, func(i, j int) bool { return p.Applied[i].Path < p.Applied[j].Path })
	if env != nil {
		p.Note, p.Workspace = "", gowork
		p.Warn = append(p.Warn, "compat: "+gowork+" set aside (GOWORK=off) to apply the overlays: this module's build list is the same without it")
	}
	return p
}

// replaceWarnings are the Warn lines of the entries that a replace directive
// keeps from applying: the module, the version the build list selects, the
// replacement and why no entry applies to it.
func replaceWarnings(skipped []Skipped) []string {
	var w []string
	for _, s := range skipped {
		if s.Target != "" {
			w = append(w, fmt.Sprintf("compat: WARNING: %s@%s is replaced by %s in go.mod and its overlay is not applied: %s", s.Path, s.Version, s.Target, s.Note))
		}
	}
	return w
}

// workOff says why the module in dir (with modfile) must not be built with
// GOWORK=off, or "" when it may. The check lists the build of sc (its
// package patterns and -tags, with the user's GOFLAGS, for wasip1) with the
// workspace, as the user's own go build would, and without it, as the
// overlay's build does (-mod=mod -modfile=modfile). GOWORK=off may be used
// when:
//   - every module that provides a package of the build (the patterns and
//     their dependencies, in either mode) resolves to the same source (the
//     same module version, replacement or directory) in both build lists;
//     a module in one list only fails this;
//   - the patterns match the same packages in both modes (all matches
//     every package of every workspace module with the go.work, only
//     those the module imports without it);
//   - every package of the patterns has the same DefaultGODEBUG in both
//     modes (in workspace mode the go.work's go and godebug lines set it,
//     without it the go.mod's);
//   - the go command picks the same toolchain.
//
// A module that provides no package of the build only takes part in
// version selection, whose outcome the comparison sees. The workspace
// listing drops -mod=mod from GOFLAGS, which workspace mode refuses (the
// census sets it); that changes no version a successful listing selects.
// known reports whether the workspace's build list has a module compat has
// an entry for, so that a refusal that costs nothing need not be shown.
func workOff(goCmd, dir, modfile, goflags string, sc Scope) (why string, known bool, err error) {
	var wsFlags []string
	for _, f := range strings.Fields(goflags) {
		if f != "-mod=mod" && f != "--mod=mod" {
			wsFlags = append(wsFlags, f)
		}
	}
	wsEnv := []string{"GOFLAGS=" + strings.Join(wsFlags, " ")}
	offEnv, offArgs := []string{"GOWORK=off"}, []string{"-mod=mod", "-modfile=" + modfile}
	var build []string // the -tags and package patterns of the build
	if sc.Tags != "" {
		build = append(build, "-tags="+sc.Tags)
	}
	if len(sc.Pkgs) == 0 {
		build = append(build, "./...")
	}
	build = append(build, sc.Pkgs...)
	run := func(env []string, args ...string) ([]byte, error) {
		cmd := exec.Command(goCmd, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil { // on one line, for Prep.Warn
			msg := strings.Join(strings.Fields(strings.ReplaceAll(stderr.String(), "\n", " | ")), " ")
			return nil, fmt.Errorf("go %s (%s): %v: %s", strings.Join(args[:2], " "), strings.Join(env, " "), err, strings.Trim(msg, " |"))
		}
		return out, nil
	}
	list := func(env []string, args ...string) (map[string]listed, error) {
		out, err := run(append(env, "GOOS=", "GOARCH="), append(append([]string{"list", "-m", "-json"}, args...), "all")...)
		if err != nil {
			return nil, err
		}
		ms := map[string]listed{}
		dec := json.NewDecoder(strings.NewReader(string(out)))
		for dec.More() {
			var m listed
			if err := dec.Decode(&m); err != nil {
				return nil, err
			}
			ms[m.Path] = m
		}
		return ms, nil
	}
	used := map[string]bool{}     // modules providing a package of the build, in either mode
	inModule := map[string]bool{} // packages of the patterns that a module provides (not std), in either mode
	// uses lists the build in one mode: the modules that provide its
	// packages into used, the DefaultGODEBUG of each package of the
	// patterns into godebug.
	uses := func(godebug map[string]string, env []string, args ...string) error {
		const format = "{{with .Module}}{{.Path}}{{end}}\t{{if not .DepOnly}}{{.ImportPath}}\t{{.DefaultGODEBUG}}{{end}}"
		out, err := run(append(env, "GOOS=wasip1", "GOARCH=wasm"), append(append([]string{"list", "-e", "-deps", "-f", format}, args...), build...)...)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Split(l, "\t")
			if f[0] != "" {
				used[f[0]] = true
			}
			if len(f) == 3 {
				godebug[f[1]] = f[2]
				if f[0] != "" {
					inModule[f[1]] = true
				}
			}
		}
		return nil
	}
	ws, err := list(wsEnv)
	if err != nil {
		return "", false, err
	}
	for p := range ws {
		if _, k, _ := lookup(p, ""); k {
			known = true
		}
	}
	off, err := list(offEnv, offArgs...)
	if err != nil {
		return "", known, err
	}
	wsDebug, offDebug := map[string]string{}, map[string]string{}
	if err := uses(wsDebug, wsEnv); err != nil {
		return "", known, err
	}
	if err := uses(offDebug, offEnv, offArgs...); err != nil {
		return "", known, err
	}
	for _, p := range slices.Sorted(maps.Keys(used)) {
		// a module absent from one list has the source "nothing", which no
		// listed module has
		if o, w := off[p], ws[p]; source(o) != source(w) {
			return fmt.Sprintf("%s would be %s instead of %s", p, source(o), source(w)), known, nil
		}
	}
	// The patterns must match the same packages in both modes: a pattern
	// whose meaning depends on the mode can match more packages of a
	// module that resolves the same (all matches every package of every
	// workspace module with the go.work, only those the module imports
	// without it). With the same packages from the same sources, the
	// dependencies are the same too.
	if ws, off := slices.Sorted(maps.Keys(wsDebug)), slices.Sorted(maps.Keys(offDebug)); !slices.Equal(ws, off) {
		counts := ""
		if len(ws) != len(off) { // equal counts of other packages would read as no difference
			counts = fmt.Sprintf(" (%d packages instead of %d)", len(off), len(ws))
		}
		return fmt.Sprintf("the patterns would match %s%s", onlyIn(ws, off, inModule), counts), known, nil
	}
	for _, p := range slices.Sorted(maps.Keys(wsDebug)) { // the same packages in both: checked just above
		if o, w := offDebug[p], wsDebug[p]; o != w {
			return fmt.Sprintf("the default GODEBUG of %s would be %q instead of %q (the go.work's go and godebug lines are not the go.mod's)", p, o, w), known, nil
		}
	}
	var vs [2]string
	for i, env := range [][]string{wsEnv, offEnv} {
		b, err := run(env, "env", "GOVERSION")
		if err != nil {
			return "", known, err
		}
		vs[i] = strings.TrimSpace(string(b))
	}
	if vs[0] != vs[1] {
		return fmt.Sprintf("the toolchain would be %s instead of %s", vs[1], vs[0]), known, nil
	}
	return "", known, nil
}

// onlyIn names a package of ws (the workspace listing) or off (the GOWORK=off
// one) that the other does not have: the first that a module provides
// (inModule), else the first at all (std, or a pattern's error entry); ws and
// off are sorted and not equal.
func onlyIn(ws, off []string, inModule map[string]bool) string {
	var diffs []string
	for _, p := range ws {
		if !slices.Contains(off, p) {
			diffs = append(diffs, p+" only with the go.work")
		}
	}
	for _, p := range off {
		if !slices.Contains(ws, p) {
			diffs = append(diffs, p+" only without it")
		}
	}
	for _, d := range diffs {
		if inModule[strings.Fields(d)[0]] {
			return d
		}
	}
	if len(diffs) > 0 {
		return diffs[0]
	}
	return "other packages"
}

// source is where the build takes module m from: a directory (a workspace
// module, or a replace by a directory) or a module version (the replacement's,
// if any).
func source(m listed) string {
	switch {
	case m.Path == "":
		return "nothing (not in the build list)"
	case m.Main:
		return "directory " + filepath.Clean(m.Dir)
	case m.Replace == nil:
		return m.Path + "@" + m.Version
	case m.Replace.Version == "":
		d := m.Replace.Dir
		if d == "" { // not on disk: compare the spelling, which fails closed
			d = m.Replace.Path
		}
		return "directory " + filepath.Clean(d)
	}
	return m.Replace.Path + "@" + m.Replace.Version
}

// under reports whether package pkg is in module path mod.
func under(pkg, mod string) bool {
	return pkg == mod || strings.HasPrefix(pkg, mod+"/")
}

// Explain says what compat knows about a package that fails to build, or ""
// if it knows nothing: the overlay entry that covers its module (applied, so
// the failure is something it does not fix; or not applied, and why), or the
// versions an entry exists for.
func (p Prep) Explain(pkg string) string {
	for _, m := range p.Applied {
		if under(pkg, m.Path) {
			return fmt.Sprintf("compat: the overlay for %s@%s is applied (%s) and this package still fails", m.Path, m.Version, m.Kind)
		}
	}
	for _, s := range p.Skipped {
		if under(pkg, s.Path) && s.Target != "" {
			return fmt.Sprintf("compat: %s is replaced by %s in go.mod; overlay not applied", s.Path, s.Target)
		}
		if under(pkg, s.Path) && s.Note != "" {
			return fmt.Sprintf("compat: the overlay for %s does not apply to the %s this build uses; overlay not applied: %s", s.Path, s.Version, s.Note)
		}
		if under(pkg, s.Path) && s.Main {
			return fmt.Sprintf("compat: %s is the module being built, not a dependency; its overlay entries (%s) patch it only as a dependency of another module", s.Path, s.Supported)
		}
		if under(pkg, s.Path) {
			return fmt.Sprintf("compat: %s has an overlay entry for %s only, not for the %s this build uses; add the entry for that version (go.escoza.com/mangosim/compat/X7.md)", s.Path, s.Supported, s.Version)
		}
	}
	for i := range Modules {
		m := &Modules[i]
		if under(pkg, m.Path) {
			why := p.Note
			if why == "" {
				why = "mangosim build did not apply it"
			}
			return fmt.Sprintf("compat: an overlay entry for %s exists (%s) but was not applied: %s", m.Path, supported(m.Path), why)
		}
	}
	return ""
}

// MergeOverlays writes the union of go build overlay files to out. A file
// replaced by two of them is an error.
func MergeOverlays(out string, in ...string) error {
	all := map[string]string{}
	for _, f := range in {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var o struct {
			Replace map[string]string // go build -overlay JSON: original file path -> replacement file path
		}
		if err := json.Unmarshal(b, &o); err != nil {
			return fmt.Errorf("%s: %v", f, err)
		}
		for k, v := range o.Replace {
			if old, ok := all[k]; ok && old != v {
				return fmt.Errorf("overlay conflict on %s: %s and %s", k, old, v)
			}
			all[k] = v
		}
	}
	b, err := json.MarshalIndent(struct {
		Replace map[string]string // go build -overlay JSON: original file path -> replacement file path
	}{all}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, b, 0o644)
}

// goEnv returns GOFLAGS and GOWORK as the go command in dir sees them.
func goEnv(goCmd, dir string) (goflags, gowork string) {
	c := exec.Command(goCmd, "env", "GOFLAGS", "GOWORK")
	c.Dir = dir
	b, err := c.Output()
	if err != nil {
		return "", ""
	}
	ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(ls) > 0 {
		goflags = strings.TrimSpace(ls[0])
	}
	if len(ls) > 1 {
		gowork = strings.TrimSpace(ls[1])
	}
	return goflags, gowork
}

// vendorMode reports whether the go command builds dir from its vendor
// directory: it has one, and -mod says nothing else (the default) or vendor.
func vendorMode(dir, goflags string) bool {
	if _, err := os.Stat(filepath.Join(dir, "vendor", "modules.txt")); err != nil {
		return false
	}
	mod := ""
	for _, f := range strings.Fields(goflags) {
		if strings.HasPrefix(f, "-mod=") {
			mod = strings.TrimPrefix(f, "-mod=")
		}
	}
	return mod == "" || mod == "vendor"
}

// prepareVendor is Prepare for a vendor tree: the go command ignores -modfile
// there, but it does let an overlay edit the vendored files, which are not in
// the module cache. The versions come from vendor/modules.txt, and the
// pins are checked against the vendored bytes as against the cache's. An
// entry's files in a package directory the vendor tree lacks are dropped
// (vendoredPart), and an entry left with none is Skipped.
func prepareVendor(goCmd, dir string, at Place) Prep {
	var p Prep
	out := at.Out
	b, err := os.ReadFile(filepath.Join(dir, "vendor", "modules.txt"))
	if err != nil {
		p.Note = err.Error()
		return p
	}
	found := map[*Module]string{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || f[0] != "#" { // "# path version", or "# path [version] => replacement [version]"
			continue
		}
		var m *Module
		var known bool
		if i := slices.Index(f, "=>"); i >= 0 {
			// the vendor tree holds the replacement's files under the
			// module's own path, so the same rule as resolve's applies
			path, ver, rpath, rver, ok := vendorReplace(f[1:i], f[i+1:])
			if !ok {
				continue
			}
			if _, known, _ = lookup(path, ""); !known {
				continue
			}
			var why string
			if m, why, err = replacedBy(path, ver, rpath, rver); err != nil {
				p.Note = err.Error()
				return p
			}
			if m == nil {
				target := rpath
				if rver != "" {
					target += "@" + rver
				}
				p.Skipped = append(p.Skipped, Skipped{Path: path, Version: ver, Supported: supported(path), Target: target, Note: why})
				continue
			}
			f = []string{"#", path, rver}
		} else if len(f) != 3 {
			continue
		} else if m, known, err = lookup(f[1], f[2]); err != nil {
			p.Note = err.Error()
			return p
		}
		switch {
		case m != nil:
			md := filepath.Join(dir, "vendor", filepath.FromSlash(m.Path))
			if why := m.guard(md); why != "" {
				p.Skipped = append(p.Skipped, Skipped{Path: f[1], Version: f[2], Supported: supported(f[1]), Note: why})
				continue
			}
			if m = vendoredPart(m, md); m == nil {
				p.Skipped = append(p.Skipped, Skipped{Path: f[1], Version: f[2], Supported: supported(f[1]), Note: f[1] + "@" + f[2] + " not vendored: the vendor tree has no directory of the entry's files (go mod vendor leaves out the packages nothing imports)"})
				continue
			}
			found[m] = md
		case known:
			p.Skipped = append(p.Skipped, Skipped{Path: f[1], Version: f[2], Supported: supported(f[1])})
		}
	}
	p.Warn = replaceWarnings(p.Skipped)
	if len(found) == 0 {
		return p
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		p.Note = err.Error()
		return p
	}
	bd, err := writeFound(goCmd, dir, "", at, false, found, nil, vendored)
	if err != nil {
		p.Note = err.Error()
		return p
	}
	p.Build = bd
	for m := range found {
		p.Applied = append(p.Applied, m)
	}
	sort.Slice(p.Applied, func(i, j int) bool { return p.Applied[i].Path < p.Applied[j].Path })
	return p
}

// vendoredPart is m without the files whose directory is absent from md, the
// module's vendor directory: go mod vendor leaves out the packages nothing
// imports, and nothing compiles a file of a package that is not there, so
// there is nothing to patch or pin. Only a directory that does not exist
// counts: a missing file in a directory that exists, or a directory that
// cannot be read, stays writeFound's error. It is m when no file is dropped,
// nil when every file is (an entry with no files is kept), else a copy.
func vendoredPart(m *Module, md string) *Module {
	absent := func(rel string) bool {
		_, err := os.Stat(filepath.Dir(filepath.Join(md, filepath.FromSlash(rel))))
		return errors.Is(err, fs.ErrNotExist)
	}
	c := *m
	c.Add = slices.DeleteFunc(slices.Clone(m.Add), absent)
	c.Pin, c.Replace, c.Retag = present(m.Pin, absent), present(m.Replace, absent), present(m.Retag, absent)
	all := len(m.Add) + len(m.Pin) + len(m.Replace) + len(m.Retag)
	switch kept := len(c.Add) + len(c.Pin) + len(c.Replace) + len(c.Retag); {
	case kept == all:
		return m
	case kept == 0:
		return nil
	}
	return &c
}

// present is files without the paths absent says are absent; nil stays nil.
func present[V any](files map[string]V, absent func(string) bool) map[string]V {
	c := maps.Clone(files)
	maps.DeleteFunc(c, func(rel string, _ V) bool { return absent(rel) })
	return c
}

// vendorReplace parses the two sides of a vendor/modules.txt module line
// with a replacement ("# path version => replacement [version]"); ok is
// false for any other shape, such as the list of the go.mod's replace
// directives at the end ("# path => replacement version", no version on
// the left).
func vendorReplace(left, right []string) (path, version, rpath, rversion string, ok bool) {
	if len(left) != 2 || len(right) < 1 || len(right) > 2 {
		return "", "", "", "", false
	}
	path, version, rpath = left[0], left[1], right[0]
	if len(right) == 2 {
		rversion = right[1]
	}
	return path, version, rpath, rversion, true
}
