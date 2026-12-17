package compat

import (
	"bytes"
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

	"go.escoza.com/mangosim/internal/goflags"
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
	// MainOverlay is the compat overlay applied to the module under test (the
	// module whose packages are built), through -overlay only: no file of it
	// is changed on disk. nil = none applied, because compat has no entry for
	// the module or its structural check failed (Skipped says why).
	MainOverlay *MainOverlay
	// DirOverlays are the compat overlays applied in place, through -overlay
	// only, to directories that replace directives swap dependencies for
	// whose files are a version an entry covers (dirReplaced); nil = none.
	// Sorted by Path.
	DirOverlays []DirOverlay
	// List is why the build list was read from the packages the build needs
	// (`go list -m all` failed, so resolve took the modules from the listing
	// of the build's own packages), as one line without the "compat: " prefix;
	// "" = `go list -m all` read it, which is every build whose module cache
	// has the go.mod of every module the graph names. The same line is in Warn.
	List string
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
	if p.Build.Modfile == "" { // a vendor tree, or only the module under test: the overlay edits files in place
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

// patterns is the package patterns of the build s is: Pkgs, or ./... when it
// has none. They are what workOff lists and what the second way of reading a
// build list (listPkgs) takes the modules of the build from.
func (s Scope) patterns() []string {
	if len(s.Pkgs) == 0 {
		return []string{"./..."}
	}
	return s.Pkgs
}

// Prepare is the package's Prepare for a build of s.
func (s Scope) Prepare(goCmd, dir, modfile, out string) Prep {
	return prepare(goCmd, dir, modfile, Place{Out: out}, copies, s)
}

// tags is the -tags of the build s is: its own when it has any (the go
// command's command line wins over GOFLAGS), else the -tags of the caller's
// GOFLAGS as the go command reads them there.
func (s Scope) tags(gf string) string {
	if s.Tags != "" {
		return s.Tags
	}
	tags, _ := goflags.Value(gf, "tags")
	return tags
}

// PrepareAt is s's Prepare writing where at says, for a caller that renames
// at.Out to at.Final and at.ModOut to at.ModFinal once it returns: the Prep's
// flags, its overlay and its modfile name the final paths. With at.ModOut
// set and at.ModFinal under dir (the module root), the modfile's replace
// directives are relative to dir ("=> ./<ModFinal, relative>/mod/<module>@<version>"),
// which the go command resolves from the main module's root wherever the
// modfile is. With -trimpath a binary's build info records a replace as it
// is spelled, and the overlay's paths are not recorded, so a test binary
// built with these flags is the same for every checkout path and every
// at.Out, as long as ModFinal is the same path relative to dir. Otherwise
// the replaces are absolute, as Prepare's. mangosim env builds every overlay
// through it, and mangosim check passes its -tags here, as mangosim build
// passes its Scope to Prepare.
func (s Scope) PrepareAt(goCmd, dir, modfile string, at Place) Prep {
	return prepare(goCmd, dir, modfile, at, copies, s)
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

// CheckWorkspace runs the workspace set-aside proof (workOff) for a build of s
// in dir with modfile ("" = go.mod), without writing an overlay. Outside
// workspace mode, or when the module builds the same with GOWORK=off, it
// returns "". Otherwise it returns the refusal note Prepare puts in Prep.Note.
// It copies modfile and its .sum to a temporary directory so go list -m
// -mod=mod never edits the caller's files, and fails closed if go env fails.
func (s Scope) CheckWorkspace(goCmd, dir, modfile string) string {
	var err error
	if dir, err = filepath.Abs(dir); err != nil {
		return err.Error()
	}
	if modfile == "" {
		modfile = filepath.Join(dir, "go.mod")
	} else if !filepath.IsAbs(modfile) {
		modfile = filepath.Join(dir, modfile)
	}
	c := exec.Command(goCmd, "env", "GOFLAGS", "GOWORK")
	c.Dir = dir
	var se strings.Builder
	c.Stderr = &se
	b, err := c.Output()
	if err != nil {
		return fmt.Sprintf("go env in %s: %v: %s", dir, err, strings.TrimSpace(se.String()))
	}
	ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	var goflags, gowork string
	if len(ls) > 0 {
		goflags = strings.TrimSpace(ls[0])
	}
	if len(ls) > 1 {
		gowork = strings.TrimSpace(ls[1])
	}
	if gowork == "" || gowork == "off" {
		return ""
	}
	tmp, err := os.MkdirTemp("", "mangosim-workoff-*")
	if err != nil {
		return err.Error()
	}
	defer os.RemoveAll(tmp)
	base := filepath.Join(tmp, "base.mod")
	if err := copyFile(modfile, base); err != nil {
		return err.Error()
	}
	if err := copyFile(strings.TrimSuffix(modfile, ".mod")+".sum", filepath.Join(tmp, "base.sum")); err != nil && !os.IsNotExist(err) {
		return err.Error()
	}
	note, _ := workspaceRefusal(goCmd, dir, base, goflags, gowork, s)
	return note
}

// workspaceRefusal runs workOff for an active go.work and returns the Prep.Note
// refusal string ("" when GOWORK=off builds the same program) and whether
// prepare should emit a warning (a known module in the workspace or an error).
func workspaceRefusal(goCmd, dir, base, goflags, gowork string, sc Scope) (note string, warn bool) {
	why, known, err := workOff(goCmd, dir, base, goflags, sc)
	if err != nil {
		why = err.Error()
	}
	if why == "" {
		return "", false
	}
	return "workspace mode (" + gowork + "), which -modfile cannot be combined with; not set aside with GOWORK=off: " + why, known || err != nil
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
	gf, gowork := goEnv(goCmd, dir)
	work := gowork != "" && gowork != "off"
	mod, _ := goflags.Value(gf, "mod")
	settings := Settings{Tags: sc.tags(gf), Mod: mod, GOFLAGS: gf}
	// Vendor mode first, as the go command decides it, and never in workspace
	// mode: there `go list -m` names the workspace's modules, not the one in
	// dir, so a fork beside a go.work got the entry of the workspace's
	// upstream module, and a module of the workspace its silence.
	if vendorMode(dir, gf, work) {
		return prepareVendor(goCmd, dir, at, settings)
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
		if note, warn := workspaceRefusal(goCmd, dir, base, gf, gowork, sc); note != "" {
			p.Note = note
			if warn {
				p.Warn = append(p.Warn, "compat: WARNING: overlays not applied: "+p.Note)
			}
			return p
		}
		env = []string{"GOWORK=off"}
	}
	found, skipped, dirs, list, err := resolve(goCmd, dir, base, false, settings, sc, env...)
	p.Skipped = skipped
	p.Warn = append(p.Warn, replaceWarnings(skipped)...)
	p.Warn = append(p.Warn, mainWarnings(p)...) // skipped here; the applied line follows writeFound
	if list != "" {
		p.List = list
		p.Warn = append(p.Warn, "compat: "+list)
	}
	if err != nil {
		p.Note = err.Error()
		return p
	}
	// With no supported module, an absolute directory replace still gets a
	// guest overlay: its path would otherwise be in the binary (see
	// VirtualRoot). The copies layout leaves it as it is.
	if len(found) == 0 && (l != virtual || len(dirs) == 0) {
		if env != nil { // the go.work was set aside: the stale refusal is false
			p.Note, p.Workspace = "", gowork
		}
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
		if m.main {
			p.MainOverlay = mainOverlay(m)
		}
		if m.dir != nil {
			p.DirOverlays = append(p.DirOverlays, dirOverlay(m))
		}
	}
	if p.MainOverlay != nil { // the applied line; a refusal was said above, once
		p.Warn = append(p.Warn, mainWarnings(p)...)
	}
	sort.Slice(p.Applied, func(i, j int) bool { return p.Applied[i].Path < p.Applied[j].Path })
	slices.SortFunc(p.DirOverlays, func(a, b DirOverlay) int { return strings.Compare(a.Path, b.Path) })
	p.Warn = append(p.Warn, dirOverlayWarnings(p)...)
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
func workOff(goCmd, dir, modfile, gf string, sc Scope) (why string, known bool, err error) {
	var wsFlags []string
	for _, f := range goflags.Fields(gf) {
		if _, v, _ := strings.Cut(goflags.Field(f), "="); goflags.Name(f) == "mod" && v == "mod" {
			continue // workspace mode refuses -mod=mod, in any spelling
		}
		wsFlags = append(wsFlags, f)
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
		cmd.Env = dirEnv(dir, env...)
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
	viaOverlay, err := markOverlayImports(used, ws, off)
	if err != nil {
		return "", known, err
	}
	for _, p := range slices.Sorted(maps.Keys(used)) {
		// a module absent from one list has the source "nothing", which no
		// listed module has
		if o, w := off[p], ws[p]; !sameSource(o, w) {
			if viaOverlay[p] {
				return fmt.Sprintf("%s would be %s instead of %s (an overlay file imports it)", p, source(o), source(w)), known, nil
			}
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

// markOverlayImports is viaOverlay: the modules of used that only an overlay
// file imports. An overlay adds imports of its own (mmap-go's file imports
// golang.org/x/sys/unix, which upstream's mmap_wasm.go does not), so every
// module that the overlay of any entry of a used module imports counts as
// used too, in each mode at the version and source that mode selects (a
// go.work that replaces it must not be set aside); again while that makes
// another module used. Only a module of either build list (ws, off) counts.
// An entry's overlay file that cannot be read is an error.
func markOverlayImports(used map[string]bool, ws, off map[string]listed) (viaOverlay map[string]bool, err error) {
	viaOverlay = map[string]bool{}
	for more := true; more; {
		more = false
		for p := range used {
			for i := range Modules {
				e := &Modules[i]
				if e.Path != p {
					continue
				}
				imps, err := overlayImports(e)
				if err != nil {
					return nil, fmt.Errorf("%s@%s: %v", e.Path, e.Version, err)
				}
				for _, need := range imps {
					if (ws[need].Path != "" || off[need].Path != "") && !used[need] {
						used[need], viaOverlay[need], more = true, true, true
					}
				}
			}
		}
	}
	return viaOverlay, nil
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

// sourceDir is the directory of a module sourced from disk (a workspace module
// or a directory replace) and true; otherwise "", false.
func sourceDir(m listed) (string, bool) {
	switch {
	case m.Path == "":
		return "", false
	case m.Main:
		return filepath.Clean(m.Dir), true
	case m.Replace != nil && m.Replace.Version == "":
		d := m.Replace.Dir
		if d == "" { // not on disk: compare the spelling, which fails closed
			d = m.Replace.Path
		}
		return filepath.Clean(d), true
	}
	return "", false
}

// sameSource reports whether a and b come from the same module version or
// directory on disk, comparing canonical file identity (os.SameFile) when both
// are directories so a symlinked spelling in go.work or go.mod matches its
// target while missing or distinct directories still fail closed.
func sameSource(a, b listed) bool {
	da, oka := sourceDir(a)
	db, okb := sourceDir(b)
	if oka && okb {
		if da == db {
			return true
		}
		fa, erra := os.Stat(da)
		fb, errb := os.Stat(db)
		return erra == nil && errb == nil && os.SameFile(fa, fb)
	}
	return source(a) == source(b)
}

// source is where the build takes module m from: a directory (a workspace
// module, or a replace by a directory) or a module version (the replacement's,
// if any).
func source(m listed) string {
	if d, ok := sourceDir(m); ok {
		return "directory " + d
	}
	switch {
	case m.Path == "":
		return "nothing (not in the build list)"
	case m.Replace == nil:
		return m.Path + "@" + m.Version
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
		if under(pkg, s.Path) && s.Main {
			if s.Note != "" {
				return fmt.Sprintf("compat: %s is the module being built; its overlay entries (%s) did not match: %s", s.Path, s.Supported, s.Note)
			}
			return fmt.Sprintf("compat: %s is the module being built, not a dependency; its overlay entries (%s) patch it only as a dependency of another module", s.Path, s.Supported)
		}
		if under(pkg, s.Path) && s.Target != "" {
			msg := fmt.Sprintf("compat: %s is replaced by %s in go.mod; overlay not applied", s.Path, s.Target)
			if s.Note != "" {
				msg += ": " + s.Note
			}
			return msg
		}
		if under(pkg, s.Path) && s.Note != "" {
			return fmt.Sprintf("compat: the overlay for %s does not apply to the %s this build uses; overlay not applied: %s", s.Path, s.Version, s.Note)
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

// WorkspaceFiles lists the files of the go.work workspace active in dir that
// decide a build, as sorted absolute paths: the go.work, its go.work.sum when
// present, and the go.mod and (when present) go.sum of every module the
// go.work uses. Outside workspace mode (GOWORK unset or "off") it returns nil,
// nil. It asks the go command (`go list -m`) rather than parsing go.work text,
// and fails closed on any command or stat error.
func WorkspaceFiles(goCmd, dir string) ([]string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	envCmd := exec.Command(goCmd, "env", "GOWORK")
	envCmd.Dir = dir
	var envErr strings.Builder
	envCmd.Stderr = &envErr
	out, err := envCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOWORK in %s: %w: %s", dir, err, strings.TrimSpace(envErr.String()))
	}
	gowork := strings.TrimSpace(string(out))
	if gowork == "" || gowork == "off" {
		return nil, nil
	}
	if gowork, err = filepath.Abs(gowork); err != nil {
		return nil, err
	}
	files := []string{gowork}
	addIfPresent := func(p string) error {
		if _, err := os.Stat(p); err == nil {
			files = append(files, p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := addIfPresent(gowork + ".sum"); err != nil {
		return nil, err
	}
	// Workspace mode refuses -mod=mod and -modfile in GOFLAGS; set
	// GOFLAGS=-mod=readonly (non-empty, so go does not fall back to go env -w
	// GOFLAGS=-mod=mod) and clear GOOS/GOARCH so go list -m lists the
	// workspace's used modules. workOff still runs with the caller's GOFLAGS
	// and degrades a GOENV -mod=mod to a refusal note.
	listCmd := exec.Command(goCmd, "list", "-m", "-f", "{{.Dir}}\t{{.GoMod}}")
	listCmd.Dir = dir
	listCmd.Env = dirEnv(dir, "GOFLAGS=-mod=readonly", "GOOS=", "GOARCH=")
	var listErr strings.Builder
	listCmd.Stderr = &listErr
	listOut, err := listCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -m in %s: %w: %s", dir, err, strings.TrimSpace(listErr.String()))
	}
	for _, line := range strings.Split(strings.TrimRight(string(listOut), "\n"), "\n") {
		if line == "" {
			continue
		}
		modDir, gomod, ok := strings.Cut(line, "\t")
		if !ok || modDir == "" || gomod == "" {
			return nil, fmt.Errorf("go list -m in %s: unexpected line %q", dir, line)
		}
		if gomod, err = filepath.Abs(gomod); err != nil {
			return nil, err
		}
		files = append(files, gomod)
		if modDir, err = filepath.Abs(modDir); err != nil {
			return nil, err
		}
		if err := addIfPresent(filepath.Join(modDir, "go.sum")); err != nil {
			return nil, err
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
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
// directory: it has one, the build is not in workspace mode (work: there the
// go command reads no vendor directory, and refuses -mod=vendor), and -mod
// says nothing else: unset, or vendor, in either dash spelling and quoted or
// not, as the go command reads GOFLAGS (goflags.Fields). An explicit
// -mod=mod or -mod=readonly builds from the module graph and ignores the
// vendor tree, and -modfile with it; an overlay that edited the vendor tree
// in place would then change nothing.
func vendorMode(dir, gf string, work bool) bool {
	if work {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "vendor", "modules.txt")); err != nil {
		return false
	}
	mod, _ := goflags.Value(gf, "mod")
	return mod == "" || mod == "vendor"
}

// prepareVendor is Prepare for a vendor tree: the go command ignores -modfile
// there, but it does let an overlay edit the vendored files, which are not in
// the module cache. The versions come from vendor/modules.txt, and the
// pins are checked against the vendored bytes as against the cache's. An
// entry's files in a package directory the vendor tree lacks are dropped
// (vendoredPart), and an entry left with none is Skipped. The module under
// test gets its entry as in any other tree (mainMatch, on the module root).
func prepareVendor(goCmd, dir string, at Place, s Settings) Prep {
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
			if rver == "" {
				// A directory: the vendor tree holds its files under the
				// module's own path (go mod vendor copied them from it), so
				// the entry whose structural check passes on them applies
				// there, as to any tree (treeMatch); f[1] and f[2] still
				// name the module and the version its go.mod requires.
				if m, why = treeMatch(path, filepath.Join(dir, "vendor", filepath.FromSlash(path)), s); m == nil {
					p.Skipped = append(p.Skipped, Skipped{Path: path, Version: ver, Supported: supported(path), Target: rpath, Note: dirReplaceNote(path, ver, rpath, supported(path), why)})
					continue
				}
			} else if m, why, err = replacedBy(path, ver, rpath, rver); err != nil {
				p.Note = err.Error()
				return p
			} else if m == nil {
				target := rpath
				if rver != "" {
					target += "@" + rver
				}
				p.Skipped = append(p.Skipped, Skipped{Path: path, Version: ver, Supported: supported(path), Target: target, Note: why})
				continue
			} else {
				f = []string{"#", path, rver}
			}
		} else if len(f) != 3 {
			continue
		} else if m, known, err = lookup(f[1], f[2]); err != nil {
			p.Note = err.Error()
			return p
		}
		switch {
		case m != nil:
			md := filepath.Join(dir, "vendor", filepath.FromSlash(m.Path))
			if why := m.guard(md, s); why != "" {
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
	if err := withoutUnmet(found, &p.Skipped, false, func(path string) string {
		for _, s := range p.Skipped {
			if s.Path == path && s.Note != "" {
				return s.Note
			}
		}
		return "not in the vendor tree"
	}); err != nil {
		p.Note = err.Error()
		return p
	}
	ov := mainVendor(goCmd, dir, &p, found, s)
	p.Warn = append(replaceWarnings(p.Skipped), mainWarnings(p)...) // the main module's skip line; its applied one follows writeFound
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
	p.Build, p.MainOverlay = bd, ov
	for m := range found {
		p.Applied = append(p.Applied, m)
	}
	if p.MainOverlay != nil { // the applied line; a refusal was said above, once
		p.Warn = append(p.Warn, mainWarnings(p)...)
	}
	sort.Slice(p.Applied, func(i, j int) bool { return p.Applied[i].Path < p.Applied[j].Path })
	return p
}

// mainVendor adds to found the overlay for the module under test of a vendor
// tree (prepareVendor) and returns its MainOverlay (nil = none applied): its
// module path is the main module's (go list -m), and mainMatch applies the
// entry for it to the module root as to any tree, a refusal going to
// p.Skipped. A path that cannot be read applies nothing and is said in
// p.Warn: the module may be one compat has an entry for.
func mainVendor(goCmd, dir string, p *Prep, found map[*Module]string, s Settings) *MainOverlay {
	mp, err := mainModulePath(goCmd, dir)
	if err != nil {
		p.Warn = append(p.Warn, "compat: WARNING: the overlay for the module under test, if compat has one, is not applied: "+err.Error())
		return nil
	}
	if !Known(mp) {
		return nil
	}
	m, ov, why := mainMatch(mp, dir, s)
	if m == nil {
		p.Skipped = append(p.Skipped, Skipped{Path: mp, Supported: supported(mp), Main: true, Note: why})
		return nil
	}
	// The entry is in found before its imports are checked: a self-import (an
	// overlay file of the module under test importing one of its own packages,
	// as bbolt's bolt_wasip1.go imports go.etcd.io/bbolt/errors) is always met
	// by the overlay being applied, and an entry not yet in found would make
	// it look unmet.
	found[m] = dir
	if unmet := unmetImports(m, found); len(unmet) > 0 {
		delete(found, m)
		p.Skipped = append(p.Skipped, Skipped{Path: mp, Supported: supported(mp), Main: true, Note: "its overlay imports " + strings.Join(unmet, ", ") + ", whose overlay is not in the vendor tree"})
		return nil
	}
	return ov
}

// mainModulePath is the module path of the module in dir, as `go list -m`
// names the main module outside workspace mode (prepare takes the vendor
// layout only there: in workspace mode go list -m names every module of the
// go.work, whatever directory it runs in).
func mainModulePath(goCmd, dir string) (string, error) {
	c := exec.Command(goCmd, "list", "-m", "-f", "{{.Path}}")
	c.Dir = dir
	var se bytes.Buffer
	c.Stderr = &se
	b, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("go list -m in %s: %v: %s", dir, err, strings.TrimSpace(se.String()))
	}
	return strings.TrimSpace(string(b)), nil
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
