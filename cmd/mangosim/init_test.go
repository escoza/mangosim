package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// runInit runs `mangosim init` with args, the words after "init". workdir,
// when not empty, is the directory the command runs in. It returns the exit
// code, stdout and stderr.
func runInit(t *testing.T, workdir string, args ...string) (rc int, stdout, stderr string) {
	t.Helper()
	if workdir != "" {
		t.Chdir(workdir)
	}
	var so, se bytes.Buffer
	rc = initCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

// initStoreFixture is the fixture package of testdata/init/kv: one store.go
// the command can read the package name of.
func initStoreFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testWd, "testdata", "init", "kv", "store.go"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// initTempDir is t.TempDir checked to have no go.mod at or above it: the
// command walks up from -dir for the module root, so a go.mod above $TMPDIR
// would make the test write into that module's AGENTS.md.
func initTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	for d := abs; ; d = filepath.Dir(d) {
		if info, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && !info.IsDir() {
			t.Fatalf("%s: a go.mod at %s is at or above this test's temp dir; the command would write into that module's root", dir, d)
		}
		if parent := filepath.Dir(d); parent == d {
			return dir
		}
	}
}

// initValidDir is a temp directory holding the fixture store.go, so every
// refusal but the one under test can pass.
func initValidDir(t *testing.T) string {
	t.Helper()
	dir := initTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "store.go"), initStoreFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// initTreeSnapshot records every name under root with its kind and, for a
// regular file, its bytes, so a refusal can prove it wrote nothing.
func initTreeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			out[rel] = "dir"
		case d.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = "symlink:" + target
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = "file:" + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestInitCrashGolden: the command writes testdata/init/<shape>/crash_test.go
// byte for byte from the template and prints the next steps with the temp path.
func TestInitCrashGolden(t *testing.T) {
	rows := []struct {
		name     string   // subtest name and testdata/init/<name> directory
		args     []string // extra args before -dir (empty tests the default shape)
		blank    string   // blank function named in the next-steps line
		testFunc string   // test function named in the go test commands
	}{
		{name: "kv", blank: "openCrashKV", testFunc: "TestCrashKV"},
		{name: "log", args: []string{"-shape", "log"}, blank: "openCrashLog", testFunc: "TestCrashLog"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir := initTempDir(t)
			if err := os.WriteFile(filepath.Join(dir, "store.go"), initStoreFixture(t), 0o644); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"crash"}, row.args...)
			args = append(args, "-dir", dir)
			rc, so, se := runInit(t, "", args...)
			if rc != 0 || se != "" {
				t.Fatalf("init %s: rc %d, stderr %q; want 0 and none", strings.Join(args, " "), rc, se)
			}
			want, err := os.ReadFile(filepath.Join(testWd, "testdata", "init", row.name, "crash_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "crash_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("crash_test.go differs from testdata/init/%s/crash_test.go:\n%s", row.name, lineDiff(string(want), string(got)))
			}
			wantOut := "wrote " + dir + "/crash_test.go\n" +
				"no go.mod at or above " + dir + ": AGENTS.md not changed\n" +
				"next: fill in " + row.blank + " in that file, then run\n" +
				"  go test -race -count=1 -run '^" + row.testFunc + "$' " + dir + "\n" +
				"  eval \"$(mangosim env)\"\n" +
				"  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^" + row.testFunc + "$' " + dir + "\n"
			if so != wantOut {
				t.Errorf("stdout:\n%s\nwant:\n%s", so, wantOut)
			}
		})
	}
}

// TestInitCrashKnobComment: each shape template's one knob.Choice line is a
// comment, so the written file builds without importing package knob, and it
// is the only line naming the call.
func TestInitCrashKnobComment(t *testing.T) {
	for _, shape := range initShapes {
		t.Run(shape.name, func(t *testing.T) {
			dir := initValidDir(t)
			rc, _, se := runInit(t, "", "crash", "-shape", shape.name, "-dir", dir)
			if rc != 0 || se != "" {
				t.Fatalf("init crash -shape %s -dir %s: rc %d, stderr %q; want 0 and none", shape.name, dir, rc, se)
			}
			b, err := os.ReadFile(filepath.Join(dir, "crash_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			var hits []string
			for _, line := range strings.Split(string(b), "\n") {
				if strings.Contains(line, "knob.Choice(") {
					hits = append(hits, line)
				}
			}
			if len(hits) != 1 {
				t.Fatalf("crash_test.go holds %d lines with knob.Choice(, want 1:\n%s", len(hits), strings.Join(hits, "\n"))
			}
			if trimmed := strings.TrimLeft(hits[0], " \t"); !strings.HasPrefix(trimmed, "//") {
				t.Errorf("the knob.Choice line is not a comment, so the file would not build: %q", hits[0])
			}
			if _, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "crash_test.go"), b, 0); err != nil {
				t.Errorf("crash_test.go does not parse: %v", err)
			}
		})
	}
}

// crashBuildGOFLAGS is the GOFLAGS value TestInitCrashExampleBuilds builds
// the scratch module with: the caller's flags kept, and -mod=mod last, so it
// wins over a caller -mod. A later duplicate GOFLAGS key would drop the
// caller's flags, -p included.
func crashBuildGOFLAGS(caller string) string {
	return strings.TrimSpace(caller + " -mod=mod")
}

// crashBuildCmd is the scratch build TestInitCrashExampleBuilds runs.
func crashBuildCmd(root string) *exec.Cmd {
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off",
		"GOFLAGS="+crashBuildGOFLAGS(os.Getenv("GOFLAGS")))
	return cmd
}

// checkCrashExample builds the example for shape through run, then checks its order.
func checkCrashExample(t *testing.T, shape initShape, run func(*exec.Cmd) ([]byte, error)) {
	t.Helper()
	dir := initValidDir(t)
	rc, _, se := runInit(t, "", "crash", "-shape", shape.name, "-dir", dir)
	if rc != 0 || se != "" {
		t.Fatalf("init crash -shape %s -dir %s: rc %d, stderr %q; want 0 and none", shape.name, dir, rc, se)
	}
	b, err := os.ReadFile(filepath.Join(dir, "crash_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "func "+shape.blank+"(") {
		t.Fatalf("crash_test.go for shape %s does not define %s", shape.name, shape.blank)
	}
	// The example lines are the tab-indented comment lines after the TODO
	// that opens the block, so the prose comments and the run instructions
	// at the top of the file are left out.
	var example []string
	inExample := false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "TODO(mangosim): open your store") {
			inExample = true
			continue
		}
		if !inExample {
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimLeft(line, " \t"), "//\t")
		if !ok {
			break
		}
		example = append(example, rest)
	}
	if len(example) == 0 {
		t.Fatalf("crash_test.go holds no commented example line (//\\t...):\n%s", b)
	}
	root := initTempDir(t)
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := os.ReadFile(filepath.Join(moduleRoot(), "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	write("go.mod", "module example\n\ngo 1.26.0\n\nrequire go.escoza.com/mangosim v0.0.0\n\nreplace go.escoza.com/mangosim => "+moduleRoot()+"\n")
	write("go.sum", string(sum))
	write("mystore/mystore.go", `package mystore

// Options is the stub's option struct: an int field for the drawn knob.
type Options struct {
	SyncWrites bool
	BlockSize  int
}

func Open(dir string, o Options) (any, error) { return nil, nil }
`)
	write("example/example.go", "package example\n\nimport (\n\t\"example/mystore\"\n\n\t\"go.escoza.com/mangosim/mangosim/knob\"\n)\n\nfunc "+shape.blank+"(dir string) (any, error) {\n\t"+
		strings.Join(example, "\n\t")+"\n\treturn db, err\n}\n")
	cmd := crashBuildCmd(root)
	if out, err := run(cmd); err != nil {
		t.Errorf("the uncommented example does not build: %v\n%s", err, out)
	}
	// The order is part of the example: opts declared, the draw into its int
	// field, then Open with the drawn value. A build alone cannot see a draw
	// moved after Open (that compiles; the store never gets the value), so
	// check the order too.
	decl, draw, open := -1, -1, -1
	for i, line := range example {
		switch {
		case strings.Contains(line, "opts :="):
			decl = i
		case strings.Contains(line, "knob.Choice("):
			draw = i
		case strings.Contains(line, "mystore.Open("):
			open = i
		}
	}
	if decl < 0 || draw < 0 || open < 0 || !(decl < draw && draw < open) {
		t.Errorf("the example's order is opts:%d, knob.Choice:%d, Open:%d; want opts, then the draw, then Open:\n%s", decl, draw, open, strings.Join(example, "\n"))
	}
	// The Open call must pass the declared opts, not a fresh Options value:
	// the build and the order check above cannot tell the two apart (a field
	// assignment counts as a use of opts), but a fresh value throws the drawn
	// knob away, and a user copying the example gets a knob with no effect.
	if open >= 0 && !strings.Contains(example[open], "mystore.Open(dir, opts)") {
		t.Errorf("the example's Open line is %q; want it to pass the declared opts (mystore.Open(dir, opts)), so the drawn knob reaches the store", example[open])
	}
}

// TestInitCrashExampleBuilds: the template's commented example, uncommented
// into a scratch module with a stub mystore, builds against the real knob
// package. It declares opts, draws the knob into an int field of opts, and
// only then calls Open with that declared opts, so the drawn value reaches
// the store; a fresh Options value in the Open argument compiles and keeps
// the order, and still throws the draw away. The old order (a draw written to
// an opts the inline Open argument never declared, after the Open call) fails
// the build.
func TestInitCrashExampleBuilds(t *testing.T) {
	for _, shape := range initShapes {
		t.Run(shape.name, func(t *testing.T) {
			checkCrashExample(t, shape, (*exec.Cmd).CombinedOutput)
		})
	}
}

// TestCrashBuildGOFLAGS pins the GOFLAGS string the scratch build runs with,
// whole: the caller's flags first, -mod=mod last, so -mod=mod wins over a
// caller -mod and every other caller flag survives. The build itself cannot
// pin the order: the scratch module builds under -mod=readonly too, so a
// build with the order swapped still passes. The order is pinned here, at
// the string level.
func TestCrashBuildGOFLAGS(t *testing.T) {
	for _, c := range []struct {
		caller string // the caller's GOFLAGS, "" when unset
		want   string // the whole GOFLAGS value the build gets
	}{
		{caller: "", want: "-mod=mod"},
		{caller: "   ", want: "-mod=mod"},
		{caller: "-p=2", want: "-p=2 -mod=mod"},
		{caller: "-mod=readonly", want: "-mod=readonly -mod=mod"},
		{caller: "-p=2 -mod=vendor", want: "-p=2 -mod=vendor -mod=mod"},
	} {
		if got := crashBuildGOFLAGS(c.caller); got != c.want {
			t.Errorf("crashBuildGOFLAGS(%q) = %q, want %q", c.caller, got, c.want)
		}
	}
}

// lastEnv returns the last env entry for key, the one os/exec uses, or "".
func lastEnv(env []string, key string) string {
	last := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			last = kv
		}
	}
	return last
}

// TestCrashBuildCmdEnv pins the helper's command whole: the caller's GOFLAGS,
// GOWORK off, Dir root and the build args. The build-based test cannot see
// these, since a call site with a fixed GOFLAGS would still build.
func TestCrashBuildCmdEnv(t *testing.T) {
	root := initTempDir(t)
	for _, c := range []struct{ goflags, want string }{
		{"-p=2", "-p=2 -mod=mod"},
		{"", "-mod=mod"},
	} {
		t.Setenv("GOFLAGS", c.goflags)
		cmd := crashBuildCmd(root)
		for _, kv := range []struct{ name, got, want string }{
			{"GOFLAGS", lastEnv(cmd.Env, "GOFLAGS"), "GOFLAGS=" + c.want},
			{"GOWORK", lastEnv(cmd.Env, "GOWORK"), "GOWORK=off"},
			{"Dir", cmd.Dir, root},
			{"Args", strings.Join(cmd.Args, " "), "go build ./..."},
		} {
			if kv.got != kv.want {
				t.Errorf("caller GOFLAGS %q: %s = %q, want %q", c.goflags, kv.name, kv.got, kv.want)
			}
		}
	}
}

// TestCrashExampleBuildCommand pins the example build's command for each
// shape: one build, the caller's GOFLAGS with -mod=mod last, GOWORK off, the
// scratch Dir, and an example.go that defines the shape's blank function.
func TestCrashExampleBuildCommand(t *testing.T) {
	t.Setenv("GOFLAGS", "-p=2")
	for _, shape := range initShapes {
		t.Run(shape.name, func(t *testing.T) {
			calls := 0
			var args, path, gowork, goflags, exampleBody string
			var goMod bool
			rec := func(cmd *exec.Cmd) ([]byte, error) {
				calls++
				args = strings.Join(cmd.Args, " ")
				path = filepath.Base(cmd.Path)
				gowork = lastEnv(cmd.Env, "GOWORK")
				goflags = lastEnv(cmd.Env, "GOFLAGS")
				if b, err := os.ReadFile(filepath.Join(cmd.Dir, "example", "example.go")); err == nil {
					exampleBody = string(b)
				}
				_, modErr := os.Stat(filepath.Join(cmd.Dir, "go.mod"))
				goMod = modErr == nil
				return nil, nil
			}
			checkCrashExample(t, shape, rec)
			for _, c := range []struct{ name, got, want string }{
				{"calls", fmt.Sprint(calls), "1"},
				{"Args", args, "go build ./..."},
				{"Path base", path, "go"},
				{"GOWORK", gowork, "GOWORK=off"},
				{"GOFLAGS", goflags, "GOFLAGS=-p=2 -mod=mod"},
				{"example/example.go defines " + shape.blank, fmt.Sprint(strings.Contains(exampleBody, "func "+shape.blank+"(")), "true"},
				{"go.mod present", fmt.Sprint(goMod), "true"},
			} {
				if c.got != c.want {
					t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
				}
			}
		})
	}
}

// crashBuildGoCall reports whether call is exec.Command("go", "build", ...) or
// the CommandContext form with the context first.
func crashBuildGoCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "exec" {
		return false
	}
	prog := 0
	if sel.Sel.Name == "CommandContext" {
		prog = 1
	} else if sel.Sel.Name != "Command" {
		return false
	}
	if len(call.Args) < prog+2 {
		return false
	}
	isLit := func(e ast.Expr, want string) bool {
		lit, ok := e.(*ast.BasicLit)
		return ok && lit.Kind == token.STRING && lit.Value == want
	}
	return isLit(call.Args[prog], `"go"`) && isLit(call.Args[prog+1], `"build"`)
}

// crashBuildRunnerArg reports whether e is the method expression
// (*exec.Cmd).CombinedOutput, the runner TestInitCrashExampleBuilds passes.
func crashBuildRunnerArg(e ast.Expr) bool {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "CombinedOutput" {
		return false
	}
	star, ok := ast.Unparen(sel.X).(*ast.StarExpr)
	if !ok {
		return false
	}
	typ, ok := ast.Unparen(star.X).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := typ.X.(*ast.Ident)
	return ok && pkg.Name == "exec" && typ.Sel.Name == "Cmd"
}

// TestCrashBuildCallSite pins the call site: TestInitCrashExampleBuilds passes
// (*exec.Cmd).CombinedOutput to checkCrashExample, which runs the build through
// crashBuildCmd; no exec.Command("go", "build", ...) sits outside it. The scan
// reads the parsed init_test.go, not runtime.Caller(0), whose name -trimpath
// loses.
func TestCrashBuildCallSite(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "init_test.go", nil, 0)
	if err != nil {
		t.Fatalf("parse init_test.go: %v", err)
	}
	var funcs []*ast.FuncDecl
	exampleCallsHelper, helperCallsBuild := false, false
	ast.Inspect(f, func(n ast.Node) bool {
		if fd, ok := n.(*ast.FuncDecl); ok {
			funcs = append(funcs, fd)
			return true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var enclosing *ast.FuncDecl
		for i := len(funcs) - 1; i >= 0 && enclosing == nil; i-- {
			fd := funcs[i]
			if fd.Body != nil && fd.Body.Pos() <= call.Pos() && call.Pos() <= fd.Body.End() {
				enclosing = fd
			}
		}
		if id, ok := call.Fun.(*ast.Ident); ok && enclosing != nil {
			switch {
			case id.Name == "crashBuildCmd" && enclosing.Name.Name == "checkCrashExample":
				helperCallsBuild = true
			case id.Name == "checkCrashExample" && enclosing.Name.Name == "TestInitCrashExampleBuilds" &&
				len(call.Args) == 3 && crashBuildRunnerArg(call.Args[2]):
				exampleCallsHelper = true
			}
		}
		if crashBuildGoCall(call) && (enclosing == nil || enclosing.Name.Name != "crashBuildCmd") {
			t.Errorf("%s: exec.Command(\"go\", \"build\", ...) outside crashBuildCmd", fset.Position(call.Pos()))
		}
		return true
	})
	if !exampleCallsHelper {
		t.Errorf("TestInitCrashExampleBuilds does not call checkCrashExample with (*exec.Cmd).CombinedOutput: the build must run through the helper, with the real build as its runner")
	}
	if !helperCallsBuild {
		t.Errorf("checkCrashExample does not call crashBuildCmd: the build must run through it so GOWORK=off and the caller's GOFLAGS reach it")
	}
}

// TestInitCrashPackageName: the package name comes from the directory's
// non-test .go files, not its name, and a _test.go file is not read.
func TestInitCrashPackageName(t *testing.T) {
	dir := filepath.Join(initTempDir(t), "x-y")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package zeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package zeta_test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, se := runInit(t, "", "crash", "-dir", dir)
	if rc != 0 || se != "" {
		t.Fatalf("init crash -dir %s: rc %d, stderr %q; want 0 and none", dir, rc, se)
	}
	b, err := os.ReadFile(filepath.Join(dir, "crash_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(string(b), "\n"); first != "package zeta" {
		t.Errorf("crash_test.go starts %q, want %q", first, "package zeta")
	}
}

// TestInitCrashRefusals: one row per refusal. Each exits 2 with one
// "mangosim init: " line on stderr and writes nothing: the tree holds the
// same names and the same bytes before and after.
func TestInitCrashRefusals(t *testing.T) {
	write := func(t *testing.T, dir, name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct {
		name    string
		setup   func(t *testing.T) (root string, args []string)
		needles []string
	}{
		{
			name: "no argument",
			setup: func(t *testing.T) (string, []string) {
				return initTempDir(t), nil
			},
			needles: []string{"usage: mangosim init crash"},
		},
		{
			name: "first argument is not crash",
			setup: func(t *testing.T) (string, []string) {
				return initTempDir(t), []string{"nope"}
			},
			needles: []string{"usage: mangosim init crash"},
		},
		{
			name: "argument after the flags",
			setup: func(t *testing.T) (string, []string) {
				dir := initValidDir(t)
				return dir, []string{"crash", "-dir", dir, "extra"}
			},
			needles: []string{"unexpected argument"},
		},
		{
			name: "unknown shape",
			setup: func(t *testing.T) (string, []string) {
				dir := initValidDir(t)
				return dir, []string{"crash", "-shape", "nope", "-dir", dir}
			},
			needles: []string{"unknown shape", "kv", "log"},
		},
		{
			name: "dir does not exist",
			setup: func(t *testing.T) (string, []string) {
				root := initTempDir(t)
				return root, []string{"crash", "-dir", filepath.Join(root, "missing")}
			},
			needles: []string{"not a directory"},
		},
		{
			name: "dir is a file",
			setup: func(t *testing.T) (string, []string) {
				root := initTempDir(t)
				write(t, root, "plain", []byte("x\n"))
				return root, []string{"crash", "-dir", filepath.Join(root, "plain")}
			},
			needles: []string{"not a directory"},
		},
		{
			name: "no Go package",
			setup: func(t *testing.T) (string, []string) {
				root := initTempDir(t)
				write(t, root, "notes.txt", []byte("x\n"))
				return root, []string{"crash", "-dir", root}
			},
			needles: []string{"no Go package"},
		},
		{
			name: "two packages",
			setup: func(t *testing.T) (string, []string) {
				root := initTempDir(t)
				write(t, root, "a.go", []byte("package alpha\n"))
				write(t, root, "b.go", []byte("package beta\n"))
				return root, []string{"crash", "-dir", root}
			},
			needles: []string{"package name"},
		},
		{
			name: "a package clause does not parse",
			setup: func(t *testing.T) (string, []string) {
				root := initTempDir(t)
				write(t, root, "a.go", []byte("package alpha\n"))
				write(t, root, "bad.go", []byte("package\n"))
				return root, []string{"crash", "-dir", root}
			},
			needles: []string{"package name"},
		},
		{
			name: "crash_test.go exists as a file",
			setup: func(t *testing.T) (string, []string) {
				dir := initValidDir(t)
				write(t, dir, "crash_test.go", []byte("sentinel\n"))
				return dir, []string{"crash", "-dir", dir}
			},
			needles: []string{"already exists", "not overwritten"},
		},
		{
			name: "crash_test.go exists as a directory",
			setup: func(t *testing.T) (string, []string) {
				dir := initValidDir(t)
				if err := os.Mkdir(filepath.Join(dir, "crash_test.go"), 0o755); err != nil {
					t.Fatal(err)
				}
				return dir, []string{"crash", "-dir", dir}
			},
			needles: []string{"already exists", "not overwritten"},
		},
		{
			name: "crash_test.go exists as a dangling symlink",
			setup: func(t *testing.T) (string, []string) {
				dir := initValidDir(t)
				if err := os.Symlink("gone", filepath.Join(dir, "crash_test.go")); err != nil {
					t.Fatal(err)
				}
				return dir, []string{"crash", "-dir", dir}
			},
			needles: []string{"already exists", "not overwritten"},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root, args := row.setup(t)
			before := initTreeSnapshot(t, root)
			rc, so, se := runInit(t, "", args...)
			if rc != 2 {
				t.Errorf("rc %d, want 2; stderr %q", rc, se)
			}
			if so != "" {
				t.Errorf("stdout %q, want none", so)
			}
			if !strings.HasPrefix(se, "mangosim init: ") {
				t.Errorf("stderr %q does not start %q", se, "mangosim init: ")
			}
			for _, n := range row.needles {
				if !strings.Contains(se, n) {
					t.Errorf("stderr %q does not hold %q", se, n)
				}
			}
			if after := initTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
				t.Errorf("the refusal changed the directory:\nbefore: %v\nafter:  %v", before, after)
			}
		})
	}
}

// TestInitCrashUsageText pins the two shape-name messages whole, separators
// included: the usage line joins the shapes with "|" and the unknown-shape
// refusal with ", ". A substring check cannot tell those separators apart, so
// a swap between the two, or a shape missing from one of them, failed nothing
// before this test.
func TestInitCrashUsageText(t *testing.T) {
	const usage = "mangosim init: usage: mangosim init crash [-shape kv|log] [-dir <package dir>]\n"
	rows := []struct {
		name string   // subtest name
		args []string // the words after "init"
		want string   // the whole stderr
	}{
		{
			name: "no argument",
			args: []string{},
			want: usage,
		},
		{
			name: "first argument is not crash",
			args: []string{"other"},
			want: usage,
		},
		{
			name: "unknown shape",
			args: []string{"crash", "-shape", "bogus"},
			want: `mangosim init: unknown shape "bogus" (shapes: kv, log)` + "\n",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rc, so, se := runInit(t, "", row.args...)
			if rc != 2 {
				t.Errorf("init %s: rc %d, want 2", strings.Join(row.args, " "), rc)
			}
			if so != "" {
				t.Errorf("init %s: stdout %q, want none", strings.Join(row.args, " "), so)
			}
			if se != row.want {
				t.Errorf("init %s: stderr %q, want %q", strings.Join(row.args, " "), se, row.want)
			}
		})
	}
}

// TestInitCrashIgnoredFiles: only the non-test .go files the go command would
// build here decide the package name. A file it ignores (a //go:build
// constraint, a name starting with _ or ., another GOOS) does not vote, and a
// constraint that always holds still does. I7 covers the MatchFile error.
func TestInitCrashIgnoredFiles(t *testing.T) {
	const store = "package mystore\n"
	type file struct{ name, body string }
	write := func(t *testing.T, dir string, files []file) {
		t.Helper()
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows := []struct {
		name  string
		files []file
		pkg   string // want package name, when err is empty
		err   string // want whole initPlan error, when set; %s is the directory
	}{
		{
			name:  "I1 a //go:build ignore generator",
			files: []file{{"store.go", store}, {"gen.go", "//go:build ignore\n\npackage main\n"}},
			pkg:   "mystore",
		},
		{
			name:  "I2 an underscore file",
			files: []file{{"store.go", store}, {"_old.go", "package other\n"}},
			pkg:   "mystore",
		},
		{
			name:  "I3 a dot file",
			files: []file{{"store.go", store}, {".hidden.go", "package other\n"}},
			pkg:   "mystore",
		},
		{
			name:  "I4 another GOOS file",
			files: []file{{"store.go", store}, {"x_plan9.go", "package other\n"}},
			pkg:   "mystore",
		},
		{
			name:  "I5 a constraint that always holds still votes",
			files: []file{{"store.go", store}, {"both.go", "//go:build linux || !linux\n\npackage other\n"}},
			err:   "%s: package name: both.go is other, store.go is mystore",
		},
		{
			name:  "I6 only an ignored file is no package",
			files: []file{{"gen.go", "//go:build ignore\n\npackage main\n"}},
			err:   "%s: no Go package (no non-test .go file): run it in your store's package, or start one with a file that holds only `package <name>`",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir := initTempDir(t)
			write(t, dir, row.files)
			p, err := initPlan(initArgs{shape: initShapes[0].name, dir: dir})
			if row.err != "" {
				want := fmt.Sprintf(row.err, dir)
				if err == nil {
					t.Fatalf("initPlan(-dir %s): no error, want %q", dir, want)
				}
				if err.Error() != want {
					t.Errorf("error %q, want %q", err, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("initPlan(-dir %s): %v", dir, err)
			}
			if p.pkg != row.pkg {
				t.Errorf("package %q, want %q", p.pkg, row.pkg)
			}
		})
	}
	t.Run("I7 an unreadable file is an error", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skipf("euid %d reads a mode 000 file, so MatchFile cannot fail", os.Geteuid())
		}
		dir := initTempDir(t)
		write(t, dir, []file{{"store.go", store}, {"bad.go", "package other\n"}})
		bad := filepath.Join(dir, "bad.go")
		if err := os.Chmod(bad, 0); err != nil {
			t.Fatal(err)
		}
		_, matchErr := build.Default.MatchFile(dir, "bad.go")
		if matchErr == nil {
			t.Fatalf("MatchFile on mode 000 %s: no error", bad)
		}
		want := fmt.Sprintf("%s: package name: bad.go: %v", dir, matchErr)
		_, err := initPlan(initArgs{shape: initShapes[0].name, dir: dir})
		if err == nil || err.Error() != want {
			t.Errorf("initPlan error %v, want %q", err, want)
		}
	})
}

// TestInitParseEmptyDir: an explicit -dir "" is refused as a usage error
// before anything is written; no -dir still means the current directory.
func TestInitParseEmptyDir(t *testing.T) {
	t.Run("D1 an explicit empty -dir is refused", func(t *testing.T) {
		dir := initTempDir(t)
		before := initTreeSnapshot(t, dir)
		rc, so, se := runInit(t, dir, "crash", "-dir", "")
		const want = "mangosim init: -dir is empty (use -dir . for the current directory)\n"
		if rc != 2 {
			t.Errorf("rc %d, want 2; stderr %q", rc, se)
		}
		if so != "" {
			t.Errorf("stdout %q, want none", so)
		}
		if se != want {
			t.Errorf("stderr %q, want %q", se, want)
		}
		if after := initTreeSnapshot(t, dir); !reflect.DeepEqual(before, after) {
			t.Errorf("the refusal changed the directory:\nbefore: %v\nafter:  %v", before, after)
		}
	})
	t.Run("D2 no -dir means the current directory", func(t *testing.T) {
		var se bytes.Buffer
		a, rc := initParse(nil, &se)
		if rc != 0 || se.Len() != 0 {
			t.Fatalf("initParse(nil): rc %d, stderr %q; want 0 and none", rc, se.String())
		}
		if a.dir != "." {
			t.Errorf("-dir %q, want %q", a.dir, ".")
		}
	})
}

// initPlanFor plans `init crash -dir dir` over a valid package directory, so
// a test can stage the write itself.
func initPlanFor(t *testing.T, dir string) initRequest {
	t.Helper()
	p, err := initPlan(initArgs{shape: initShapes[0].name, dir: dir})
	if err != nil {
		t.Fatalf("initPlan(-dir %s): %v", dir, err)
	}
	return p
}

// TestInitCrashWriteRace: a file or a symlink that appears between initPlan
// and initRun is not overwritten. The create is O_EXCL, so it refuses even
// though the plan's Lstat saw nothing, and the file that appeared keeps its
// bytes.
func TestInitCrashWriteRace(t *testing.T) {
	const sentinel = "sentinel\n"
	t.Run("a regular file appears", func(t *testing.T) {
		p := initPlanFor(t, initValidDir(t))
		if err := os.WriteFile(p.path, []byte(sentinel), 0o644); err != nil {
			t.Fatal(err)
		}
		err := initRun(p)
		if err == nil {
			t.Fatalf("initRun over the %s that appeared: no error", p.path)
		}
		if !strings.Contains(err.Error(), p.path) {
			t.Errorf("error %q does not name %s", err, p.path)
		}
		if b, err := os.ReadFile(p.path); err != nil || string(b) != sentinel {
			t.Errorf("%s holds %q (read error %v) after the refused write, want %q", p.path, b, err, sentinel)
		}
	})
	t.Run("a symlink appears", func(t *testing.T) {
		p := initPlanFor(t, initValidDir(t))
		victim := filepath.Join(initTempDir(t), "victim")
		if err := os.WriteFile(victim, []byte(sentinel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, p.path); err != nil {
			t.Fatal(err)
		}
		err := initRun(p)
		if err == nil {
			t.Fatalf("initRun over the symlink at %s: no error", p.path)
		}
		if target, err := os.Readlink(p.path); err != nil || target != victim {
			t.Errorf("%s -> %q (read error %v) after the refused write, want -> %q", p.path, target, err, victim)
		}
		if b, err := os.ReadFile(victim); err != nil || string(b) != sentinel {
			t.Errorf("the symlink's target holds %q (read error %v) after the refused write, want %q", b, err, sentinel)
		}
	})
}

// TestInitCrashWriteFailure: a failed write after a good plan exits 1, prints
// one "mangosim init: " line on stderr and leaves stdout empty. The write
// step is passed in (initCommand), so both a write that errors and a file
// that appears between the plan and the write are staged without a race.
func TestInitCrashWriteFailure(t *testing.T) {
	const sentinel = "sentinel\n"
	rows := []struct {
		name  string
		run   func(t *testing.T, p initRequest) error
		check func(t *testing.T, dir string, before map[string]string)
	}{
		{
			name: "the write errors",
			run: func(t *testing.T, p initRequest) error {
				return fmt.Errorf("%s: %w", p.path, os.ErrPermission)
			},
			check: func(t *testing.T, dir string, before map[string]string) {
				if after := initTreeSnapshot(t, dir); !reflect.DeepEqual(before, after) {
					t.Errorf("the failed write changed the directory:\nbefore: %v\nafter:  %v", before, after)
				}
			},
		},
		{
			name: "a file appears before the write",
			run: func(t *testing.T, p initRequest) error {
				if err := os.WriteFile(p.path, []byte(sentinel), 0o644); err != nil {
					t.Fatal(err)
				}
				return initRun(p)
			},
			check: func(t *testing.T, dir string, before map[string]string) {
				want := map[string]string{}
				for name, v := range before {
					want[name] = v
				}
				want["crash_test.go"] = "file:" + sentinel
				if after := initTreeSnapshot(t, dir); !reflect.DeepEqual(want, after) {
					t.Errorf("the refused write changed the directory:\nwant: %v\ngot:  %v", want, after)
				}
			},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir := initValidDir(t)
			before := initTreeSnapshot(t, dir)
			var so, se bytes.Buffer
			rc := initCommand([]string{"crash", "-dir", dir}, &so, &se, func(p initRequest) error {
				return row.run(t, p)
			})
			if rc != 1 {
				t.Errorf("rc %d, want 1; stderr %q", rc, se.String())
			}
			if so.Len() != 0 {
				t.Errorf("stdout %q, want none", so.String())
			}
			if !strings.HasPrefix(se.String(), "mangosim init: ") {
				t.Errorf("stderr %q does not start %q", se.String(), "mangosim init: ")
			}
			row.check(t, dir, before)
		})
	}
}

// TestInitCrashRelativeDir: a relative -dir is named ./<dir> in the next
// steps, not <dir>.
func TestInitCrashRelativeDir(t *testing.T) {
	root := initTempDir(t)
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "store.go"), initStoreFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	rc, so, se := runInit(t, "", "crash", "-dir", "sub")
	if rc != 0 || se != "" {
		t.Fatalf("init crash -dir sub: rc %d, stderr %q; want 0 and none", rc, se)
	}
	for _, want := range []string{
		"  go test -race -count=1 -run '^TestCrashKV$' ./sub\n",
		"  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^TestCrashKV$' ./sub\n",
	} {
		if !strings.Contains(so, want) {
			t.Errorf("stdout lacks %q:\n%s", want, so)
		}
	}
}

// TestInitCrashShapesTable: every shape row has an embedded template that
// holds the package token exactly once and defines its test and blank
// functions, and the -h text names every shape.
func TestInitCrashShapesTable(t *testing.T) {
	for _, s := range initShapes {
		b, err := initData.ReadFile(s.template)
		if err != nil {
			t.Errorf("shape %s: %v", s.name, err)
			continue
		}
		text := string(b)
		if n := strings.Count(text, initToken); n != 1 {
			t.Errorf("shape %s: template %s holds %s %d times, want 1", s.name, s.template, initToken, n)
		}
		for _, fn := range []string{s.testFunc, s.blank} {
			if !strings.Contains(text, "func "+fn+"(") {
				t.Errorf("shape %s: template %s does not define %s", s.name, s.template, fn)
			}
		}
	}
	for _, args := range [][]string{{"-h"}, {"crash", "-h"}} {
		var so, se bytes.Buffer
		if rc := initCmd(args, &so, &se); rc != 0 {
			t.Errorf("init %s: rc %d, want 0", strings.Join(args, " "), rc)
		}
		if so.Len() != 0 {
			t.Errorf("init %s: stdout %q, want none", strings.Join(args, " "), so.String())
		}
		for _, s := range initShapes {
			if !strings.Contains(se.String(), s.name) {
				t.Errorf("init %s does not name shape %s:\n%s", strings.Join(args, " "), s.name, se.String())
			}
		}
	}
}

// TestInitCrashDefaultDir: with no -dir the command writes into the current
// directory and names the package ".".
func TestInitCrashDefaultDir(t *testing.T) {
	dir := initTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "store.go"), initStoreFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := runInit(t, dir, "crash")
	if rc != 0 || se != "" {
		t.Fatalf("init crash: rc %d, stderr %q; want 0 and none", rc, se)
	}
	if _, err := os.Stat(filepath.Join(dir, "crash_test.go")); err != nil {
		t.Errorf("crash_test.go not written: %v", err)
	}
	for _, want := range []string{
		"wrote ./crash_test.go\n",
		"  go test -race -count=1 -run '^TestCrashKV$' .\n",
		"  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^TestCrashKV$' .\n",
	} {
		if !strings.Contains(so, want) {
			t.Errorf("stdout lacks %q:\n%s", want, so)
		}
	}
}

// initMust fails t when err != nil.
func initMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// initModuleDir creates a temp module with go.mod and one valid Go package per rel.
func initModuleDir(t *testing.T, rels ...string) (string, []string) {
	t.Helper()
	root := initTempDir(t)
	initMust(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module ex\n\ngo 1.26.0\n"), 0o644))
	dirs := make([]string, len(rels))
	for i, rel := range rels {
		d := filepath.Join(root, rel)
		initMust(t, os.MkdirAll(d, 0o755))
		initMust(t, os.WriteFile(filepath.Join(d, "store.go"), initStoreFixture(t), 0o644))
		dirs[i] = d
	}
	return root, dirs
}

// TestInitAgentsSection checks the embedded text and valid AGENTS.md cases:
// absent, empty, unmarked (with/without final newline, leading newline,
// trailing spaces or blank lines, look-alikes), LF/CRLF replace keeping
// surrounding bytes verbatim, and mode preservation.
func TestInitAgentsSection(t *testing.T) {
	body, err := initData.ReadFile(initAgentsFile)
	initMust(t, err)
	text := string(body)
	// The section is the crash kit's recipe (guide chapter 11 includes it,
	// TestKitDocs in examples); the cap keeps it a page an agent reads whole.
	if lines := strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1; lines > 120 {
		t.Errorf("%s has %d lines, want <= 120", initAgentsFile, lines)
	}
	for _, want := range []string{
		"## Crash tests (mangosim)", "go test -race -count=1 -run '^TestCrash' ./...",
		`eval "$(mangosim env)"`, `MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec "mangosim exec" -run '^TestCrash' ./...`,
		"marked blanks in each `crash_test.go`", "weaken a check to make it pass", "docs/guide/10-crash-recovery.md",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s missing %q", initAgentsFile, want)
		}
	}
	lfSec := initAgentsBegin + "\n" + text + initAgentsEnd + "\n"
	crlfSec := strings.ReplaceAll(lfSec, "\n", "\r\n")
	rows := []struct {
		name   string      // subtest name
		old    string      // initial AGENTS.md bytes; ignored when absent is true
		absent bool        // true leaves AGENTS.md absent before the run
		want   string      // expected AGENTS.md bytes after init
		wantM  os.FileMode // initial (when !absent) and expected mode after init
		verb   string      // expected report verb ("wrote" or "updated")
	}{
		{name: "absent", absent: true, want: lfSec, wantM: 0o644, verb: "wrote"},
		{name: "empty file", old: "", want: lfSec, wantM: 0o644, verb: "updated"},
		{name: "starts with a newline", old: "\n# Agents\nkeep me\n", want: "\n# Agents\nkeep me\n\n" + lfSec, wantM: 0o644, verb: "updated"},
		{name: "no section LF", old: "# Agents\nkeep me\n", want: "# Agents\nkeep me\n\n" + lfSec, wantM: 0o644, verb: "updated"},
		{name: "no final newline", old: "# Agents\nkeep me", want: "# Agents\nkeep me\n\n" + lfSec, wantM: 0o644, verb: "updated"},
		{name: "append keeps trailing spaces", old: "# Agents\nkeep me\t  ", want: "# Agents\nkeep me\t  \n\n" + lfSec, wantM: 0o644, verb: "updated"},
		{name: "append keeps trailing blank lines", old: "# Agents\nkeep me\n\n\n", want: "# Agents\nkeep me\n\n\n\n" + lfSec, wantM: 0o644, verb: "updated"},
		{name: "append CRLF keeps trailing spaces", old: "# A\r\nkeep me  ", want: "# A\r\nkeep me  \r\n\r\n" + crlfSec, wantM: 0o644, verb: "updated"},
		{name: "look-alike markers untouched", old: "# A\n  " + initAgentsBegin + "\n<!-- mangosim:crash ends -->\n", want: "# A\n  " + initAgentsBegin + "\n<!-- mangosim:crash ends -->\n\n" + lfSec, wantM: 0o644, verb: "updated"},
		{name: "replace LF", old: "head  \n" + initAgentsBegin + "\nold\n" + initAgentsEnd + "\ntail   ", want: "head  \n" + lfSec + "tail   ", wantM: 0o644, verb: "updated"},
		{name: "replace CRLF", old: "# A\r\n" + initAgentsBegin + "\r\nold\r\n" + initAgentsEnd + "\r\ntail  \r\n\r\n", want: "# A\r\n" + crlfSec + "tail  \r\n\r\n", wantM: 0o644, verb: "updated"},
		{name: "mode 0600 kept", old: "# A\n" + initAgentsBegin + "\nold\n" + initAgentsEnd + "\n", want: "# A\n" + lfSec, wantM: 0o600, verb: "updated"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root, dirs := initModuleDir(t, "pkg")
			ap := filepath.Join(root, "AGENTS.md")
			if !row.absent {
				initMust(t, os.WriteFile(ap, []byte(row.old), row.wantM))
				initMust(t, os.Chmod(ap, row.wantM))
			}
			rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
			if rc != 0 || se != "" {
				t.Fatalf("rc %d, stderr %q; want 0 and none", rc, se)
			}
			if got, err := os.ReadFile(ap); err != nil || string(got) != row.want {
				t.Errorf("AGENTS.md err=%v diff:\n%s", err, lineDiff(row.want, string(got)))
			}
			if info, err := os.Stat(ap); err != nil || info.Mode().Perm() != row.wantM {
				t.Errorf("mode err=%v got=%v want=%04o", err, info, row.wantM)
			}
			if wantLine := row.verb + " " + ap + " (section mangosim:crash)\n"; !strings.Contains(so, wantLine) {
				t.Errorf("stdout lacks %q:\n%s", wantLine, so)
			}
		})
	}
}

// TestInitAgentsModuleRoot checks the module root lookup: -dir at a
// single-package module's root writes that root's AGENTS.md, and -dir inside a
// nested module writes the inner AGENTS.md, leaving the outer one untouched.
func TestInitAgentsModuleRoot(t *testing.T) {
	body, err := initData.ReadFile(initAgentsFile)
	initMust(t, err)
	lfSec := initAgentsBegin + "\n" + string(body) + initAgentsEnd + "\n"
	rows := []struct {
		name   string // subtest name
		nested bool   // true gives the outer directory its own go.mod
	}{
		{name: "single-package module root"},
		{name: "nested module", nested: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			outer := initTempDir(t)
			if row.nested {
				initMust(t, os.WriteFile(filepath.Join(outer, "go.mod"), []byte("module outer\n\ngo 1.26.0\n"), 0o644))
			}
			outerAgents := filepath.Join(outer, "AGENTS.md")
			initMust(t, os.WriteFile(outerAgents, []byte("# outer\n"), 0o644))
			dir := filepath.Join(outer, "mod")
			initMust(t, os.Mkdir(dir, 0o755))
			initMust(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module inner\n\ngo 1.26.0\n"), 0o644))
			initMust(t, os.WriteFile(filepath.Join(dir, "store.go"), initStoreFixture(t), 0o644))
			rc, so, se := runInit(t, "", "crash", "-dir", dir)
			if rc != 0 || se != "" {
				t.Fatalf("rc %d, stderr %q; want 0 and none", rc, se)
			}
			ap := filepath.Join(dir, "AGENTS.md")
			if got, err := os.ReadFile(ap); err != nil || string(got) != lfSec {
				t.Errorf("%s err=%v diff:\n%s", ap, err, lineDiff(lfSec, string(got)))
			}
			if got, err := os.ReadFile(outerAgents); err != nil || string(got) != "# outer\n" {
				t.Errorf("outer AGENTS.md err=%v got %q, want untouched %q", err, got, "# outer\n")
			}
			if want := "wrote " + ap + " (section mangosim:crash)\n"; !strings.Contains(so, want) {
				t.Errorf("stdout lacks %q:\n%s", want, so)
			}
		})
	}
}

// TestInitAgentsIdempotentAndNoGoMod checks two-package idempotence and no go.mod.
func TestInitAgentsIdempotentAndNoGoMod(t *testing.T) {
	t.Run("idempotent", func(t *testing.T) {
		root, dirs := initModuleDir(t, "a", "b")
		ap := filepath.Join(root, "AGENTS.md")
		initMust(t, os.WriteFile(ap, []byte("# Agents\nkeep me\n"), 0o644))
		if rc, _, se := runInit(t, "", "crash", "-dir", dirs[0]); rc != 0 || se != "" {
			t.Fatalf("first init: rc %d, stderr %q", rc, se)
		}
		first, err := os.ReadFile(ap)
		initMust(t, err)
		if rc, _, se := runInit(t, "", "crash", "-shape", "log", "-dir", dirs[1]); rc != 0 || se != "" {
			t.Fatalf("second init: rc %d, stderr %q", rc, se)
		}
		if second, err := os.ReadFile(ap); err != nil || !bytes.Equal(first, second) || strings.Count(string(second), initAgentsBegin) != 1 {
			t.Errorf("second init err=%v begins=%d diff:\n%s", err, strings.Count(string(second), initAgentsBegin), lineDiff(string(first), string(second)))
		}
	})
	t.Run("no go.mod", func(t *testing.T) {
		dir := initValidDir(t)
		rc, so, se := runInit(t, "", "crash", "-dir", dir)
		if rc != 0 || se != "" {
			t.Fatalf("rc %d, stderr %q; want 0 and none", rc, se)
		}
		if _, err := os.Stat(filepath.Join(dir, "crash_test.go")); err != nil {
			t.Errorf("crash_test.go missing: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
			t.Errorf("AGENTS.md should not exist, err=%v", err)
		}
		if want := "no go.mod at or above " + dir + ": AGENTS.md not changed\n"; !strings.Contains(so, want) {
			t.Errorf("stdout lacks %q:\n%s", want, so)
		}
	})
}

// TestInitAgentsRefusals checks every AGENTS.md refusal exits 2 before any write.
func TestInitAgentsRefusals(t *testing.T) {
	rows := []struct {
		name   string // subtest name
		kind   string // "" = regular file with body, "symlink", or "dir"
		body   string // file bytes when kind == ""
		needle string // required substring on stderr besides path
	}{
		{name: "two begins", body: "# a\n" + initAgentsBegin + "\nx\n" + initAgentsBegin + "\n" + initAgentsEnd + "\n", needle: ":4:"},
		{name: "two ends", body: "# a\n" + initAgentsBegin + "\n" + initAgentsEnd + "\nx\n" + initAgentsEnd + "\n", needle: ":5:"},
		{name: "begin without end", body: "# a\n" + initAgentsBegin + "\nx\n", needle: ":2:"},
		{name: "end before begin", body: "# a\n" + initAgentsEnd + "\nx\n" + initAgentsBegin + "\n", needle: ":2:"},
		{name: "end without begin", body: "# a\nx\n" + initAgentsEnd + "\n", needle: ":3:"},
		{name: "look-alike end", body: "# a\n" + initAgentsBegin + "\n" + initAgentsEnd + " \n", needle: ":2:"},
		{name: "look-alike begin", body: "# a\n<!-- mangosim:crash begins -->\n" + initAgentsEnd + "\n", needle: ":3:"},
		{name: "symlink", kind: "symlink", needle: "not a regular file"},
		{name: "directory", kind: "dir", needle: "not a regular file"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root, dirs := initModuleDir(t, "pkg")
			ap := filepath.Join(root, "AGENTS.md")
			switch row.kind {
			case "symlink":
				target := filepath.Join(initTempDir(t), "real.md")
				initMust(t, os.WriteFile(target, []byte("# t\n"), 0o644))
				initMust(t, os.Symlink(target, ap))
			case "dir":
				initMust(t, os.Mkdir(ap, 0o755))
			default:
				initMust(t, os.WriteFile(ap, []byte(row.body), 0o644))
			}
			before := initTreeSnapshot(t, root)
			rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
			if rc != 2 || so != "" || !strings.HasPrefix(se, "mangosim init: ") || !strings.Contains(se, ap) || !strings.Contains(se, row.needle) {
				t.Errorf("rc=%d stdout=%q stderr=%q; want 2, empty stdout, prefix, %q and %q", rc, so, se, ap, row.needle)
			}
			if after := initTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
				t.Errorf("refusal changed tree:\nbefore: %v\nafter:  %v", before, after)
			}
		})
	}
}

// TestInitAgentsWriteRace checks concurrent AGENTS.md changes between plan and run.
func TestInitAgentsWriteRace(t *testing.T) {
	rows := []struct {
		name    string // subtest name
		initial string // initial AGENTS.md content; ignored when absent is true
		absent  bool   // true leaves AGENTS.md absent at plan time
		after   string // concurrent AGENTS.md content written before initRun
		remove  bool   // true removes AGENTS.md before initRun
	}{
		{name: "modified", initial: "# v1\n", after: "# concurrent\n"},
		{name: "created empty", absent: true, after: ""},
		{name: "removed", initial: "# v1\n", remove: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root, dirs := initModuleDir(t, "pkg")
			ap := filepath.Join(root, "AGENTS.md")
			if !row.absent {
				initMust(t, os.WriteFile(ap, []byte(row.initial), 0o644))
			}
			var want map[string]string
			var so, se bytes.Buffer
			rc := initCommand([]string{"crash", "-dir", dirs[0]}, &so, &se, func(p initRequest) error {
				if row.remove {
					initMust(t, os.Remove(ap))
				} else {
					initMust(t, os.WriteFile(ap, []byte(row.after), 0o644))
				}
				want = initTreeSnapshot(t, root)
				return initRun(p)
			})
			if rc != 1 || so.Len() != 0 || !strings.Contains(se.String(), ap) || !strings.Contains(se.String(), "changed") {
				t.Errorf("rc=%d stdout=%q stderr=%q; want 1, empty stdout, and %q + changed", rc, so.String(), se.String(), ap)
			}
			if after := initTreeSnapshot(t, root); !reflect.DeepEqual(want, after) {
				t.Errorf("failed run left stray files:\nwant: %v\ngot:  %v", want, after)
			}
		})
	}
}

// initAgentsSectionText is the AGENTS.md section the command writes for a
// file without markers, with LF line endings.
func initAgentsSectionText(t *testing.T) string {
	t.Helper()
	body, err := initData.ReadFile(initAgentsFile)
	initMust(t, err)
	return initAgentsBegin + "\n" + string(body) + initAgentsEnd + "\n"
}

// TestInitAgentsFences: a marker line inside a fenced code block is plain
// text. A document that shows the markers as an example keeps the fence byte
// for byte and gets the section appended; a real pair after the fence is the
// one replaced. Every near-miss closer sits before the markers, so a false
// close would expose them and lose the example text.
func TestInitAgentsFences(t *testing.T) {
	body, err := initData.ReadFile(initAgentsFile)
	initMust(t, err)
	sec := initAgentsSectionText(t)
	beg, end := initAgentsBegin, initAgentsEnd
	rows := []struct {
		name string // subtest name
		old  string // AGENTS.md bytes
		want string // whole file after init
	}{
		{
			name: "markers in a backtick fence are shown text",
			old:  "# A\n```\n" + beg + "\nold\n" + end + "\n```\ntail\n",
			want: "# A\n```\n" + beg + "\nold\n" + end + "\n```\ntail\n\n" + sec,
		},
		{
			name: "markers in a tilde fence, then a real section",
			old:  "# A\n~~~\n" + beg + "\nold\n" + end + "\n~~~\n" + beg + "\nold2\n" + end + "\ntail\n",
			want: "# A\n~~~\n" + beg + "\nold\n" + end + "\n~~~\n" + sec + "tail\n",
		},
		{
			name: "an indented fence opens",
			old:  "  ```\n" + beg + "\nx\n" + end + "\n  ```\n",
			want: "  ```\n" + beg + "\nx\n" + end + "\n  ```\n\n" + sec,
		},
		{
			name: "a short closer does not close a longer fence",
			old:  "````\n```\n" + beg + "\nUSER\n" + end + "\n````\n",
			want: "````\n```\n" + beg + "\nUSER\n" + end + "\n````\n\n" + sec,
		},
		{
			name: "a backtick line does not close a tilde fence",
			old:  "~~~\n```\n" + beg + "\nUSER\n" + end + "\n~~~\n",
			want: "~~~\n```\n" + beg + "\nUSER\n" + end + "\n~~~\n\n" + sec,
		},
		{
			name: "a closer with trailing spaces still closes",
			old:  "```\nuser\n```   \n" + beg + "\nold\n" + end + "\ntail\n",
			want: "```\nuser\n```   \n" + sec + "tail\n",
		},
		{
			name: "a closer with trailing text does not close",
			old:  "```\n``` x\n" + beg + "\nUSER\n" + end + "\n```\n",
			want: "```\n``` x\n" + beg + "\nUSER\n" + end + "\n```\n\n" + sec,
		},
		{
			name: "a two-backtick line does not open a fence",
			old:  "``\n" + beg + "\nold\n" + end + "\n``\n",
			want: "``\n" + sec + "``\n",
		},
		{
			name: "a three-space closer closes",
			old:  "```\nuser\n   ```\n" + beg + "\nold\n" + end + "\ntail\n",
			want: "```\nuser\n   ```\n" + sec + "tail\n",
		},
		{
			name: "a four-space closer does not close",
			old:  "```\nuser\n    ```\n" + beg + "\nUSER\n" + end + "\n```\n",
			want: "```\nuser\n    ```\n" + beg + "\nUSER\n" + end + "\n```\n\n" + sec,
		},
		{
			name: "a tab-indented closer does not close",
			old:  "```\nuser\n\t```\n" + beg + "\nUSER\n" + end + "\n```\n",
			want: "```\nuser\n\t```\n" + beg + "\nUSER\n" + end + "\n```\n\n" + sec,
		},
		{
			name: "four-space and tab closers keep the user's text",
			old:  "```\n    ```\n" + beg + "\nUSER\n" + end + "\n\t```\n" + beg + "\nUSER2\n" + end + "\n```\n",
			want: "```\n    ```\n" + beg + "\nUSER\n" + end + "\n\t```\n" + beg + "\nUSER2\n" + end + "\n```\n\n" + sec,
		},
		{
			name: "a list-indented fence closes",
			old:  "# Build\n1. Install:\n    ```sh\n    go install ./...\n    ```\n\n" + beg + "\nold\n" + end + "\n",
			want: "# Build\n1. Install:\n    ```sh\n    go install ./...\n    ```\n\n" + sec,
		},
		{
			name: "a closer three spaces past an indented opener closes",
			old:  "    ```\nuser\n       ```\n" + beg + "\nold\n" + end + "\ntail\n",
			want: "    ```\nuser\n       ```\n" + sec + "tail\n",
		},
		{
			name: "a closer four spaces past an indented opener does not close",
			old:  "    ```\nuser\n        ```\n" + beg + "\nUSER\n" + end + "\n    ```\n",
			want: "    ```\nuser\n        ```\n" + beg + "\nUSER\n" + end + "\n    ```\n\n" + sec,
		},
		{
			name: "a tab after an indented opener's spaces does not close",
			old:  "    ```\nuser\n    \t```\n" + beg + "\nUSER\n" + end + "\n    ```\n",
			want: "    ```\nuser\n    \t```\n" + beg + "\nUSER\n" + end + "\n    ```\n\n" + sec,
		},
		{
			name: "a tab-indented line does not open a fence",
			old:  "\t```sh\n\tgo test\n\t```\n" + beg + "\nold\n" + end + "\n",
			want: "\t```sh\n\tgo test\n\t```\n" + sec,
		},
		{
			name: "an indented fence does not widen the next top-level fence's closer indent",
			old:  "    ```\nx\n    ```\n```\n    ```\n" + beg + "\nUSER\n" + end + "\n```\n",
			want: "    ```\nx\n    ```\n```\n    ```\n" + beg + "\nUSER\n" + end + "\n```\n\n" + sec,
		},
		{
			name: "empty file",
			old:  "",
			want: sec,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := initAgentsBytes("AGENTS.md", []byte(row.old), true, body)
			if err != nil {
				t.Fatalf("initAgentsBytes: %v", err)
			}
			if string(got) != row.want {
				t.Errorf("whole file differs:\n%s", lineDiff(row.want, string(got)))
			}
		})
	}
	t.Run("a list-indented fence writes via CLI", func(t *testing.T) {
		root, dirs := initModuleDir(t, "pkg")
		ap := filepath.Join(root, "AGENTS.md")
		old := "# Build\n1. Install:\n    ```sh\n    go install ./...\n    ```\n\n" + beg + "\nold\n" + end + "\n"
		want := "# Build\n1. Install:\n    ```sh\n    go install ./...\n    ```\n\n" + sec
		initMust(t, os.WriteFile(ap, []byte(old), 0o644))
		rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
		if rc != 0 || se != "" {
			t.Fatalf("rc=%d stdout=%q stderr=%q; want 0 and empty stderr", rc, so, se)
		}
		if b, err := os.ReadFile(ap); err != nil || string(b) != want {
			t.Errorf("AGENTS.md err=%v diff:\n%s", err, lineDiff(want, string(b)))
		}
	})
}

// TestInitFenceParsers tables the fence helpers directly: the run length's
// boundary, the closer's character and trailing text, and the base+3 space
// indentation a closing fence may have.
func TestInitFenceParsers(t *testing.T) {
	opens := []struct {
		name string // subtest name
		line string // the line after its leading spaces
		ch   byte   // expected fence character
		n    int    // expected run length
	}{
		{"three backticks", "```", '`', 3},
		{"three tildes", "~~~", '~', 3},
		{"four backticks and text", "````x", '`', 4},
		{"two backticks", "``", 0, 0},
		{"two tildes", "~~", 0, 0},
		{"leading tab", "\t```", 0, 0},
		{"other character first", "x```", 0, 0},
		{"empty", "", 0, 0},
	}
	for _, row := range opens {
		t.Run("opens/"+row.name, func(t *testing.T) {
			ch, n := initFenceOpens(row.line)
			if ch != row.ch || n != row.n {
				t.Errorf("initFenceOpens(%q) = %q,%d, want %q,%d", row.line, ch, n, row.ch, row.n)
			}
		})
	}
	closes := []struct {
		name string // subtest name
		line string // the line after its leading spaces
		ch   byte   // the opening fence character
		n    int    // the opening run length
		want bool   // whether the line closes the block
	}{
		{"exact", "```", '`', 3, true},
		{"longer", "````", '`', 3, true},
		{"shorter", "``", '`', 3, false},
		{"trailing spaces", "```   ", '`', 3, true},
		{"trailing tab", "```\t", '`', 3, true},
		{"trailing text", "``` x", '`', 3, false},
		{"other character", "~~~", '`', 3, false},
		{"tilde closes tilde", "~~~", '~', 3, true},
	}
	for _, row := range closes {
		t.Run("closes/"+row.name, func(t *testing.T) {
			if got := initFenceCloses(row.line, row.ch, row.n); got != row.want {
				t.Errorf("initFenceCloses(%q, %q, %d) = %v, want %v", row.line, row.ch, row.n, got, row.want)
			}
		})
	}
	indents := []struct {
		name   string // subtest name
		line   string // the line
		base   int    // the opening fence's leading spaces
		indent int    // expected leading spaces
		ok     bool   // whether it may be a closing fence
	}{
		{"none", "```", 0, 0, true},
		{"one space", " ```", 0, 1, true},
		{"three spaces", "   ```", 0, 3, true},
		{"four spaces", "    ```", 0, 4, false},
		{"tab", "\t```", 0, 0, false},
		{"space then tab", " \t```", 0, 1, false},
		{"base 4, same indent", "    ```", 4, 4, true},
		{"base 4, less indent", "  ```", 4, 2, true},
		{"base 4, plus 3", "       ```", 4, 7, true},
		{"base 4, plus 4", "        ```", 4, 8, false},
		{"base 4, spaces then tab", "    \t```", 4, 4, false},
	}
	for _, row := range indents {
		t.Run("indent/"+row.name, func(t *testing.T) {
			indent, ok := initFenceIndent(row.line, row.base)
			if indent != row.indent || ok != row.ok {
				t.Errorf("initFenceIndent(%q, %d) = %d,%v, want %d,%v", row.line, row.base, indent, ok, row.indent, row.ok)
			}
		})
	}
}

// TestInitAgentsUnclosedFence: a file that ends inside a fenced block is
// refused, naming the line of the opening fence, and left byte-identical.
func TestInitAgentsUnclosedFence(t *testing.T) {
	body, err := initData.ReadFile(initAgentsFile)
	initMust(t, err)
	beg, end := initAgentsBegin, initAgentsEnd
	rows := []struct {
		name string // subtest name
		old  string // AGENTS.md bytes
		line int    // the opening fence's line
	}{
		{"only a fence line", "```\n", 1},
		{"four backticks closed by three", "````\n" + beg + "\nx\n" + end + "\n```\n", 1},
		{"a tilde fence is not closed by backticks", "~~~\n" + beg + "\nx\n" + end + "\n```\n", 1},
		{"unclosed fence before a marker pair", "# A\n```\n" + beg + "\nold\n" + end + "\n", 2},
		{"a four-space closer leaves it open", "```\nx\n    ```\n", 1},
		{"a tab closer leaves it open", "```\nx\n\t```\n", 1},
		{"a closer four spaces past an indented opener leaves it open", "    ```\nx\n        ```\n", 1},
		{"a tab after an indented opener's spaces leaves it open", "    ```\nx\n    \t```\n", 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := initAgentsBytes("AGENTS.md", []byte(row.old), true, body)
			want := fmt.Sprintf("AGENTS.md:%d: unclosed code fence, not changed", row.line)
			if err == nil || err.Error() != want || got != nil {
				t.Errorf("initAgentsBytes: got %q, %v; want nil, %q", got, err, want)
			}
		})
	}
	t.Run("two runs refuse and keep the file", func(t *testing.T) {
		root, dirs := initModuleDir(t, "pkg")
		ap := filepath.Join(root, "AGENTS.md")
		const old = "# A\n```\nunclosed\n"
		initMust(t, os.WriteFile(ap, []byte(old), 0o644))
		before := initTreeSnapshot(t, root)
		want := "mangosim init: " + ap + ":2: unclosed code fence, not changed\n"
		for run := 1; run <= 2; run++ {
			rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
			if rc != 2 || so != "" || se != want {
				t.Errorf("run %d: rc=%d stdout=%q stderr=%q; want 2, empty stdout, %q", run, rc, so, se, want)
			}
			if b, err := os.ReadFile(ap); err != nil || string(b) != old {
				t.Errorf("run %d: %s holds %q (read error %v), want unchanged %q", run, ap, b, err, old)
			}
		}
		if after := initTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
			t.Errorf("refusal changed tree:\nbefore: %v\nafter:  %v", before, after)
		}
	})
}

// TestInitAgentsReadOnly: a file with no owner write bit is refused with exit
// 2 before any write, and its bytes and mode are unchanged.
func TestInitAgentsReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file mode bits; the read-only refusal row is skipped as the plan says")
	}
	root, dirs := initModuleDir(t, "pkg")
	ap := filepath.Join(root, "AGENTS.md")
	const old = "# A\nkeep\n"
	initMust(t, os.WriteFile(ap, []byte(old), 0o444))
	initMust(t, os.Chmod(ap, 0o444))
	before := initTreeSnapshot(t, root)
	rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
	want := "mangosim init: " + ap + ": read-only (no owner write bit), not changed\n"
	if rc != 2 || so != "" || se != want {
		t.Errorf("rc=%d stdout=%q stderr=%q; want 2, empty stdout, %q", rc, so, se, want)
	}
	if b, err := os.ReadFile(ap); err != nil || string(b) != old {
		t.Errorf("%s holds %q (read error %v), want unchanged %q", ap, b, err, old)
	}
	if info, err := os.Stat(ap); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("%s mode err=%v got=%v, want 0444", ap, err, info)
	}
	if after := initTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
		t.Errorf("refusal changed tree:\nbefore: %v\nafter:  %v", before, after)
	}
}

// TestInitAgentsHardLinks: a file with more than one hard link is refused
// with exit 2 before any write, and both names still reach the same inode.
func TestInitAgentsHardLinks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the hard-link refusal row is skipped as root, as the plan says")
	}
	root, dirs := initModuleDir(t, "pkg")
	ap := filepath.Join(root, "AGENTS.md")
	const old = "# A\nkeep\n"
	initMust(t, os.WriteFile(ap, []byte(old), 0o644))
	link := filepath.Join(root, "AGENTS.link")
	initMust(t, os.Link(ap, link))
	before := initTreeSnapshot(t, root)
	rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
	want := fmt.Sprintf("mangosim init: %s: has 2 hard links, not changed (a rename would split the link)\n", ap)
	if rc != 2 || so != "" || se != want {
		t.Errorf("rc=%d stdout=%q stderr=%q; want 2, empty stdout, %q", rc, so, se, want)
	}
	a, err := os.Stat(ap)
	if err != nil {
		t.Fatal(err)
	}
	l, err := os.Stat(link)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a, l) {
		t.Errorf("%s and %s no longer name the same inode", ap, link)
	}
	if b, err := os.ReadFile(ap); err != nil || string(b) != old {
		t.Errorf("%s holds %q (read error %v), want unchanged %q", ap, b, err, old)
	}
	if after := initTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
		t.Errorf("refusal changed tree:\nbefore: %v\nafter:  %v", before, after)
	}
}

// TestInitAgentsByteOrderMark: the first line of a file that starts with a
// byte-order mark is text, not a marker; the refusal says so.
func TestInitAgentsByteOrderMark(t *testing.T) {
	root, dirs := initModuleDir(t, "pkg")
	ap := filepath.Join(root, "AGENTS.md")
	old := "\ufeff" + initAgentsBegin + "\nold\n" + initAgentsEnd + "\n"
	initMust(t, os.WriteFile(ap, []byte(old), 0o644))
	before := initTreeSnapshot(t, root)
	rc, so, se := runInit(t, "", "crash", "-dir", dirs[0])
	want := "mangosim init: " + ap + ":3: " + initAgentsEnd + " without matching " + initAgentsBegin +
		" (the file starts with a byte-order mark, so line 1 is text, not a marker)\n"
	if rc != 2 || so != "" || se != want {
		t.Errorf("rc=%d stdout=%q stderr=%q; want 2, empty stdout, %q", rc, so, se, want)
	}
	if after := initTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
		t.Errorf("refusal changed tree:\nbefore: %v\nafter:  %v", before, after)
	}
}

// TestInitAgentsGoModDirectory: a go.mod directory at the package's level is
// not a module; the real go.mod one level up is the module root.
func TestInitAgentsGoModDirectory(t *testing.T) {
	root := initTempDir(t)
	initMust(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module ex\n\ngo 1.26.0\n"), 0o644))
	dir := filepath.Join(root, "pkg")
	initMust(t, os.Mkdir(dir, 0o755))
	initMust(t, os.WriteFile(filepath.Join(dir, "store.go"), initStoreFixture(t), 0o644))
	initMust(t, os.Mkdir(filepath.Join(dir, "go.mod"), 0o755))
	rc, so, se := runInit(t, "", "crash", "-dir", dir)
	if rc != 0 || se != "" {
		t.Fatalf("rc %d, stderr %q; want 0 and none", rc, se)
	}
	ap := filepath.Join(root, "AGENTS.md")
	if b, err := os.ReadFile(ap); err != nil || string(b) != initAgentsSectionText(t) {
		t.Errorf("%s err=%v diff:\n%s", ap, err, lineDiff(initAgentsSectionText(t), string(b)))
	}
	if _, err := os.Lstat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("%s/AGENTS.md exists (err=%v); the go.mod directory is not a module root", dir, err)
	}
	if want := "wrote " + ap + " (section mangosim:crash)\n"; !strings.Contains(so, want) {
		t.Errorf("stdout lacks %q:\n%s", want, so)
	}
}
