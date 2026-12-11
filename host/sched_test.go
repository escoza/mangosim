package host

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// schedTestSim builds a Sim's streams as Run does, plus one node stream,
// without a guest.
func schedTestSim(seed uint64) (*Sim, *rand.Rand) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Seed: seed}}, pcg: map[*rand.Rand]*rand.PCG{}}
	s.schedRng = s.newRand(seed, schedStream)
	s.netRng = s.newRand(seed, netStream)
	setCoinRngs(s, seed)
	s.schedChaosRng = s.newRand(seed, schedChaosStream)
	return s, s.newRand(seed, nodeStream(0, 0))
}

// TestSchedSeedStream: mangosim.sched_seed's bytes are the seed's stream
// (seed, 4) draws, mode 1 and depth 0; the same seed gives the same bytes,
// another seed others; the call leaves the node-choice, network and node
// streams where a sim that never made it has them; and a branch re-seed
// restarts the stream at (branch seed, 4).
func TestSchedSeedStream(t *testing.T) {
	a, _ := schedTestSim(7)
	b, _ := schedTestSim(7)
	c, _ := schedTestSim(8)
	a1, a2 := a.schedSeedBytes(), a.schedSeedBytes()
	if a1 != b.schedSeedBytes() || a2 != b.schedSeedBytes() {
		t.Fatal("same seed, different sched_seed bytes")
	}
	if a1 == c.schedSeedBytes() || a1 == a2 {
		t.Fatal("another seed or the next call gave the same bytes")
	}
	want := rand.New(rand.NewPCG(7, 4))
	for i, x := range [][16]byte{a1, a2} {
		if got := binary.LittleEndian.Uint64(x[0:]); got != want.Uint64() {
			t.Errorf("call %d: seed %#x is not stream (7, 4)'s draw", i, got)
		}
		if m, d := binary.LittleEndian.Uint32(x[8:]), binary.LittleEndian.Uint32(x[12:]); m != schedModeRandom || d != 0 {
			t.Errorf("call %d: mode %d depth %d, want 1 0", i, m, d)
		}
	}

	used, node := schedTestSim(9)
	for range 100 {
		used.schedSeedBytes()
	}
	fresh, fnode := schedTestSim(9)
	for name, p := range map[string][2]*rand.Rand{
		"sched (node choice)": {used.schedRng, fresh.schedRng},
		"net":                 {used.netRng, fresh.netRng},
		"node":                {node, fnode},
	} {
		if p[0].Uint64() != p[1].Uint64() {
			t.Errorf("%s stream moved by sched_seed", name)
		}
	}

	used.cfg.Branch = &Branch{Seed: 11}
	used.applyBranch(11)
	if got, w := used.schedSeedBytes(), rand.New(rand.NewPCG(11, 4)).Uint64(); binary.LittleEndian.Uint64(got[0:]) != w {
		t.Error("applyBranch did not re-seed the sched stream with (seed, 4)")
	}
	cl := used.clone()
	if cl.schedChaosRng == used.schedChaosRng || cl.schedSeedBytes() != used.schedSeedBytes() {
		t.Error("clone does not carry its own copy of the sched stream")
	}
}

// TestParseSched: every accepted spelling parses to its typed Sched, and
// every refused one gets the whole error string (canonical decimal only, and
// one spelling per mode).
func TestParseSched(t *testing.T) {
	for _, c := range []struct {
		v    string
		want Sched
	}{
		{"", Sched{Mode: schedModeRandom}},
		{"random", Sched{Mode: schedModeRandom}},
		{"fifo", Sched{Mode: schedModeFIFO}},
		{"pct:0", Sched{Mode: schedModePCT}},
		{"pct:1", Sched{Mode: schedModePCT, Depth: 1}},
		{"pct:16", Sched{Mode: schedModePCT, Depth: 16}},
		{"pct:3/1", Sched{Mode: schedModePCT, Depth: 3, Span: 1}},
		{"pct:3/64", Sched{Mode: schedModePCT, Depth: 3, Span: 64}},
		{"pct:3/1048575", Sched{Mode: schedModePCT, Depth: 3, Span: 1048575}},
		{"pct:1/1048575", Sched{Mode: schedModePCT, Depth: 1, Span: 1048575}},
		{"pct:16/1", Sched{Mode: schedModePCT, Depth: 16, Span: 1}},
	} {
		got, err := ParseSched(c.v)
		if err != nil || got != c.want {
			t.Errorf("ParseSched(%q) = %+v, %v; want %+v", c.v, got, err, c.want)
		}
	}
	wantErr := func(v string) string {
		return fmt.Sprintf(`sched %q: want fifo, random, pct:<d> with 0 <= d <= 16, or pct:<d>/<h> with 1 <= d <= 16 and 1 <= h < 1048576`, v)
	}
	for _, v := range []string{
		"Random", "FIFO", "pct", "pct:", "pct:17", "pct:-1", "pct:04", "pct:+4", "pct:4 ", "pct:1e1", "uniform",
		"pct:3/", "pct:3/0", "pct:3/1048576", "pct:0/8", "pct:17/8", "pct:3/08", "pct:3//8", "pct:/8",
		"pct:03/8", "pct:3/+8", "pct:3/8 ", "pct:3/8/9",
	} {
		got, err := ParseSched(v)
		if err == nil || err.Error() != wantErr(v) {
			t.Errorf("ParseSched(%q) = %+v, %v; want error %q", v, got, err, wantErr(v))
		}
	}
}

// TestSchedMode: the mode and depth bytes mangosim.sched_seed writes and the
// span mangosim.sched_span reports for each mode, and a bad Config.Sched
// refused by Run, TakeSnapshot and ForkWith before a guest starts.
func TestSchedMode(t *testing.T) {
	for _, c := range []struct {
		v           string
		mode, depth uint32
		span        uint32
	}{
		{"", 1, 0, SchedCPSpan}, {"random", 1, 0, SchedCPSpan}, {"fifo", 0, 0, SchedCPSpan},
		{"pct:0", 2, 0, SchedCPSpan}, {"pct:1", 2, 1, SchedCPSpan}, {"pct:4", 2, 4, SchedCPSpan}, {"pct:16", 2, 16, SchedCPSpan},
		{"pct:3/64", 2, 3, 64}, {"pct:1/1", 2, 1, 1}, {"pct:16/1048575", 2, 16, 1048575},
	} {
		s, _ := schedTestSim(3)
		s.cfg.Sched = c.v
		b := s.schedSeedBytes()
		if m, d := binary.LittleEndian.Uint32(b[8:]), binary.LittleEndian.Uint32(b[12:]); m != c.mode || d != c.depth {
			t.Errorf("%q: sched_seed wrote mode %d depth %d, want %d %d", c.v, m, d, c.mode, c.depth)
		}
		var st [1]uint64
		s.schedSpan(context.Background(), nil, st[:])
		if got := uint32(st[0]); got != c.span {
			t.Errorf("%q: sched_span = %d, want %d", c.v, got, c.span)
		}
	}
	for _, v := range []string{"Random", "FIFO", "pct", "pct:", "pct:17", "pct:-1", "pct:04", "pct:+4", "pct:4 ", "pct:1e1", "uniform", "pct:3/0"} {
		if _, err := ParseSched(v); err == nil || !strings.Contains(err.Error(), "want fifo, random, pct:<d>") {
			t.Errorf("ParseSched(%q): %v, want an error", v, err)
		}
	}
	if _, err := Run(nil, Config{RunSpec: RunSpec{Sched: "pct:17"}}); err == nil || !strings.Contains(err.Error(), `Config.Sched: sched "pct:17"`) {
		t.Errorf("Run with an unknown mode: %v", err)
	}
	if _, err := TakeSnapshot(nil, Config{RunSpec: RunSpec{Branch: &Branch{}, Sched: "lifo"}, Harness: Harness{Fast: true}}); err == nil || !strings.Contains(err.Error(), "Config.Sched") {
		t.Errorf("TakeSnapshot with an unknown mode: %v", err)
	}
	s, _ := schedTestSim(3)
	if _, err := (&Snapshot{sim: s}).ForkWith(4, nil, func(c *Config) { c.Sched = "pct:99" }); err == nil || !strings.Contains(err.Error(), "Config.Sched") {
		t.Errorf("ForkWith setting an unknown mode: %v", err)
	}
	s.cfg.Sched = "bogus"
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("schedSeedBytes with an unvalidated bad mode did not panic")
			}
		}()
		s.schedSeedBytes()
	}()
}

// schedSpanGuests builds host/testdata/schedprobe with the sched set, once
// per process, with the overlay edited to log the drawn change points
// (logCpsEdit). old builds it with the pre-span draw and no span import, so
// it stands in for a guest built by origin/main's overlay.
var (
	schedNewOnce sync.Once
	schedNewWasm []byte
	schedNewErr  error
	schedOldOnce sync.Once
	schedOldWasm []byte
	schedOldErr  error
)

func schedSpanGuest(t *testing.T, old bool) []byte {
	t.Helper()
	once, wasm, errp := &schedNewOnce, &schedNewWasm, &schedNewErr
	if old {
		once, wasm, errp = &schedOldOnce, &schedOldWasm, &schedOldErr
	}
	once.Do(func() {
		*wasm, *errp = buildSetsEdit("./testdata/schedprobe", logCpsEdit(old), stdoverlay.Sched)
	})
	if *errp != nil {
		t.Fatal(*errp)
	}
	return *wasm
}

// logCpsEdit is the sched overlay edit schedSpanGuest builds with: it logs
// the drawn change points as a guest output line ("cps a b c", traced as an
// "out" row), and for old it first restores the pre-span draw (oldSchedSource).
func logCpsEdit(old bool) func(stdoverlay.Set, string, []byte) ([]byte, error) {
	return func(s stdoverlay.Set, rel string, src []byte) ([]byte, error) {
		if s.Name != "sched" || rel != "runtime/mangosim_sched_wasip1.go" {
			return src, nil
		}
		if old {
			var err error
			if src, err = oldSchedSource(src); err != nil {
				return nil, err
			}
		}
		const end = "\t\tst.cps[j] = cp\n\t}\n}"
		const logged = "\t\tst.cps[j] = cp\n\t}\n\tprintln(\"cps\", st.cps[0], st.cps[1], st.cps[2])\n}"
		if !bytes.Contains(src, []byte(end)) {
			return nil, fmt.Errorf("the sched overlay no longer ends its change-point draw with the shape this test logs")
		}
		return bytes.Replace(src, []byte(end), []byte(logged), 1), nil
	}
}

// oldSchedSource turns the sched overlay back into origin/main's source: no
// sched_span import and the 2^20 draw. It fails closed on a source it no
// longer recognizes.
func oldSchedSource(src []byte) ([]byte, error) {
	const importDecl = `
// mangosim_sched_span returns the pick span PCT's change points are spread
// over: Config.Sched's H, or 2^20 when the mode names none. It draws
// nothing and advances no time.
//
//go:wasmimport mangosim sched_span
//go:noescape
func mangosim_sched_span() int32
`
	const spanBlock = `	span := uint64(mangosim_sched_span())
	if span == 0 || span > mangosimSchedCPSpan {
		span = mangosimSchedCPSpan
	}
`
	const oldSpanBlock = `	span := uint64(mangosimSchedCPSpan)
`
	const bucketsLine = `	buckets := mangosimSchedBitlen(span) // log2(span)+1; 21 for 2^20`
	const oldBucketsLine = `	buckets := uint64(21) // 2^e in [1, 2^20]`
	if !bytes.Contains(src, []byte(importDecl)) {
		return nil, fmt.Errorf("the sched overlay no longer has the span import this test strips")
	}
	if !bytes.Contains(src, []byte(spanBlock)) {
		return nil, fmt.Errorf("the sched overlay no longer has the span call this test removes")
	}
	if !bytes.Contains(src, []byte(bucketsLine)) {
		return nil, fmt.Errorf("the sched overlay no longer has the span bucket line this test replaces")
	}
	src = bytes.Replace(src, []byte(importDecl), nil, 1)
	src = bytes.Replace(src, []byte(spanBlock), []byte(oldSpanBlock), 1)
	return bytes.Replace(src, []byte(bucketsLine), []byte(oldBucketsLine), 1), nil
}

// schedCpsRE reads the "cps a b c" lines logCpsEdit adds to the trace.
var schedCpsRE = regexp.MustCompile(`(?m)^\S+ \S+ +\| cps (\d+) (\d+) (\d+)$`)

// schedCps is the change points each cps line of tr reports.
func schedCps(tr []byte) [][3]uint64 {
	var out [][3]uint64
	for _, m := range schedCpsRE.FindAllSubmatch(tr, -1) {
		var c [3]uint64
		for i := range c {
			c[i], _ = strconv.ParseUint(string(m[i+1]), 10, 64)
		}
		out = append(out, c)
	}
	return out
}

// TestSchedSpanRefusesOldGuest: a guest built before mangosim.sched_span is
// refused pct:3/64 with the whole error text, before anything runs; the same
// guest runs pct:3, so the refusal is about the span only.
func TestSchedSpanRefusesOldGuest(t *testing.T) {
	old := schedSpanGuest(t, true)
	c := Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: 10 * time.Second, Sched: "pct:3/64"}, Harness: Harness{Fast: true}}
	_, err := Run(old, c)
	want := `host: Config.Sched "pct:3/64": the guest's sched set has no span support (built before pct:<d>/<h>); rebuild it with this mangosim`
	if err == nil || err.Error() != want {
		t.Fatalf("Run with pct:3/64 on a pre-span guest: %v, want %q", err, want)
	}
	c.Sched = "pct:3"
	if _, err := Run(old, c); err != nil {
		t.Fatalf("Run with pct:3 on the same guest: %v", err)
	}
}

// TestSchedSpanPlacesChangePoints: pct:3/64 spreads every change point over
// the first 64 picks (20 seeds). The observable is the guest's own log of
// the drawn change points (logCpsEdit), because the demotion pick is inside
// the guest's runtime. That plain pct:<d> still draws what origin/main drew
// is not this test's claim: its pre-span build is this change's own overlay
// source, so a comparison here would compare the change with itself. That
// claim is TestSchedPctTracePin's, against hashes recorded at origin/main.
func TestSchedSpanPlacesChangePoints(t *testing.T) {
	newWasm := schedSpanGuest(t, false)
	run := func(seed uint64) []byte {
		t.Helper()
		r, err := Run(newWasm, Config{RunSpec: RunSpec{Seed: seed, Nodes: 1, StopAt: 10 * time.Second, Sched: "pct:3/64"}, Harness: Harness{Fast: true}})
		if err != nil {
			t.Fatalf("seed %d pct:3/64: %v", seed, err)
		}
		return r.Trace
	}
	var all []uint64
	for seed := uint64(1); seed <= 20; seed++ {
		tr := run(seed)
		cps := schedCps(tr)
		if len(cps) != 1 {
			t.Fatalf("seed %d pct:3/64: %d change-point lines, want 1:\n%s", seed, len(cps), tr)
		}
		for _, cp := range cps[0] {
			if cp < 1 || cp > 64 {
				t.Errorf("seed %d pct:3/64: change point %d outside [1, 64]", seed, cp)
			}
			all = append(all, cp)
		}
	}
	// The clamp to span hides a wrong bucket count from the bound above: with
	// 21 buckets every draw over 64 clamps to 64. So also bound how many of
	// the 60 change points land on the clamp: bitlen(64) is 7, and a point is
	// 64 only when e == 6, one draw in 7 (about 9 of 60); a fixed 21 buckets
	// clamps 15 draws in 21 (about 43). The bound kills "buckets := 21 always"
	// while the correct draw is far below it.
	at64 := 0
	for _, cp := range all {
		if cp == 64 {
			at64++
		}
	}
	if at64 > 25 {
		t.Errorf("%d of %d pct:3/64 change points are the clamp 64, want about 9: the draw does not use bitlen(span) buckets", at64, len(all))
	}
}

// schedPinCfg is the run behind every pinned hash: the fixture's
// TestHandlerOrder, one node, no net. Fast gives the same traces, only
// faster.
func schedPinCfg(seed uint64, sched string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  1,
			StopAt: 30 * time.Second,
			Sched:  sched,
			Args:   func(int) []string { return []string{"-test.run", "^TestHandlerOrder$"} },
		},
		Harness: Harness{Fast: true},
	}
}

// schedPinGuest builds cmd/mangosim/testdata/wmrepro with the sched set, once
// per process: a _test fixture, so go test -c, the exec harness's build
// (buildStdWasm) with the loopback test's overlay plumbing. The pin cannot
// run the span tests' own guest: this change edits testdata/schedprobe, and
// its draw log is the change's own overlay source, which would compare the
// change with itself. wmrepro is a guest this change does not touch, and the
// one the repo already pins behavior on under PCT (exec_sched_test.go: 45 of
// 200 seeds fail under pct:3): its handler goroutines are spawned back to
// back and their append order is printed, so the run-queue hook's picks -
// and a demotion a moved change point fires - reorder printed output and
// move the trace. The probe that chose it measured both draw mutants moving
// 2-7 of these 20 seeds' hashes per mode, against 0 for the host testdata
// guests (sysflock, probesrv, tcparm, loopback).
var (
	schedPinOnce sync.Once
	schedPinW    []byte
	schedPinErr  error
)

func schedPinGuest(t *testing.T) []byte {
	t.Helper()
	schedPinOnce.Do(func() {
		schedPinW, schedPinErr = buildTestSets("../cmd/mangosim/testdata/wmrepro", stdoverlay.Sched)
	})
	if schedPinErr != nil {
		t.Fatal(schedPinErr)
	}
	return schedPinW
}

// buildTestSets is buildSets for a fixture that is a _test package: go test
// -c of the package in dir, with the overlay flags. Everything else is
// buildSets's shape (syscall_test.go).
func buildTestSets(dir string, sets ...stdoverlay.Set) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "mangosim-schedpin")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	gocmd, err := goenv.Tool()
	if err != nil {
		return nil, err
	}
	b, err := stdoverlay.Write(stdoverlay.Options{Go: gocmd}, filepath.Join(tmp, "ov"), sets...)
	if err != nil {
		return nil, err
	}
	out := filepath.Join(tmp, "g.wasm")
	args := []string{"test", "-c", "-trimpath", "-o", out}
	args = append(args, b.Flags()...)
	cmd := exec.Command(b.Go, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
	if o, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build %s: %v\n%s", dir, err, o)
	}
	return os.ReadFile(out)
}

// schedPinPct3 and schedPinPct16 are the trace hashes TestSchedPctTracePin
// pins, seeds 1-20 in order. The values were recorded at origin/main
// 50d7abdf335d9c2a04e7a194dd1e59b5aa362445, before the pct:<d>/<h> horizon
// change: a change to them means every pct:<d> schedule moved (a draw added,
// moved or reordered in the overlay's change-point draw), not that the table
// needs refreshing. Record again only on a baseline tree: leave both tables
// empty and copy the printed "sched-pin" lines.
var (
	schedPinPct3 = [20]string{
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
	}
	schedPinPct16 = [20]string{
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"f2b642c46eac093eca02bf8f30f421830160b5af7fe42d0ba5fa06684612138f",
		"6f183754e50825fb078fbeb1a1132bc60ae47b40268dcbf1d5eafd974aae2fc3",
	}
)

// TestSchedPctTracePin: pct:3 and pct:16 on a guest this change does not
// edit give the trace hashes recorded at origin/main (the tables above).
// With the tables empty the test prints the hashes and skips; record them on
// a baseline tree only.
func TestSchedPctTracePin(t *testing.T) {
	wasm := schedPinGuest(t)
	tabs := []struct {
		sched string
		want  *[20]string
	}{
		{"pct:3", &schedPinPct3},
		{"pct:16", &schedPinPct16},
	}
	record := true
	for _, tab := range tabs {
		for _, h := range tab.want {
			if h != "" {
				record = false
			}
		}
	}
	for _, tab := range tabs {
		for i, want := range tab.want {
			seed := uint64(i + 1)
			r, err := Run(wasm, schedPinCfg(seed, tab.sched))
			if err != nil {
				t.Fatalf("seed %d %s: %v", seed, tab.sched, err)
			}
			if !strings.Contains(string(r.Trace), "PASS") && !strings.Contains(string(r.Trace), "FAIL") {
				t.Fatalf("seed %d %s: the guest did not finish:\n%s", seed, tab.sched, tail(r.Trace, 40))
			}
			if record {
				t.Logf("sched-pin %s %d %s", tab.sched, seed, r.TraceHash)
				continue
			}
			if r.TraceHash != want {
				t.Errorf("seed %d %s: trace hash %s, want %s (recorded at origin/main: the schedule moved)", seed, tab.sched, r.TraceHash, want)
			}
		}
	}
	if record {
		t.Skip("the pin tables are empty: the sched-pin lines above are the values to record")
	}
}
