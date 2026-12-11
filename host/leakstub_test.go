package host

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/stdoverlay"
)

// leakGuests builds host/testdata/leakstub without and with the stdoverlay
// leak set, once per process.
var (
	leakOnce          sync.Once
	leakPlain, leakOn []byte
	leakBuildErr      error
)

func leakGuests(t *testing.T) (plain, on []byte) {
	t.Helper()
	leakOnce.Do(func() {
		if leakPlain, leakBuildErr = buildSets("./testdata/leakstub"); leakBuildErr != nil {
			return
		}
		leakOn, leakBuildErr = buildSets("./testdata/leakstub", stdoverlay.Leak)
	})
	if leakBuildErr != nil {
		t.Fatal(leakBuildErr)
	}
	return leakPlain, leakOn
}

// leakReportWasm builds host/testdata/leakreport with stdoverlay.Net and
// stdoverlay.Leak once per process.
var (
	leakRepOnce sync.Once
	leakRepWasm []byte
	leakRepErr  error
)

func leakReportGuest(t *testing.T) []byte {
	t.Helper()
	leakRepOnce.Do(func() {
		leakRepWasm, leakRepErr = buildSets("./testdata/leakreport", stdoverlay.Net, stdoverlay.Leak)
	})
	if leakRepErr != nil {
		t.Fatal(leakRepErr)
	}
	return leakRepWasm
}

// runLeak runs wasm as one node under cfg, bounding wall time so a livelock
// fails fast instead of hitting the test timeout.
func runLeak(t *testing.T, wasm []byte, cfg Config) *Result {
	t.Helper()
	if cfg.Ctx == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cfg.Ctx = ctx
	}
	r, err := Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestLeakSetStubTraceIdentity: a guest built with the leak set ends in
// os.Exit, so it runs the set's hook and calls mangosim.leak_settle on its
// last step. The host's stub answers 0, and the run is the one the guest
// without the set gives: the same trace, steps and virtual end on every
// seed. A stub that answered a settle time would put the hook's sleep into
// the trace, and fail here.
func TestLeakSetStubTraceIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	plain, on := leakGuests(t)
	if importsFunc(plain, ImportModule, "leak_settle") || !importsFunc(on, ImportModule, "leak_settle") || !importsFunc(on, ImportModule, "leak_report") {
		t.Fatalf("leak_settle in the plain build %v; leak_settle and leak_report in the build with the set %v %v",
			importsFunc(plain, ImportModule, "leak_settle"), importsFunc(on, ImportModule, "leak_settle"), importsFunc(on, ImportModule, "leak_report"))
	}
	for _, seed := range []uint64{1, 2, 3} {
		cfg := Config{RunSpec: RunSpec{Seed: seed, Nodes: 1, StopAt: 5 * time.Second}}
		a, b := runLeak(t, plain, cfg), runLeak(t, on, cfg)
		if !bytes.Contains(a.Trace, []byte("line 3")) || a.VirtEnd < 30*time.Millisecond {
			t.Fatalf("seed %d: %d steps, virtual end %s, no last line: the guest did not get through its three sleeps to os.Exit", seed, a.Steps, a.VirtEnd)
		}
		if !bytes.Equal(a.Trace, b.Trace) || a.Steps != b.Steps || a.VirtEnd != b.VirtEnd {
			t.Errorf("seed %d: the leak set's hook changed the run: trace %s without the set, %s with it; steps %d vs %d; virtual end %s vs %s",
				seed, a.TraceHash, b.TraceHash, a.Steps, b.Steps, a.VirtEnd, b.VirtEnd)
		}
	}
}

// TestLeakStubsAreNoOps: the two stubs the host exports for the leak set
// (host/wasi.go) answer 0 and read nothing: settle leaves no settle time,
// and report returns whatever pointers it is given.
func TestLeakStubsAreNoOps(t *testing.T) {
	s := &Sim{}
	st := []uint64{7, 1, 2, 3, 4}
	s.leakSettle(context.Background(), nil, st)
	if st[0] != 0 {
		t.Errorf("leak_settle left %d in the result slot, want 0", st[0])
	}
	s.leakReport(context.Background(), nil, st[1:])
}

// leakCapture holds the values observed by a test-only Harness.leakHook.
type leakCapture struct {
	settleCalls int                // number of mangosim.leak_settle calls
	reportCalls int                // number of mangosim.leak_report calls
	readersPtr  uint32             // guest pointer passed to leak_report
	readers     []leakReaderRecord // records decoded from guest memory
	stack       []byte             // stack dump copied from guest memory
}

// runLeakCapture runs leakreport with args and a Harness.leakHook answering
// settleNs. The run's *Result is taken into a local before the return, so the
// capture is read after the run finishes rather than in an unspecified order.
func runLeakCapture(t *testing.T, wasm []byte, settleNs int64, args ...string) (*Result, leakCapture) {
	t.Helper()
	var got leakCapture
	cfg := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: 5 * time.Second,
			Args:   func(int) []string { return args },
		},
		Harness: Harness{
			leakHook: &leakTestHook{
				settle: func(code int32) int64 {
					got.settleCalls++
					if code != 0 {
						t.Errorf("leak_settle code = %d, want 0", code)
					}
					return settleNs
				},
				report: func(readers []leakReaderRecord, readersPtr uint32, stack []byte) {
					got.reportCalls++
					got.readersPtr = readersPtr
					got.readers = readers
					got.stack = stack
				},
			},
		},
	}
	r := runLeak(t, wasm, cfg)
	return r, got
}

// parseTraceFDs extracts the comma-separated fd list from the "FDS ..." line
// in a leakreport trace.
func parseTraceFDs(t *testing.T, trace []byte) map[int32]bool {
	t.Helper()
	out := map[int32]bool{}
	for _, line := range strings.Split(string(trace), "\n") {
		idx := strings.Index(line, "FDS ")
		if idx < 0 {
			continue
		}
		for _, tok := range strings.Split(strings.TrimSpace(line[idx+len("FDS "):]), ",") {
			if tok == "" {
				continue
			}
			fd, err := strconv.ParseInt(tok, 10, 32)
			if err != nil {
				t.Fatalf("parse fd %q: %v", tok, err)
			}
			out[int32(fd)] = true
		}
		return out
	}
	t.Fatalf("no FDS line in trace:\n%s", trace)
	return nil
}

// parseParkedReaders returns the goids of goroutines in stack whose state is
// "IO wait" and whose frames include main.parkSocketReader.
func parseParkedReaders(t *testing.T, stack []byte) map[uint64]bool {
	t.Helper()
	out := map[uint64]bool{}
	for _, block := range strings.Split(string(stack), "\n\n") {
		if !strings.Contains(block, "main.parkSocketReader(") {
			continue
		}
		head, _, _ := strings.Cut(block, "\n")
		if !strings.HasPrefix(head, "goroutine ") || !strings.Contains(head, "[IO wait]:") {
			continue
		}
		rest := strings.TrimPrefix(head, "goroutine ")
		idStr, _, ok := strings.Cut(rest, " ")
		if !ok {
			t.Fatalf("malformed goroutine header %q", head)
		}
		goid, err := strconv.ParseUint(idStr, 10, 64)
		if err != nil {
			t.Fatalf("parse goid %q: %v", idStr, err)
		}
		out[goid] = true
	}
	return out
}

// assertLeakReport checks that every reported record matches a unique expected
// fd and a unique parked-reader goid in the stack dump, with zero reserved.
func assertLeakReport(t *testing.T, trace []byte, cap leakCapture, wantCount int) {
	t.Helper()
	wantFDs := parseTraceFDs(t, trace)
	if len(wantFDs) != wantCount {
		t.Fatalf("guest printed %d distinct fds, want %d", len(wantFDs), wantCount)
	}
	parked := parseParkedReaders(t, cap.stack)
	if len(parked) != wantCount {
		t.Fatalf("stack dump holds %d parked readers, want %d (len(stack)=%d)", len(parked), wantCount, len(cap.stack))
	}
	if len(cap.readers) != wantCount {
		t.Fatalf("leak_report received %d records, want %d", len(cap.readers), wantCount)
	}
	seenGoids := make(map[uint64]bool, wantCount)
	seenFDs := make(map[int32]bool, wantCount)
	for i, r := range cap.readers {
		if r.reserved != 0 {
			t.Errorf("record[%d].reserved = %d, want 0", i, r.reserved)
		}
		if r.goid == 0 || !parked[r.goid] {
			t.Errorf("record[%d] = %+v: goid not among parked IO-wait readers", i, r)
		}
		if seenGoids[r.goid] {
			t.Errorf("record[%d]: duplicate goid %d", i, r.goid)
		}
		seenGoids[r.goid] = true
		if !wantFDs[r.fd] {
			t.Errorf("record[%d] = %+v: fd not among guest socket fds", i, r)
		}
		if seenFDs[r.fd] {
			t.Errorf("record[%d]: duplicate fd %d", i, r.fd)
		}
		seenFDs[r.fd] = true
	}
}

// TestLeakHookReport drives the leak set's os.Exit hook past leak_settle
// through Harness.leakHook: a 0 answer makes no leak_report call, and a
// non-zero answer sleeps virtual time, collects > 256 parked socket readers
// via the second pass, grows the stack dump past 64 KiB, and reports every
// reader's goid and fd accurately; <= 256 readers use the static first-pass
// buffer.
func TestLeakHookReport(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	wasm := leakReportGuest(t)

	t.Run("settle-zero", func(t *testing.T) {
		r, cap := runLeakCapture(t, wasm, 0, "-readers=2")
		if cap.settleCalls != 1 {
			t.Errorf("leak_settle calls = %d, want 1", cap.settleCalls)
		}
		if cap.reportCalls != 0 {
			t.Errorf("leak_report calls = %d, want 0 on settle=0", cap.reportCalls)
		}
		if r.VirtEnd >= 100*time.Millisecond {
			t.Errorf("VirtEnd = %s on settle=0, want < 100ms", r.VirtEnd)
		}
	})

	t.Run("settle-above-first-pass", func(t *testing.T) {
		const k = 300 // > mangosimLeakMaxReaders (256), and stack > 64 KiB
		const settle = 250 * time.Millisecond
		r, cap := runLeakCapture(t, wasm, int64(settle), "-readers="+strconv.Itoa(k))
		if cap.settleCalls != 1 || cap.reportCalls != 1 {
			t.Fatalf("calls settle=%d report=%d, want 1 1", cap.settleCalls, cap.reportCalls)
		}
		if r.VirtEnd < settle {
			t.Errorf("VirtEnd = %s, want >= settle %s", r.VirtEnd, settle)
		}
		if len(cap.stack) <= 64<<10 {
			t.Errorf("len(stack) = %d, want > 64 KiB (growth past first buffer)", len(cap.stack))
		}
		assertLeakReport(t, r.Trace, cap, k)
	})

	t.Run("first-pass-static-buf", func(t *testing.T) {
		const settle = 10 * time.Millisecond
		rA, capA := runLeakCapture(t, wasm, int64(settle), "-readers=2", "-pad=0")
		if capA.reportCalls != 1 {
			t.Fatalf("pad=0 reportCalls = %d, want 1", capA.reportCalls)
		}
		assertLeakReport(t, rA.Trace, capA, 2)

		rB, capB := runLeakCapture(t, wasm, int64(settle), "-readers=2", "-pad=1024")
		if capB.reportCalls != 1 {
			t.Fatalf("pad=1024 reportCalls = %d, want 1", capB.reportCalls)
		}
		assertLeakReport(t, rB.Trace, capB, 2)

		const over = 257 // > mangosimLeakMaxReaders (256)
		rOver, capOver := runLeakCapture(t, wasm, int64(settle), "-readers="+strconv.Itoa(over))
		if capOver.reportCalls != 1 {
			t.Fatalf("readers=%d reportCalls = %d, want 1", over, capOver.reportCalls)
		}
		assertLeakReport(t, rOver.Trace, capOver, over)

		if capA.readersPtr == 0 || capOver.readersPtr == 0 {
			t.Fatalf("expected non-zero readersPtrs (static=%#x heap=%#x)", capA.readersPtr, capOver.readersPtr)
		}
		if capA.readersPtr != capB.readersPtr {
			t.Errorf("<= 256 readers pointer moved across heap/stack padding (%#x -> %#x): first-pass static buffer not used",
				capA.readersPtr, capB.readersPtr)
		}
		if capOver.readersPtr == capA.readersPtr {
			t.Errorf("> 256 readers used same pointer %#x as <= 256 readers", capOver.readersPtr)
		}
	})
}

// buildEditedLeakReport builds ./testdata/leakreport with stdoverlay.Net and
// stdoverlay.Leak, applying edit to runtime/mangosim_leak_wasip1.go.
func buildEditedLeakReport(t *testing.T, edit func(string) (string, error)) []byte {
	t.Helper()
	var n int
	wasm, err := buildSetsEdit("./testdata/leakreport", func(s stdoverlay.Set, rel string, src []byte) ([]byte, error) {
		if s.Name == stdoverlay.Leak.Name && rel == "runtime/mangosim_leak_wasip1.go" {
			n++
			out, err := edit(string(src))
			if err != nil {
				return nil, err
			}
			return []byte(out), nil
		}
		return src, nil
	}, stdoverlay.Net, stdoverlay.Leak)
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("buildEditedLeakReport: edit never ran on runtime/mangosim_leak_wasip1.go in set %s", stdoverlay.Leak.Name)
	}
	if n > 1 {
		t.Fatalf("buildEditedLeakReport: edit ran %d times, want 1", n)
	}
	return wasm
}

// TestLeakScanIgnoresPdWait verifies that a pollDesc in netpoll's pds whose
// rg equals pdWait (a transient state between netpollblock's CAS and gopark)
// is skipped rather than dereferenced as a *g. It injects a synthetic pdWait
// pollDesc via stdoverlay Options.Edit on the test build only.
func TestLeakScanIgnoresPdWait(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	const pdWaitVar = "\nvar mangosimTestPdWait pollDesc\n"
	const beforeExitTarget = "func mangosimBeforeExit(code int32) {\n"
	const beforeExitInject = beforeExitTarget +
		"\tmangosimTestPdWait.fd = 999\n" +
		"\tmangosimTestPdWait.rg.Store(pdWait)\n" +
		"\tlock(&mtx)\n" +
		"\tpds = append(pds, &mangosimTestPdWait)\n" +
		"\tunlock(&mtx)\n"
	wasm := buildEditedLeakReport(t, func(s string) (string, error) {
		if !strings.Contains(s, beforeExitTarget) {
			return "", os.ErrNotExist
		}
		return strings.Replace(s, beforeExitTarget, beforeExitInject, 1) + pdWaitVar, nil
	})
	r, cap := runLeakCapture(t, wasm, int64(10*time.Millisecond), "-readers=2")
	if cap.reportCalls != 1 {
		t.Fatalf("leak_report calls = %d, want 1", cap.reportCalls)
	}
	assertLeakReport(t, r.Trace, cap, 2)
}

// TestLeakSetStubSpinYieldIdentity verifies that the leak overlay's imports do
// not count toward Config.SpinYield, so with the leak stub OFF a guest built
// with stdoverlay.Leak stays byte-identical to a plain build even right across
// the spinYieldAfter boundary.
func TestLeakSetStubSpinYieldIdentity(t *testing.T) {
	for _, imp := range stdoverlay.Leak.Imports {
		name, ok := strings.CutPrefix(imp, ImportModule+".")
		if !ok {
			t.Fatalf("leak import %q is not in module %s", imp, ImportModule)
		}
		if !noSpinCount[name] {
			t.Errorf("leak import %s counts toward SpinYield (missing from noSpinCount)", imp)
		}
	}
	if testing.Short() {
		t.Skip("builds guests")
	}
	plain, on := leakGuests(t)
	var sawZero, sawOne bool
	for n := 1015; n <= 1026; n++ {
		cfg := Config{
			RunSpec: RunSpec{
				Seed:      1,
				Nodes:     1,
				StopAt:    5 * time.Second,
				SpinYield: 10 * time.Millisecond,
				Args:      func(int) []string { return []string{"-writes", strconv.Itoa(n)} },
			},
		}
		a := runLeak(t, plain, cfg)
		b := runLeak(t, on, cfg)
		spins := bytes.Count(a.Trace, []byte(" spinyield "))
		if spins == 0 {
			sawZero = true
		} else {
			sawOne = true
		}
		if !bytes.Equal(a.Trace, b.Trace) || a.Steps != b.Steps || a.VirtEnd != b.VirtEnd {
			t.Fatalf("writes=%d (leak OFF, SpinYield=10ms): trace diverged:\n  plain: hash=%s steps=%d virt=%v spinyields=%d\n  leak:  hash=%s steps=%d virt=%v spinyields=%d",
				n, a.TraceHash, a.Steps, a.VirtEnd, spins,
				b.TraceHash, b.Steps, b.VirtEnd, bytes.Count(b.Trace, []byte(" spinyield ")))
		}
	}
	if !sawZero || !sawOne {
		t.Fatalf("sweep writes=1015..1026 did not cross spinYieldAfter boundary (sawZero=%v sawOne=%v)", sawZero, sawOne)
	}
}

// assertLeakSnapshotConsistent checks that every reported reader has reserved=0,
// unique goid and fd, an fd in the guest's FDS line, and a matching parked
// IO-wait goroutine in the stack dump, with bijective counts.
func assertLeakSnapshotConsistent(t *testing.T, trace []byte, cap leakCapture, minCount int) {
	t.Helper()
	wantFDs := parseTraceFDs(t, trace)
	parked := parseParkedReaders(t, cap.stack)
	if len(cap.readers) < minCount {
		t.Fatalf("leak_report received %d records, want >= %d (parked=%v)", len(cap.readers), minCount, parked)
	}
	if len(cap.readers) != len(parked) {
		t.Errorf("inconsistent snapshot: %d readers reported (%+v), but %d parked in stack (%v)",
			len(cap.readers), cap.readers, len(parked), parked)
	}
	seenGoids := make(map[uint64]bool, len(cap.readers))
	seenFDs := make(map[int32]bool, len(cap.readers))
	for i, r := range cap.readers {
		if r.reserved != 0 {
			t.Errorf("record[%d].reserved = %d, want 0", i, r.reserved)
		}
		if r.goid == 0 || !parked[r.goid] {
			t.Errorf("record[%d] = %+v: goid not parked in stack dump (parked=%v)", i, r, parked)
		}
		if seenGoids[r.goid] {
			t.Errorf("record[%d]: duplicate goid %d (readers=%+v)", i, r.goid, cap.readers)
		}
		seenGoids[r.goid] = true
		if !wantFDs[r.fd] {
			t.Errorf("record[%d] = %+v: fd not among guest socket fds %v", i, r, wantFDs)
		}
		if seenFDs[r.fd] {
			t.Errorf("record[%d]: duplicate fd %d (readers=%+v)", i, r.fd, cap.readers)
		}
		seenFDs[r.fd] = true
	}
}

// TestLeakReentrantExit verifies that a second goroutine calling os.Exit while
// the first caller is settling neither bypasses settle/report nor corrupts
// mangosimLeakBuf: the first settling caller wins settle, report, and exit code.
func TestLeakReentrantExit(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	wasm := leakReportGuest(t)

	t.Run("bypass-once-settle-code0", func(t *testing.T) {
		var cap leakCapture
		var codes []int32
		const settle = 250 * time.Millisecond
		cfg := Config{
			RunSpec: RunSpec{
				Seed:   1,
				Nodes:  1,
				StopAt: 5 * time.Second,
				Args:   func(int) []string { return []string{"-mode=bypass", "-code=0", "-code2=0"} },
			},
			Harness: Harness{
				leakHook: &leakTestHook{
					settle: func(code int32) int64 {
						cap.settleCalls++
						codes = append(codes, code)
						if cap.settleCalls == 1 {
							return int64(settle)
						}
						return 0 // host settles once
					},
					report: func(readers []leakReaderRecord, readersPtr uint32, stack []byte) {
						cap.reportCalls++
						cap.readersPtr = readersPtr
						cap.readers = readers
						cap.stack = stack
					},
				},
			},
		}
		r := runLeak(t, wasm, cfg)
		if cap.settleCalls != 1 {
			t.Errorf("leak_settle calls = %d (codes=%v), want 1", cap.settleCalls, codes)
		}
		if cap.reportCalls != 1 {
			t.Fatalf("leak_report calls = %d, want 1 (virt=%s)", cap.reportCalls, r.VirtEnd)
		}
		if r.VirtEnd < settle {
			t.Errorf("VirtEnd = %s, want >= %s", r.VirtEnd, settle)
		}
		if !bytes.Contains(r.Trace, []byte("exit 0")) {
			t.Errorf("expected exit 0 from first caller, trace tail missing it")
		}
		assertLeakReport(t, r.Trace, cap, 2)
	})

	t.Run("bypass-code1-during-settle", func(t *testing.T) {
		var cap leakCapture
		var codes []int32
		const settle = 250 * time.Millisecond
		cfg := Config{
			RunSpec: RunSpec{
				Seed:   1,
				Nodes:  1,
				StopAt: 5 * time.Second,
				Args:   func(int) []string { return []string{"-mode=bypass", "-code=0", "-code2=1"} },
			},
			Harness: Harness{
				leakHook: &leakTestHook{
					settle: func(code int32) int64 {
						cap.settleCalls++
						codes = append(codes, code)
						if code == 0 {
							return int64(settle)
						}
						return 0
					},
					report: func(readers []leakReaderRecord, readersPtr uint32, stack []byte) {
						cap.reportCalls++
						cap.readersPtr = readersPtr
						cap.readers = readers
						cap.stack = stack
					},
				},
			},
		}
		r := runLeak(t, wasm, cfg)
		if cap.settleCalls != 1 {
			t.Errorf("leak_settle calls = %d (codes=%v), want 1", cap.settleCalls, codes)
		}
		if cap.reportCalls != 1 {
			t.Fatalf("leak_report calls = %d, want 1 (virt=%s)", cap.reportCalls, r.VirtEnd)
		}
		if r.VirtEnd < settle {
			t.Errorf("VirtEnd = %s, want >= %s", r.VirtEnd, settle)
		}
		if !bytes.Contains(r.Trace, []byte("exit 0")) {
			t.Errorf("first exit code 0 did not win")
		}
		assertLeakReport(t, r.Trace, cap, 2)
	})

	t.Run("corrupt-static-buf", func(t *testing.T) {
		var cap leakCapture
		const settle = 250 * time.Millisecond
		cfg := Config{
			RunSpec: RunSpec{
				Seed:   1,
				Nodes:  1,
				StopAt: 5 * time.Second,
				Args:   func(int) []string { return []string{"-mode=corrupt", "-settlems=250"} },
			},
			Harness: Harness{
				leakHook: &leakTestHook{
					settle: func(code int32) int64 {
						cap.settleCalls++
						return int64(settle)
					},
					report: func(readers []leakReaderRecord, readersPtr uint32, stack []byte) {
						cap.reportCalls++
						cap.readersPtr = readersPtr
						cap.readers = readers
						cap.stack = stack
					},
				},
			},
		}
		r := runLeak(t, wasm, cfg)
		if cap.settleCalls != 1 {
			t.Errorf("leak_settle calls = %d, want 1", cap.settleCalls)
		}
		if cap.reportCalls != 1 {
			t.Fatalf("leak_report calls = %d, want 1", cap.reportCalls)
		}
		if r.VirtEnd < settle {
			t.Errorf("VirtEnd = %s, want >= %s", r.VirtEnd, settle)
		}
		assertLeakSnapshotConsistent(t, r.Trace, cap, 1)
	})
}

// TestLeakSnapshotConsistent verifies that the reported readers and stack dump
// come from a consistent snapshot even when a socket closes during stack
// collection (GC-assist yield) or becomes readable during Stack's startTheWorld.
func TestLeakSnapshotConsistent(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	wasm := leakReportGuest(t)

	t.Run("toctou-single-exit", func(t *testing.T) {
		const settle = 250 * time.Millisecond
		r, cap := runLeakCapture(t, wasm, int64(settle), "-mode=toctou", "-settlems=250")
		if cap.settleCalls != 1 || cap.reportCalls != 1 {
			t.Fatalf("calls settle=%d report=%d, want 1 1", cap.settleCalls, cap.reportCalls)
		}
		assertLeakSnapshotConsistent(t, r.Trace, cap, 1)
	})

	t.Run("retry-on-change-across-stack", func(t *testing.T) {
		// Simulate startTheWorld's netpoll(0) unblocking one parked reader
		// during the first Stack() call so mangosimLeakSame sees a mismatch and
		// forces a clean re-scan + Stack pass.
		const stackCallTarget = "\t\tsn := Stack(stackBuf, true)\n"
		const stackCallInject = stackCallTarget +
			"\t\tif !mangosimTestUnblocked {\n" +
			"\t\t\tmangosimTestUnblocked = true\n" +
			"\t\t\tlock(&mtx)\n" +
			"\t\t\tfor _, pd := range pds {\n" +
			"\t\t\t\tif rg := pd.rg.Load(); rg > pdWait {\n" +
			"\t\t\t\t\tpd.rg.Store(pdReady)\n" +
			"\t\t\t\t\tgoready(guintptr(rg).ptr(), 0)\n" +
			"\t\t\t\t\tbreak\n" +
			"\t\t\t\t}\n" +
			"\t\t\t}\n" +
			"\t\t\tunlock(&mtx)\n" +
			"\t\t}\n"
		const unblockedVar = "\nvar mangosimTestUnblocked bool\n"
		editedWasm := buildEditedLeakReport(t, func(s string) (string, error) {
			if !strings.Contains(s, stackCallTarget) {
				return "", os.ErrNotExist
			}
			return strings.Replace(s, stackCallTarget, stackCallInject, 1) + unblockedVar, nil
		})
		r, cap := runLeakCapture(t, editedWasm, int64(10*time.Millisecond), "-readers=2")
		if cap.settleCalls != 1 || cap.reportCalls != 1 {
			t.Fatalf("calls settle=%d report=%d, want 1 1", cap.settleCalls, cap.reportCalls)
		}
		if len(cap.readers) != 1 {
			t.Errorf("readers = %+v (len %d), want 1 (mangosimLeakSame must retry after change across Stack)", cap.readers, len(cap.readers))
		}
		assertLeakSnapshotConsistent(t, r.Trace, cap, 1)
	})
}

// TestLeakReadersRetryOnGrowth verifies that when the number of parked readers
// grows between scan passes (> 256, then growing again during slice allocation),
// the hook retries until all readers fit rather than silently dropping the tail.
func TestLeakReadersRetryOnGrowth(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	const scanEndTarget = "\tunlock(&mtx)\n\treturn n\n"
	const scanEndStub = "\tunlock(&mtx)\n" +
		"\tmangosimTestScanCalls++\n" +
		"\tif mangosimTestScanCalls == 1 && n > 257 {\n" +
		"\t\treturn 257\n" +
		"\t}\n" +
		"\tif mangosimTestScanCalls == 2 && n > 258 {\n" +
		"\t\treturn 258\n" +
		"\t}\n" +
		"\treturn n\n"
	const scanCallsVar = "\nvar mangosimTestScanCalls int\n"
	wasm := buildEditedLeakReport(t, func(s string) (string, error) {
		if !strings.Contains(s, scanEndTarget) {
			return "", os.ErrNotExist
		}
		return strings.Replace(s, scanEndTarget, scanEndStub, 1) + scanCallsVar, nil
	})
	const k = 259
	r, cap := runLeakCapture(t, wasm, int64(10*time.Millisecond), "-readers="+strconv.Itoa(k))
	if cap.reportCalls != 1 {
		t.Fatalf("leak_report calls = %d, want 1", cap.reportCalls)
	}
	assertLeakReport(t, r.Trace, cap, k)
}
