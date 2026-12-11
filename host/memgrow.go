package host

import (
	"bytes"
	"fmt"

	"github.com/tetratelabs/wazero/api"
)

// The memory.grow watch: how a refused grow of a Go guest is recorded at any
// cap, the default 4 GiB one included (memcap.go records only the grows the
// allocator sees).
//
// A Go module declares no memory maximum, so wazero gives it Max = 65536
// pages and MemoryInstance.Grow refuses newPages > Max before it calls the
// allocator: at the default cap capMem.Reallocate never sees the grow that
// fails. The Go runtime grows memory in one place, runtime.growMemory
// (src/runtime/sys_wasm.s), whose body the compiler emits as goGrowBody.
// watchGrow moves that body into a new function at the end of the module,
// with one check added after the memory.grow: a result of -1 sets the new
// global growRefusedExport to 1. runtime.growMemory becomes a call of it,
// padded with nops to its old size, so no other function body moves (the
// DWARF line table keys on code section offsets) and no function index
// shifts. node.exited reads the global and marks the incarnation
// (node.memCapHit).
//
// The record is exact. memory.grow returns -1 only when the grow is refused,
// and for a module with no declared maximum wazero refuses only past the
// bound: newPages > 65536, a delta of 2^31 pages or more, or the allocator's
// size > cap (capMem.Reallocate; wazero has no other failure, and a host out
// of memory panics in make instead). So the global is set if and only if the
// guest asked memory.grow for more than the simulator's linear memory limit.
// A module watchGrow cannot rewrite (a declared maximum, no exact match of
// goGrowBody, an imported global, a padded function or code section count, a
// function count whose LEB would change length) runs unchanged: its refused
// grows go unrecorded, as before, and the run keeps the fail its exit gives
// (never a pass or an inconclusive).

// growRefusedExport is the export name of the global the watched
// runtime.growMemory sets to 1 when memory.grow returns -1.
const growRefusedExport = "mangosim.memgrow_refused"

// goGrowBody is the code section body of runtime.growMemory as the Go
// compiler emits it (go1.24 to go1.27): one i32 local, then
// local.set 1 (global.get 0 = SP); i32.store offset=16 (memory.grow
// (i32.load offset=8)) on local 1; SP += 8; return 0.
var goGrowBody = []byte{
	0x01, 0x01, 0x7f, // locals: 1 x i32
	0x23, 0x00, 0x21, 0x01, // global.get 0 (SP); local.set 1
	0x20, 0x01, 0x20, 0x01, 0x28, 0x02, 0x08, // local.get 1; local.get 1; i32.load offset=8 (pages)
	0x40, 0x00, // memory.grow 0
	0x36, 0x02, 0x10, // i32.store offset=16 (ret)
	0x20, 0x01, 0x41, 0x08, 0x6a, 0x22, 0x01, 0x24, 0x00, // SP = local 1 + 8
	0x41, 0x00, 0x0f, 0x00, 0x0b, // return 0; unreachable; end
}

// goGrowSplit is the offset in goGrowBody just past the i32.store of the
// grow's result, where the watch's check goes.
const goGrowSplit = 19

// watchGrow returns wasm with runtime.growMemory watched (see above), or
// wasm itself, unchanged, when the module does not fit the rewrite, and the
// number of functions it appended: the output's function count less the
// input's (funcCount), so 1 or 0. The Fast rewrite needs it: the appended
// function has no Go function table entry (locateGoFuncs).
func watchGrow(wasm []byte) (out []byte, added uint64) {
	out, err := watchGrowErr(wasm)
	if err != nil {
		return wasm, 0
	}
	n0, err0 := funcCount(wasm)
	n1, err1 := funcCount(out)
	if err0 != nil || err1 != nil || n1 < n0 {
		return wasm, 0 // not reached: watchGrowErr read both counts
	}
	return out, n1 - n0
}

// funcCount is the count of wasm's function section (the last one; 0 when
// it has none).
func funcCount(wasm []byte) (uint64, error) {
	var n uint64
	for p := 8; p < len(wasm); {
		id := wasm[p]
		p++
		sz, err := readULEB(wasm, &p)
		if err != nil || sz > uint64(len(wasm)-p) {
			return 0, fmt.Errorf("section %d: bad size", id)
		}
		if id == 3 {
			q := p
			if n, err = readULEB(wasm[:p+int(sz)], &q); err != nil {
				return 0, fmt.Errorf("function section: count: %w", err)
			}
		}
		p += int(sz)
	}
	return n, nil
}

// watchGrowErr is watchGrow with the reason a module does not fit.
func watchGrowErr(wasm []byte) ([]byte, error) {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte("\x00asm")) {
		return nil, fmt.Errorf("not a wasm module")
	}
	var secs []wasmSection
	at := map[byte]int{} // section id -> index in secs, for the ones the rewrite edits
	for p := 8; p < len(wasm); {
		id := wasm[p]
		p++
		n, err := readULEB(wasm, &p)
		if err != nil || n > uint64(len(wasm)-p) {
			return nil, fmt.Errorf("section %d: bad size", id)
		}
		if _, dup := at[id]; dup && id != 0 {
			return nil, fmt.Errorf("section %d twice", id)
		}
		if id != 0 {
			at[id] = len(secs)
		}
		secs = append(secs, wasmSection{id, wasm[p : p+int(n)]})
		p += int(n)
	}
	for _, id := range []byte{3, 5, 6, 7, 10} {
		if _, ok := at[id]; !ok {
			return nil, fmt.Errorf("no section %d", id)
		}
	}
	var nimp, nimpG uint32
	if imp, ok := at[2]; ok {
		var err error
		if nimp, nimpG, _, err = scanImportSection(secs[imp].payload, false); err != nil || nimpG != 0 {
			return nil, fmt.Errorf("imports: %d globals, %v", nimpG, err)
		}
	}
	if mem := secs[at[5]].payload; len(mem) < 2 || mem[0] != 1 || mem[1] != 0 {
		return nil, fmt.Errorf("memory section %x: want one memory with no maximum", mem)
	}
	// The code section: find the one body equal to goGrowBody.
	code := secs[at[10]].payload
	q := 0
	nfn, err := readULEB(code, &q)
	if err != nil {
		return nil, err
	}
	if q != len(appendULEB(nil, nfn)) {
		return nil, fmt.Errorf("code section: function count %d is a padded LEB", nfn)
	}
	grow, growI := -1, uint64(0) // the body's offset in code, and its index
	for i := uint64(0); i < nfn; i++ {
		sz, err := readULEB(code, &q)
		if err != nil || sz > uint64(len(code)-q) {
			return nil, fmt.Errorf("code body %d: bad size", i)
		}
		if bytes.Equal(code[q:q+int(sz)], goGrowBody) {
			if grow >= 0 {
				return nil, fmt.Errorf("two runtime.growMemory bodies (%d, %d)", grow, i)
			}
			grow, growI = q, i
		}
		q += int(sz)
	}
	if grow < 0 {
		return nil, fmt.Errorf("no runtime.growMemory body")
	}
	if len(appendULEB(nil, nfn)) != len(appendULEB(nil, nfn+1)) {
		return nil, fmt.Errorf("function count %d: its LEB would grow", nfn)
	}
	// The function section: the new function gets growMemory's type.
	fsec := secs[at[3]].payload
	q = 0
	if n, err := readULEB(fsec, &q); err != nil || n != nfn {
		return nil, fmt.Errorf("function section count %d, code section %d", n, nfn)
	}
	if q != len(appendULEB(nil, nfn)) {
		return nil, fmt.Errorf("function section: function count %d is a padded LEB", nfn)
	}
	var growType uint64
	for i := uint64(0); i <= growI; i++ {
		if growType, err = readULEB(fsec, &q); err != nil {
			return nil, err
		}
	}
	idx := uint64(nimp) + nfn // the new function's index
	newFsec := appendULEB(nil, nfn+1)
	newFsec = append(newFsec, fsec[len(appendULEB(nil, nfn)):]...)
	newFsec = appendULEB(newFsec, growType)
	// The global section: one mutable i32 = 0.
	gsec := secs[at[6]].payload
	q = 0
	ng, err := readULEB(gsec, &q)
	if err != nil {
		return nil, err
	}
	newGsec := appendULEB(nil, ng+1)
	newGsec = append(newGsec, gsec[q:]...)
	newGsec = append(newGsec, 0x7f, 0x01, 0x41, 0x00, 0x0b)
	// The export section: the global, by name.
	esec := secs[at[7]].payload
	q = 0
	ne, err := readULEB(esec, &q)
	if err != nil {
		return nil, err
	}
	newEsec := appendULEB(nil, ne+1)
	newEsec = append(newEsec, esec[q:]...)
	newEsec = appendULEB(newEsec, uint64(len(growRefusedExport)))
	newEsec = append(newEsec, growRefusedExport...)
	newEsec = append(newEsec, 3)
	newEsec = appendULEB(newEsec, ng)
	// The code section: growMemory calls the new function, padded with
	// nops to its old size; the new function is the old body plus the check.
	stub := []byte{0x00, 0x20, 0x00, 0x10} // no locals; local.get 0 (PC_B); call
	stub = appendULEB(stub, idx)
	if len(stub)+1 > len(goGrowBody) {
		return nil, fmt.Errorf("function index %d too long for the stub", idx)
	}
	stub = append(stub, bytes.Repeat([]byte{0x01}, len(goGrowBody)-len(stub)-1)...) // nop
	stub = append(stub, 0x0b)
	check := []byte{0x20, 0x01, 0x28, 0x02, 0x10, 0x41, 0x7f, 0x46, 0x04, 0x40, 0x41, 0x01, 0x24} // i32.load offset=16 (ret) == -1: global = 1
	check = appendULEB(check, ng)
	check = append(check, 0x0b)
	body := append(append(append([]byte(nil), goGrowBody[:goGrowSplit]...), check...), goGrowBody[goGrowSplit:]...)
	newCode := appendULEB(nil, nfn+1)
	newCode = append(newCode, code[len(appendULEB(nil, nfn)):grow]...)
	newCode = append(newCode, stub...)
	newCode = append(newCode, code[grow+len(goGrowBody):]...)
	newCode = appendULEB(newCode, uint64(len(body)))
	newCode = append(newCode, body...)
	secs[at[3]].payload, secs[at[6]].payload = newFsec, newGsec
	secs[at[7]].payload, secs[at[10]].payload = newEsec, newCode
	out := append([]byte(nil), wasm[:8]...)
	for _, s := range secs {
		out = append(out, s.id)
		out = appendULEB(out, uint64(len(s.payload)))
		out = append(out, s.payload...)
	}
	return out, nil
}

// growRefused reports whether mod's watched runtime.growMemory saw a
// memory.grow refused (false for a module watchGrow left unchanged).
func growRefused(mod api.Module) bool {
	g := mod.ExportedGlobal(growRefusedExport)
	return g != nil && g.Get() != 0
}
