package host

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tetratelabs/wazero"
)

// A pooled runtime is put back only after the run closed its guest modules:
// Compiler.put clears the Sim lists closeLeftovers reads, so closeLeftovers
// running after put would leave modules open and the pool would hand the
// runtime to a run whose module names collide. put refuses such a runtime
// with a panic naming the module.
func TestPoolPutRefusesRuntimeWithOpenModule(t *testing.T) {
	wasm := spinGuest(t)
	c := privateCompiler(t)
	cfg := spinCfg("never", nil)
	cfg.Compiler = c
	e, err := c.getModule(loadModule(wasm), cfg)
	if err != nil {
		t.Fatal(err)
	}
	m, err := e.rt.InstantiateModule(bgCtx, e.mod, wazero.NewModuleConfig().WithName("n0").WithStartFunctions())
	if err != nil {
		t.Fatal(err)
	}
	e.sim.byName = map[string]*node{"n0": nil}
	func() {
		defer func() {
			r := recover()
			if s, _ := r.(string); !strings.Contains(s, "closeLeftovers") || !strings.Contains(s, "n0") {
				t.Errorf("put with module n0 open: recovered %v, want the closeLeftovers panic naming n0", r)
			}
		}()
		c.put(e)
	}()
	m.Close(bgCtx)
	c.put(e) // closed first, as Run does: pooled
	if n := poolLen(wasm, cfg); n != 1 {
		t.Errorf("pool after put with the module closed = %d, want 1", n)
	}
}

// Run closes its leftover modules (here the child module of a node that ran a
// process) before it pools the runtime. This is the order the put guard
// checks; with closeLeftovers after put the run panics.
func TestRunClosesLeftoversBeforePooling(t *testing.T) {
	c := privateCompiler(t)
	cfg := procCfg(9, "diskwasm")
	cfg.Env = []string{"PATH=/bin"}
	cfg.Files = []File{{Path: "bin", Dir: true}, {Path: "bin/tool.wasm", Data: execWasm(t)}}
	cfg.Fast = true
	cfg.Compiler = c
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Run panicked pooling its runtime: %v", r)
		}
	}()
	for i := 0; i < 2; i++ {
		procRun(t, cfg)
	}
	if n := poolLen(execWasm(t), cfg); n != 1 {
		t.Errorf("pool after two runs = %d, want 1", n)
	}
}

// An idle pooled runtime holds nothing of the run it served. Its Sim kept the
// run's nodes, simulated disks and the guest memory the nodes point at until
// the pool key's next run, so one big run (compat's bbolt test, several GB)
// stayed resident for the rest of the process. Only the runtime stays. A
// second run through the cleared Sim gives the same trace, since Run resets
// the Sim itself and clearing it early must not change what a run does.
func TestPooledSimHoldsNothingOfItsRun(t *testing.T) {
	wasm := spinGuest(t)
	c := privateCompiler(t)
	cfg := spinCfg("never", nil)
	cfg.Compiler = c
	a, err := Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var e *pooled
	c.mu.Lock()
	for _, l := range c.pool {
		if len(l) == 1 {
			e = l[0]
		}
	}
	c.mu.Unlock()
	if e == nil {
		t.Fatal("the run left no pooled runtime")
	}
	v := reflect.ValueOf(e.sim).Elem()
	for i := 0; i < v.NumField(); i++ {
		if n := v.Type().Field(i).Name; n != "ctx" && n != "rt" && !v.Field(i).IsZero() {
			t.Errorf("the idle pooled Sim still holds %s from its run", n)
		}
	}
	b, err := Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.TraceHash != b.TraceHash {
		t.Errorf("a run on the cleared pooled Sim differs: %s vs %s", a.TraceHash, b.TraceHash)
	}
}

// Config.Compiler nil means DefaultCompiler() and changes nothing (R2): the
// same seed gives the same trace on the default and on a private Compiler,
// with and without Fast, and a private Compiler's runtimes go to its own
// pool, never to the default's.
func TestCompilerNilIsDefault(t *testing.T) {
	wasm := spinGuest(t)
	priv := privateCompiler(t)
	for _, fast := range []bool{true, false} {
		def := spinCfg("never", nil)
		def.Fast = fast
		if def.compiler() != DefaultCompiler() {
			t.Fatal("Config.Compiler nil does not resolve to DefaultCompiler()")
		}
		own := def
		own.Compiler = priv
		defBefore, ownBefore := poolLen(wasm, def), poolLen(wasm, own)
		a, err := Run(wasm, own)
		if err != nil {
			t.Fatal(err)
		}
		if got := poolLen(wasm, def); got != defBefore {
			t.Errorf("fast=%v: a private-Compiler run changed the default pool %d -> %d", fast, defBefore, got)
		}
		if got := poolLen(wasm, own); fast && got != ownBefore+1 {
			t.Errorf("fast=%v: private pool %d -> %d, want +1", fast, ownBefore, got)
		}
		b, err := Run(wasm, def)
		if err != nil {
			t.Fatal(err)
		}
		if a.TraceHash != b.TraceHash {
			t.Errorf("fast=%v: private Compiler trace %s, default %s", fast, a.TraceHash, b.TraceHash)
		}
	}
}

// A Compiler made with a dir keeps compiled modules there; Precompile alone
// fills it.
func TestCompilerDir(t *testing.T) {
	wasm := spinGuest(t)
	dir := t.TempDir()
	c, err := NewCompiler(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.retire)
	cfg := spinCfg("never", nil)
	cfg.Compiler = c
	if err := Precompile(wasm, cfg); err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, dir); n == 0 {
		t.Fatalf("no compiled modules under %s", dir)
	}
	if poolLen(wasm, cfg) != 1 {
		t.Fatalf("Fast Precompile left %d pooled runtimes, want 1", poolLen(wasm, cfg))
	}
}

// UseCompileCacheDir replaces the process-wide default: later nil-Compiler
// runs compile into dir, the old default's idle runtimes are closed, and a
// runtime returned to the old default after the swap is closed, not pooled.
// It restores an in-memory default when done, so other tests see a fresh one.
func TestUseCompileCacheDir(t *testing.T) {
	wasm := spinGuest(t)
	cfg := spinCfg("never", nil)
	old := DefaultCompiler()
	inUse, err := old.getModule(loadModule(wasm), cfg) // a runtime "in use" across the swap
	if err != nil {
		t.Fatal(err)
	}
	if err := Precompile(wasm, cfg); err != nil { // and an idle one in the old default
		t.Fatal(err)
	}
	if poolLen(wasm, cfg) < 1 {
		t.Fatal("Precompile left no idle runtime")
	}
	dir := t.TempDir()
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := UseCompileCacheDir(""); err != nil {
			t.Error(err)
		}
	})
	if DefaultCompiler() == old {
		t.Fatal("UseCompileCacheDir did not replace the default")
	}
	old.put(inUse)
	old.mu.Lock()
	n := 0
	for _, l := range old.pool {
		n += len(l)
	}
	old.mu.Unlock()
	if n != 0 {
		t.Fatalf("old default still pools %d runtimes after the swap", n)
	}
	if poolLen(wasm, cfg) != 0 {
		t.Fatal("new default starts with pooled runtimes")
	}
	if _, err := Run(wasm, cfg); err != nil {
		t.Fatal(err)
	}
	if countFiles(t, dir) == 0 {
		t.Fatalf("a run after UseCompileCacheDir left no compiled modules under %s", dir)
	}
	if poolLen(wasm, cfg) != 1 {
		t.Fatal("the run's runtime did not go to the new default's pool")
	}
}

// UseCompileCacheDir with the dir the default already has does nothing: the
// same Compiler stays, with its idle runtimes and cached rewrites, so the
// next Fast run does not compile (Compiles stays put). The same dir spelled
// another way counts as the same; a different dir still replaces it (also
// TestUseCompileCacheDir).
func TestUseCompileCacheDirSameDirKeepsPool(t *testing.T) {
	wasm := spinGuest(t)
	cfg := spinCfg("never", nil)
	dir := t.TempDir()
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := UseCompileCacheDir(""); err != nil {
			t.Error(err)
		}
	})
	def := DefaultCompiler()
	if err := Precompile(wasm, cfg); err != nil {
		t.Fatal(err)
	}
	compiles := def.Compiles()
	if compiles == 0 || poolLen(wasm, cfg) != 1 {
		t.Fatalf("setup: %d compiles, %d pooled; want >0 and 1", compiles, poolLen(wasm, cfg))
	}
	for _, again := range []string{dir, dir + string(filepath.Separator), filepath.Join(dir, "sub", "..")} {
		if err := UseCompileCacheDir(again); err != nil {
			t.Fatal(err)
		}
		if DefaultCompiler() != def {
			t.Fatalf("UseCompileCacheDir(%q), the dir already in use, replaced the default", again)
		}
	}
	if poolLen(wasm, cfg) != 1 {
		t.Fatalf("pool after a same-dir call = %d, want 1", poolLen(wasm, cfg))
	}
	if _, err := Run(wasm, cfg); err != nil {
		t.Fatal(err)
	}
	if got := def.Compiles(); got != compiles {
		t.Fatalf("a run after a same-dir call compiled again: %d -> %d", compiles, got)
	}
	// A different dir is not a no-op.
	if err := UseCompileCacheDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if DefaultCompiler() == def || poolLen(wasm, cfg) != 0 {
		t.Fatal("a different dir did not replace the default")
	}
	// The in-memory default: "" again is a no-op once it is in place.
	if err := UseCompileCacheDir(""); err != nil {
		t.Fatal(err)
	}
	mem := DefaultCompiler()
	if err := UseCompileCacheDir(""); err != nil {
		t.Fatal(err)
	}
	if DefaultCompiler() != mem {
		t.Fatal(`UseCompileCacheDir("") on the in-memory default replaced it`)
	}
}

// A same-dir UseCompileCacheDir after the dir was deleted is not a no-op: it
// replaces the default, which makes the dir again, so a later non-Fast run
// (a module not in memory) compiles instead of failing with ENOENT under the
// deleted dir. A dir deleted and made again at the same path is another
// directory (os.SameFile) and is replaced too. Review 313 of PR #220.
func TestUseCompileCacheDirDeletedDir(t *testing.T) {
	wasm := spinGuest(t)
	dir := filepath.Join(t.TempDir(), "c")
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := UseCompileCacheDir(""); err != nil {
			t.Error(err)
		}
	})
	fast := spinCfg("never", nil)
	if err := Precompile(wasm, fast); err != nil {
		t.Fatal(err)
	}
	def := DefaultCompiler()
	if !def.CacheDirOK() {
		t.Fatal("CacheDirOK false on a fresh dir")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if def.CacheDirOK() {
		t.Fatal("CacheDirOK true after the dir was deleted")
	}
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	slow := fast
	slow.Fast = false
	if _, err := Run(wasm, slow); err != nil { // the bug itself: ENOENT under the deleted dir
		t.Fatalf("non-Fast run after the dir was deleted and set again: %v", err)
	}
	if DefaultCompiler() == def {
		t.Fatal("UseCompileCacheDir kept a Compiler whose dir was deleted")
	}
	if countFiles(t, dir) == 0 {
		t.Fatalf("no compiled modules under the re-made %s", dir)
	}
	// Deleted and made again at the same path: a different directory.
	cur := DefaultCompiler()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if cur.CacheDirOK() {
		t.Fatal("CacheDirOK true for a dir replaced at the same path")
	}
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	if DefaultCompiler() == cur {
		t.Fatal("UseCompileCacheDir kept a Compiler whose dir was replaced")
	}
	if _, err := Run(wasm, slow); err != nil {
		t.Fatalf("non-Fast run after the dir was replaced: %v", err)
	}
	// Only wazero's versioned subdir deleted: the dir stays, compiles still fail.
	cur = DefaultCompiler()
	subs, err := filepath.Glob(filepath.Join(dir, "wazero-*"))
	if err != nil || len(subs) != 1 {
		t.Fatalf("wazero subdirs under %s: %v (err %v), want 1", dir, subs, err)
	}
	if err := os.RemoveAll(subs[0]); err != nil {
		t.Fatal(err)
	}
	if cur.CacheDirOK() {
		t.Fatal("CacheDirOK true after wazero's subdir was deleted")
	}
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	if DefaultCompiler() == cur {
		t.Fatal("UseCompileCacheDir kept a Compiler whose wazero subdir was deleted")
	}
	if _, err := Run(wasm, slow); err != nil {
		t.Fatalf("non-Fast run after wazero's subdir was deleted: %v", err)
	}
	// An intact dir is still a no-op.
	cur = DefaultCompiler()
	if err := UseCompileCacheDir(dir); err != nil {
		t.Fatal(err)
	}
	if DefaultCompiler() != cur {
		t.Fatal("UseCompileCacheDir replaced a Compiler whose dir is intact")
	}
}

// Compiles counts a child module compiled for exec: a non-Fast run on a
// private Compiler that execs a wasm file from its disk compiles twice, the
// guest and the child. (A SelfExe child reuses the guest's module and
// compiles nothing.)
func TestCompilesCountsChild(t *testing.T) {
	cfg := procCfg(9, "diskwasm")
	cfg.Env = []string{"PATH=/bin"}
	cfg.Files = []File{{Path: "bin", Dir: true}, {Path: "bin/tool.wasm", Data: execWasm(t)}}
	cfg.Compiler = privateCompiler(t)
	r := procRun(t, cfg)
	wantResults(t, r, "diskwasm lookpath /bin/tool.wasm <nil>", `diskwasm "from disk" <nil>`)
	if got := cfg.Compiler.Compiles(); got != 2 {
		t.Fatalf("Compiles = %d after a run that execs one child, want 2 (guest + child)", got)
	}
}

// Six goroutines run four times each at once: some on the default, some on a
// Compiler they share, some on one of their own, with Fast on and off, while
// UseCompileCacheDir swaps the default's dir under them. No run may see a
// closed or half-built runtime, and every trace equals the one a private
// Compiler gives. Run with -race.
func TestCompilerConcurrentUse(t *testing.T) {
	wasm := spinGuest(t)
	ref := map[bool]string{}
	for _, fast := range []bool{true, false} {
		cfg := spinCfg("never", nil)
		cfg.Fast, cfg.Compiler = fast, privateCompiler(t)
		r, err := Run(wasm, cfg)
		if err != nil {
			t.Fatal(err)
		}
		ref[fast] = r.TraceHash
	}
	if ref[true] != ref[false] {
		t.Fatalf("reference differs between Fast and not: %s %s", ref[true], ref[false])
	}
	dirs := []string{t.TempDir(), t.TempDir()}
	t.Cleanup(func() {
		if err := UseCompileCacheDir(""); err != nil {
			t.Error(err)
		}
	})
	shared := privateCompiler(t)
	const workers, runs = 6, 4
	var wg sync.WaitGroup
	start := make(chan struct{}) // closed once every goroutine is launched, so all of them run at once
	done := make(chan struct{})
	swapErr := make(chan error, 1)
	swaps := 0  // replacements of the default seen while the workers ran; read after <-swapErr
	go func() { // the swapper: each dir twice in a row (the second a no-op), then the other
		defer close(swapErr)
		<-start
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			before := DefaultCompiler()
			if err := UseCompileCacheDir(dirs[(i/2)%2]); err != nil {
				swapErr <- err
				return
			}
			if DefaultCompiler() != before {
				swaps++
			}
		}
	}()
	errs := make(chan error, workers*runs)
	for w := 0; w < workers; w++ {
		own := privateCompiler(t)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < runs; i++ {
				cfg := spinCfg("never", nil)
				cfg.Fast = (w+i)%2 == 0
				switch w % 3 {
				case 1:
					cfg.Compiler = shared
				case 2:
					cfg.Compiler = own
				} // 0: the default, which the swapper replaces
				r, err := Run(wasm, cfg)
				if err != nil {
					errs <- fmt.Errorf("worker %d run %d (fast=%v): %v", w, i, cfg.Fast, err)
					continue
				}
				if r.TraceHash != ref[cfg.Fast] {
					errs <- fmt.Errorf("worker %d run %d (fast=%v): trace %s, want %s", w, i, cfg.Fast, r.TraceHash, ref[cfg.Fast])
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(done)
	if err := <-swapErr; err != nil {
		t.Fatal(err)
	}
	if swaps < 2 {
		t.Fatalf("the swapper replaced the default %d times while the workers ran, want >= 2", swaps)
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// countFiles is the number of regular files under dir.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
