package stdoverlay

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// syscallProbe uses every name the syscall set adds.
const syscallProbe = `package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

func main() {
	var st syscall.Statfs_t
	var ru syscall.RawSockaddrUnix
	fmt.Println(syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB), syscall.Flock(3, syscall.LOCK_UN))
	fmt.Println(syscall.LOCK_SH, syscall.O_DIRECT, syscall.MSG_PEEK, syscall.MSG_DONTWAIT, syscall.EWOULDBLOCK == syscall.EAGAIN)
	fmt.Println(syscall.Statfs("/", &st), syscall.UnixRights(1, 2), unsafe.Sizeof(ru), unsafe.Sizeof(st))
	syscall.ForkLock.RLock()
	syscall.ForkLock.RUnlock()
}
`

// TestSyscallBuilds builds a program that uses every name of the syscall
// set, alone and together with every other set, for the running toolchain
// and every GOROOT in $STDOVERLAY_GOROOTS, and checks that the wasm's import
// section has the set's Imports.
func TestSyscallBuilds(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{goroot}
	if v := os.Getenv("STDOVERLAY_GOROOTS"); v != "" {
		roots = append(roots, filepath.SplitList(v)...)
	}
	cases := []struct {
		name string
		sets []Set
	}{
		{"alone", []Set{Syscall}},
		{"all", []Set{Fastpath, Net, Exec, Syscall}},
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
				if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(syscallProbe), 0o644); err != nil {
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
				checkImports(t, root, wasm, Syscall.Imports)
			})
		}
	}
}

// TestSyscallAddedFileRefused: the syscall set adds syscall/mangosim_wasip1.go,
// so a GOROOT in which that file exists (upstream grew it) is refused by
// Check and by Write, naming the file; a GOROOT without it passes.
func TestSyscallAddedFileRefused(t *testing.T) {
	root := fakeGoroot(t, Syscall)
	if err := Check(root, "go9.99", Syscall); err != nil {
		t.Fatalf("clean GOROOT: %v", err)
	}
	if !Syscall.Files[0].Added() {
		t.Fatal("syscall/mangosim_wasip1.go is not an added file")
	}
	if err := os.WriteFile(filepath.Join(root, "src", "syscall", "mangosim_wasip1.go"), []byte("package syscall\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := "go9.99: GOROOT/src/syscall/mangosim_wasip1.go exists"
	if err := Check(root, "go9.99", Syscall); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Check: %v, want %q", err, want)
	}
	out := filepath.Join(t.TempDir(), "ov")
	if _, err := WriteFor(Options{}, GoEnv{GOROOT: root, GOVERSION: "go9.99"}, out, Syscall); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("WriteFor: %v, want %q", err, want)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("%s written", out)
	}
}
