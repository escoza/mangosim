// Package diag explains why a Go package does not build for GOOS=wasip1
// GOARCH=wasm, the target of every mangosim guest.
//
// Diagnose runs `go list -e -deps -json` for the load errors and the import
// graph, then `go build` over every package that loaded cleanly, so one run
// lists every failing package and not just the first. Each failure gets a
// class (cgo, mmap, flock, syscall, arch, oshelper or other), the package and
// file:line, the import chain that pulls it in, and a one-line fix. With
// Options.Tests the test binaries are built instead (go test -c), and Compare
// adds the native build of the same packages, which alone says whether a
// failure is a limit or a compile error. A static scan of the
// non-standard packages that do compile adds warnings for the two classes that
// build but fail at run time: UDP and os/exec.
package diag

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Class says what is wrong. mmap, flock and cgo are build failures. udp and
// exec are warnings: the package compiles and fails (or silently does nothing
// useful) when it runs.
type Class string

const (
	CGO     Class = "cgo"
	Mmap    Class = "mmap"
	Flock   Class = "flock"
	UDP     Class = "udp"
	Exec    Class = "exec"
	Syscall Class = "syscall" // any other syscall or x/sys/unix symbol
	NoPort  Class = "noport"  // pure Go (or transpiled C) with no wasip1/wasm files; not cgo
	// Arch: a name declared only in files left out for wasip1 that the native
	// build (host GOOS and GOARCH, cgo off) takes in and host GOOS with GOARCH
	// wasm still leaves out: they are for listed processor types. A file no
	// native build reads (ignore, _name.go, a custom tag, another OS) is other.
	Arch Class = "arch"
	// OSHelper: a name declared only in files left out for wasip1 that match
	// once GOOS is the host's; or a package whose every file is such a file.
	OSHelper Class = "oshelper"
	Pattern  Class = "pattern" // not a wasip1 problem: the package or pattern was not found
	// Vet: a go vet finding in a "# [p]" block, which go test -c prints and
	// fails on after p compiled; not a build failure and not a mangosim limit.
	Vet   Class = "vet"
	Other Class = "other"
)

// Finding is one (package, class) problem.
type Finding struct {
	Class   Class    // what is wrong
	Package string   // import path of the failing package
	Pos     string   // Msgs[0]'s file:line[:col], as the compiler or go list printed it
	Msgs    []string // the messages behind it, in order
	Poss    []string // Poss[i] is Msgs[i]'s position, in Pos's form; "" = none; nil = all at Pos
	Via     []string // import chain from a requested package to Package
	Fix     string   // suggested remedy; "" = none known
	Own     bool     // the package is in the main module (the guest's own code)
}

// Report is the result of Diagnose.
type Report struct {
	Failures []Finding // the build fails: exit 1
	Warnings []Finding // builds, but fails at run time
	Raw      string    // output of go build, kept for -v
	Unparsed string    // go build failed and no package could be blamed
	Stderr   string    // go list's stderr ("go: downloading ..."), kept for -v
}

// Options says where and how to run go.
type Options struct {
	Dir string   // working directory ("" = current)
	Go  string   // go tool ("" = "go" from PATH)
	Env []string // extra KEY=VALUE entries appended to the environment of the go tool; nil = none
	// Ctx, when not nil, kills the go commands it starts once it is done;
	// Scan and Diagnose then return Ctx.Err() and no report, because a
	// killed go build prints nothing and would read as a clean build.
	Ctx context.Context
	// Tests builds and lists the test binaries (go test -c, go list -test), so
	// an error in a _test.go file is found; false = go build, no test files.
	Tests bool
	// NativeEnv is the environment of Compare's native half instead of Env:
	// the caller's own GOFLAGS (-tags, -modfile), never mangosim's overlay or
	// modfile flags. GOOS and GOARCH there are always the host's.
	NativeEnv []string
}

// Ok reports that the build succeeded and nothing could be blamed.
func (r *Report) Ok() bool { return len(r.Failures) == 0 && r.Unparsed == "" }

type listErr struct {
	ImportStack []string // import chain to the package with the error
	Pos         string   // source position of the error; "" = none
	Err         string   // error message
}

type lpkg struct {
	ImportPath string   // import path; with -test, "p [p.test]" for a test variant
	Name       string   // package name
	ForTest    string   // with -test, the package whose test this variant is for; "" = none
	Dir        string   // source directory; "" = none
	Standard   bool     // true for a standard library package
	DepOnly    bool     // true if only a dependency of the requested packages, not requested itself
	GoFiles    []string // files that build for wasip1/wasm
	CgoFiles   []string // files that import "C"; nil = none
	Imports    []string // import paths the package imports
	Error      *listErr // go list's error for the package; nil = none
	// Module is nil for the standard library.
	Module *struct {
		Main bool // the package is in the main module
	}
}

// run executes go with stdout and stderr apart: go list's JSON is on stdout,
// and "go: downloading ..." progress (a cold module cache) is on stderr.
func (o Options) run(env []string, args ...string) (stdout, stderr []byte, err error) {
	g := o.Go
	if g == "" {
		g = "go"
	}
	ctx := o.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	c := exec.CommandContext(ctx, g, args...)
	c.Dir = o.Dir
	c.Env = append(append(os.Environ(), o.Env...), env...)
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	err = c.Run()
	return so.Bytes(), se.Bytes(), err
}

// done is the context's error once Ctx is done: whatever the go commands
// printed (often nothing, they were killed) says nothing about the code.
func (o Options) done() error {
	if o.Ctx == nil {
		return nil
	}
	return o.Ctx.Err()
}

// list runs go list -e -deps -json over patterns and returns its packages,
// in go list order, with go's stderr. The -e keeps a package that does not
// load in the list, with its Error set, so a load error is a package here.
// A non-nil error means the list is not complete and must not be used: go
// exited non-zero (whatever it printed: the exit can cut the list short) or
// its output is not JSON. It is nil only when go exited 0.
func (o Options) list(env []string, fields string, patterns []string) ([]lpkg, string, error) {
	args := []string{"list", "-e", "-deps", "-json=" + fields}
	if o.Tests {
		args = append(args, "-test")
	}
	out, errb, err := o.run(env, append(append(args, "--"), patterns...)...)
	var ps []lpkg
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p lpkg
		if derr := dec.Decode(&p); derr != nil {
			return nil, "", fmt.Errorf("go list: %v\n%s", derr, errb)
		}
		ps = append(ps, p)
	}
	if err != nil {
		partial := ""
		if len(ps) > 0 { // packages read before the exit are not the whole list
			partial = fmt.Sprintf(" (partial output: %d package(s) read before it exited)", len(ps))
		}
		return nil, "", fmt.Errorf("go list: %w%s\n%s", err, partial, errb)
	}
	return ps, string(errb), nil
}

const (
	wasip1     = "GOOS=wasip1"
	listFields = "ImportPath,Name,ForTest,Dir,Standard,DepOnly,GoFiles,Imports,Error,Module"
)

// Scan reads the code of every non-standard package in patterns and their
// dependencies for the calls that build for wasip1 and then fail or do nothing
// when run (UDP, os/exec), without building anything.
func Scan(o Options, patterns []string) ([]Finding, error) {
	ps, _, err := o.list([]string{wasip1, "GOARCH=wasm", "CGO_ENABLED=0"}, listFields, patterns)
	if err := o.done(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	by := index(ps)
	r := &Report{}
	d := &differ{o: o, by: by, ps: ps, rep: r}
	d.parents()
	d.scan()
	sortFindings(r.Warnings)
	if err := o.done(); err != nil { // the lazy cgo go list may have been killed
		return nil, err
	}
	return r.Warnings, nil
}

// Diagnose builds patterns for wasip1/wasm. A non-nil error is an internal
// failure (go missing, go list unreadable or exited non-zero, Ctx done); a
// build that fails is a Report.
func Diagnose(o Options, patterns []string) (*Report, error) {
	env := []string{wasip1, "GOARCH=wasm"}
	ps, stderr, err := o.list(append(env, "CGO_ENABLED=0"), listFields, patterns)
	if err := o.done(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	by := index(ps)
	r := &Report{Stderr: stderr}
	d := &differ{o: o, by: by, ps: ps, rep: r}
	d.parents()
	if len(ps) == 0 { // e.g. "pattern ./...: matched no packages"
		d.addAs(&r.Failures, Pattern, "(pattern)", "", strings.TrimSpace(strings.Join(patterns, " ")+": "+stderr))
	}
	// Load errors: a package with no file for wasip1, a missing import.
	bad := map[string]bool{}
	for _, p := range ps {
		if p.Error != nil {
			bad[p.ImportPath] = true
			if dupLoadErr(by, p) {
				continue
			}
			pos := p.Error.Pos
			if pos == "" && len(p.Error.ImportStack) > 1 {
				pos = d.importPos(p.Error.ImportStack[len(p.Error.ImportStack)-2], p.ImportPath)
			}
			if pos == "" {
				pos = p.Dir
			}
			if (!p.DepOnly || patternErrRE.MatchString(p.Error.Err)) && !strings.Contains(p.Error.Err, "build constraints exclude all Go files") {
				d.addAs(&r.Failures, Pattern, p.ImportPath, pos, p.Error.Err)
				continue
			}
			d.add(&r.Failures, p.ImportPath, pos, p.Error.Err)
		}
	}
	// Compile errors. With a load error go build compiles nothing, so build
	// only the packages that cannot be affected by one: the requested ones,
	// then, as packages, every other one none of those compiles (each package
	// in one go command, so its errors are read once). The second group holds
	// the dependencies and, with Tests, a requested package whose test binary
	// does not load (go test -c compiles nothing for it). It is built as
	// packages even with Tests: go test -c on a dependency would compile its
	// own _test.go files, which the requested test binaries never do. A
	// package that imports one the first group failed to compile is left out
	// of the second: go would not compile it, and would compile that one again.
	type group struct {
		o    Options  // Tests off for the second group
		pkgs []string // packages to compile
	}
	groups := []group{{o, patterns}}
	var built map[string]bool // what the first group compiles, beside a load error
	if len(bad) > 0 {
		plain := o
		plain.Tests = false
		groups = []group{{o, nil}, {plain, nil}}
		for _, p := range ps {
			if !p.DepOnly && !p.Standard && !variant(p) && !d.tainted(p.ImportPath, bad, map[string]bool{}) {
				groups[0].pkgs = append(groups[0].pkgs, p.ImportPath)
			}
		}
		built = d.compiled(groups[0].pkgs, bad)
	}
	failed := map[string]bool{} // plain packages the first group failed to compile
	for i, g := range groups {
		if i == 1 {
			for _, p := range ps {
				if !p.Standard && !variant(p) && !built[p.ImportPath] && !d.tainted(p.ImportPath, bad, map[string]bool{}) && !d.tainted(p.ImportPath, failed, map[string]bool{}) {
					g.pkgs = append(g.pkgs, p.ImportPath)
				}
			}
		}
		if len(g.pkgs) == 0 {
			continue
		}
		so, se, berr := o.run(env, g.o.buildArgs([]string{"-gcflags=-e"}, g.pkgs)...)
		raw := append(se, so...)
		r.Raw += string(raw)
		if berr != nil {
			n := d.parseBuild(string(raw), failed)
			if d.cgoBlock { // the build ran cgo, which cannot work on wasm: name the cgo-only dependencies that made it
				n += d.blameCgoOnly()
			}
			if n == 0 && len(bad) == 0 {
				r.Unparsed += string(raw)
			}
		}
	}
	d.scan()
	sortFindings(r.Failures)
	sortFindings(r.Warnings)
	if err := o.done(); err != nil { // go build (or the lazy cgo go list) was killed
		return nil, err
	}
	return r, nil
}

type differ struct {
	o        Options             // options the go tool is run with
	by       map[string]*lpkg    // loaded packages by import path
	ps       []lpkg              // loaded packages in go list order
	rep      *Report             // report being filled in
	parent   map[string]string   // BFS tree from the requested packages
	cgo      map[string][]string // import path -> cgo files (loaded lazily)
	cgoRan   bool                // true once the lazy cgo go list has run
	cgoOnly  map[string]string   // import path -> Dir of each cgo-only package of the lazy cgo list
	cgoImp   map[string]string   // import path -> the first importer of a cgo-only package that itself builds without cgo
	cgoBlock bool                // a "# runtime/cgo" block was in a build's output: the build ran cgo, which cannot work on wasm
}

// parents records, for each package, who imported it first from a root.
func (d *differ) parents() {
	d.parent = map[string]string{}
	var q []string
	for _, p := range d.ps {
		if !p.DepOnly {
			d.parent[p.ImportPath] = ""
			q = append(q, p.ImportPath)
		}
	}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		if p := d.by[cur]; p != nil {
			for _, im := range p.Imports {
				if _, seen := d.parent[im]; !seen {
					d.parent[im] = cur
					q = append(q, im)
				}
			}
		}
	}
}

func (d *differ) via(pkg string) []string {
	var chain []string
	for p := d.parent[pkg]; p != ""; p = d.parent[p] {
		chain = append([]string{strip(p)}, chain...) // "p_test [p.test]" imports a dependency only for its test
	}
	return chain
}

// strip drops the " [p.test]" suffix go list -test and go test -c put on a
// test variant: the name the report uses for it.
func strip(importPath string) string {
	if i := strings.Index(importPath, " ["); i >= 0 {
		return importPath[:i]
	}
	return importPath
}

// testMain is the generated main package of a test binary ("p.test").
func testMain(p lpkg) bool { return p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test") }

// variant is a package go list -test adds for a test binary: a test variant
// ("p [p.test]", "p_test [p.test]") or the generated main. It is never a
// build target, a cgo root or scanned; its plain package is.
func variant(p lpkg) bool { return p.ForTest != "" || testMain(p) }

// dupLoadErr: p is the test variant of a package whose own load error is
// reported, so p's (the same one) is not reported again.
func dupLoadErr(by map[string]*lpkg, p lpkg) bool {
	plain := by[strip(p.ImportPath)]
	return plain.ImportPath != p.ImportPath && plain.Error != nil
}

// index maps import paths to packages. A test variant is also found under its
// stripped name, unless that name is a package of its own.
func index(ps []lpkg) map[string]*lpkg {
	by := map[string]*lpkg{}
	for i := range ps {
		by[ps[i].ImportPath] = &ps[i]
	}
	for i := range ps {
		if s := strip(ps[i].ImportPath); by[s] == nil {
			by[s] = &ps[i]
		}
	}
	return by
}

// buildArgs is the go command that compiles pkgs: the test binaries with
// Tests, else the packages.
func (o Options) buildArgs(flags, pkgs []string) []string {
	if o.Tests {
		return append(append([]string{"test", "-c", "-o", os.DevNull}, flags...), pkgs...)
	}
	return append(append(append([]string{"build", "-o", os.DevNull}, flags...), "--"), pkgs...)
}

// Comparison is the result of Compare: the wasip1 diagnosis and, when that
// failed, the native build of the same packages, which decides between a
// limit (builds natively) and a compile error (fails natively too).
type Comparison struct {
	Wasip1 *Report // the diagnosis for wasip1/wasm; never nil
	// Native is the native build; nil when the wasip1 build succeeded and
	// nothing native ran. A native build that could not be judged is
	// Compare's error, never a Native with no failures.
	Native *Native
}

// Native is the result of the native half of Compare.
type Native struct {
	Failed []string // packages that fail to build natively, as the report names them, sorted; empty = all build
	Setup  []string // of Failed, the packages go test ends "[setup failed]": the go command never compiled them, sorted
	// Unbuilt is every package, by plain import path, that the native go
	// command never compiled, read from the native package graph (see
	// unbuilt): it imports, directly or not, a package the native build
	// blames, or it lies in the import closure of a target go ended
	// "[setup failed]" and in that of no target that got past setup; sorted,
	// nil when the native build succeeded or every package it reached compiled.
	Unbuilt []string
	Raw     string // output of the native go command, kept for -v
}

// NativeEnv is the pairs that make a go build native, the one form Compare's
// native half and mangosim check's and exec's own native builds append after
// the process's environment (R1): GOOS and GOARCH set to the host platform
// and GOFLAGS cleared, so whatever the shell's mangosim env exported (the
// wasip1 target, the overlay and modfile flags) stays out of the native
// build, then extra after them (the undo of a shadow GOROOT and of GOWORK=off,
// the user's own GOFLAGS), where a later pair wins.
func NativeEnv(extra ...string) []string {
	return append([]string{"GOOS=" + runtime.GOOS, "GOARCH=" + runtime.GOARCH, "GOFLAGS="}, extra...)
}

// Compare diagnoses patterns for wasip1/wasm and, only when that fails,
// builds the same packages for the host with Options.NativeEnv and none of
// Options.Env. A non-nil error is an internal failure or a half that could
// not be judged (go missing, output with no package to blame, Ctx done).
// Native output that blames no package is no error when every wasip1
// failure is a pattern not found: Native.Failed is then nil.
func Compare(o Options, patterns []string) (*Comparison, error) {
	rep, err := Diagnose(o, patterns)
	if err != nil {
		return nil, err
	}
	if rep.Unparsed != "" {
		return nil, fmt.Errorf("the wasip1 build failed and no package could be blamed:\n%s", rep.Unparsed)
	}
	c := &Comparison{Wasip1: rep}
	if rep.Ok() {
		return c, nil
	}
	n := o
	n.Env = nil // mangosim's overlay and modfile flags stay out of the native half
	env := NativeEnv(o.NativeEnv...)
	so, se, berr := n.run(env, n.buildArgs(nil, patterns)...)
	if err := o.done(); err != nil {
		return nil, err
	}
	c.Native = &Native{Raw: string(append(se, so...))}
	if berr == nil {
		return c, nil
	}
	var bad []string
	if c.Native.Failed, c.Native.Setup, bad = nativeFailed(c.Native.Raw); c.Native.Failed == nil {
		if onlyPattern(rep.Failures) { // a pattern not found is no limit, whatever the native half printed
			return c, nil
		}
		return nil, fmt.Errorf("the native build failed and no package could be blamed: %v\n%s", berr, c.Native.Raw)
	}
	// go compiles a package only after its imports compiled, and names a
	// setup failure by the target, not by the package whose file broke the
	// load, so which packages it never compiled is read from the native
	// package graph: the wasip1 one lacks the native-only imports (a
	// _linux.go file's) and holds the wasip1-only ones.
	ps, _, err := n.list(env, graphFields, patterns)
	if err := o.done(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("the native build failed and its packages could not be listed: %v", err)
	}
	c.Native.Unbuilt = unbuilt(ps, o.Tests, c.Native.Setup, bad)
	return c, nil
}

// onlyPattern says whether fs holds a failure and each is a pattern that
// was not found (class Pattern).
func onlyPattern(fs []Finding) bool {
	for _, f := range fs {
		if f.Class != Pattern {
			return false
		}
	}
	return len(fs) > 0
}

// graphFields are the go list fields unbuilt reads.
const graphFields = "ImportPath,Name,ForTest,DepOnly,Imports"

// unbuilt is the set, by plain import path and sorted, of the packages of ps
// (go list -deps of the native build's patterns) that the go command never
// compiled. One kind imports, directly or not, a package of bad (each as the
// native build named it, a test variant with its " [p.test]"): go compiles a
// package only after all its imports compiled. The other kind lies in the
// import closure of a target in setup ("[setup failed]") and in that of no
// target that got past setup. A setup target's external test package is in
// its closure even when ps does not hold it: go names that test binary's
// setup failure by the target. A setup target that ps does not hold as a
// target, or a package of bad that ps does not hold, has importers nothing
// shows, so then every package of ps that no target past setup reaches, or
// every package of ps, is unbuilt (fail closed).
func unbuilt(ps []lpkg, tests bool, setup, bad []string) []string {
	d := &differ{o: Options{Tests: tests}, by: index(ps), ps: ps}
	var stopped, past []string
	for _, p := range ps {
		switch {
		case p.DepOnly || variant(p):
		case slices.Contains(setup, p.ImportPath):
			stopped = append(stopped, p.ImportPath)
		default:
			past = append(past, p.ImportPath)
		}
	}
	in := d.closure(flat(d.roots(stopped)))
	for _, s := range setup {
		in[s+"_test"] = true
		if !slices.Contains(stopped, s) {
			for _, p := range ps {
				in[strip(p.ImportPath)] = true
			}
		}
	}
	for p := range d.closure(flat(d.roots(past))) {
		delete(in, p)
	}
	for p := range importers(ps, bad) {
		in[p] = true
	}
	return slices.Sorted(maps.Keys(in))
}

// importers is the set, by plain import path, of the packages of ps that
// import, directly or not, a package of bad (matched by exact import path);
// every package of ps when ps does not hold one of bad.
func importers(ps []lpkg, bad []string) map[string]bool {
	up, known := map[string][]string{}, map[string]bool{}
	for _, p := range ps {
		known[p.ImportPath] = true
		for _, im := range p.Imports {
			up[im] = append(up[im], p.ImportPath)
		}
	}
	out, seen := map[string]bool{}, map[string]bool{}
	var q []string
	for _, b := range bad {
		if !known[b] {
			for _, p := range ps {
				out[strip(p.ImportPath)] = true
			}
			return out
		}
		q = append(q, up[b]...)
	}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		if !seen[cur] {
			seen[cur], out[strip(cur)] = true, true
			q = append(q, up[cur]...)
		}
	}
	return out
}

// nativeLoadRE is go's line for a package that does not load natively:
// "package p: <error>", or "package p" with the import chain indented below.
// go test -c then also prints "FAIL\tp [setup failed]" (or "[build failed]").
var nativeLoadRE = regexp.MustCompile(`^(?:package (\S+)(?::|$)|FAIL\t(\S+) \[(setup|build) failed\]$)`)

// noTestsRE is go test's line for a package with no _test.go file.
var noTestsRE = regexp.MustCompile(`^\?   \t\S+\t\[no test files\]$`)

// nativeFailed reads the failing native build's output: the packages of its
// "# p" blocks and its "package p" load errors (failed), and of those the
// packages of its "FAIL\tp [setup failed]" lines (setup), each sorted; and
// the packages go blames errors on (bad), in output order: each compile
// block's header as go prints it ("p" or "p [q.test]"), and each load
// error's p. A vet block's package compiled, so neither its "# [p]" nor the
// bare "# p" go test prints right above it is in bad. Nor is one "# p" when
// "FAIL\tp [setup failed]" ends the block a "# p" opened: go prints a load
// error in p or in p's test files under such a header, and p's plain package
// may still have compiled for its importers (a load error in p's non-test
// files fails every target that imports p in setup too, which unbuilt's
// setup part covers). go may print p's own compile block between that load
// error and its FAIL line; both headers read "p", so one stays in bad. A
// "package p" line stays, and so does the header when another package's
// block comes between (p's importers are then unbuilt: it fails closed).
// All are nil when any
// other line is not an error line or an indented line under one of those,
// "go: downloading", go test's exact "?   \tp\t[no test files]", or go test's
// bare "FAIL" summary (which names no package), so that a package no line
// names can never read as building natively (a limit). The no-test line is
// accepted for any p, not only a requested one: the wasip1 go list drops a
// package a wildcard matches when wasip1 excludes all its files, while the
// native go test keeps it, and the line only says that p built natively, so
// accepting it never hides a failure.
func nativeFailed(raw string) (failed, setup, bad []string) {
	seen, stopped := map[string]bool{}, map[string]bool{}
	inBlock, bare := false, "" // bare: the package of the previous line when it was a "# p" header
	head := -1                 // the index in bad of the current block's "# p" header
	for _, line := range strings.Split(raw, "\n") {
		name, prev := "", bare
		bare = ""
		if p, vet, ok := Block(line); ok {
			name, head = p, -1
			switch {
			case vet && prev == p: // go test's "# p" over "# [p]": p compiled
				bad = bad[:len(bad)-1]
			case !vet:
				bad, bare, head = append(bad, strings.TrimPrefix(line, "# ")), p, len(bad)
			}
		} else if m := nativeLoadRE.FindStringSubmatch(line); m != nil {
			name = m[1] + m[2] // one of the two is ""
			if m[1] != "" {
				bad = append(bad, m[1])
			}
			if m[3] == "setup" {
				stopped[name] = true // plain: \S+ holds no " [p.test]"
				// the header over this load error: that block compiled nothing
				if head >= 0 && bad[head] == name {
					bad = slices.Delete(bad, head, head+1)
				}
			}
			if m[2] != "" { // a FAIL line ends the block
				head = -1
			}
		}
		switch {
		case name != "":
			seen[strip(name)], inBlock = true, true
		case noTestsRE.MatchString(line): // built natively; it has no test to compile
			inBlock, head = false, -1
		case line == "FAIL": // go test -c's summary after a failure; blames nothing
			inBlock, head = false, -1
		case line == "" || strings.HasPrefix(line, "go: downloading "):
		case inBlock && (posRE.MatchString(line) || strings.HasPrefix(line, "\t")):
		default:
			return nil, nil, nil
		}
	}
	return slices.Sorted(maps.Keys(seen)), slices.Sorted(maps.Keys(stopped)), bad
}

// compiled is the set of packages, by plain import path, that the go command
// building targets compiles: the closure of each target's roots. A target
// with a tainted root gets a setup failure and compiles nothing, so it adds
// nothing: the target and its dependencies are then built as packages in the
// second group, never left out.
func (d *differ) compiled(targets []string, bad map[string]bool) map[string]bool {
	var q []string
	for _, rs := range d.roots(targets) {
		clean := true
		for _, r := range rs {
			clean = clean && !d.tainted(r, bad, map[string]bool{})
		}
		if clean {
			q = append(q, rs...)
		}
	}
	return d.closure(q)
}

// roots maps each target to the packages the go command building it starts
// from: the target and, with Tests, the packages go list -test made for its
// test binary (ForTest; the generated main imports only those and the
// standard library).
func (d *differ) roots(targets []string) map[string][]string {
	roots := map[string][]string{}
	for _, t := range targets {
		roots[t] = []string{t}
	}
	if d.o.Tests {
		for _, p := range d.ps {
			if rs, ok := roots[p.ForTest]; ok && p.ForTest != "" {
				roots[p.ForTest] = append(rs, p.ImportPath)
			}
		}
	}
	return roots
}

// flat is every root of roots, in no order.
func flat(roots map[string][]string) []string {
	var q []string
	for _, rs := range roots {
		q = append(q, rs...)
	}
	return q
}

// closure is the set, by plain import path, of the packages q holds and
// those they import, transitively.
func (d *differ) closure(q []string) map[string]bool {
	seen, built := map[string]bool{}, map[string]bool{}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		if seen[cur] {
			continue
		}
		seen[cur], built[strip(cur)] = true, true
		if p := d.by[cur]; p != nil {
			q = append(q, p.Imports...)
		}
	}
	return built
}

// tainted: pkg is bad or imports (transitively) a bad package.
func (d *differ) tainted(pkg string, bad, seen map[string]bool) bool {
	if bad[pkg] {
		return true
	}
	if seen[pkg] {
		return false
	}
	seen[pkg] = true
	if p := d.by[pkg]; p != nil {
		for _, im := range p.Imports {
			if d.tainted(im, bad, seen) {
				return true
			}
		}
	}
	return false
}

var (
	// blockRE is the header of go's block of errors for one package: "# p",
	// with go test -c "# p [p.test]", or go vet's "# [p]" (go test runs vet).
	// Group 1 is "[" for vet's form; group 2 is the package p.
	blockRE = regexp.MustCompile(`^# (\[?)([^\s\[\]]+)`)
	posRE   = regexp.MustCompile(`^(\S+?\.go:\d+(?::\d+)?): (.*)$`)
)

// Block reads the header line of go's block of errors for one package: "# p",
// "# p [p.test]" (go test -c) or "# [p]" (go vet). pkg is p, as the report
// names it; vet is true for go vet's form; ok is false for any other line.
func Block(line string) (pkg string, vet, ok bool) {
	m := blockRE.FindStringSubmatch(line)
	if m == nil {
		return "", false, false
	}
	return m[2], m[1] == "[", true
}

// parseBuild reads go build's "# pkg" blocks and returns how many errors it
// attributed. A finding in a vet block is class Vet. It adds to failed each
// plain package with a compile error outside a _test.go file: a block with
// only a setup failure ("# p" over "package p (test)"), only test-file
// errors or only vet findings (vet runs on a package that compiled) does not
// stop p from compiling. Two things the compiler does not put in a block it
// attributes too: the load error of a dependency go fails to load ("package
// <root>" over a tab-indented "imports p: build constraints exclude all Go
// files"), which only a build that reaches p can print, is blamed on p; and
// a "# runtime/cgo" block marks d.cgoBlock, so the caller blames the
// cgo-only dependencies that made the build run cgo at all.
func (d *differ) parseBuild(out string, failed map[string]bool) int {
	pkg, vet, n := "", false, 0
	for _, line := range strings.Split(out, "\n") {
		if p, v, ok := Block(line); ok {
			pkg, vet = p, v
			if p == "runtime/cgo" && !v {
				d.cgoBlock = true
			}
		} else if m := loadErrRE.FindStringSubmatch(line); m != nil {
			if d.addCgoOnly(m[1], m[2]) {
				n++
			}
		} else if m := posRE.FindStringSubmatch(line); m != nil && pkg != "" {
			if vet {
				d.addAs(&d.rep.Failures, Vet, pkg, m[1], m[2])
			} else {
				d.add(&d.rep.Failures, pkg, m[1], m[2])
				if !strings.Contains(m[1], "_test.go:") {
					failed[strip(pkg)] = true
				}
			}
			n++
		}
	}
	return n
}

// loadErrRE is go build's line for a dependency that failed to load, as
// against a "# p" block for one that failed to compile. Go prints it under
// the "package <root>" line of the command that imports p, tab-indented:
// "imports p: build constraints exclude all Go files in <dir>". The one-line
// "package p: <error>" form is go's own line for a root, and a root is always
// in the go list (it runs with -e), so the list path blames it and this
// branch must not.
var loadErrRE = regexp.MustCompile(`^\timports (\S+): (.*)$`)

var (
	mmapRE  = regexp.MustCompile(`undefined: (?:syscall|unix)\.(?:Mmap|Munmap|Madvise|Mlock\w*|Munlock\w*|Msync|PROT_\w+|MAP_\w+|MADV_\w+|MS_\w+)\b`)
	flockRE = regexp.MustCompile(`undefined: (?:syscall|unix)\.(?:Flock|FcntlFlock|LOCK_\w+|F_[A-Z]LCK|F_SETLKW?|Flock_t)\b`)
	sysRE   = regexp.MustCompile(`undefined: (?:syscall|unix)\.`)
)

// known maps module paths whose wasip1 failure is documented (see
// the research notes) to a class, for the failures
// whose message does not say.
var known = []struct {
	prefix string // module or package path prefix to match
	class  Class  // class assigned to a match
}{
	{"go.etcd.io/bbolt", Mmap},
	{"go.etcd.io/etcd/client/pkg/v3/fileutil", Flock},
	{"modernc.org", NoPort}, {"github.com/mattn/go-sqlite3", CGO},
}

// classify names the cause of one message in one package.
func (d *differ) classify(pkg, msg string) Class {
	switch {
	case flockRE.MatchString(msg):
		return Flock
	case mmapRE.MatchString(msg):
		return Mmap
	}
	for _, k := range known {
		if pkg == k.prefix || strings.HasPrefix(pkg, k.prefix+"/") {
			return k.class
		}
	}
	if d.hasCgo(pkg) != nil {
		return CGO
	}
	if sysRE.MatchString(msg) {
		return Syscall
	}
	if c := d.leftOut(pkg, msg); c != "" {
		return c
	}
	return Other
}

var (
	// undefRE is a name the compiler cannot find, in the two forms it prints:
	// a plain use, and a use as an array length.
	undefRE      = regexp.MustCompile(`^(?:undefined: (\w+)|undefined array length (\w+) or missing type constraint)$`)
	excludeAllRE = regexp.MustCompile(`build constraints exclude all Go files`)
)

// leftOut is Arch or OSHelper when msg is about files that wasip1 leaves out:
// OSHelper when host GOOS with GOARCH wasm takes one in, Arch when only the
// native build (host GOOS and GOARCH) does. It is "" when neither does, so a
// file no native build reads (ignore, _name.go, a custom tag, another OS) is
// never called a limit. Only the class depends on it, never whether pkg fails.
func (d *differ) leftOut(pkg, msg string) Class {
	p := d.by[pkg]
	if p == nil || p.Dir == "" {
		return ""
	}
	if excludeAllRE.MatchString(msg) {
		for _, f := range goFiles(p.Dir) {
			if match(hostOS, p.Dir, f) {
				return OSHelper
			}
		}
		return ""
	}
	m := undefRE.FindStringSubmatch(msg)
	if m == nil {
		return ""
	}
	fs := declaredIn(p.Dir, m[1]+m[2])
	for _, f := range fs {
		if match(hostOS, p.Dir, f) {
			return OSHelper
		}
	}
	for _, f := range fs {
		if match(native, p.Dir, f) {
			return Arch
		}
	}
	return ""
}

var (
	// wasip1Ctx, hostOS and native are the file filters: the guest's target,
	// the same with GOOS set to the host's, and the host's own. cgo is off in
	// all three, as in the guest build, so a cgo file is never a limit here.
	wasip1Ctx = buildCtx("wasip1", "wasm")
	hostOS    = buildCtx(runtime.GOOS, "wasm")
	native    = buildCtx(runtime.GOOS, runtime.GOARCH)
)

func buildCtx(goos, goarch string) build.Context {
	c := build.Default
	c.GOOS, c.GOARCH, c.CgoEnabled = goos, goarch, false
	return c
}

func match(c build.Context, dir, file string) bool {
	ok, err := c.MatchFile(dir, file)
	return ok && err == nil
}

func goFiles(dir string) []string {
	es, _ := os.ReadDir(dir)
	var fs []string
	for _, e := range es {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			fs = append(fs, e.Name())
		}
	}
	return fs
}

// declaredIn is the files in dir, left out of the wasip1 build, that declare
// name at package level; nil = none. A file that does not parse is skipped.
func declaredIn(dir, name string) []string {
	var fs []string
	for _, f := range goFiles(dir) {
		if match(wasip1Ctx, dir, f) {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, f), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range af.Decls {
			if declares(decl, name) {
				fs = append(fs, f)
				break
			}
		}
	}
	return fs
}

func declares(decl ast.Decl, name string) bool {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return d.Recv == nil && d.Name.Name == name
	case *ast.GenDecl:
		for _, sp := range d.Specs {
			switch sp := sp.(type) {
			case *ast.ValueSpec:
				for _, n := range sp.Names {
					if n.Name == name {
						return true
					}
				}
			case *ast.TypeSpec:
				if sp.Name.Name == name {
					return true
				}
			}
		}
	}
	return false
}

// hasCgo asks go list with cgo on, which fills CgoFiles for the packages that
// have them. Under CGO_ENABLED=0 those files are dropped, which is why the
// failure otherwise reads "build constraints exclude all Go files" or
// "undefined: helper". The same pass fills cgoOnly with the packages whose
// only files for wasip1 are cgo files, or that go cannot load for wasip1 at
// all although a cgo build reaches them: those need cgo, which wasip1 lacks,
// whatever CGO_ENABLED says.
func (d *differ) hasCgo(pkg string) []string {
	d.runCgoList()
	return d.cgo[pkg]
}

// runCgoList runs the lazy go list with cgo on over the requested packages
// and their dependencies, once. A non-standard package of it is cgo-only when
// its CgoFiles are set and it has no plain Go files (a package that also has
// plain files builds without cgo), or when go reports it excluded from the
// build all the same (a cgo file it cannot process reports both ways). A
// package the wasip1 go list without cgo loaded is never cgo-only: it builds
// without cgo, whatever cgo would add. For each cgo-only package it also
// records the first importer (in go list order) that itself builds without
// cgo — it is in the cgo-off list — because that importer is the non-cgo
// fallback the fix names: with cgo off its cgo file is dropped and the import
// with it.
func (d *differ) runCgoList() {
	if d.cgoRan {
		return
	}
	d.cgoRan = true
	d.cgo = map[string][]string{}
	d.cgoOnly = map[string]string{}
	d.cgoImp = map[string]string{}
	var roots []string
	for _, p := range d.ps {
		if !p.DepOnly && !variant(p) {
			roots = append(roots, p.ImportPath)
		}
	}
	if ps, _, err := d.o.list([]string{wasip1, "GOARCH=wasm", "CGO_ENABLED=1"}, "ImportPath,Dir,Standard,GoFiles,CgoFiles,Imports,Error", roots); err == nil {
		for _, p := range ps {
			if p.Standard || len(p.CgoFiles) == 0 {
				continue
			}
			for _, f := range p.CgoFiles {
				d.cgo[p.ImportPath] = append(d.cgo[p.ImportPath], filepath.Join(p.Dir, f))
			}
			if _, listed := d.by[p.ImportPath]; listed {
				continue
			}
			if len(p.GoFiles) == 0 || (p.Error != nil && excludeAllRE.MatchString(p.Error.Err)) {
				d.cgoOnly[p.ImportPath] = p.Dir
			}
		}
		for _, p := range ps {
			if d.by[p.ImportPath] == nil {
				continue // the importer itself needs cgo: it promises no fallback
			}
			for _, imp := range p.Imports {
				if d.cgoOnly[imp] != "" && d.cgoImp[imp] == "" {
					d.cgoImp[imp] = p.ImportPath
				}
			}
		}
	}
}

// cgoOnFix is the fix of a finding whose package the build reached only with
// cgo on: with cgo off the build does not load pkg at all (it is not in the
// cgo-off list), so CGO_ENABLED=0 is the one-step remedy, and when an
// importer of pkg builds without cgo it is the non-cgo fallback — the library
// need not be replaced.
func (d *differ) cgoOnFix(pkg string) string {
	if imp := d.cgoImp[pkg]; imp != "" {
		return "set CGO_ENABLED=0 (or unset it): " + imp + " then builds without cgo and no longer imports " + pkg
	}
	return "set CGO_ENABLED=0 (or unset it): with cgo off the build does not reach " + pkg
}

// addCgoOnly blames the cgo-only package pkg with go's own load error msg: a
// module that has no Go files for wasip1 and needs cgo, which wasip1 lacks.
// It reports whether it blamed: a pkg the cgo list does not know stays
// unblamed (the list is the evidence that the package needs cgo), so the
// caller keeps the failure unattributed. A package the cgo-off list loaded is
// never in cgoOnly, so blaming it twice — from the list and from the build's
// echo of its load error — cannot happen.
func (d *differ) addCgoOnly(pkg, msg string) bool {
	d.runCgoList()
	dir, ok := d.cgoOnly[pkg]
	if !ok {
		return false
	}
	d.addAsFix(&d.rep.Failures, CGO, pkg, dir, msg, d.cgoOnFix(pkg))
	return true
}

// cgoRanMsg is the message of a finding the "# runtime/cgo" block led to:
// there go printed no load error (the build stops before one), so the finding
// says what happened instead of wording a message as if go had.
const cgoRanMsg = "the build ran with cgo on (CGO_ENABLED=1), which wasip1 cannot do"

// blameCgoOnly blames every cgo-only dependency the cgo list found: the build
// ran cgo (a "# runtime/cgo" block in its output), which cannot work on wasm,
// and each of these packages is in the build only through cgo, so it fails
// wherever CGO_ENABLED points. It returns how many findings it added.
func (d *differ) blameCgoOnly() int {
	d.runCgoList()
	n := 0
	for _, pkg := range slices.Sorted(maps.Keys(d.cgoOnly)) {
		d.addAsFix(&d.rep.Failures, CGO, pkg, d.cgoOnly[pkg], cgoRanMsg, d.cgoOnFix(pkg))
		n++
	}
	return n
}

// CgoNote starts the note that ends a CGO finding's first message for a
// package the cgo-off build loaded: its cgo files were dropped from that
// build. CgoRanNote is the note for a package only a cgo-on build reaches:
// its cgo files are what made the build run cgo. The compiler's message (or
// the cgo-on finding's own) is the text before the note.
const (
	CgoNote    = " (cgo files, dropped when cross-compiling: "
	CgoRanNote = " (its only files for wasip1 are cgo files: "
)

var patternErrRE = regexp.MustCompile(`no required module provides package|cannot find package|cannot find module|missing go.sum entry|is not in std|import cycle|directory not found|matched no packages`)

func (d *differ) add(list *[]Finding, pkg, pos, msg string) {
	d.addAs(list, d.classify(pkg, msg), pkg, pos, msg)
}

func (d *differ) addAs(list *[]Finding, c Class, pkg, pos, msg string) {
	d.addAsFix(list, c, pkg, pos, msg, "")
}

// addAsFix appends to list the finding for one message, as addAs does, with
// fix in place of Fix(c, pkg) when fix is not empty.
func (d *differ) addAsFix(list *[]Finding, c Class, pkg, pos, msg, fix string) {
	pkg = strip(pkg)
	for i := range *list {
		if f := &(*list)[i]; f.Package == pkg && f.Class == c {
			f.Msgs = append(f.Msgs, msg)
			f.Poss = append(f.Poss, relTo(d.o.Dir, pos))
			return
		}
	}
	if c == CGO {
		if files := d.hasCgo(pkg); files != nil {
			var names []string
			for _, f := range files {
				names = append(names, filepath.Base(f))
			}
			if _, listed := d.by[pkg]; listed {
				// the build ran with cgo off: the files were dropped from it
				msg += CgoNote + strings.Join(names, ", ") + ")"
			} else {
				// the build reached the package only with cgo on: its cgo
				// files are what made the build run cgo, which wasip1 cannot
				// do — they were not dropped from anything
				msg += CgoRanNote + strings.Join(names, ", ") + ")"
			}
			if strings.HasPrefix(msg, "build constraints exclude") { // point at the file, not the importer
				fset := token.NewFileSet()
				if af, err := parser.ParseFile(fset, files[0], nil, parser.ImportsOnly); err == nil {
					for _, im := range af.Imports {
						if im.Path.Value == `"C"` {
							pos = fset.Position(im.Pos()).String()
						}
					}
				}
			}
		}
	}
	if fix == "" {
		fix = Fix(c, pkg)
	}
	// Own: go list placed the package in the main module. A package go list
	// did not load (a pattern, the standard library) is not the caller's code.
	p := d.by[pkg]
	own := p != nil && p.Module != nil && p.Module.Main
	pos = relTo(d.o.Dir, pos)
	*list = append(*list, Finding{Class: c, Package: pkg, Pos: pos, Msgs: []string{msg}, Poss: []string{pos}, Via: d.via(pkg), Fix: fix, Own: own})
}

func sortFindings(f []Finding) {
	sort.SliceStable(f, func(i, j int) bool {
		if f[i].Package != f[j].Package {
			return f[i].Package < f[j].Package
		}
		return f[i].Class < f[j].Class
	})
}

// importPos finds the line in importer that imports target.
func (d *differ) importPos(importer, target string) string {
	p := d.by[importer]
	if p == nil {
		return ""
	}
	fset := token.NewFileSet()
	for _, f := range p.GoFiles {
		af, err := parser.ParseFile(fset, filepath.Join(p.Dir, f), nil, parser.ImportsOnly)
		if err != nil {
			continue
		}
		for _, im := range af.Imports {
			if s, _ := strconv.Unquote(im.Path.Value); s == target {
				return fset.Position(im.Pos()).String()
			}
		}
	}
	return ""
}

// udpFuncs are the net functions that open UDP sockets.
var udpFuncs = map[string]bool{"ListenUDP": true, "DialUDP": true, "ListenMulticastUDP": true, "ListenPacket": true, "Dial": true, "DialTimeout": true}

// scan adds the run-time-only warnings for every non-standard package that
// compiles: an os/exec import, and calls that open UDP sockets.
func (d *differ) scan() {
	for _, p := range d.ps {
		if p.Standard || p.Error != nil || variant(p) {
			continue
		}
		if len(p.GoFiles) > 0 {
			// A package whose directory is not on disk (a virtual overlay
			// directory, see compat.PrepareGuest) cannot be read: say so,
			// instead of reporting a clean scan.
			if _, err := os.Stat(p.Dir); err != nil {
				d.warn(Other, p, token.Position{Filename: p.Dir}, "the source directory cannot be read, so the run-time scan (os/exec, UDP) skipped this package: "+err.Error())
				d.rep.Warnings[len(d.rep.Warnings)-1].Fix = "the diagnosis needs a real directory for every package: use compat.Prepare (real copies), not PrepareGuest, for the flags of a diagnosis"
				continue
			}
		}
		fset := token.NewFileSet()
		for _, f := range p.GoFiles {
			af, err := parser.ParseFile(fset, filepath.Join(p.Dir, f), nil, 0)
			if err != nil {
				continue
			}
			netName := ""
			for _, im := range af.Imports {
				switch s, _ := strconv.Unquote(im.Path.Value); s {
				case "os/exec":
					d.warn(Exec, p, fset.Position(im.Pos()), `imports "os/exec"`)
				case "net":
					netName = "net"
					if im.Name != nil {
						netName = im.Name.Name
					}
				}
			}
			if netName == "" {
				continue
			}
			ast.Inspect(af, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == netName && udpFuncs[sel.Sel.Name] {
					// Dial and DialTimeout open UDP only for a "udp..." literal.
					if (sel.Sel.Name == "Dial" || sel.Sel.Name == "DialTimeout") && !udpLiteral(call) {
						return true
					}
					d.warn(UDP, p, fset.Position(call.Pos()), "calls net."+sel.Sel.Name)
				}
				return true
			})
		}
	}
}

func udpLiteral(call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok {
		return false
	}
	s, _ := strconv.Unquote(lit.Value)
	return strings.HasPrefix(s, "udp")
}

func (d *differ) warn(c Class, p lpkg, pos token.Position, msg string) {
	pos.Filename = relTo(d.o.Dir, pos.Filename)
	for i := range d.rep.Warnings {
		if f := &d.rep.Warnings[i]; f.Package == p.ImportPath && f.Class == c {
			f.Msgs = append(f.Msgs, msg)
			f.Poss = append(f.Poss, pos.String())
			return
		}
	}
	d.rep.Warnings = append(d.rep.Warnings, Finding{Class: c, Package: p.ImportPath, Pos: pos.String(), Msgs: []string{msg}, Poss: []string{pos.String()}, Via: d.via(p.ImportPath), Fix: Fix(c, p.ImportPath), Own: p.Module == nil || p.Module.Main})
}

func relTo(dir, file string) string {
	if !filepath.IsAbs(file) {
		return file
	}
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if r, err := filepath.Rel(dir, file); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return file
}
