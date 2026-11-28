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

// schedProbe has more than one runnable goroutine at a time, so the hook
// draws and the wasm keeps the mangosim.sched_seed import.
const schedProbe = `package main

import "fmt"

func main() {
	done := make(chan int)
	for i := 0; i < 4; i++ {
		go func() { done <- i }()
	}
	for i := 0; i < 4; i++ {
		fmt.Println(<-done)
	}
}
`

// TestSchedBuilds builds a program with the sched set alone and with every
// set at once, for the running toolchain and every GOROOT in
// $STDOVERLAY_GOROOTS, and checks that the wasm imports mangosim.sched_seed
// (the hook is compiled in: mangosimSched is true on wasip1) and that the
// overlay's proc.go is upstream's plus exactly the snippet.
func TestSchedBuilds(t *testing.T) {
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
		{"alone", schedProbe, []Set{Sched}, []Set{Sched}},
		{"all", netExecProbe, []Set{Fastpath, Net, Exec, Syscall, Sched}, []Set{Net, Exec, Sched}},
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
				ov := filepath.Join(dir, "ov")
				b, err := Write(Options{Go: gobin, Dir: dir, Env: env}, ov, c.sets...)
				if err != nil {
					t.Fatal(err)
				}
				up, err := os.ReadFile(filepath.Join(root, "src", "runtime", "proc.go"))
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(ov, "files", "runtime", "proc.go"))
				if err != nil {
					t.Fatal(err)
				}
				snip, _ := Source(Sched, "runtime/proc.go")
				if len(got) != len(up)+len(snip) || bytes.Count(got, snip) != 1 {
					t.Errorf("overlay proc.go: %d bytes, upstream %d + snippet %d; snippet %d times", len(got), len(up), len(snip), bytes.Count(got, snip))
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
				// Off wasip1 the overlay still compiles (mangosimSched false):
				// `go vet` or an -overlay user with another GOOS.
				vet := exec.Command(b.Go, append(append([]string{"build", "-o", os.DevNull}, b.Flags()...), "runtime")...)
				vet.Dir = dir
				vet.Env = append(append(append(os.Environ(), env...), b.Env...), "GOOS=linux", "GOARCH=amd64")
				if o, err := vet.CombinedOutput(); err != nil {
					t.Fatalf("linux/amd64 build of runtime with the overlay: %v\n%s", err, o)
				}
			})
		}
	}
}

// fakeRunqget is a runqget with the anchor line, in the shape of upstream.
const fakeRunqget = "package runtime\n\nfunc runqget(pp *p) (gp *g, inheritTime bool) {\n\tfor {\n\t\th := atomic.LoadAcq(&pp.runqhead)\n\t\tt := pp.runqtail\n" +
	"\t\tgp := pp.runq[h%uint32(len(pp.runq))].ptr()\n\t\tif atomic.CasRel(&pp.runqhead, h, h+1) {\n\t\t\treturn gp, false\n\t\t}\n\t}\n}\n\nfunc other() {}\n"

// TestFixSchedFailsClosed: no runqget, two of them, no anchor in it, the
// anchor twice in it, or the anchor only outside it is refused with an
// error naming the set; other files pass through unchanged.
func TestFixSchedFailsClosed(t *testing.T) {
	src, err := Source(Sched, "runtime/proc.go")
	if err != nil {
		t.Fatal(err)
	}
	anchor := "\t\tgp := pp.runq[h%uint32(len(pp.runq))].ptr()\n"
	for name, up := range map[string]string{
		"no runqget":     strings.Replace(fakeRunqget, "func runqget(", "func runqget2(", 1),
		"two runqget":    fakeRunqget + strings.TrimPrefix(fakeRunqget, "package runtime\n"),
		"no anchor":      strings.Replace(fakeRunqget, anchor, "\t\tgp := pp.runq[h].ptr()\n", 1),
		"anchor twice":   strings.Replace(fakeRunqget, anchor, anchor+anchor, 1),
		"anchor outside": strings.Replace(fakeRunqget, anchor, "", 1) + "func x() {\n" + anchor + "}\n",
		"no end":         strings.TrimSuffix(strings.Replace(fakeRunqget, "\n}\n", "\n", -1), "func other() {}\n"),
	} {
		if _, err := fixSched("runtime/proc.go", []byte(up), src); err == nil || !strings.Contains(err.Error(), "build without the sched set") {
			t.Errorf("%s: err %v, want a refusal naming the sched set", name, err)
		}
	}
	if _, err := fixSched("runtime/proc.go", []byte(fakeRunqget), []byte("no newline")); err == nil {
		t.Error("a snippet without a final newline was not refused")
	}
	if got, err := fixSched("runtime/mangosim_sched_wasip1.go", []byte(fakeRunqget), src); err != nil || !bytes.Equal(got, src) {
		t.Errorf("another file: err %v, changed %v", err, !bytes.Equal(got, src))
	}
	// Through WriteFor, the error also names the toolchain and nothing is
	// written.
	root := fakeGoroot(t, Sched)
	if err := os.WriteFile(filepath.Join(root, "src", "runtime", "proc.go"), []byte(strings.Replace(fakeRunqget, anchor, "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	pinned := Sched
	pinned.Files = append([]File(nil), Sched.Files...)
	b, _ := os.ReadFile(filepath.Join(root, "src", "runtime", "proc.go"))
	pinned.Files[0].Pins = []Pin{{SHA256: Sum(b)}}
	out := filepath.Join(t.TempDir(), "ov")
	if _, err := WriteFor(Options{}, GoEnv{GOROOT: root, GOVERSION: "go9.99"}, out, pinned); err == nil || !strings.Contains(err.Error(), "go9.99: ") || !strings.Contains(err.Error(), "build without the sched set") {
		t.Errorf("WriteFor: %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("%s written", out)
	}
}

// TestFixSchedInserts: the output is the input with the snippet inserted
// once, directly before the anchor line, and the anchor still once.
func TestFixSchedInserts(t *testing.T) {
	src, err := Source(Sched, "runtime/proc.go")
	if err != nil {
		t.Fatal(err)
	}
	got, err := fixSched("runtime/proc.go", []byte(fakeRunqget), src)
	if err != nil {
		t.Fatal(err)
	}
	anchor := "\t\tgp := pp.runq[h%uint32(len(pp.runq))].ptr()\n"
	want := strings.Replace(fakeRunqget, anchor, string(src)+anchor, 1)
	if string(got) != want {
		t.Errorf("fixSched:\n%s\nwant:\n%s", got, want)
	}
	if n := strings.Count(string(got), anchor); n != 1 {
		t.Errorf("anchor %d times", n)
	}
	if !strings.Contains(string(src), "mangosimSchedPick(pp, h, t)") {
		t.Error("the snippet does not call mangosimSchedPick(pp, h, t)")
	}
}
