package host

// The host half of the guest fast paths (package
// fastpath): mangosim.sha256_block and mangosim.crc32_update, called by the
// standard-library overlay that `mangosim build` applies. Both are pure
// functions of their arguments and of guest memory: they read no host
// state, clock or randomness, never yield, and cost no virtual time, so a
// guest gives the same trace with the overlay as without it.

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/fastpath"
)

// fastpathFns are the host halves of fastpath.Imports, by name without the
// ImportModule prefix (TestSpinYieldFastpathImports checks the two lists match).
var fastpathFns = []struct {
	name   string          // import name in module ImportModule
	params []api.ValueType // i32 each
	bind   func(s *Sim) fn // the method value for s
}{
	{"sha256_block", []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, func(s *Sim) fn { return s.sha256Block }},
	{"crc32_update", []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, func(s *Sim) fn { return s.crc32Update }},
}

func (s *Sim) installFastpath(g wazero.HostModuleBuilder) {
	for _, f := range fastpathFns {
		g.NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(s.wrapProf(f.name, f.bind(s))), f.params, []api.ValueType{api.ValueTypeI32}).Export(f.name)
	}
}

// guestBytes is guest memory [ptr, ptr+n). The callers are the overlay's own
// files, which pass a live slice, so an out-of-range pointer is a bug in
// mangosim or a corrupt guest. Memory().Read checks the range in 64-bit
// arithmetic (ptr+n cannot wrap), so nothing outside guest memory is ever
// read or written. On a bad range this panics; wazero recovers the panic and
// returns it as the guest's error, so the host survives, the node logs
// "error ..." and "exit 255" to the trace, and the run goes on with the other
// nodes. The failure therefore looks like a guest crash, not a failed run;
// the message names the import and the range. No hash is computed and no
// counter is bumped for the bad call (TestFastpathBadPointer).
func guestBytes(m api.Module, ptr, n uint32, what string) []byte {
	b, ok := m.Memory().Read(ptr, n)
	if !ok {
		panic(fmt.Sprintf("%s.%s: [%#x, +%d) is outside guest memory", ImportModule, what, ptr, n))
	}
	return b
}

// sha256_block(h, p, n): the SHA-256 compression of the n bytes at p from
// the 8 little-endian state words at h, stored back at h. Returns 0.
func (s *Sim) sha256Block(_ context.Context, m api.Module, st []uint64) {
	hb := guestBytes(m, uint32(st[0]), 32, "sha256_block")
	p := guestBytes(m, uint32(st[1]), uint32(st[2]), "sha256_block")
	var h [8]uint32
	for i := range h {
		h[i] = binary.LittleEndian.Uint32(hb[4*i:])
	}
	s.fp.sha.Block(&h, p)
	s.fp.fastCalls++
	s.fp.fastBytes += int64(len(p))
	for i := range h {
		binary.LittleEndian.PutUint32(hb[4*i:], h[i])
	}
	st[0] = 0
}

// crc32_update(poly, crc, p, n): crc32.Update(crc, MakeTable(poly), the n
// bytes at p) for poly IEEE or Castagnoli.
func (s *Sim) crc32Update(_ context.Context, m api.Module, st []uint64) {
	p := guestBytes(m, uint32(st[2]), uint32(st[3]), "crc32_update")
	c, ok := fastpath.CRC32Update(uint32(st[0]), uint32(st[1]), p)
	if !ok {
		panic(fmt.Sprintf("%s.crc32_update: polynomial %#x is not IEEE or Castagnoli", ImportModule, uint32(st[0])))
	}
	s.fp.fastCalls++
	s.fp.fastBytes += int64(len(p))
	st[0] = uint64(c)
}
