package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// The host half of the stdoverlay "sched" set (the plan document).
// A guest built with the set asks mangosim.sched_seed for a seed
// on its first run-queue pick with more than one runnable goroutine and
// every 4096 picks after; its runtime then draws which goroutine runs next
// from its own state. On its first epoch it also asks mangosim.sched_span
// for the pick span PCT's change points are spread over. A guest built
// without the set never calls either, so nothing here changes its trace.

// The sched set draws from one sim-wide stream, schedChaosStream
// (streams.go): the order of the guests' calls is itself fixed by the seed.

// Sched modes, as mangosim.sched_seed reports them to the guest.
const (
	schedModeFIFO   = 0
	schedModeRandom = 1
	schedModePCT    = 2
)

// SchedMaxDepth is the largest PCT depth (change points) a sched mode
// "pct:<d>" takes; the guest keeps that many demoted goroutines.
const SchedMaxDepth = 16

// SchedCPSpan is the default pick span PCT's change points are spread over,
// 2^20: the span of a "pct:<d>" mode, whose run length is not known.
const SchedCPSpan = 1 << 20

// Sched is a parsed run-queue order (ParseSched): the mode and depth
// mangosim.sched_seed reports, and the pick span mangosim.sched_span
// reports.
type Sched struct {
	Mode  uint32 // schedModeFIFO, schedModeRandom or schedModePCT
	Depth uint32 // PCT change points (0 for every other mode)
	Span  uint32 // PCT pick span ("pct:<d>/<h>"); 0 = SchedCPSpan
}

// ParseSched parses a run-queue order: "" or "random" (uniform random, the
// default), "fifo" (Go's own order: the set's hook keeps the head),
// "pct:<d>" (PCT: random per-goroutine priorities, the highest-priority
// runnable goroutine runs, and d change points each demote the goroutine
// about to run below all others; 0 <= d <= SchedMaxDepth) or
// "pct:<d>/<h>" (the same, with the change points spread over the first h
// picks; 1 <= d <= SchedMaxDepth and 1 <= h < SchedCPSpan). Every number is
// written canonically, so "pct:04" and "pct:3/08" are refused and a mode has
// one spelling. It returns what mangosim.sched_seed and mangosim.sched_span
// report.
func ParseSched(v string) (Sched, error) {
	switch v {
	case "", SchedRandom:
		return Sched{Mode: schedModeRandom}, nil
	case SchedFIFO:
		return Sched{Mode: schedModeFIFO}, nil
	}
	if rest, ok := strings.CutPrefix(v, "pct:"); ok {
		d, h, span := strings.Cut(rest, "/")
		n, err := strconv.ParseUint(d, 10, 32)
		if err == nil && strconv.FormatUint(n, 10) == d {
			if !span && n <= SchedMaxDepth {
				return Sched{Mode: schedModePCT, Depth: uint32(n)}, nil
			}
			if m, herr := strconv.ParseUint(h, 10, 32); span && herr == nil && strconv.FormatUint(m, 10) == h &&
				n >= 1 && n <= SchedMaxDepth && m >= 1 && m < SchedCPSpan {
				return Sched{Mode: schedModePCT, Depth: uint32(n), Span: uint32(m)}, nil
			}
		}
	}
	return Sched{}, fmt.Errorf("sched %q: want fifo, random, pct:<d> with 0 <= d <= %d, or pct:<d>/<h> with 1 <= d <= %d and 1 <= h < %d", v, SchedMaxDepth, SchedMaxDepth, SchedCPSpan)
}

// SchedFIFO is the mode name of Go's own run-queue order on a guest built
// with the sched set.
const SchedFIFO = "fifo"

// sched is Config.Sched parsed (ParseSched), with the Config prefix.
func (cfg Config) sched() (Sched, error) {
	s, err := ParseSched(cfg.Sched)
	if err != nil {
		return Sched{}, fmt.Errorf("host: Config.Sched: %w", err)
	}
	return s, nil
}

// checkSchedSpan refuses a Config.Sched span on a guest built before
// mangosim.sched_span existed: such a guest draws its change points over
// SchedCPSpan picks and would ignore the span, so the run would not mean
// what it says. It runs where Sim.run checks the guest's imports, before
// any side effect (R22).
func checkSchedSpan(wasm []byte, cfg Config) error {
	s, err := cfg.sched()
	if err != nil {
		return err
	}
	if s.Span != 0 && !importsFunc(wasm, ImportModule, "sched_span") {
		return fmt.Errorf("host: Config.Sched %q: the guest's sched set has no span support (built before pct:<d>/<h>); rebuild it with this mangosim", cfg.Sched)
	}
	return nil
}

func (s *Sim) installSched(g wazero.HostModuleBuilder) {
	i32 := api.ValueTypeI32
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("sched_seed", s.schedSeed)), []api.ValueType{i32}, []api.ValueType{i32}).Export("sched_seed")
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("sched_span", s.schedSpan)), nil, []api.ValueType{i32}).Export("sched_span")
}

// schedSeedBytes is what mangosim.sched_seed writes: the next draw of the
// sched stream, the mode and the depth, little endian. It draws from no
// other stream, writes no trace line and does not advance time.
func (s *Sim) schedSeedBytes() [16]byte {
	var b [16]byte
	sched, err := s.cfg.sched()
	if err != nil {
		// Run, TakeSnapshot and ForkWith refuse a bad Config.Sched before
		// any guest starts, so this is a host bug, not the guest's.
		panic(err)
	}
	binary.LittleEndian.PutUint64(b[0:], s.schedChaosRng.Uint64())
	binary.LittleEndian.PutUint32(b[8:], sched.Mode)
	binary.LittleEndian.PutUint32(b[12:], sched.Depth)
	return b
}

// sched_span() -> i32: the pick span the guest spreads PCT's change points
// over, Config.Sched's H, or SchedCPSpan when the mode names none. It draws
// nothing, writes no trace line and does not advance time.
func (s *Sim) schedSpan(_ context.Context, _ api.Module, st []uint64) {
	sched, err := s.cfg.sched()
	if err != nil {
		// Run, TakeSnapshot and ForkWith refuse a bad Config.Sched before
		// any guest starts, so this is a host bug, not the guest's.
		panic(err)
	}
	if sched.Span == 0 {
		st[0] = uint64(SchedCPSpan)
		return
	}
	st[0] = uint64(sched.Span)
}

// sched_seed(out): write schedSeedBytes at out. Returns 0. A bad pointer
// panics as in guestBytes (a guest crash, not a host failure).
func (s *Sim) schedSeed(_ context.Context, m api.Module, st []uint64) {
	dst := guestBytes(m, uint32(st[0]), 16, "sched_seed")
	b := s.schedSeedBytes()
	copy(dst, b[:])
	st[0] = 0
}
