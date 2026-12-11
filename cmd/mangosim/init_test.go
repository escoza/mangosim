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

// initValidDir is a temp directory holding the fixture store.go, so every
// refusal but the one under test can pass.
func initValidDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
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

// TestInitCrashGolden: the command writes testdata/init/kv/crash_test.go byte
// for byte from the template and prints the next steps with the temp path.
func TestInitCrashGolden(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "store.go"), initStoreFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := runInit(t, "", "crash", "-dir", dir)
	if rc != 0 || se != "" {
		t.Fatalf("init crash -dir %s: rc %d, stderr %q; want 0 and none", dir, rc, se)
	}
	want, err := os.ReadFile(filepath.Join(testWd, "testdata", "init", "kv", "crash_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "crash_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("crash_test.go differs from testdata/init/kv/crash_test.go:\n%s", lineDiff(string(want), string(got)))
	}
	wantOut := "wrote " + dir + "/crash_test.go\n" +
		"next: fill in openCrashKV in that file, then run\n" +
		"  go test -race -count=1 -run '^TestCrashKV$' " + dir + "\n" +
		"  eval \"$(mangosim env)\"\n" +
		"  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^TestCrashKV$' " + dir + "\n"
	if so != wantOut {
		t.Errorf("stdout:\n%s\nwant:\n%s", so, wantOut)
	}
}

// TestInitCrashKnobComment: the template's one knob.Choice line is a comment,
// so the written file builds without importing package knob, and it is the
// only line naming the call.
func TestInitCrashKnobComment(t *testing.T) {
	dir := initValidDir(t)
	rc, _, se := runInit(t, "", "crash", "-dir", dir)
	if rc != 0 || se != "" {
		t.Fatalf("init crash -dir %s: rc %d, stderr %q; want 0 and none", dir, rc, se)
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

// checkCrashExample builds the example through run, then checks its order.
func checkCrashExample(t *testing.T, run func(*exec.Cmd) ([]byte, error)) {
	t.Helper()
	dir := initValidDir(t)
	rc, _, se := runInit(t, "", "crash", "-dir", dir)
	if rc != 0 || se != "" {
		t.Fatalf("init crash -dir %s: rc %d, stderr %q; want 0 and none", dir, rc, se)
	}
	b, err := os.ReadFile(filepath.Join(dir, "crash_test.go"))
	if err != nil {
		t.Fatal(err)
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
	root := t.TempDir()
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
	write("example/example.go", "package example\n\nimport (\n\t\"example/mystore\"\n\n\t\"go.escoza.com/mangosim/mangosim/knob\"\n)\n\nfunc openCrashKV(dir string) (any, error) {\n\t"+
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
	checkCrashExample(t, (*exec.Cmd).CombinedOutput)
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
	root := t.TempDir()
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

// TestCrashExampleBuildCommand pins the example build's command: one build,
// the caller's GOFLAGS with -mod=mod last, GOWORK off and the scratch Dir.
func TestCrashExampleBuildCommand(t *testing.T) {
	t.Setenv("GOFLAGS", "-p=2")
	calls := 0
	var args, path, gowork, goflags string
	var exampleGo, goMod bool
	rec := func(cmd *exec.Cmd) ([]byte, error) {
		calls++
		args = strings.Join(cmd.Args, " ")
		path = filepath.Base(cmd.Path)
		gowork = lastEnv(cmd.Env, "GOWORK")
		goflags = lastEnv(cmd.Env, "GOFLAGS")
		_, exampleErr := os.Stat(filepath.Join(cmd.Dir, "example", "example.go"))
		exampleGo = exampleErr == nil
		_, modErr := os.Stat(filepath.Join(cmd.Dir, "go.mod"))
		goMod = modErr == nil
		return nil, nil
	}
	checkCrashExample(t, rec)
	for _, c := range []struct{ name, got, want string }{
		{"calls", fmt.Sprint(calls), "1"},
		{"Args", args, "go build ./..."},
		{"Path base", path, "go"},
		{"GOWORK", gowork, "GOWORK=off"},
		{"GOFLAGS", goflags, "GOFLAGS=-p=2 -mod=mod"},
		{"example/example.go present", fmt.Sprint(exampleGo), "true"},
		{"go.mod present", fmt.Sprint(goMod), "true"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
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
				len(call.Args) == 2 && crashBuildRunnerArg(call.Args[1]):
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
	dir := filepath.Join(t.TempDir(), "x-y")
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
				return t.TempDir(), nil
			},
			needles: []string{"usage: mangosim init crash"},
		},
		{
			name: "first argument is not crash",
			setup: func(t *testing.T) (string, []string) {
				return t.TempDir(), []string{"nope"}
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
			needles: []string{"unknown shape", "kv"},
		},
		{
			name: "dir does not exist",
			setup: func(t *testing.T) (string, []string) {
				root := t.TempDir()
				return root, []string{"crash", "-dir", filepath.Join(root, "missing")}
			},
			needles: []string{"not a directory"},
		},
		{
			name: "dir is a file",
			setup: func(t *testing.T) (string, []string) {
				root := t.TempDir()
				write(t, root, "plain", []byte("x\n"))
				return root, []string{"crash", "-dir", filepath.Join(root, "plain")}
			},
			needles: []string{"not a directory"},
		},
		{
			name: "no Go package",
			setup: func(t *testing.T) (string, []string) {
				root := t.TempDir()
				write(t, root, "notes.txt", []byte("x\n"))
				return root, []string{"crash", "-dir", root}
			},
			needles: []string{"no Go package"},
		},
		{
			name: "two packages",
			setup: func(t *testing.T) (string, []string) {
				root := t.TempDir()
				write(t, root, "a.go", []byte("package alpha\n"))
				write(t, root, "b.go", []byte("package beta\n"))
				return root, []string{"crash", "-dir", root}
			},
			needles: []string{"package name"},
		},
		{
			name: "a package clause does not parse",
			setup: func(t *testing.T) (string, []string) {
				root := t.TempDir()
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
			err:   "%s: no Go package (no non-test .go file)",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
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
		dir := t.TempDir()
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
		dir := t.TempDir()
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
		victim := filepath.Join(t.TempDir(), "victim")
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
	root := t.TempDir()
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
	dir := t.TempDir()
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
