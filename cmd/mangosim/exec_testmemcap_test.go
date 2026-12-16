package main

// The test-only memory cap (execTestMemPages, exec_run.go) and the rows that
// run under it: setExecTestMemCapPages is the one setter, the guest-filling
// rows call it, and TestExecTestMemCapPages pins what execHostConfig does
// with the variable (carries it; changes nothing at 0).

import (
	"context"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// execTestMemCapPages is the cap the guest-filling rows run at: 256 MiB
// (4096 pages), the lowest round cap at which every row keeps its meaning.
// Those rows fill the guest only to reach the refusal: their assertions read
// the class, the "memory cap: " reason and the hint, never the cap's size.
// The largest retained allocation a row makes before the refusal is
// healthy_busy_loop's 150 MiB (1200 rounds of 128 KiB, so its 1200 reads
// pass spinStallReads in total with the refusal still ahead of it), then
// TestAllocMemCapNoSpin's 64 MiB; the other rows allocate in 1 MiB slabs
// only until the cap refuses. The real 4 GiB limit stays with
// TestExecGrowToLimitIsMemoryCap and TestExecMemCapCreep
// (MANGOSIM_MEMCAP_BIG=1), which do not call the helper.
const execTestMemCapPages = 4096

// setExecTestMemCapPages sets execTestMemPages to pages for one test (or
// subtest) and restores it with t.Cleanup. It is the variable's only setter
// in the tests. No test of this package calls t.Parallel (the
// noparallel_test.go belt forbids it), and the rows that use the helper run
// their guests in-process (runExec calls execMain here), so the package
// variable is the calling test's alone while it runs.
func setExecTestMemCapPages(t *testing.T, pages uint32) {
	t.Helper()
	old := execTestMemPages
	execTestMemPages = pages
	t.Cleanup(func() { execTestMemPages = old })
}

// TestExecTestMemCapPages pins execHostConfig's two behaviours around the
// test-only cap: a non-0 execTestMemPages reaches host.Config.MemPages (a
// builder that ignores it would send every guest-filling row to the 4 GiB
// limit again, and pass, slowly), and a 0 one leaves MemPages 0 — exec sets
// no cap (exec_classify.go), so a builder that set one at 0 would change the
// product. The helper's restore is pinned too: a setter that leaks the cap
// would cap every later run of the process, this package's included.
func TestExecTestMemCapPages(t *testing.T) {
	// Registered first, so it runs after the helper's restore (t.Cleanup is
	// LIFO): the check below must see the variable as the helper left it.
	t.Cleanup(func() {
		if execTestMemPages != 0 {
			t.Errorf("execTestMemPages is %d after the helper's cleanup, want 0 (the restore leaked)", execTestMemPages)
		}
	})
	if execTestMemPages != 0 {
		t.Fatalf("execTestMemPages is %d before the test, want 0 (a leaked cap from another test)", execTestMemPages)
	}
	spec := execHostSpec{crash: host.CrashSeeded}
	if cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, spec, 1, nil, "", nil, nil, nil, nil); cfg.MemPages != 0 {
		t.Errorf("at execTestMemPages 0: cfg.MemPages = %d, want 0 (exec sets no cap; the guest keeps wasm32's 4 GiB)", cfg.MemPages)
	}
	setExecTestMemCapPages(t, execTestMemCapPages)
	if cfg := execHostConfig(context.Background(), host.DefaultCompiler(), false, spec, 1, nil, "", nil, nil, nil, nil); cfg.MemPages != execTestMemCapPages {
		t.Errorf("at execTestMemPages %d: cfg.MemPages = %d, want %d", execTestMemCapPages, cfg.MemPages, execTestMemCapPages)
	}
	o, err := execOptions(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	wx := &execPlan{o: o, comp: host.DefaultCompiler()}
	if cfg := (&execWorkerPipe{}).config(wx, host.CrashSeeded, 5*time.Second, 1, nil, nil, nil); cfg.MemPages != execTestMemCapPages {
		t.Errorf("a worker's run at execTestMemPages %d: cfg.MemPages = %d, want %d (both of execHostConfig's callers take the cap)", execTestMemCapPages, cfg.MemPages, execTestMemCapPages)
	}
}
