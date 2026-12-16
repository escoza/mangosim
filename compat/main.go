package compat

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// The module under test (the main module) has no version to pin, and it
// lives in the user's tree, not in the module cache: it is never copied and
// gets no replace directive. An entry for its path applies to it when
// mainMatch proves, file by file, that the tree is the one the overlay was
// written against; then writeFound overlays its files in place, through
// -overlay only, and nothing on disk changes.

// OverlayFile is one file of the main module built differently through -overlay.
type OverlayFile struct {
	Action string `json:"action"` // "add", "replace" or "retag"; "" = none
	Path   string `json:"path"`   // slash-separated path of the file, relative to the module root; "" = none
}

// MainOverlay describes the compat overlay applied to the module under test.
type MainOverlay struct {
	Path    string            `json:"path"`           // module path of the module under test; "" = none
	Matched string            `json:"matched"`        // version of the entry that matched, "any" for an AnyVersion entry; "" = none
	Files   []OverlayFile     `json:"files"`          // every file built differently, sorted by action then path; nil = none
	Pins    map[string]string `json:"pins,omitempty"` // slash path of each Pin, Replace and Retag file checked -> sha256 of its bytes as checked; nil = none checked
}

// Known reports whether Modules has an entry for the module path.
func Known(path string) bool {
	return slices.ContainsFunc(Modules, func(m Module) bool { return m.Path == path })
}

// MainFingerprint is the sha256 (hex) of what mainMatch reads in dir, the
// module under test at path, for a build with these -tags ("" for none):
// over every entry of Modules for path, the bytes of every Pin, Replace and
// Retag file, whether each Add file exists, the bytes of every file of each
// Add package directory that the check reads for its declarations (the ones
// of the same test-ness as the Add file and the internal test files that
// build for wasip1), whether a file of the package that builds for wasip1
// parses, and, for an AnyVersion entry, the verdict of its Guard (the guard
// is code: what it reads is its own, and its verdict is all mainCheck goes
// by). It is "" when no entry is for path. Editing a pinned file, adding a
// wasip1 file or an unparseable one, or a file the guard refuses changes it
// while go.mod stays the same, so mangosim env folds it into its cache key. A
// file that cannot be read counts as missing.
func MainFingerprint(dir, modPath string, s Settings) string {
	h := sha256.New()
	ctx := wasip1Build(s)
	any := false
	for i := range Modules {
		e := &Modules[i]
		if e.Path != modPath {
			continue
		}
		any = true
		fmt.Fprintf(h, "entry %s\n", e.src())
		for _, k := range []struct {
			name  string            // how the file is named in the hash
			files map[string]string // the entry's files of that kind: slash path -> sha256
		}{{"replace", e.Replace}, {"pin", e.Pin}} {
			for _, rel := range slices.Sorted(maps.Keys(k.files)) {
				fmt.Fprintf(h, "%s %s %s\n", k.name, rel, fileSum(filepath.Join(dir, filepath.FromSlash(rel))))
			}
		}
		for _, rel := range slices.Sorted(maps.Keys(e.Retag)) {
			fmt.Fprintf(h, "retag %s %s\n", rel, fileSum(filepath.Join(dir, filepath.FromSlash(rel))))
		}
		why := ""
		if e.AnyVersion && e.Guard != nil {
			why = e.Guard(dir, s)
		}
		fmt.Fprintf(h, "guard %q\n", why)
		for _, rel := range e.Add {
			fmt.Fprintf(h, "add %s %v\n", rel, exists(filepath.Join(dir, filepath.FromSlash(rel))))
			names, err := addPackageNames(e, dir, rel)
			if err != nil {
				fmt.Fprintf(h, "dir %s\n", err)
				continue
			}
			pkgDir := filepath.Dir(filepath.Join(dir, filepath.FromSlash(rel)))
			ovPkg, err := overlayPkg(e, rel)
			if err != nil {
				fmt.Fprintf(h, "overlay file %s\n", err)
				continue
			}
			for _, name := range names {
				if strings.HasSuffix(name, "_test.go") && !internalTest(pkgDir, name, ovPkg) {
					continue // an external test file (package <ovPkg>_test): go test compiles it apart
				}
				ok, err := ctx.MatchFile(pkgDir, name)
				switch {
				case err != nil:
					fmt.Fprintf(h, "file %s unreadable %v\n", name, err)
				case ok:
					fmt.Fprintf(h, "file %s %s\n", name, fileSum(filepath.Join(pkgDir, name)))
				case strings.HasSuffix(name, "_test.go"):
					// a test file the go command leaves out: nothing compiles it
				default:
					// one the go command leaves out: the check parses it and refuses on an error
					if _, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkgDir, name), nil, 0); err != nil {
						fmt.Fprintf(h, "file %s unparseable\n", name)
					}
				}
			}
		}
	}
	if !any {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// wasip1Build is go/build's context of the builds the overlays are for:
// GOOS=wasip1, GOARCH=wasm, cgo off, with this toolchain's release tags and
// the build's -tags, which the go command reads when it picks the files of a
// package (a file behind //go:build customlock builds with -tags customlock,
// and its declarations are the overlay's then).
func wasip1Build(s Settings) *build.Context {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "wasip1", "wasm", false
	ctx.BuildTags = buildTags(s.Tags)
	return &ctx
}

// fileSum is the sha256 (hex) of the file p, "missing" when it cannot be read.
func fileSum(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "missing"
	}
	return sum(b)
}

// exists reports whether p is there.
func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// mainMatch is the entry of Modules that applies to the module under test at
// path in dir: a copy of it with main set, the MainOverlay it applies, and
// "". treeMatch finds the entry (every entry for path is checked by
// mainCheck, which fails closed; when none passes the reason names the entry
// that came closest and its first failing check). nil, nil and the reason
// otherwise.
func mainMatch(path, dir string, s Settings) (*Module, *MainOverlay, string) {
	m, why := treeMatch(path, dir, s)
	if m == nil {
		return nil, nil, why
	}
	c := *m
	c.main = true
	if c.AnyVersion {
		c.Version = anyVersionLabel
	}
	return &c, mainOverlay(&c), ""
}

// treeMatch is the entry of Modules whose overlay was written for the module at
// path in dir: that entry itself, or nil and the reason. Every entry for path
// is checked by mainCheck, which fails closed; when none passes the reason
// names the entry that came closest (the most checks passed, the first of
// equals) and its first failing check, and when more than one passes with
// different overlays it is ambiguous. The module under test (mainMatch) and a
// directory a replace directive swaps a dependency for (dirReplaced) are both
// trees no go.sum vouches for, so both are matched this way.
func treeMatch(path, dir string, s Settings) (*Module, string) {
	var match, closest *Module
	var best mainChecks
	for i := range Modules {
		e := &Modules[i]
		if e.Path != path {
			continue
		}
		c := mainCheck(e, dir, s)
		if c.why == "" {
			switch {
			case match == nil:
				match = e
			case overlayIdentity(match) != overlayIdentity(e):
				return nil, fmt.Sprintf("ambiguous: entries %s and %s both match", entryLabel(match), entryLabel(e))
			}
			continue
		}
		if closest == nil || c.passed > best.passed {
			closest, best = e, c
		}
	}
	if match == nil {
		if closest == nil {
			return nil, "compat has no entry for this module"
		}
		return nil, entryLabel(closest) + ": " + best.why
	}
	return match, ""
}

// anyVersionLabel is the Version of a copy of an AnyVersion entry applied to
// the module under test, which has no version of its own.
const anyVersionLabel = "any"

// mainChecks is mainCheck's verdict on one entry.
type mainChecks struct {
	passed int               // count of checks passed; ranks the entries that failed
	pins   map[string]string // slash path of each Pin, Replace and Retag file -> sha256 of its bytes, the ones that passed; empty = none
	why    string            // the first failing check; "" = the entry applies
}

// mainCheck is whether entry e was written for the module in dir: every
// Replace, Retag and Pin file must be there with the entry's sha256, a Retag
// file must still build for wasip1 and carry its constraint line, and every
// Add file must be absent while its package is there, declares the overlay
// file's package, and none of its files that build for wasip1 declares what
// the overlay file declares. An AnyVersion entry needs a Guard that holds;
// a pinned one needs at least one pin. Every check runs, whatever an earlier
// one found (the count ranks the entries); an I/O, go/build or go/parser
// error is a failure, never a pass.
func mainCheck(e *Module, dir string, s Settings) mainChecks {
	var c mainChecks
	c.pins = map[string]string{}
	fail := func(why string) {
		if c.why == "" {
			c.why = why
		}
	}
	switch {
	case e.AnyVersion && e.Guard == nil:
		fail("guard: the any-version entry has no guard")
	case e.AnyVersion:
		if why := e.Guard(dir, s); why != "" {
			fail(why)
		} else {
			c.passed++
		}
	case len(e.Pin)+len(e.Replace)+len(e.Retag) == 0:
		fail("the entry pins no upstream file, so nothing shows the module is the one it was written for")
	default:
		c.passed++
	}
	for _, k := range []struct {
		kind  string            // the reason's prefix
		files map[string]string // the entry's files of that kind: slash path -> sha256
	}{{"replace", e.Replace}, {"pin", e.Pin}} {
		for _, rel := range slices.Sorted(maps.Keys(k.files)) {
			if why := checkPinnedFile(dir, rel, k.files[rel]); why != "" {
				fail(k.kind + " " + why)
				continue
			}
			c.passed++
			c.pins[rel] = k.files[rel]
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(e.Retag)) {
		if why := checkRetagFile(dir, rel, e.Retag[rel], s); why != "" {
			fail("retag " + why)
			continue
		}
		c.passed++
		c.pins[rel] = e.Retag[rel].SHA256
	}
	for _, rel := range e.Add {
		if why := checkAddPackage(e, dir, rel, s); why != "" {
			fail(why)
			continue
		}
		c.passed++
	}
	return c
}

// checkPinnedFile is why the upstream file rel of the module in dir is not
// the one the entry pins (missing, not a regular file, or another sha256), or
// "".
func checkPinnedFile(dir, rel, want string) string {
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		return fmt.Sprintf("%s is not a regular file of the module", rel)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Sprintf("%s: %v", rel, err)
	}
	if have := sum(b); have != want {
		return fmt.Sprintf("%s sha256 mismatch (have %s, want %s)", rel, have, want)
	}
	return ""
}

// checkRetagFile is why entry's Retag rt does not apply to the upstream file
// rel of the module in dir: checkPinnedFile's reason, a constraint line that
// is not in the file verbatim (for an untagged file, Line "": one that grew a
// constraint), a file go/build cannot read, or one that no longer builds for
// wasip1 (retagging it would be wrong: the go command already leaves it out),
// or "".
func checkRetagFile(dir, rel string, rt Retag, s Settings) string {
	if why := checkPinnedFile(dir, rel, rt.SHA256); why != "" {
		return why
	}
	p := filepath.Join(dir, filepath.FromSlash(rel))
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Sprintf("%s: %v", rel, err)
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if rt.Line == "" {
		for _, l := range lines {
			if strings.HasPrefix(l, "//go:build ") || strings.HasPrefix(l, "// +build ") {
				return fmt.Sprintf("%s carries the build constraint %q now; the entry pins an untagged file", rel, l)
			}
		}
	} else if !slices.Contains(lines, rt.Line) {
		return fmt.Sprintf("%s no longer has the constraint line %q", rel, rt.Line)
	}
	ok, err := wasip1Build(s).MatchFile(filepath.Dir(p), filepath.Base(p))
	if err != nil {
		return fmt.Sprintf("%s: cannot tell whether it builds for wasip1: %v", rel, err)
	}
	if !ok {
		return fmt.Sprintf("%s no longer builds for wasip1, so there is nothing to retag", rel)
	}
	return ""
}

// overlayPkg is the package clause of the entry's overlay file rel (what
// checkAddPackage's collisions compare a package directory's files with),
// read from the overlay tree. An unreadable or clause-less overlay file is
// an error: the fingerprint says so, and the check refuses the entry.
func overlayPkg(e *Module, rel string) (string, error) {
	b, err := fs.ReadFile(overlayFiles, path.Join("_overlay", e.src(), rel))
	if err != nil {
		return "", err
	}
	f, err := parser.ParseFile(token.NewFileSet(), rel, b, parser.PackageClauseOnly)
	if err != nil {
		return "", err
	}
	return f.Name.Name, nil
}

// internalTest reports whether the test file (pkgDir, name) is an internal
// test file of the overlay's package ovPkg: go test compiles those with the
// package, where an external one (package <ovPkg>_test, or any other clause)
// is compiled apart, and a build without compat fails on it just the same.
// A clause that cannot be read keeps the file read (fail closed).
func internalTest(pkgDir, name, ovPkg string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkgDir, name), nil, parser.PackageClauseOnly)
	if err != nil {
		return true
	}
	return f.Name.Name == ovPkg
}

// addPackageNames lists the files of the package directory of the overlay
// file rel that checkAddPackage reads and MainFingerprint hashes: every .go
// file the go command does not ignore (a name starting with "_" or "."), but
// not a file of the package the entry itself retags or replaces (the overlay
// takes those out of the build). An unreadable directory is an error.
func addPackageNames(e *Module, dir, rel string) ([]string, error) {
	pkgDir := filepath.Dir(filepath.Join(dir, filepath.FromSlash(rel)))
	pkgRel, err := filepath.Rel(dir, pkgDir)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, ent := range ents {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			continue
		}
		up := path.Join(filepath.ToSlash(pkgRel), name)
		if _, edited := e.Retag[up]; edited {
			continue
		}
		if _, edited := e.Replace[up]; edited {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// checkAddPackage is why the overlay file rel of entry e does not join the
// module in dir, for a build with these -tags, as it was written to: its
// package directory is gone, the file is there already (upstream added it),
// the overlay file cannot be parsed, no file of the package declares its
// package name, a file of the package that go/build cannot read, or a file of
// the package that builds for wasip1 and is in another package or declares
// what the overlay file declares (the build would fail on the
// redeclaration). The files looked at are those of the same test-ness as the
// overlay file (addPackageNames leaves out the ones the entry itself retags
// or replaces, and the ones the go command ignores); and those of the other
// test-ness that go test compiles into the same package: an internal test
// file beside a non-test overlay file, a non-test file beside a test overlay
// file (go test compiles the package's files and its internal test files
// together, so their declarations collide; an external test file, package
// <pkg>_test, is another package). Of the other test-ness only a file that
// builds for wasip1 is read, and it is not parsed when the go command leaves
// it out. "" when the file can be added.
func checkAddPackage(e *Module, dir, rel string, s Settings) string {
	p := filepath.Join(dir, filepath.FromSlash(rel))
	pkgDir := filepath.Dir(p)
	pkgRel, err := filepath.Rel(dir, pkgDir)
	if err != nil {
		return fmt.Sprintf("add %s: %v", rel, err)
	}
	pkgRel = filepath.ToSlash(pkgRel)
	if fi, err := os.Stat(pkgDir); err != nil || !fi.IsDir() {
		return fmt.Sprintf("add %s: the package directory %s is not in the module", rel, pkgRel)
	}
	if exists(p) {
		return fmt.Sprintf("add %s: upstream has this file now; the overlay would replace it", rel)
	}
	src, err := fs.ReadFile(overlayFiles, path.Join("_overlay", e.src(), rel))
	if err != nil {
		return fmt.Sprintf("add %s: %v", rel, err)
	}
	ovPkg, ovDecls, err := fileDecls(src)
	if err != nil {
		return fmt.Sprintf("add %s: the overlay file: %v", rel, err)
	}
	ents, err := os.ReadDir(pkgDir)
	if err != nil {
		return fmt.Sprintf("add %s: the package directory %s: %v", rel, pkgRel, err)
	}
	ctx := wasip1Build(s)
	declared := false
	testRel := strings.HasSuffix(rel, "_test.go")
	for _, ent := range ents {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			continue
		}
		up := path.Join(pkgRel, name)
		if _, edited := e.Retag[up]; edited {
			continue
		}
		if _, edited := e.Replace[up]; edited {
			continue
		}
		fpath := filepath.Join(pkgDir, name)
		if strings.HasSuffix(name, "_test.go") != testRel {
			if why := checkAcrossTestness(ctx, fpath, name, up, ovPkg, ovDecls); why != "" {
				return "add " + rel + ": " + why
			}
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), fpath, nil, 0)
		if err != nil {
			return fmt.Sprintf("add %s: cannot parse upstream %s: %v", rel, up, err)
		}
		declared = declared || f.Name.Name == ovPkg
		ok, err := ctx.MatchFile(pkgDir, name)
		if err != nil {
			return fmt.Sprintf("add %s: cannot tell whether upstream %s builds for wasip1: %v", rel, up, err)
		}
		if !ok {
			continue
		}
		if why := collisions(up, f, ovPkg, ovDecls); why != "" {
			return "add " + rel + ": " + why
		}
	}
	if !declared {
		return fmt.Sprintf("add %s: no file of package %s declares package %s", rel, pkgRel, ovPkg)
	}
	return ""
}

// checkAcrossTestness is why the upstream file up (fpath on disk), of the
// other test-ness than the overlay file of package ovPkg with the
// declarations ovDecls, keeps that file from joining its package: one the go
// command leaves out of the wasip1 build (ctx) is nothing; a file that cannot
// be read or parsed is a failure; an upstream test file in another package is
// an external test file, its own package; otherwise (an internal test file, or
// a non-test file beside a test overlay file) a declaration of the overlay's
// is a collision. "" when it keeps nothing.
func checkAcrossTestness(ctx *build.Context, fpath, name, up, ovPkg string, ovDecls map[string]bool) string {
	if strings.HasSuffix(name, "_test.go") && !internalTest(filepath.Dir(fpath), name, ovPkg) {
		return "" // an external test file: package <ovPkg>_test, compiled apart
	}
	ok, err := ctx.MatchFile(filepath.Dir(fpath), name)
	if err != nil {
		return fmt.Sprintf("cannot tell whether upstream %s builds for wasip1: %v", up, err)
	}
	if !ok {
		return ""
	}
	f, err := parser.ParseFile(token.NewFileSet(), fpath, nil, 0)
	if err != nil {
		return fmt.Sprintf("cannot parse upstream %s: %v", up, err)
	}
	return collisions(up, f, ovPkg, ovDecls)
}

// collisions is why upstream file up (f), which builds for wasip1, cannot
// share the package of an overlay file that declares ovPkg and ovDecls: it is
// in another package, or it declares what the overlay file declares. ""
// when it can.
func collisions(up string, f *ast.File, ovPkg string, ovDecls map[string]bool) string {
	if f.Name.Name != ovPkg {
		return fmt.Sprintf("upstream %s builds for wasip1 in package %s, not %s", up, f.Name.Name, ovPkg)
	}
	names, err := parseDecls(f)
	if err != nil {
		return fmt.Sprintf("upstream %s: %v", up, err)
	}
	for _, d := range slices.Sorted(maps.Keys(names)) {
		if ovDecls[d] {
			return fmt.Sprintf("upstream %s builds for wasip1 and declares %s, which the overlay's file declares too", up, d)
		}
	}
	return ""
}

// fileDecls is the package name of the Go source b and parseDecls of it.
func fileDecls(b []byte) (string, map[string]bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "", b, 0)
	if err != nil {
		return "", nil, err
	}
	names, err := parseDecls(f)
	if err != nil {
		return "", nil, err
	}
	return f.Name.Name, names, nil
}

// parseDecls is the set of top-level names file f declares: functions,
// methods as "Recv.Method" (the receiver's pointer and type parameters left
// out), types, consts and vars, without "_" and without func init. An error
// names a receiver it cannot read.
func parseDecls(f *ast.File) (map[string]bool, error) {
	names := map[string]bool{}
	add := func(name string) {
		if name != "" && name != "_" && name != "init" {
			names[name] = true
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil || len(d.Recv.List) == 0 {
				add(d.Name.Name)
				continue
			}
			id, ok := recvName(d.Recv.List[0].Type).(*ast.Ident)
			if !ok {
				return nil, fmt.Errorf("%s: cannot read the receiver of method %s", f.Name.Name, d.Name.Name)
			}
			add(id.Name + "." + d.Name.Name)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					add(s.Name.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						add(n.Name)
					}
				}
			}
		}
	}
	return names, nil
}

// recvName is the type of a method receiver expr, without its pointer and
// its type parameters, or nil when it is not a plain name.
func recvName(expr ast.Expr) ast.Expr {
	for {
		switch r := expr.(type) {
		case *ast.StarExpr:
			expr = r.X
		case *ast.ParenExpr:
			expr = r.X
		case *ast.IndexExpr:
			expr = r.X
		case *ast.IndexListExpr:
			expr = r.X
		default:
			return expr
		}
	}
}

// entryLabel names entry e in a reason: its version, or "any version".
func entryLabel(e *Module) string {
	if e.AnyVersion {
		return "any version"
	}
	return e.Version
}

// overlayIdentity is what two entries must share to put the same overlay on
// the module under test: the _overlay directory, the Add files, the Replace
// files and each Retag file with its constraint line (their pins differ and
// were checked each).
func overlayIdentity(e *Module) string {
	lines := map[string]string{}
	for rel, rt := range e.Retag {
		lines[rel] = rt.Line
	}
	return fmt.Sprintf("%s\x00%q\x00%q\x00%q", e.src(), e.Add, e.Replace, lines)
}

// mainOverlayFiles lists, sorted by action then path, every file of the
// overlay of entry e, a _test.go Retag included: go test compiles the module
// under test's own tests.
func mainOverlayFiles(e *Module) []OverlayFile {
	var files []OverlayFile
	for _, rel := range e.Add {
		files = append(files, OverlayFile{Action: "add", Path: rel})
	}
	for _, rel := range slices.Sorted(maps.Keys(e.Replace)) {
		files = append(files, OverlayFile{Action: "replace", Path: rel})
	}
	for _, rel := range slices.Sorted(maps.Keys(e.Retag)) {
		files = append(files, OverlayFile{Action: "retag", Path: rel})
	}
	slices.SortFunc(files, func(a, b OverlayFile) int {
		if c := strings.Compare(a.Action, b.Action); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return files
}

// mainOverlay is the MainOverlay of entry e, which mainMatch applied to the
// module under test: its files, and the sha256 of every Pin, Replace and
// Retag file as checked (the entry's own, which the files matched).
func mainOverlay(e *Module) *MainOverlay {
	return &MainOverlay{Path: e.Path, Matched: e.Version, Files: mainOverlayFiles(e), Pins: overlayPins(e)}
}

// DirOverlay is one compat overlay applied in place, through -overlay only, to
// the directory that a replace directive swaps the dependency Path for: a
// plain record, as MainOverlay is for the module under test.
type DirOverlay struct {
	Path    string            `json:"path"`           // module path the replace directive swaps
	Target  string            `json:"target"`         // the replacement as the go command names it: relative to the module root, or absolute
	Dir     string            `json:"dir"`            // absolute directory it is replaced with
	Matched string            `json:"matched"`        // version of the entry that matched, "any" for an AnyVersion entry
	Files   []OverlayFile     `json:"files"`          // every file built differently, sorted by action then path
	Pins    map[string]string `json:"pins,omitempty"` // slash path of each Pin, Replace and Retag file checked -> sha256 of its bytes as checked; nil = none checked
}

// dirOverlay is the DirOverlay of entry e, which dirReplaced applied to the
// directory e.dir names.
func dirOverlay(e *Module) DirOverlay {
	matched := e.Version
	if e.AnyVersion {
		matched = anyVersionLabel
	}
	return DirOverlay{Path: e.Path, Target: e.dir.target, Dir: e.dir.dir, Matched: matched, Files: mainOverlayFiles(e), Pins: overlayPins(e)}
}

// overlayPins is, for every Pin, Replace and Retag file of entry e, the
// entry's sha256 (the bytes its structural check matched), by slash path.
func overlayPins(e *Module) map[string]string {
	pins := make(map[string]string, len(e.Pin)+len(e.Replace)+len(e.Retag))
	for rel, want := range e.Pin {
		pins[rel] = want
	}
	for rel, want := range e.Replace {
		pins[rel] = want
	}
	for rel, rt := range e.Retag {
		pins[rel] = rt.SHA256
	}
	return pins
}

// FormatOverlayFiles lists the files as "<action> <path>", comma-space
// separated, sorted by action then path.
func FormatOverlayFiles(files []OverlayFile) string {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b OverlayFile) int {
		if c := strings.Compare(a.Action, b.Action); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	parts := make([]string, len(sorted))
	for i, f := range sorted {
		parts[i] = f.Action + " " + f.Path
	}
	return strings.Join(parts, ", ")
}

// dirOverlayWarnings are the Warn lines of p on the replaced directories it
// overlaid in place (Prep.DirOverlays): what is built differently, and that
// nothing on disk changed; nil = none.
func dirOverlayWarnings(p Prep) []string {
	var w []string
	for _, d := range p.DirOverlays {
		w = append(w, fmt.Sprintf("compat: overlay on %s, replaced by %s (matched %s; disk unchanged): %s", d.Path, d.Target, d.Matched, FormatOverlayFiles(d.Files)))
	}
	return w
}

// mainWarnings are the Warn lines of p on the module under test: the overlay
// applied to it, or why none was though compat has entries for it; nil when
// compat has no entry for that module.
func mainWarnings(p Prep) []string {
	if p.MainOverlay != nil {
		return []string{fmt.Sprintf("compat: overlay on main module %s (matched %s; disk unchanged): %s", p.MainOverlay.Path, p.MainOverlay.Matched, FormatOverlayFiles(p.MainOverlay.Files))}
	}
	for _, s := range p.Skipped {
		if s.Main {
			return []string{fmt.Sprintf("compat: overlay skipped for main module %s (supported: %s): %s", s.Path, s.Supported, s.Note)}
		}
	}
	return nil
}
