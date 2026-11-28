package stdoverlay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// yieldProbe reaches every kind of yield point: a mutex, an RWMutex, a
// channel send and receive, a select and time.Now.
const yieldProbe = `package main

import (
	"fmt"
	"sync"
	"time"
)

func main() {
	var mu sync.Mutex
	var rw sync.RWMutex
	n := 0
	done := make(chan int)
	for i := 0; i < 4; i++ {
		go func() {
			mu.Lock()
			n++
			mu.Unlock()
			rw.RLock()
			rw.RUnlock()
			done <- i
		}()
	}
	for i := 0; i < 4; i++ {
		select {
		case v := <-done:
			fmt.Println(v)
		case <-time.After(time.Hour):
		}
	}
	rw.Lock()
	rw.Unlock()
	fmt.Println(n, time.Now().IsZero())
}
`

// TestYieldBuilds builds a program with the yield set alone and with every
// set at once, for the running toolchain and every GOROOT in
// $STDOVERLAY_GOROOTS, and checks that the wasm imports mangosim.yield_seed
// (the yield points are compiled in), that each patched file is upstream's
// plus the snippet once per yield point, and that runtime, sync and time
// still build off wasip1.
func TestYieldBuilds(t *testing.T) {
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
		{"alone", []Set{Yield}},
		{"all", []Set{Fastpath, Net, Exec, Syscall, Sched, Yield}},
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
				if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(yieldProbe), 0o644); err != nil {
					t.Fatal(err)
				}
				ov := filepath.Join(dir, "ov")
				b, err := Write(Options{Go: gobin, Dir: dir, Env: env}, ov, c.sets...)
				if err != nil {
					t.Fatal(err)
				}
				for rel, heads := range yieldFuncs {
					up, err := os.ReadFile(filepath.Join(root, "src", filepath.FromSlash(rel)))
					if err != nil {
						t.Fatal(err)
					}
					got, err := os.ReadFile(filepath.Join(ov, "files", filepath.FromSlash(rel)))
					if err != nil {
						t.Fatal(err)
					}
					snip, _ := Source(Yield, rel)
					if len(got) != len(up)+len(heads)*len(snip) || bytes.Count(got, snip) != len(heads) {
						t.Errorf("overlay %s: %d bytes, upstream %d + %d snippets of %d; snippet %d times", rel, len(got), len(up), len(heads), len(snip), bytes.Count(got, snip))
					}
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
				checkImports(t, root, wasm, Yield.Imports)
				vet := exec.Command(b.Go, append(append([]string{"build", "-o", os.DevNull}, b.Flags()...), "runtime", "sync", "time")...)
				vet.Dir = dir
				vet.Env = append(append(append(os.Environ(), env...), b.Env...), "GOOS=linux", "GOARCH=amd64")
				if o, err := vet.CombinedOutput(); err != nil {
					t.Fatalf("linux/amd64 build of runtime, sync, time with the overlay: %v\n%s", err, o)
				}
			})
		}
	}
}

// fakeMutex is sync/mutex.go in the shape of upstream.
const fakeMutex = "package sync\n\nfunc (m *Mutex) Lock() {\n\tm.mu.Lock()\n}\n\nfunc (m *Mutex) TryLock() bool {\n\treturn m.mu.TryLock()\n}\n\nfunc (m *Mutex) Unlock() {\n\tm.mu.Unlock()\n}\n"

// TestFixYieldInserts: the snippet becomes the first statement of each
// yield function and nothing else changes.
func TestFixYieldInserts(t *testing.T) {
	src, err := Source(Yield, "sync/mutex.go")
	if err != nil {
		t.Fatal(err)
	}
	got, err := fixYield("sync/mutex.go", []byte(fakeMutex), src)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(strings.Replace(fakeMutex, "Lock() {\n", "Lock() {\n"+string(src), 1), "Unlock() {\n", "Unlock() {\n"+string(src), 1)
	if string(got) != want {
		t.Errorf("fixYield:\n%s\nwant:\n%s", got, want)
	}
	if !strings.HasPrefix(string(src), "\tmangosimYield()") {
		t.Errorf("snippet %q does not call mangosimYield", src)
	}
	for rel := range yieldFuncs {
		if s, err := Source(Yield, rel); err != nil || !bytes.Equal(s, src) {
			t.Errorf("%s: snippet differs from sync/mutex.go's (err %v)", rel, err)
		}
	}
}

// TestFixYieldFailsClosed: a yield function missing or twice is refused
// with an error naming the set; added files pass through unchanged; a
// multi-line snippet is refused.
func TestFixYieldFailsClosed(t *testing.T) {
	src, _ := Source(Yield, "sync/mutex.go")
	for name, up := range map[string]string{
		"no Lock":    strings.Replace(fakeMutex, "func (m *Mutex) Lock() {", "func (m *Mutex) Lock2() {", 1),
		"two Unlock": fakeMutex + "func (m *Mutex) Unlock() {\n}\n",
		"indented":   strings.Replace(fakeMutex, "func (m *Mutex) Lock() {", " func (m *Mutex) Lock() {", 1),
	} {
		if _, err := fixYield("sync/mutex.go", []byte(up), src); err == nil || !strings.Contains(err.Error(), "build without the yield set") {
			t.Errorf("%s: err %v, want a refusal naming the yield set", name, err)
		}
	}
	if _, err := fixYield("sync/mutex.go", []byte(fakeMutex), []byte("\tmangosimYield()\n\tmangosimYield()\n")); err == nil {
		t.Error("a two-line snippet was not refused")
	}
	added, _ := Source(Yield, "runtime/mangosim_yield_wasip1.go")
	if got, err := fixYield("runtime/mangosim_yield_wasip1.go", []byte(fakeMutex), added); err != nil || !bytes.Equal(got, added) {
		t.Errorf("an added file: err %v, changed %v", err, !bytes.Equal(got, added))
	}
	// Every patched file has its yield functions; every file of the set
	// is a patched or an added one.
	for _, f := range Yield.Files {
		if _, ok := yieldFuncs[f.Rel]; ok == f.Added() {
			t.Errorf("%s: added %v but in yieldFuncs %v", f.Rel, f.Added(), ok)
		}
	}
}
