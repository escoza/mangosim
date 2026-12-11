package main

import (
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// initData holds the crash-test templates of mangosim init, one per shape.
//
//go:embed initdata/crash_kv.go.tmpl
var initData embed.FS

// initToken is the only token init replaces in a shape's template: the
// package name the test file is written into.
const initToken = "__PACKAGE__"

// initShape is one row of initShapes: a kind of crash test `mangosim init
// crash` can write.
type initShape struct {
	name     string // the -shape value, and how the help text lists it
	template string // the embedded template file, relative to initData's root
	testFunc string // the test function the template defines, named in the next-steps text
	blank    string // the function the template leaves for the user to fill in
}

// initShapes is the shape table: add a row with its template for a new shape.
var initShapes = []initShape{
	{name: "kv", template: "initdata/crash_kv.go.tmpl", testFunc: "TestCrashKV", blank: "openCrashKV"},
}

// initArgs is the typed value initParse returns: the words of `mangosim init
// crash` after the flags are read.
type initArgs struct {
	shape string // -shape: the shape row's name
	dir   string // -dir: the package directory to write into, as given
	help  bool   // -h was given: print the flags and the paragraph, write nothing
}

// initRequest is what initRun writes and initReport prints: a validated request.
type initRequest struct {
	shape initShape // the row the file is written from
	dir   string    // the cleaned package directory
	pkg   string    // the package name read from the directory
	path  string    // the file to create: <dir>/crash_test.go
	bytes []byte    // the template with pkg filled in
}

// initCmd is `mangosim init crash [-shape kv] [-dir <package dir>]`: it
// writes a crash test into <dir>/crash_test.go and prints the next steps.
// Exit 0 on success and on -h, 2 on a refusal (nothing is written), 1 when
// the write fails.
func initCmd(args []string, stdout, stderr io.Writer) int {
	return initCommand(args, stdout, stderr, initRun)
}

// initCommand is initCmd with the write step passed in, so a test can fail
// the write after a good plan without a race: a file that appears between
// initPlan and the write, or a write that errors. The production path is
// initRun.
func initCommand(args []string, stdout, stderr io.Writer, run func(initRequest) error) int {
	// `mangosim init -h` is the help text the golden runs; the subcommand
	// word comes after it only when a command follows.
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		_, rc := initParse(args[:1], stderr)
		return rc
	}
	if len(args) == 0 || args[0] != "crash" {
		fmt.Fprintln(stderr, "mangosim init: usage: mangosim init crash [-shape "+initShapeNames()+"] [-dir <package dir>]")
		return 2
	}
	a, rc := initParse(args[1:], stderr)
	if rc != 0 || a.help {
		return rc
	}
	p, err := initPlan(a)
	if err != nil {
		fmt.Fprintln(stderr, "mangosim init:", err)
		return 2
	}
	if err := run(p); err != nil {
		fmt.Fprintln(stderr, "mangosim init:", err)
		return 1
	}
	initReport(stdout, p)
	return 0
}

// initParse reads the flags of `mangosim init crash` into a typed value. It
// writes the flag set's own errors and its -h text to stderr; a non-zero rc
// is the exit code to return.
func initParse(args []string, stderr io.Writer) (initArgs, int) {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var a initArgs
	fs.StringVar(&a.shape, "shape", initShapes[0].name, "crash-test shape to write ("+initShapeNames()+")")
	fs.StringVar(&a.dir, "dir", ".", "package directory to write crash_test.go into")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim init crash [-shape "+initShapeNames()+"] [-dir <package dir>]")
		fmt.Fprintln(stderr, "Writes <dir>/crash_test.go for the shape: a seeded workload, a power loss at a seeded disk operation, a reopen, and a check against a model. The store calls are left as marked blanks to fill in. Shapes: "+initShapeNames()+".")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.help = true
			return a, 0
		}
		return a, 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "mangosim init: unexpected argument %q\n", fs.Arg(0))
		return a, 2
	}
	// -dir's default is ".", so an empty value is always the user's own
	// -dir "": refuse it here rather than let initPlan clean it to "." and
	// write into the current directory. No file has been touched yet.
	if a.dir == "" {
		fmt.Fprintln(stderr, "mangosim init: -dir is empty (use -dir . for the current directory)")
		return a, 2
	}
	return a, 0
}

// initPlan checks a request and builds what initRun writes. Every refusal
// happens here, before the file is created: an unknown shape, a -dir that is
// not a directory, an existing crash_test.go, and a directory whose non-test
// .go files do not name exactly one package.
func initPlan(a initArgs) (initRequest, error) {
	shape, ok := initShapeOf(a.shape)
	if !ok {
		return initRequest{}, fmt.Errorf("unknown shape %q (shapes: %s)", a.shape, initShapeNames())
	}
	dir := filepath.Clean(a.dir)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return initRequest{}, fmt.Errorf("%s: not a directory", dir)
	}
	path := dir + "/crash_test.go"
	if _, err := os.Lstat(path); err == nil {
		return initRequest{}, fmt.Errorf("%s: already exists, not overwritten", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return initRequest{}, fmt.Errorf("%s: %w", path, err)
	}
	pkg, err := initPackage(dir)
	if err != nil {
		return initRequest{}, err
	}
	tmpl, err := initData.ReadFile(shape.template)
	if err != nil {
		return initRequest{}, fmt.Errorf("read template %s: %w", shape.template, err)
	}
	if n := strings.Count(string(tmpl), initToken); n != 1 {
		return initRequest{}, fmt.Errorf("template %s: %s appears %d times, want 1", shape.template, initToken, n)
	}
	return initRequest{
		shape: shape,
		dir:   dir,
		pkg:   pkg,
		path:  path,
		bytes: []byte(strings.Replace(string(tmpl), initToken, pkg, 1)),
	}, nil
}

// initPackage reads the package name of dir from the non-test files the go
// command would build here, taken in name order: every such file must name
// the same package. A file the build context excludes — a _test.go, a
// //go:build ignore generator, a name starting with _ or ., another GOOS —
// does not vote, since the go test the user runs next will not compile it.
func initPackage(dir string) (string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("%s: package name: %w", dir, err)
	}
	pkg, first := "", ""
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(dir, name)
		if err != nil {
			return "", fmt.Errorf("%s: package name: %s: %w", dir, name, err)
		}
		if !match {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.PackageClauseOnly)
		if err != nil {
			return "", fmt.Errorf("%s: package name: %s: %w", dir, name, err)
		}
		if first == "" {
			first, pkg = name, f.Name.Name
			continue
		}
		if f.Name.Name != pkg {
			return "", fmt.Errorf("%s: package name: %s is %s, %s is %s", dir, first, pkg, name, f.Name.Name)
		}
	}
	if pkg == "" {
		return "", fmt.Errorf("%s: no Go package (no non-test .go file)", dir)
	}
	return pkg, nil
}

// initRun creates p.path with O_EXCL and writes p.bytes; an error after the
// create removes the file it created.
func initRun(p initRequest) error {
	f, err := os.OpenFile(p.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("%s: %w", p.path, err)
	}
	if _, err := f.Write(p.bytes); err != nil {
		f.Close()
		os.Remove(p.path)
		return fmt.Errorf("%s: write: %w", p.path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(p.path)
		return fmt.Errorf("%s: close: %w", p.path, err)
	}
	return nil
}

// initReport prints the next steps after the write: where the file is and
// the two commands that run it.
func initReport(w io.Writer, p initRequest) {
	pkg := initPackagePath(p.dir)
	fmt.Fprintf(w, "wrote %s\n", p.path)
	fmt.Fprintf(w, "next: fill in %s in that file, then run\n", p.shape.blank)
	fmt.Fprintf(w, "  go test -race -count=1 -run '^%s$' %s\n", p.shape.testFunc, pkg)
	fmt.Fprintln(w, `  eval "$(mangosim env)"`)
	fmt.Fprintf(w, "  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^%s$' %s\n", p.shape.testFunc, pkg)
}

// initPackagePath is the package argument of the next-step go test commands:
// "." for the current directory, "./<dir>" for a relative one, and the path
// itself for an absolute one.
func initPackagePath(dir string) string {
	switch {
	case dir == ".":
		return "."
	case filepath.IsAbs(dir):
		return dir
	default:
		return "./" + dir
	}
}

// initShapeOf returns the row of initShapes named name, if there is one.
func initShapeOf(name string) (initShape, bool) {
	for _, s := range initShapes {
		if s.name == name {
			return s, true
		}
	}
	return initShape{}, false
}

// initShapeNames lists the names of initShapes, comma-separated, for the help
// text and the unknown-shape refusal.
func initShapeNames() string {
	names := make([]string, len(initShapes))
	for i, s := range initShapes {
		names[i] = s.name
	}
	return strings.Join(names, ", ")
}
