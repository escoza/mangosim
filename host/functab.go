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
	mem, err := buildInitImage(scan, info.minPages)
	if err != nil {
		return nil, err
	}
	return funcTableNames(mem)
}

// funcTableNames reads the function table from mem, a module's initial
// memory: exactly one pcHeader (pcHeaderAt), whose table must lie in mem.
func funcTableNames(mem []byte) ([]string, error) {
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
			return nil, fmt.Errorf("no Go function table (pclntab) in the module's data: %v", why)
		}
		return nil, fmt.Errorf("no Go function table (pclntab) in the module's data: %d valid headers, want 1", len(hdrs))
	}
	return walkFuncTable(mem, hdrs[0])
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

// walkFuncTable reads the names of the header at h's nfunc functions, with
// every offset checked to lie in mem.
func walkFuncTable(mem []byte, h int) ([]string, error) {
	end := uint64(len(mem))
	at := func(i int) uint64 { return binary.LittleEndian.Uint64(mem[h+pcHeaderOffs+8*i:]) }
	for i, name := range []string{"funcnametab", "cutab", "filetab", "pctab", "functab"} {
		if off := at(i); off < pcHeaderSize || off >= end-uint64(h) {
			return nil, fmt.Errorf("header at %#x: %s offset %#x outside the header's %#x bytes of memory", h, name, off, end-uint64(h))
		}
	}
	nameTab, ftab := uint64(h)+at(0), uint64(h)+at(4)
	nfunc := binary.LittleEndian.Uint64(mem[h+8:])
	if nfunc > (end-ftab)/8 || ftab+8*nfunc+4 > end {
		return nil, fmt.Errorf("header at %#x: functab of %d functions at %#x runs past memory's %#x bytes", h, nfunc, ftab, end)
	}
	names := make([]string, 0, nfunc)
	for i := uint64(0); i < nfunc; i++ {
		entry := binary.LittleEndian.Uint32(mem[ftab+8*i:])
		f := ftab + uint64(binary.LittleEndian.Uint32(mem[ftab+8*i+4:]))
		if f+funcHeaderSize > end {
			return nil, fmt.Errorf("function %d: _func at %#x runs past memory's %#x bytes", i, f, end)
		}
		if e := binary.LittleEndian.Uint32(mem[f:]); e != entry {
			return nil, fmt.Errorf("function %d: _func entryOff %#x, functab says %#x", i, e, entry)
		}
		nameOff := int32(binary.LittleEndian.Uint32(mem[f+4:]))
		if nameOff < 0 || nameTab+uint64(nameOff) >= end {
			return nil, fmt.Errorf("function %d: nameOff %d outside memory", i, nameOff)
		}
		s := mem[nameTab+uint64(nameOff):]
		n := bytes.IndexByte(s, 0)
		if n <= 0 {
			return nil, fmt.Errorf("function %d: name at %#x is empty or not NUL-terminated", i, nameTab+uint64(nameOff))
		}
		names = append(names, string(s[:n]))
	}
	return names, nil
}
