package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"strconv"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// The host half of the stdoverlay "yield" set (experimental).
// A guest built with the set asks mangosim.yield_seed on its first yield
// decision and every 4096 after; its runtime then decides at each yield
// point (channel ops, select, sync.Mutex and RWMutex, time.Now) whether to
// call Gosched, from its own state and with probability Config.Yield/100. A
// guest built without the set never calls it, so nothing here changes its
// trace, and Config.Yield 0 (the default) makes a guest with the set
// decide nothing.

// YieldMax is the largest Config.Yield: a percent.
const YieldMax = 100

// checkYield refuses a Config.Yield above YieldMax before any guest starts.
func (cfg Config) checkYield() error {
	if cfg.Yield > YieldMax {
		return fmt.Errorf("host: Config.Yield %d: want a percent, 0 to %d", cfg.Yield, YieldMax)
	}
	return nil
}

// ParseYield parses a yield percent: a canonical decimal 0 to YieldMax, so
// "05", "+5" and "5%" are refused and a percent has one spelling in a
// header, a replay line and a run id.
func ParseYield(v string) (uint32, error) {
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil || n > YieldMax || strconv.FormatUint(n, 10) != v {
		return 0, fmt.Errorf("yield %q: want a percent, 0 to %d, in canonical decimal", v, YieldMax)
	}
	return uint32(n), nil
}

// YieldSet reports whether a guest was built with the stdoverlay yield set
// (it imports mangosim.yield_seed). It reads the import section only and
// reports false for a module that does not parse.
func YieldSet(wasm []byte) bool { return importsFunc(wasm, ImportModule, "yield_seed") }

func (s *Sim) installYield(g wazero.HostModuleBuilder) {
	i32 := api.ValueTypeI32
	g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf("yield_seed", s.yieldSeed)), []api.ValueType{i32}, []api.ValueType{i32}).Export("yield_seed")
}

// yieldSeedBytes is what mangosim.yield_seed writes: the next draw of the
// yield stream, the percent and a reserved zero word, little endian. It
// draws from no other stream, writes no trace line and does not advance
// time.
func (s *Sim) yieldSeedBytes() [16]byte {
	var b [16]byte
	if err := s.cfg.checkYield(); err != nil {
		// Run, TakeSnapshot and ForkWith refuse a bad Config.Yield before
		// any guest starts, so this is a host bug, not the guest's.
		panic(err)
	}
	binary.LittleEndian.PutUint64(b[0:], s.yieldRng.Uint64())
	binary.LittleEndian.PutUint32(b[8:], s.cfg.Yield)
	return b
}

// yield_seed(out): write yieldSeedBytes at out. Returns 0. A bad pointer
// panics as in guestBytes (a guest crash, not a host failure).
func (s *Sim) yieldSeed(_ context.Context, m api.Module, st []uint64) {
	dst := guestBytes(m, uint32(st[0]), 16, "yield_seed")
	b := s.yieldSeedBytes()
	copy(dst, b[:])
	st[0] = 0
}
