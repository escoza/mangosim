package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
)

var (
	spinOnce sync.Once
	spinWasm []byte
	spinErr  error
)

// spinGuest builds testdata/spin (a guest that loops without yielding).
func spinGuest(t testing.TB) []byte {
	t.Helper()
	spinOnce.Do(func() {
		// A fresh directory per build: parallel test shards share TMPDIR, so a
		// fixed file name there let one shard remove the file another shard was
		// about to read.
		dir, err := os.MkdirTemp("", "mangosim-spin-")
		if err != nil {
			spinErr = err
			return
		}
		defer os.RemoveAll(dir)
		out := filepath.Join(dir, "mangosim-spin-test.wasm")
		gocmd, err := goenv.Tool()
		if err != nil {
			spinErr = err
			return
		}
		cmd := exec.Command(gocmd, "build", "-o", out, "./testdata/spin")
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			spinErr = errors.New(err.Error() + "\n" + string(b))
			return
		}
		spinWasm, spinErr = os.ReadFile(out)
	})
	if spinErr != nil {
		t.Fatalf("building testdata/spin: %v", spinErr)
	}
	return spinWasm
}

func spinCfg(at string, ctx context.Context) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: 5 * time.Second,
			Net:    DefaultNet(),
			Args:   func(int) []string { return []string{"-at", at} },
		},
		Harness: Harness{
			Fast: true,
			Ctx:  ctx,
		},
	}
}

// poolLen is the number of idle runtimes for wasm and cfg in cfg's Compiler.
func poolLen(wasm []byte, cfg Config) int {
	c := cfg.compiler()
	c.mu.Lock()
	defer c.mu.Unlock()
	w := loadModule(wasm)
	info, err := c.rewrite(w)
	if err != nil {
		return -1
	}
	return len(c.pool[poolKey(info, cfg)])
}

// privateCompiler is a Compiler of the test's own, in memory, so pool
// counts see only the test's runs.
func privateCompiler(t testing.TB) *Compiler {
	t.Helper()
	c, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.retire)
	return c
}

// A context bounds a run in wall time even when the guest never yields:
// before its first yield and after some virtual time, on the fast (pooled)
// and the reference path. The run is reported as stopped, not as a result,
// and the stopped runtime does not go back to the pool.
func TestCtxStopsSpinningGuest(t *testing.T) {
	skipNoThreadClock(t)
	comp := privateCompiler(t)
	wasm := spinGuest(t)
	for _, tc := range []struct {
		at   string
		fast bool
	}{{"start", true}, {"100ms", true}, {"start", false}, {"100ms", false}} {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		c := spinCfg(tc.at, ctx)
		c.Compiler = comp
		c.Fast = tc.fast
		before := poolLen(wasm, c)
		t0 := time.Now()
		r, err := Run(wasm, c)
		el := time.Since(t0)
		cancel()
		if r != nil || !errors.Is(err, ErrStopped) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("-at %s fast=%v: want ErrStopped+DeadlineExceeded and no result, got %v %v", tc.at, tc.fast, r != nil, err)
		}
		if el > 20*time.Second {
			t.Errorf("-at %s fast=%v: stopping took %v", tc.at, tc.fast, el)
		}
		if after := poolLen(wasm, c); tc.fast && after > before {
			t.Errorf("-at %s: the stopped runtime went back to the pool (%d -> %d)", tc.at, before, after)
		}
		t.Logf("-at %s fast=%v: %v after %v", tc.at, tc.fast, err, el.Round(time.Millisecond))
	}
	// After stopped runs, a guest that finishes still runs to the same trace
	// with and without a context, and its runtime is pooled again. The guest
	// is compiled by warmSpin first, so each finishing run below gets a
	// minute of its own and none of them spends it on compiling.
	warmSpin(t, comp, true)
	fin := spinCfg("never", wallCtx(t, time.Minute))
	fin.Compiler = comp
	a, err := Run(wasm, fin)
	if err != nil {
		t.Fatal(err)
	}
	fin0 := spinCfg("never", nil)
	fin0.Compiler = comp
	b, err := Run(wasm, fin0)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := finalsFor(t, a, 2)
	if a.TraceHash != b.TraceHash || len(f) != 2 {
		t.Fatalf("finishing guest: ctx %s vs none %s, final %v", a.TraceHash, b.TraceHash, f)
	}
	finWD := fin
	finWD.Ctx = wallCtx(t, time.Minute)
	finWD.Watchdog = 2 * time.Second // armed, it changes no trace of a run that finishes
	w, err := Run(wasm, finWD)
	if err != nil {
		t.Fatal(err)
	}
	if w.TraceHash != b.TraceHash {
		t.Fatalf("finishing guest: watchdog %s vs none %s", w.TraceHash, b.TraceHash)
	}
	if n := poolLen(wasm, fin); n < 1 {
		t.Fatalf("finished preemptible run not pooled: %d", n)
	}
}

// A run that panics half way does not put its runtime back in the pool. The
// panic used to come from a random kill planned on a 1-node run (IntN(0)),
// which checkFaults now refuses before any side effect; it is injected
// through Config.Kills naming a node the cluster does not have instead: the
// kill fires in the scheduler loop (the Run goroutine), after the pooled
// runtime is taken, and s.nodes[id] is nil for it.
func TestPanickedRunNotPooled(t *testing.T) {
	comp := privateCompiler(t)
	wasm := spinGuest(t)
	c := spinCfg("never", nil)
	c.Compiler = comp
	if _, err := Run(wasm, c); err != nil { // one pooled runtime
		t.Fatal(err)
	}
	before := poolLen(wasm, c)
	c.Kills = []Kill{{Node: 9, At: 100 * time.Millisecond}}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()
		Run(wasm, c)
	}()
	if after := poolLen(wasm, c); after != before-1 {
		t.Fatalf("pool %d -> %d after a panicked run, want %d", before, after, before-1)
	}
}

// Several spinning runs at once, each stopped by its own deadline, all
// return: nothing stays blocked on a killed instance (and the Go GC can stop
// the world while guests spin, since the loop checks enter Go).
func TestCtxStopsParallelSpinners(t *testing.T) {
	wasm := spinGuest(t)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(300+200*i)*time.Millisecond)
			defer cancel()
			at := []string{"start", "100ms"}[i%2]
			_, errs[i] = Run(wasm, spinCfg(at, ctx))
		}()
	}
	go func() { // allocation pressure: GC cycles while the guests spin
		for i := 0; i < 50; i++ {
			_ = make([]byte, 8<<20)
			runtime.GC()
			time.Sleep(20 * time.Millisecond)
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("spinning runs did not all return within 60s")
	}
	for i, err := range errs {
		if !errors.Is(err, ErrStopped) {
			t.Errorf("run %d: %v", i, err)
		}
	}
}

// A context changes nothing about a run that finishes: the kv guest's
// traces are the same with the termination checks compiled in and without.
func TestCtxKeepsTraces(t *testing.T) {
	wc := cfg(1, false, true)
	warmCtx(t, guestWasm, wc, time.Minute) // the reference path's compile
	wc.Fast = true
	ctx := warmCtx(t, guestWasm, wc, 10*time.Minute)
	for seed := uint64(1); seed <= 6; seed++ {
		for _, fast := range []bool{true, false} {
			c := cfg(seed, seed%2 == 0, true)
			c.Fast = fast
			want := run(t, c).TraceHash
			c.Ctx = ctx
			got := run(t, c).TraceHash
			if got != want {
				t.Fatalf("seed %d fast=%v: trace with ctx %s, without %s", seed, fast, got, want)
			}
		}
	}
}

// BenchmarkPreempt is the cost of the termination checks on the kv guest.
func BenchmarkPreempt(b *testing.B) {
	for _, on := range []bool{false, true} {
		name := "off"
		if on {
			name = "on"
		}
		b.Run(name, func(b *testing.B) {
			c := cfg(1, true, true)
			c.Fast, c.TraceSched = true, false
			if on {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Ctx = ctx
			}
			if _, err := Run(guestWasm, c); err != nil { // compile outside the timer
				b.Fatal(err)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				c.Seed = uint64(i + 1)
				if _, err := Run(guestWasm, c); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
