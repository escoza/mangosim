package host

import (
	"encoding/binary"

	"github.com/tetratelabs/wazero/api"
)

// stubMem is a module memory of len(b) bytes for the tests that drive a wasi
// or xsys handler without a guest (TestLivenessClearAcceptedClosedServerEnd's
// sockAccept, the tracekinds "xsys calls" run, TestXsysEmulatedPaths): Read and Write in range
// succeed and keep the bytes, as wazero's do; out of range they fail.
type stubMem struct {
	api.Memory        // nil: the methods the handlers do not call panic
	b          []byte // the memory's bytes, offset 0 first
}

// Read returns b[off:off+n].
func (m stubMem) Read(off, n uint32) ([]byte, bool) {
	if uint64(off)+uint64(n) > uint64(len(m.b)) {
		return nil, false
	}
	return m.b[off : off+n], true
}

// Write copies v to b at off.
func (m stubMem) Write(off uint32, v []byte) bool {
	if uint64(off)+uint64(len(v)) > uint64(len(m.b)) {
		return false
	}
	copy(m.b[off:], v)
	return true
}

// WriteUint32Le writes v little-endian at off.
func (m stubMem) WriteUint32Le(off, v uint32) bool {
	var w [4]byte
	binary.LittleEndian.PutUint32(w[:], v)
	return m.Write(off, w[:])
}

// stubMod is a module naming a node, with memory mem: the handlers resolve
// their node by module name (Sim.node) and call nothing else of api.Module
// but Memory.
type stubMod struct {
	api.Module         // nil: only Name and Memory are called
	name       string  // the node's trace name (Sim.byName)
	mem        stubMem // returned by Memory
}

// Name is the node's name.
func (m stubMod) Name() string { return m.name }

// Memory is mem.
func (m stubMod) Memory() api.Memory { return m.mem }
