package host

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// The Go runtime's function table (pclntab) as the go1.20+ linker writes it
// for wasm (little endian, pointer size 8). The table is data, so it is in
// the module's data segments whatever the build flags: `go test -exec`
// links with -s -w (no wasm name section), `go test -c` without.
//
//   - pcHeader (go1.27.3 runtime/symtab.go:376; cmd/link/internal/ld/pcln.go:254
//     generatePCHeader, size 8+8*PtrSize, aligned to PtrSize): magic uint32 at
//     0 (internal/abi/symtab.go:25 Go120PCLnTabMagic), pad1, pad2 = 0 at 4, 5,
//     minLC at 6 (cmd/internal/sys/arch.go:265: 1 on wasm), ptrSize at 7, then
//     the words nfunc, nfiles, an unused word, and the offsets from the header
//     of funcnametab, cutab, filetab, pctab and functab (the runtime's
//     pclntable).
//   - functab (runtime/symtab.go:579; pcln.go:796 writePCToFunc): nfunc
//     {entryoff, funcoff uint32} pairs and one end entryoff; funcoff is the
//     offset of the function's _func from functab.
//   - _func (runtime/runtime2.go:1074; pcln.go:817 writeFuncs): entryOff
//     uint32, the same as its functab entry, then nameOff int32, the offset of
//     its NUL-terminated name in funcnametab (runtime/symtab.go:761).
//
// funcnametab also holds the names of inlined callees (pcln.go:292
// walkFuncs), which are no function of the binary: only the functab walk
// names the functions.
//
// Two readers: FuncTableNames (exec lists the tests of a stripped binary)
// and locateGoFuncs (the Fast rewrite finds its two functions, wasmrw.go).
// On wasm a function's entryOff is its PC_F (cmd/link/internal/wasm/asm.go:
// PC_F = 0x1000 + defined function index, goFuncValueOffset), and the table
// has one entry per defined wasm function in index order, so
//
//	wasm function index = entryOff - 0x1000 + imported functions.
//
// locateGoFuncs checks that shape whole before it trusts it.
const (
	pclnMagic      = 0xfffffff1 // Go120PCLnTabMagic
	pclnPtrSize    = 8
	pclnMinLC      = 1
	pcHeaderSize   = 8 + 8*pclnPtrSize
	pcHeaderOffs   = 32 // funcnameOffset; then cuOffset, filetabOffset, pctabOffset, pclnOffset
	funcHeaderSize = 8  // _func.entryOff, _func.nameOff
)

// FuncTableNames is the name of every function in the Go function table of
// a Go wasip1 module, in table order: the symbol names, unmangled
// ("example.com/p.TestA", "example.com/p.(*T).M"). The table is found in the
// module's initial memory by its header; a module with no valid header, more
// than one, or a table that does not fit in memory is an error, so a caller
// fails closed.
func FuncTableNames(wasm []byte) ([]string, error) {
	mem, err := funcTableMem(wasm)
	if err != nil {
		return nil, err
	}
	return funcTableNames(mem)
}

// FuncTableRegistered reports which functions in wasm's Go function table that
// shortName maps to a non-empty test name are statically registered in the
// module's initial memory in Go's testing registration table layout: an
// 8-byte-aligned {Name string, F *funcval} entry (shared by
// testing.InternalTest, InternalFuzzTarget, and InternalExample) where Name
// equals the mapped short name and *F holds the function's Go wasm PC
// (entryOff << 16). Non-test helpers and compile-only Examples have no such
// registration entry even when present in pclntab.
func FuncTableRegistered(wasm []byte, shortName func(sym string) (string, bool)) (map[string]bool, error) {
	mem, err := funcTableMem(wasm)
	if err != nil {
		return nil, err
	}
	return funcTableRegistered(mem, shortName)
}

// funcTableMem decodes wasm's data segments into its initial linear memory
// image, failing closed on any non-wasm input or missing/corrupt data section.
func funcTableMem(wasm []byte) ([]byte, error) {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte("\x00asm")) {
		// Not the words of exec's non-wasm refusal (errNotWasm): a file
		// with the 4-byte magic passes that refusal and fails here.
		return nil, fmt.Errorf("no Go function table: %d bytes do not start with a wasm header (\\0asm and a version)", len(wasm))
	}
	info := &wasmInfo{funcIdx: map[string]uint32{}}
	scan, err := scanSections(wasm, info)
	if err != nil {
		return nil, err
	}
	if scan.dataSec == nil {
		return nil, errors.New("no Go function table: the module has no data section")
	}
	return buildInitImage(scan, info.minPages)
}

// funcTableNames reads the function table from mem, a module's initial
// memory: exactly one pcHeader (pcHeaderAt), whose table must lie in mem.
func funcTableNames(mem []byte) ([]string, error) {
	h, err := findPCHeader(mem)
	if err != nil {
		return nil, err
	}
	var names []string
	err = walkFuncTable(mem, h, func(name string, _ uint64) {
		names = append(names, name)
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

// funcTableRegistered resolves candidate functions from pclntab in mem via
// shortName and scans mem for static {Name string, F *funcval} registrations.
func funcTableRegistered(mem []byte, shortName func(sym string) (string, bool)) (map[string]bool, error) {
	h, err := findPCHeader(mem)
	if err != nil {
		return nil, err
	}
	candPC := map[uint64]string{}
	var minLen, maxLen uint64
	err = walkFuncTable(mem, h, func(sym string, f uint64) {
		name, ok := shortName(sym)
		if !ok || name == "" {
			return
		}
		entry := uint64(binary.LittleEndian.Uint32(mem[f:]))
		if entry == 0 {
			return
		}
		candPC[entry<<16] = name
		n := uint64(len(name))
		if minLen == 0 || n < minLen {
			minLen = n
		}
		if n > maxLen {
			maxLen = n
		}
	})
	if err != nil {
		return nil, err
	}
	if len(candPC) == 0 {
		return nil, nil
	}
	return findRegisteredFuncs(mem, candPC, minLen, maxLen), nil
}

// findRegisteredFuncs scans mem at 8-byte alignment for 24-byte
// {Name.ptr, Name.len, F} triples matching candPC (pc -> short name), where F
// points to an 8-byte-aligned funcval holding pc and
// mem[Name.ptr:Name.ptr+Name.len] equals candPC[pc].
func findRegisteredFuncs(mem []byte, candPC map[uint64]string, minLen, maxLen uint64) map[string]bool {
	reg := map[string]bool{}
	memLen := uint64(len(mem))
	for off := uint64(0); off+24 <= memLen; off += 8 {
		strLen := binary.LittleEndian.Uint64(mem[off+8:])
		if strLen < minLen || strLen > maxLen {
			continue
		}
		fvPtr := binary.LittleEndian.Uint64(mem[off+16:])
		if fvPtr == 0 || fvPtr&7 != 0 || fvPtr > memLen || memLen-fvPtr < 8 {
			continue
		}
		name, ok := candPC[binary.LittleEndian.Uint64(mem[fvPtr:])]
		if !ok || uint64(len(name)) != strLen {
			continue
		}
		strPtr := binary.LittleEndian.Uint64(mem[off:])
		if strPtr > memLen || strLen > memLen-strPtr {
			continue
		}
		if string(mem[strPtr:strPtr+strLen]) == name {
			reg[name] = true
		}
	}
	return reg
}

// locateGoFuncs returns the wasm function indices of wasm_pc_f_loop and
// runtime.poll_oneoff from the Go function table in mem, a module's initial
// memory, for a module with numImports imported and numDefined defined
// functions, the last added of them appended by the host after the linker's
// (watchGrow), so with no table entry (the file comment's mapping). It
// fails, and the caller does not run Fast, unless the table is exactly that
// shape: one pcHeader, numDefined-added entries, entry i with entryOff
// goFuncValueOffset+i, and each of the two names on exactly one entry.
func locateGoFuncs(mem []byte, numImports uint32, numDefined, added uint64) (loop, poll uint32, err error) {
	h, err := findPCHeader(mem)
	if err != nil {
		return 0, 0, err
	}
	at := map[string]int64{"wasm_pc_f_loop": -1, "runtime.poll_oneoff": -1}
	var i uint64
	var bad error
	err = walkFuncTable(mem, h, func(name string, f uint64) {
		if e := binary.LittleEndian.Uint32(mem[f:]); bad == nil && uint64(e) != goFuncValueOffset+i {
			bad = fmt.Errorf("Go function table: function %d (%s) has entryOff %#x, want %#x (one entry per wasm function, in index order)", i, name, e, goFuncValueOffset+i)
		}
		if j, ok := at[name]; ok {
			if j >= 0 && bad == nil {
				bad = fmt.Errorf("Go function table: %s at functions %d and %d", name, j, i)
			}
			at[name] = int64(i)
		}
		i++
	})
	if err != nil {
		return 0, 0, err
	}
	if bad != nil {
		return 0, 0, bad
	}
	if i+added != numDefined {
		return 0, 0, fmt.Errorf("Go function table: %d functions, the module defines %d, %d of them added by the host", i, numDefined, added)
	}
	for _, name := range []string{"wasm_pc_f_loop", "runtime.poll_oneoff"} {
		if at[name] < 0 {
			return 0, 0, fmt.Errorf("Go function table: no %s (not a Go wasm module?)", name)
		}
	}
	return numImports + uint32(at["wasm_pc_f_loop"]), numImports + uint32(at["runtime.poll_oneoff"]), nil
}

// findPCHeader returns the offset in mem of its one pcHeader (pcHeaderAt),
// scanning every 8-byte-aligned offset: none or more than one is an error.
func findPCHeader(mem []byte) (int, error) {
	var hdrs []int
	var why error
	for h := 0; h+pcHeaderSize <= len(mem); h += pclnPtrSize {
		if err := pcHeaderAt(mem, h); err == nil {
			hdrs = append(hdrs, h)
		} else if why == nil && binary.LittleEndian.Uint32(mem[h:]) == pclnMagic {
			why = err
		}
	}
	if len(hdrs) != 1 {
		if len(hdrs) == 0 && why != nil {
			return 0, fmt.Errorf("no Go function table (pclntab) in the module's data: %v", why)
		}
		return 0, fmt.Errorf("no Go function table (pclntab) in the module's data: %d valid headers, want 1", len(hdrs))
	}
	return hdrs[0], nil
}

// pcHeaderAt is nil when mem[h:] starts a pcHeader: the magic, two zero pad
// bytes, minLC 1, ptrSize 8 and nfunc > 0.
func pcHeaderAt(mem []byte, h int) error {
	if binary.LittleEndian.Uint32(mem[h:]) != pclnMagic {
		return errors.New("bad magic")
	}
	if mem[h+4] != 0 || mem[h+5] != 0 {
		return fmt.Errorf("header at %#x: pad bytes %#x %#x, want 0", h, mem[h+4], mem[h+5])
	}
	if mem[h+6] != pclnMinLC || mem[h+7] != pclnPtrSize {
		return fmt.Errorf("header at %#x: minLC %d ptrSize %d, want %d %d", h, mem[h+6], mem[h+7], pclnMinLC, pclnPtrSize)
	}
	if binary.LittleEndian.Uint64(mem[h+8:]) == 0 {
		return fmt.Errorf("header at %#x: nfunc 0", h)
	}
	return nil
}

// walkFuncTable calls visit, in table order, with the name and the _func
// address in mem of each of the header at h's nfunc functions, with every
// offset checked to lie in mem. On an error visit may have seen a prefix of
// the table.
func walkFuncTable(mem []byte, h int, visit func(name string, f uint64)) error {
	end := uint64(len(mem))
	at := func(i int) uint64 { return binary.LittleEndian.Uint64(mem[h+pcHeaderOffs+8*i:]) }
	for i, name := range []string{"funcnametab", "cutab", "filetab", "pctab", "functab"} {
		if off := at(i); off < pcHeaderSize || off >= end-uint64(h) {
			return fmt.Errorf("header at %#x: %s offset %#x outside the header's %#x bytes of memory", h, name, off, end-uint64(h))
		}
	}
	nameTab, ftab := uint64(h)+at(0), uint64(h)+at(4)
	nfunc := binary.LittleEndian.Uint64(mem[h+8:])
	if nfunc > (end-ftab)/8 || ftab+8*nfunc+4 > end {
		return fmt.Errorf("header at %#x: functab of %d functions at %#x runs past memory's %#x bytes", h, nfunc, ftab, end)
	}
	for i := uint64(0); i < nfunc; i++ {
		entry := binary.LittleEndian.Uint32(mem[ftab+8*i:])
		f := ftab + uint64(binary.LittleEndian.Uint32(mem[ftab+8*i+4:]))
		if f+funcHeaderSize > end {
			return fmt.Errorf("function %d: _func at %#x runs past memory's %#x bytes", i, f, end)
		}
		if e := binary.LittleEndian.Uint32(mem[f:]); e != entry {
			return fmt.Errorf("function %d: _func entryOff %#x, functab says %#x", i, e, entry)
		}
		nameOff := int32(binary.LittleEndian.Uint32(mem[f+4:]))
		if nameOff < 0 || nameTab+uint64(nameOff) >= end {
			return fmt.Errorf("function %d: nameOff %d outside memory", i, nameOff)
		}
		s := mem[nameTab+uint64(nameOff):]
		n := bytes.IndexByte(s, 0)
		if n <= 0 {
			return fmt.Errorf("function %d: name at %#x is empty or not NUL-terminated", i, nameTab+uint64(nameOff))
		}
		visit(string(s[:n]), f)
	}
	return nil
}
