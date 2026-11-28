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
// from its own state. A guest built without the set never calls it, so
// nothing here changes its trace.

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

// ParseSched parses a run-queue order: "" or "random" (uniform random, the
// default), "fifo" (Go's own order: the set's hook keeps the head) or
// "pct:<d>" (PCT: random per-goroutine priorities, the highest-priority
// runnable goroutine runs, and d change points each demote the goroutine
// about to run below all others; 0 <= d <= SchedMaxDepth, written
// canonically, so "pct:04" is refused and a mode has one spelling). It
// returns the mode and depth mangosim.sched_seed reports.
func ParseSched(v string) (mode, depth uint32, err error) {
	switch v {
	case "", SchedRandom:
		return schedModeRandom, 0, nil
	case SchedFIFO:
		return schedModeFIFO, 0, nil
	}
	if d, ok := strings.CutPrefix(v, "pct:"); ok {
		n, err := strconv.ParseUint(d, 10, 32)
		if err == nil && n <= SchedMaxDepth && strconv.FormatUint(n, 10) == d {
			return schedModePCT, uint32(n), nil
		}
	}
	return 0, 0, fmt.Errorf("sched %q: want fifo, random or pct:<d> with 0 <= d <= %d", v, SchedMaxDepth)
}

// SchedFIFO is the mode name of Go's own run-queue order on a guest built
// with the sched set.
const SchedFIFO = "fifo"

// schedMode is Config.Sched as the mode and depth mangosim.sched_seed reports.
func (cfg Config) schedMode() (mode, depth uint32, err error) {
	if mode, depth, err = ParseSched(cfg.Sched); err != nil {
		return 0, 0, fmt.Errorf("host: Config.Sched: %w", err)
	}
	return mode, depth, nil
}

func (s *Sim) installSched(g wazero.HostModuleBuilder) {
	i32 := api.ValueTypeI32
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("sched_seed", s.schedSeed)), []api.ValueType{i32}, []api.ValueType{i32}).Export("sched_seed")
}

// schedSeedBytes is what mangosim.sched_seed writes: the next draw of the
// sched stream, the mode and the depth, little endian. It draws from no
// other stream, writes no trace line and does not advance time.
func (s *Sim) schedSeedBytes() [16]byte {
	var b [16]byte
	mode, depth, err := s.cfg.schedMode()
	if err != nil {
		// Run, TakeSnapshot and ForkWith refuse a bad Config.Sched before
		// any guest starts, so this is a host bug, not the guest's.
		panic(err)
	}
	binary.LittleEndian.PutUint64(b[0:], s.schedChaosRng.Uint64())
	binary.LittleEndian.PutUint32(b[8:], mode)
	binary.LittleEndian.PutUint32(b[12:], depth)
	return b
}

// sched_seed(out): write schedSeedBytes at out. Returns 0. A bad pointer
// panics as in guestBytes (a guest crash, not a host failure).
func (s *Sim) schedSeed(_ context.Context, m api.Module, st []uint64) {
	dst := guestBytes(m, uint32(st[0]), 16, "sched_seed")
	b := s.schedSeedBytes()
	copy(dst, b[:])
	st[0] = 0
}
