package host

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
)

// TestCompilerCacheDir: CacheDir names the dir a directory Compiler keeps
// compiled modules in (absolute), "" for an in-memory one and for the default.
func TestCompilerCacheDir(t *testing.T) {
	if d := privateCompiler(t).CacheDir(); d != "" {
		t.Errorf("an in-memory Compiler's CacheDir = %q, want \"\"", d)
	}
	if d := DefaultCompiler().CacheDir(); d != "" {
		t.Errorf("the default Compiler's CacheDir = %q, want \"\"", d)
	}
	dir := t.TempDir()
	c, err := NewCompiler(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.retire)
	if d := c.CacheDir(); d != filepath.Clean(dir) {
		t.Errorf("CacheDir = %q, want %q", d, dir)
	}
}

// TestDirCompilerMatchesMemory (exec-speed PR 2 row 5): a run through a
// directory Compiler gives the trace an in-memory Compiler gives, for every
// option that enters poolKey and so the compile cache entry, Fast and not:
// the memory cap (Config.MemPages, which the spin guest never reaches) and
// the termination checks (a Ctx with a Done channel). Cold (the Compiler that
// wrote the entry) and warm (a second Compiler on the same dir, which loads
// it) both match, and the dir holds the entries the cold runs wrote.
func TestDirCompilerMatchesMemory(t *testing.T) {
	wasm := spinGuest(t)
	dir := t.TempDir()
	cold, err := NewCompiler(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cold.retire)
	warm, err := NewCompiler(dir) // made before any entry: every compile of it loads one
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(warm.retire)
	mem := privateCompiler(t)
	cases := []struct {
		name string
		set  func(t *testing.T, c *Config)
	}{
		{"defaults", func(*testing.T, *Config) {}},
		{"MemPages", func(_ *testing.T, c *Config) { c.MemPages = MiBToPages(1024) }},
		{"preempt", func(t *testing.T, c *Config) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			t.Cleanup(cancel)
			c.Ctx = ctx
		}},
	}
	for _, fast := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("fast=%v/%s", fast, tc.name), func(t *testing.T) {
				run := func(comp *Compiler) (string, error) {
					c := spinCfg("never", nil)
					c.Fast, c.Compiler = fast, comp
					tc.set(t, &c)
					r, err := Run(wasm, c)
					if err != nil {
						return "", err
					}
					return r.TraceHash, nil
				}
				want, err := run(mem)
				if err != nil {
					t.Fatal(err)
				}
				for _, comp := range []*Compiler{cold, warm} {
					before := comp.Compiles()
					got, err := run(comp)
					if err != nil {
						t.Fatalf("%s: %v", comp.CacheDir(), err)
					}
					if got != want {
						t.Errorf("fast=%v %s: dir Compiler trace %s, in-memory %s", fast, tc.name, got, want)
					}
					if n := comp.Compiles() - before; fast && n != 1 {
						t.Errorf("fast=%v %s: %d CompileModule calls for the first Fast run of a pool key, want 1", fast, tc.name, n)
					}
				}
			})
		}
	}
	if es, _ := filepath.Glob(filepath.Join(dir, "wazero-*", "*")); len(es) == 0 {
		t.Fatalf("no entry under %s: the warm Compiler loaded nothing", dir)
	}
}

// constGuest builds a guest whose one difference from constGuest of another k
// is an immediate in main.main's code (the sleep): the same functions, so the
// same count, and machine code that differs. Two of them on one cache dir are
// the case a key that ignored the module bytes would serve wrong.
func constGuest(t *testing.T, k int) []byte {
	t.Helper()
	dir := t.TempDir()
	src := fmt.Sprintf("package main\n\nimport (\n\t\"fmt\"\n\t\"time\"\n)\n\nconst k = %d\n\nfunc main() {\n\ttime.Sleep(k * 100 * time.Millisecond)\n\tfmt.Println(\"slept\", time.Duration(k*100)*time.Millisecond)\n}\n", k)
	for name, body := range map[string]string{"go.mod": "module constguest\n\ngo 1.21\n", "main.go": src} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "g.wasm")
	cmd := exec.Command(gocmd, "build", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the k=%d guest: %v\n%s", k, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// constRun runs wasm on comp (one node, seed 1) and returns its trace hash
// and end time.
func constRun(t *testing.T, wasm []byte, comp *Compiler) string {
	t.Helper()
	r, err := Run(wasm, Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: 5 * time.Second, Net: DefaultNet()}, Harness: Harness{Compiler: comp}})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s end=%v", r.TraceHash, r.VirtEnd)
}

// wazeroVersion is the wazero module version in this binary's build info, the
// one wazero names its cache subdirectory and entry headers for.
func wazeroVersion(t *testing.T) string {
	t.Helper()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("no build info")
	}
	for _, d := range info.Deps {
		if d.Path == "github.com/tetratelabs/wazero" && d.Version != "" {
			return d.Version
		}
	}
	t.Fatal("no wazero version in the build info")
	return ""
}

// TestDirCompilerTwoGuests (fix round 1, item 1): two guests that differ only
// in their machine code, compiled on one cache dir by two directory Compilers
// (as two processes would), are two entries, and each run (cold, and warm on a
// third Compiler that loads both) gives its in-memory trace. Positive control:
// the two guests' in-memory traces differ, so a served wrong entry shows.
func TestDirCompilerTwoGuests(t *testing.T) {
	a, b := constGuest(t, 1), constGuest(t, 3)
	mem := privateCompiler(t)
	wantA, wantB := constRun(t, a, mem), constRun(t, b, mem)
	if wantA == wantB {
		t.Fatalf("the two guests give one trace (%s): the row cannot see a wrong entry", wantA)
	}
	dir := t.TempDir()
	comp := func() *Compiler {
		c, err := NewCompiler(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.retire)
		return c
	}
	if got := constRun(t, a, comp()); got != wantA {
		t.Fatalf("guest a, first Compiler: %s, in memory %s", got, wantA)
	}
	if got := constRun(t, b, comp()); got != wantB {
		t.Fatalf("guest b, second Compiler on the dir a wrote: %s, in memory %s", got, wantB)
	}
	es, _ := filepath.Glob(filepath.Join(dir, "wazero-*", "*"))
	if len(es) != 2 {
		t.Fatalf("%d entries %q, want 2 (one per guest)", len(es), es)
	}
	warm := comp()
	if got := constRun(t, b, warm); got != wantB {
		t.Fatalf("guest b warm: %s, in memory %s", got, wantB)
	}
	if got := constRun(t, a, warm); got != wantA {
		t.Fatalf("guest a warm: %s, in memory %s", got, wantA)
	}
}

// TestDirCompilerStaleVersion (fix round 1, item 1): the entry sits under
// wazero-<build-info wazero version>-GOARCH-GOOS with that version in its
// header; an entry whose header names another version (same length) is not
// served: wazero deletes it and writes a new one with this version, and the
// run gives its in-memory trace.
func TestDirCompilerStaleVersion(t *testing.T) {
	a := constGuest(t, 2)
	want := constRun(t, a, privateCompiler(t))
	dir := t.TempDir()
	c1, err := NewCompiler(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c1.retire)
	if got := constRun(t, a, c1); got != want {
		t.Fatalf("cold: %s, in memory %s", got, want)
	}
	ver := wazeroVersion(t)
	sub := filepath.Join(dir, "wazero-"+ver+"-"+runtime.GOARCH+"-"+runtime.GOOS)
	if subs, _ := filepath.Glob(filepath.Join(dir, "wazero-*")); len(subs) != 1 || subs[0] != sub {
		t.Fatalf("cache subdirectories %q, want only %s", subs, sub)
	}
	es, _ := filepath.Glob(filepath.Join(sub, "*"))
	if len(es) != 1 {
		t.Fatalf("%d entries in %s, want 1", len(es), sub)
	}
	header := func() string {
		b, err := os.ReadFile(es[0])
		if err != nil {
			t.Fatal(err)
		}
		if len(b) < 7 || string(b[:6]) != "WAZEVO" || len(b) < 7+int(b[6]) {
			t.Fatalf("entry %s has no WAZEVO header", es[0])
		}
		return string(b[7 : 7+int(b[6])])
	}
	if h := header(); h != ver {
		t.Fatalf("entry header version %q, want %q", h, ver)
	}
	b, _ := os.ReadFile(es[0])
	b[7+len(ver)-1] ^= 0x01 // the version's last byte: same length, another version
	if err := os.WriteFile(es[0], b, 0o644); err != nil {
		t.Fatal(err)
	}
	stale := header()
	c2, err := NewCompiler(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c2.retire)
	if got := constRun(t, a, c2); got != want {
		t.Fatalf("on the stale entry (header %q): %s, in memory %s", stale, got, want)
	}
	if h := header(); h != ver {
		t.Fatalf("after the run the entry's header is %q, want %q: the stale entry was not replaced", h, ver)
	}
}
