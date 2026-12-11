package stdoverlay

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// leakProbe ends in os.Exit, the call the leak set hooks, and links nothing
// of the other sets' packages: for building with the set alone.
const leakProbe = `package main

import "os"

func main() {
	println("before exit")
	os.Exit(0)
}
`

// leakAllProbe uses the packages the sets replace (net, os/exec, syscall)
// and ends in os.Exit: for building with every set at once.
const leakAllProbe = `package main

import (
	"net"
	"os"
	"os/exec"
	"syscall"
)

func main() {
	_, err := net.Listen("tcp", "127.0.0.1:0")
	println("listen", err == nil)
	_, err = exec.LookPath("go")
	println("lookpath", err == nil)
	println("uid", syscall.Getuid())
	os.Exit(0)
}
`

// leakNoOS is a program that links neither os nor syscall.
const leakNoOS = `package main

func main() { println("ok") }
`

// leakTestPkg is a package with one test. Its test binary's generated main
// ends in os.Exit(m.Run()), as every go test binary's does.
const leakTestPkg = `package probe

import "testing"

func TestPass(t *testing.T) {}
`

// leakAll is every set at once.
var leakAll = []Set{Fastpath, Net, Exec, Sched, Syscall, Yield, Leak}

// leakRoots is the running toolchain's GOROOT and every GOROOT in
// $STDOVERLAY_GOROOTS (colon-separated), each building with its own
// standard library (rootEnv).
func leakRoots(t *testing.T) []string {
	t.Helper()
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{goroot}
	if v := os.Getenv("STDOVERLAY_GOROOTS"); v != "" {
		roots = append(roots, filepath.SplitList(v)...)
	}
	return roots
}

// leakMod is a throwaway module (files of a probe, and its go.mod) built by
// the toolchain at root through an overlay of sets.
type leakMod struct {
	dir   string   // the module
	goBin string   // the go command that builds it with its own standard library
	env   []string // its build environment, the overlay's included; no GOOS or GOARCH
	flags []string // the -overlay flag
}

// newLeakMod writes files (package path relative to the module -> source)
// into a fresh module built with sets by the toolchain at root.
func newLeakMod(t *testing.T, root string, sets []Set, files map[string]string) leakMod {
	t.Helper()
	dir := t.TempDir()
	env, v := rootEnv(t, root)
	files = maps.Clone(files)
	files["go.mod"] = "module probe\n\ngo " + v + "\n"
	for name, src := range files {
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := Write(Options{Go: filepath.Join(root, "bin", "go"), Dir: dir, Env: env}, filepath.Join(dir, "ov"), sets...)
	if err != nil {
		t.Fatal(err)
	}
	return leakMod{
		dir:   dir,
		goBin: b.Go,
		env:   append(append(os.Environ(), env...), b.Env...),
		flags: b.Flags(),
	}
}

// run runs the module's go command with args (a subcommand first) and the
// overlay flag, for goos/goarch, and fails the test on any error.
func (m leakMod) run(t *testing.T, root, goos, arch string, args ...string) {
	t.Helper()
	if _, err := m.out(goos, arch, args...); err != nil {
		t.Fatalf("%s %s %v: %v", filepath.Base(root), goos+"/"+arch, args, err)
	}
}

// out runs the module's go command with args and the overlay flag for
// goos/goarch and returns its stdout; an error carries the command's stderr.
func (m leakMod) out(goos, arch string, args ...string) ([]byte, error) {
	argv := append([]string{args[0]}, m.flags...)
	cmd := exec.Command(m.goBin, append(argv, args[1:]...)...)
	cmd.Dir = m.dir
	cmd.Env = append(slices.Clone(m.env), "GOOS="+goos, "GOARCH="+arch)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("%s %s: %w\n%s", goos+"/"+arch, args[0], err, ee.Stderr)
		}
		return nil, err
	}
	return out, nil
}

// wasm reads the module's file name as the built wasm.
func (m leakMod) wasm(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestLeakBuilds builds a program that ends in os.Exit with the leak set
// alone, and one that uses every set's packages with all of them at once,
// for the running toolchain and every GOROOT in $STDOVERLAY_GOROOTS, and
// checks that each wasm imports the set's two functions. It also builds os,
// runtime and testing for linux/amd64 under every set's overlay, and links
// a linux/amd64 program with it: there the hook's other half
// (mangosim_leak_other.go) is what os.Exit's call resolves to, so without
// it the program does not link.
func TestLeakBuilds(t *testing.T) {
	for _, root := range leakRoots(t) {
		t.Run(filepath.Base(root), func(t *testing.T) {
			m := newLeakMod(t, root, []Set{Leak}, map[string]string{"main.go": leakProbe})
			m.run(t, root, "wasip1", "wasm", "build", "-trimpath", "-o", "probe.wasm", ".")
			checkImports(t, root, m.wasm(t, "probe.wasm"), Leak.Imports)
			m = newLeakMod(t, root, leakAll, map[string]string{"main.go": leakAllProbe})
			m.run(t, root, "wasip1", "wasm", "build", "-trimpath", "-o", "probe.wasm", ".")
			checkImports(t, root, m.wasm(t, "probe.wasm"), Leak.Imports)
			m.run(t, root, "linux", "amd64", "build", "-o", os.DevNull, "os", "runtime", "testing")
			// A linked program: the hook os.Exit calls must resolve to the set's other half.
			m.run(t, root, "linux", "amd64", "build", "-o", filepath.Join(m.dir, "probe-linux"), ".")
		})
	}
}

// TestLeakOverlayDeadCode: only the os.Exit hook makes the set's imports,
// and the linker keeps them where os.Exit is reachable and nowhere else.
// With every set at once, a program that links neither os nor syscall
// imports neither; a test binary, whose generated main ends in
// os.Exit(m.Run()), imports both, which is what identifies the set in a
// built wasm (Identify).
func TestLeakOverlayDeadCode(t *testing.T) {
	for _, root := range leakRoots(t) {
		t.Run(filepath.Base(root), func(t *testing.T) {
			m := newLeakMod(t, root, leakAll, map[string]string{"main.go": leakNoOS})
			m.run(t, root, "wasip1", "wasm", "build", "-trimpath", "-o", "probe.wasm", ".")
			imp := wasmImports(t, m.wasm(t, "probe.wasm"))
			for _, name := range Leak.Imports {
				if imp[name] {
					t.Errorf("a program that does not link os imports %s", name)
				}
			}
			deps, err := m.out("wasip1", "wasm", "list", "-deps", ".")
			if err != nil {
				t.Fatal(err)
			}
			for _, pkg := range []string{"os", "syscall"} {
				if slices.Contains(strings.Fields(string(deps)), pkg) {
					t.Errorf("the probe imports %s: the check that it does not link os proves nothing", pkg)
				}
			}
			m = newLeakMod(t, root, leakAll, map[string]string{"probe.go": "package probe\n", "probe_test.go": leakTestPkg})
			m.run(t, root, "wasip1", "wasm", "test", "-c", "-o", "probe.test", ".")
			imp = wasmImports(t, m.wasm(t, "probe.test"))
			for _, name := range Leak.Imports {
				if !imp[name] {
					t.Errorf("the test binary does not import %s: os.Exit's hook was linked out", name)
				}
			}
			identified := false
			for _, name := range Leak.Identify() {
				identified = identified || imp[name]
			}
			if !identified {
				t.Errorf("a test binary built with the set is not identified by any of %v", Leak.Identify())
			}
		})
	}
}

// TestLeakAddedFileRefused: the set adds runtime/mangosim_leak_wasip1.go, so
// a GOROOT in which that file exists (upstream grew it) is refused by Check
// and by Write, naming the file; a GOROOT without it passes.
func TestLeakAddedFileRefused(t *testing.T) {
	root := fakeGoroot(t, Leak)
	if err := Check(root, "go9.99", Leak); err != nil {
		t.Fatalf("clean GOROOT: %v", err)
	}
	if !Leak.Files[1].Added() || !Leak.Files[2].Added() {
		t.Fatal("runtime/mangosim_leak_*.go are not added files")
	}
	if err := os.WriteFile(filepath.Join(root, "src", "runtime", "mangosim_leak_wasip1.go"), []byte("package runtime\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := "go9.99: GOROOT/src/runtime/mangosim_leak_wasip1.go exists"
	if err := Check(root, "go9.99", Leak); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Check: %v, want %q", err, want)
	}
	out := filepath.Join(t.TempDir(), "ov")
	if _, err := WriteFor(Options{}, GoEnv{GOROOT: root, GOVERSION: "go9.99"}, out, Leak); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("WriteFor: %v, want %q", err, want)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("%s written", out)
	}
}

// leakHookCall and leakHookDecl are the whole difference between the set's
// os/proc.go and upstream's: the call, before upstream's own exit hook
// (leakExitHook), and the declaration at the end of the file.
const (
	leakHookCall = "\t// mangosim: the leak overlay set's hook (stdoverlay/leak.go), so the host\n" +
		"\t// sees the process once more before it goes away.\n" +
		"\tmangosimBeforeExit(code)\n\n"
	leakHookDecl = "\n// mangosimBeforeExit is os.Exit's hook for mangosim's leak overlay set\n" +
		"// (stdoverlay/leak.go): the runtime of a guest built with the set implements\n" +
		"// it, and elsewhere it is a no-op. Not part of the Go distribution.\n" +
		"func mangosimBeforeExit(code int) // implemented in runtime\n"
	// leakExitHook is upstream's own exit hook in os.Exit, after the leak
	// set's.
	leakExitHook = "\truntime_beforeExit(code)\n"
)

// TestLeakProcIsUpstreamPlusHook: the set's os/proc.go is upstream's file
// of each pinned toolchain plus the hook and nothing else, so a guest built
// with the set runs Go's os package apart from that one call.
func TestLeakProcIsUpstreamPlusHook(t *testing.T) {
	src, err := Source(Leak, "os/proc.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range leakRoots(t) {
		up, err := os.ReadFile(filepath.Join(root, "src", "os", "proc.go"))
		if err != nil {
			t.Fatal(err)
		}
		want := insertBefore(t, string(up), "\t// Inform the runtime that os.Exit is being called. If -race is\n", leakHookCall) + leakHookDecl
		if d := firstLineDiff(string(src), want); d != "" {
			t.Errorf("%s: the overlay's os/proc.go is not upstream plus the hook: %s", root, d)
		}
	}
	// The hook runs before the runtime's, so before the exit itself: after it
	// the host would never see the process again.
	hook, exitHook := "\tmangosimBeforeExit(code)\n", strings.Index(string(src), leakExitHook)
	if h := strings.Index(string(src), hook); h < 0 || exitHook < 0 || h > exitHook {
		t.Errorf("os.Exit calls the hook at %d and runtime_beforeExit at %d: the hook must come first", h, exitHook)
	}
}

// insertBefore returns s with block right before its one anchor line, which
// must be exactly once in s.
func insertBefore(t *testing.T, s, anchor, block string) string {
	t.Helper()
	if n := strings.Count(s, anchor); n != 1 {
		t.Fatalf("%d lines %q, want 1", n, anchor)
	}
	return strings.Replace(s, anchor, block+anchor, 1)
}

// firstLineDiff names the first line where a and b differ, "" when they are
// equal.
func firstLineDiff(a, b string) string {
	as, bs := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] != bs[i] {
			return "line " + strconv.Itoa(i+1) + ": got " + strconv.Quote(as[i]) + ", want " + strconv.Quote(bs[i])
		}
	}
	if len(as) != len(bs) {
		return "got " + strconv.Itoa(len(as)) + " lines, want " + strconv.Itoa(len(bs))
	}
	return ""
}
