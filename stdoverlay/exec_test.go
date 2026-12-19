package stdoverlay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// execProbe uses every function the exec set replaces.
const execProbe = `package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func main() {
	r, w, err := os.Pipe()
	fmt.Println(r, w, err)
	_, err = exec.LookPath("git")
	fmt.Println(err)
	c := exec.Command(os.Args[0])
	fmt.Println(c.Run())
	var ws syscall.WaitStatus
	fmt.Println(syscall.Wait4(4, &ws, 0, nil))
	p, _ := os.FindProcess(4)
	fmt.Println(p.Wait())
	fmt.Println(syscall.Kill(4, syscall.SIGKILL), ws.ExitStatus(), syscall.Signal(9))
}
`

// netExecProbe is execProbe plus a TCP listen and dial (the net set's
// socket path), for building with every set at once.
var netExecProbe = strings.Replace(execProbe, "\t\"syscall\"\n", "\t\"net\"\n\t\"syscall\"\n", 1) + `
func init() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	fmt.Println(err)
	c, err := net.Dial("tcp", l.Addr().String())
	fmt.Println(c, err)
	// One UDP send to a port with no socket, so the miss report
	// (mangosim.udp_nomatch) is in the import section TestExecBuilds checks;
	// the send is never reached: this probe is built, not run.
	c2, err := net.ListenPacket("udp", "127.0.0.1:0")
	fmt.Println(c2, err)
	fmt.Println(c2.WriteTo([]byte("ping"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}))
}
`

// rootEnv is the environment that makes root's go command build with root
// itself, and root's language version ("1.24"). GOTOOLCHAIN=local: the
// cwd's go.mod must not switch root's go to the running toolchain.
// GOROOT=root: go test exports the running toolchain's GOROOT, and a go
// command honours GOROOT over its own location, so without it every root's
// go would build with the running toolchain's standard library (the gap of
// the #125 review: the go1.24.4 subtests built go1.27.3's). The check asks
// root's go for GOROOT with GOROOT dropped from its environment: with it
// set, go only echoes the env var back and every bin/go passes, whatever
// toolchain it came from. Without it, go reports the standard library it
// would use on its own (cmd/go's findGOROOT: the GOROOT the binary sits in,
// else the build-time GOROOT), so a bin/go from another toolchain fails the
// test instead of silently building root's sources with that toolchain.
func rootEnv(t *testing.T, root string) (env []string, lang string) {
	t.Helper()
	env = []string{"GOTOOLCHAIN=local", "GOFLAGS=", "GOROOT=" + root}
	// env[:2] only: GOROOT=root stays in env for the builds, not in the
	// probe's environment (a fresh slice, so env is not clobbered).
	probeEnv := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GOROOT=") {
			probeEnv = append(probeEnv, kv)
		}
	}
	probeEnv = append(probeEnv, env[:2]...)
	vcmd := exec.Command(filepath.Join(root, "bin", "go"), "env", "GOVERSION", "GOROOT")
	vcmd.Env = probeEnv
	out, err := vcmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		t.Fatalf("go env GOVERSION GOROOT: %q", out)
	}
	want, err1 := filepath.EvalSymlinks(root)
	got, err2 := filepath.EvalSymlinks(f[1])
	if err1 != nil || err2 != nil || got != want {
		t.Fatalf("%s/bin/go: GOROOT %s without $GOROOT set (%v %v), want %s", root, f[1], err1, err2, root)
	}
	v := strings.TrimPrefix(f[0], "go")
	if i := strings.LastIndex(v, "."); strings.Count(v, ".") == 2 {
		v = v[:i]
	}
	return env, v
}

// TestExecBuilds builds a program that uses the exec set's functions with
// the set, and one that also uses net with the default sets at once
// (fastpath, net, exec and syscall in one overlay), for the running
// toolchain and every GOROOT in $STDOVERLAY_GOROOTS (colon-separated;
// go1.24.4's: /usr/lib/go on a shared box; go1.25.0, go1.26.10 and go1.27.0 under
// GOMODCACHE/golang.org/toolchain@v0.0.1-*), each building with its own
// standard library (rootEnv), and checks the wasm imports the Imports of
// each set it needs.
func TestExecBuilds(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{goroot}
	if v := os.Getenv("STDOVERLAY_GOROOTS"); v != "" {
		roots = append(roots, filepath.SplitList(v)...)
	}
	cases := []struct {
		name  string
		probe string
		sets  []Set
		need  []Set
	}{
		{"exec", execProbe, []Set{Exec}, []Set{Exec}},
		{"all", netExecProbe, []Set{Fastpath, Net, Exec, Syscall}, []Set{Net, Exec}}, // mangosim's default -std
	}
	for _, root := range roots {
		for _, c := range cases {
			t.Run(filepath.Base(root)+"/"+c.name, func(t *testing.T) {
				dir := t.TempDir()
				gobin := filepath.Join(root, "bin", "go")
				env, v := rootEnv(t, root)
				if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module probe\n\ngo "+v+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(c.probe), 0o644); err != nil {
					t.Fatal(err)
				}
				b, err := Write(Options{Go: gobin, Dir: dir, Env: env}, filepath.Join(dir, "ov"), c.sets...)
				if err != nil {
					t.Fatal(err)
				}
				out := filepath.Join(dir, "probe.wasm")
				cmd := exec.Command(b.Go, append(append([]string{"build", "-trimpath", "-o", out}, b.Flags()...), ".")...)
				cmd.Dir = dir
				cmd.Env = append(append(os.Environ(), env...), b.Env...)
				cmd.Env = append(cmd.Env, "GOOS=wasip1", "GOARCH=wasm")
				if o, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("build: %v\n%s", err, o)
				}
				wasm, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range c.need {
					checkImports(t, root, wasm, s.Imports)
				}
				if slices.ContainsFunc(c.sets, func(s Set) bool { return s.Name == Syscall.Name }) {
					checkImports(t, root, wasm, Syscall.Detect) // its marker, called from the overlay's init
				}
			})
		}
	}
}

// TestFixExec: go1.24.4's lp_wasm.go defines LookPath, go1.27's lookPath;
// the fix renames the source's function only for the former.
func TestFixExec(t *testing.T) {
	src, err := Source(Exec, "os/exec/lp_wasm.go")
	if err != nil {
		t.Fatal(err)
	}
	old := []byte("package exec\n\nfunc LookPath(file string) (string, error) {\n")
	cur := []byte("package exec\n\nfunc lookPath(file string) (string, error) {\n")
	got, err := fixExec("os/exec/lp_wasm.go", old, src)
	if err != nil || !bytes.Contains(got, []byte("\nfunc LookPath(")) || bytes.Contains(got, []byte("\nfunc lookPath(")) {
		t.Fatalf("go1.24 fix: err %v, renamed %v", err, bytes.Contains(got, []byte("\nfunc LookPath(")))
	}
	if got, _ := fixExec("os/exec/lp_wasm.go", cur, src); !bytes.Equal(got, src) {
		t.Fatal("go1.27: the fix changed the source")
	}
	if got, _ := fixExec("os/pipe_wasm.go", old, src); !bytes.Equal(got, src) {
		t.Fatal("another file: the fix changed the source")
	}
	if _, err := fixExec("os/exec/lp_wasm.go", old, []byte("no function")); err == nil {
		t.Fatal("a source without lookPath was not refused")
	}
}

// TestKey: the overlay cache key is stable, does not depend on the order of
// the sets, and changes with the toolchain and the sets (net and exec
// together are another key than either alone).
func TestKey(t *testing.T) {
	e := GoEnv{GOROOT: "/r", GOVERSION: "go1.27.3"}
	k := func(e GoEnv, sets ...Set) string {
		t.Helper()
		s, err := Key(e, sets...)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a := k(e, Fastpath, Exec)
	if a != k(e, Fastpath, Exec) || len(a) != 16 {
		t.Fatalf("unstable or malformed key %q", a)
	}
	seen := map[string]string{a: "base"}
	for name, x := range map[string]string{
		"goroot":  k(GoEnv{GOROOT: "/s", GOVERSION: "go1.27.3"}, Fastpath, Exec),
		"version": k(GoEnv{GOROOT: "/r", GOVERSION: "go1.24.4"}, Fastpath, Exec),
		"fewer":   k(e, Fastpath),
		"net":     k(e, Fastpath, Net),
		"union":   k(e, Fastpath, Net, Exec),
		"netexec": k(e, Net, Exec),
	} {
		if prev, ok := seen[x]; ok {
			t.Errorf("%s: same key as %s", name, prev)
		}
		seen[x] = name
	}
	if k(e, Exec, Fastpath) != a || k(e, Exec, Net, Fastpath) != k(e, Fastpath, Net, Exec) {
		t.Error("the key depends on the order of the sets")
	}
	pinned := Exec
	pinned.Deps = append([]File(nil), Exec.Deps...)
	pinned.Deps[0].Pins = []Pin{{SHA256: "00"}}
	if k(e, Fastpath, pinned) == a {
		t.Error("a changed pin kept the key")
	}
}
