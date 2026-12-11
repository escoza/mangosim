package host

import (
	"encoding/binary"
	"maps"
	"strings"
	"testing"
)

// pclnImage is one memory page holding a function table at h for funcs,
// laid out as the linker does (functab.go): header, funcnametab (with the
// inlined-callee names first, which no _func names), cutab, filetab, pctab,
// then functab and the _funcs. Function i's entryoff is i+1. It returns the
// page and the offset of the functab from h.
func pclnImage(h int, funcs, inlined []string) ([]byte, int) {
	mem := make([]byte, 65536)
	le := binary.LittleEndian
	le.PutUint32(mem[h:], pclnMagic)
	mem[h+6], mem[h+7] = pclnMinLC, pclnPtrSize
	le.PutUint64(mem[h+8:], uint64(len(funcs)))
	le.PutUint64(mem[h+16:], 1)
	off := pcHeaderSize
	nameTab := off
	nameOff := map[string]int{}
	for _, n := range append(append([]string{}, inlined...), funcs...) {
		nameOff[n] = off - nameTab
		off += copy(mem[h+off:], n) + 1
	}
	tabs := []int{nameTab}
	for range 3 { // cutab, filetab, pctab: 4 nonzero bytes each
		tabs = append(tabs, off)
		copy(mem[h+off:], "\x01\x02\x03\x04")
		off += 4
	}
	off = (off + 7) &^ 7
	ftab := off
	tabs = append(tabs, ftab)
	for i, o := range tabs {
		le.PutUint64(mem[h+pcHeaderOffs+8*i:], uint64(o))
	}
	f := 8*len(funcs) + 8
	for i, n := range funcs {
		le.PutUint32(mem[h+ftab+8*i:], uint32(i+1))
		le.PutUint32(mem[h+ftab+8*i+4:], uint32(f))
		le.PutUint32(mem[h+ftab+f:], uint32(i+1))
		le.PutUint32(mem[h+ftab+f+4:], uint32(nameOff[n]))
		f += 16
	}
	le.PutUint32(mem[h+ftab+8*len(funcs):], uint32(len(funcs)+1))
	return mem, ftab
}

var pclnFuncs = []string{"runtime.main", "p.TestA", "p_test.TestB", "p.(*T).M", "p.TestA.func1"}

// pclnModule is a wasm module with one memory page whose one data segment
// is mem[from:to] at from.
func pclnModule(mem []byte, from, to int) []byte {
	w := append(wasmHeader(), buildSec(5, memOnePage)...)
	return append(w, buildSec(11, append(uleb(1), dataSeg(uint32(from), mem[from:to])...))...)
}

// TestFuncTableNames: the names of the functab walk, in table order, never
// the inlined-only names funcnametab also holds, from a module whose data
// segments hold the table.
func TestFuncTableNames(t *testing.T) {
	mem, _ := pclnImage(0x100, pclnFuncs, []string{"p.TestInlined"})
	got, err := FuncTableNames(pclnModule(mem, 0x100, 0x1000))
	if err != nil || strings.Join(got, ",") != strings.Join(pclnFuncs, ",") {
		t.Fatalf("FuncTableNames = %q, %v; want %q", got, err, pclnFuncs)
	}
	// An int64 -15 (the magic, then 0xff pad bytes) or an unaligned magic
	// elsewhere in data is no header.
	binary.LittleEndian.PutUint64(mem[0x40:], uint64(1<<64-15))
	binary.LittleEndian.PutUint32(mem[0x84:], pclnMagic)
	copy(mem[0x88:], "\x01\x08\x01")
	if got, err := funcTableNames(mem); err != nil || len(got) != len(pclnFuncs) {
		t.Errorf("with a -15 and an unaligned magic in data: %q, %v; want the %d names", got, err, len(pclnFuncs))
	}
	for _, c := range []struct {
		name string
		wasm []byte
		want string
	}{
		{"empty", nil, "0 bytes do not start with a wasm header"},
		{"magic only", []byte("\x00asm"), "4 bytes do not start with a wasm header"},
		{"7 bytes", []byte("\x00asm\x01\x00\x00"), "7 bytes do not start with a wasm header"},
		{"8 bytes, bad magic", []byte("\x00asn\x01\x00\x00\x00"), "8 bytes do not start with a wasm header"},
		{"8 bytes, header only", wasmHeader(), "no data section"},
		{"no data section", append(wasmHeader(), buildSec(5, memOnePage)...), "no data section"},
		{"segment beyond memory", pclnModule(append(mem, make([]byte, 16)...), 0x100, 65536+8), "beyond initial memory"},
		{"data without a table", pclnModule(make([]byte, 64), 0, 64), "0 valid headers"},
	} {
		if got, err := FuncTableNames(c.wasm); err == nil || !strings.Contains(err.Error(), c.want) || got != nil {
			t.Errorf("%s: FuncTableNames = %q, %v; want an error with %q", c.name, got, err, c.want)
		}
	}
}

// TestFuncTableCorrupt: a header that is not one, two headers, or any
// offset, functab entry or name outside memory is an error, never a partial
// list. Each bound has rows on both sides of it.
func TestFuncTableCorrupt(t *testing.T) {
	const h = 0x100
	le := binary.LittleEndian
	n := uint64(len(pclnFuncs))
	_, ftab := pclnImage(h, pclnFuncs, nil)
	fat := func(i int) int { // _func i
		return h + ftab + 8*len(pclnFuncs) + 8 + 16*i
	}
	for _, c := range []struct {
		name string
		edit func(mem []byte)
		want string // "" = no error
	}{
		{"as built", func([]byte) {}, ""},
		{"bad magic", func(m []byte) { m[h] ^= 1 }, "0 valid headers"},
		{"ptrSize 4", func(m []byte) { m[h+7] = 4 }, "ptrSize 4"},
		{"minLC 2", func(m []byte) { m[h+6] = 2 }, "minLC 2"},
		{"pad byte set", func(m []byte) { m[h+5] = 1 }, "pad bytes"},
		{"nfunc 0", func(m []byte) { le.PutUint64(m[h+8:], 0) }, "nfunc 0"},
		{"two headers", func(m []byte) { copy(m[0x8000:], m[h:h+0x1000]) }, "2 valid headers"},
		{"header unaligned", func(m []byte) { copy(m[h+4:], m[h:h+0x1000]); clear(m[h : h+4]) }, "0 valid headers"},
		{"funcnametab offset in the header", func(m []byte) { le.PutUint64(m[h+32:], pcHeaderSize-1) }, "funcnametab offset"},
		{"cutab offset at header end", func(m []byte) { le.PutUint64(m[h+40:], pcHeaderSize) }, ""},
		{"filetab offset at the last byte", func(m []byte) { le.PutUint64(m[h+48:], 65536-h-1) }, ""},
		{"pctab offset at memory end", func(m []byte) { le.PutUint64(m[h+56:], 65536-h) }, "pctab offset"},
		{"functab offset past memory", func(m []byte) { le.PutUint64(m[h+64:], 1<<40) }, "functab offset"},
		{"nfunc fills memory", func(m []byte) { le.PutUint64(m[h+8:], (65536-uint64(h+ftab)-4)/8) }, "entryOff"},
		{"functab end entry ends at memory end", func(m []byte) {
			le.PutUint64(m[h+64:], uint64(ftab+4))
			le.PutUint64(m[h+8:], (65536-uint64(h+ftab)-8)/8)
		}, "function 0: _func entryOff"},
		{"nfunc one past memory", func(m []byte) { le.PutUint64(m[h+8:], (65536-uint64(h+ftab)-4)/8+1) }, "runs past"},
		{"nfunc overflows", func(m []byte) { le.PutUint64(m[h+8:], 1<<62) }, "runs past"},
		{"_func at memory end", func(m []byte) { le.PutUint32(m[h+ftab+4:], uint32(65536-h-ftab-8)) }, "entryOff"},
		{"_func one past memory end", func(m []byte) { le.PutUint32(m[h+ftab+4:], uint32(65536-h-ftab-7)) }, "_func at"},
		{"entryOff differs", func(m []byte) { m[fat(1)]++ }, "entryOff"},
		{"last entryOff differs", func(m []byte) { m[fat(int(n)-1)]++ }, "function 4: _func entryOff"},
		{"nameOff negative", func(m []byte) { le.PutUint32(m[fat(0)+4:], 1<<31) }, "nameOff"},
		// nameOff {-1, 0, +1}: -1 is the header's last byte, a zero, so
		// only the sign check names the nameOff (review 3379 B5).
		{"nameOff -1", func(m []byte) { le.PutUint32(m[fat(0)+4:], 1<<32-1) }, "function 0: nameOff -1"},
		{"nameOff 0", func(m []byte) { le.PutUint32(m[fat(1)+4:], 0) }, ""},
		{"nameOff 1", func(m []byte) { le.PutUint32(m[fat(1)+4:], 1) }, ""},
		{"nameOff one past memory end", func(m []byte) { le.PutUint32(m[fat(0)+4:], uint32(65536-h-pcHeaderSize+1)) }, "nameOff"},
		{"second header in memory's last 72 bytes", func(m []byte) { copy(m[65536-pcHeaderSize:], m[h:h+pcHeaderSize]) }, "2 valid headers"},
		{"nameOff at memory end", func(m []byte) { le.PutUint32(m[fat(0)+4:], uint32(65536-h-pcHeaderSize)) }, "nameOff"},
		{"nameOff at the last byte", func(m []byte) { m[65535] = 'x'; le.PutUint32(m[fat(0)+4:], uint32(65536-h-pcHeaderSize-1)) }, "not NUL-terminated"},
		{"empty name", func(m []byte) { le.PutUint32(m[fat(2)+4:], uint32(len("runtime.main"))) }, "function 2: name"},
	} {
		mem, _ := pclnImage(h, pclnFuncs, nil)
		c.edit(mem)
		got, err := funcTableNames(mem)
		switch {
		case c.want == "" && (err != nil || len(got) != len(pclnFuncs)):
			t.Errorf("%s: %q, %v; want the %d names", c.name, got, err, len(pclnFuncs))
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || got != nil):
			t.Errorf("%s: %q, %v; want an error with %q", c.name, got, err, c.want)
		}
	}
}

// TestFuncTableRegistered verifies static {Name string, F *funcval} detection
// in initial memory, including dual pkg/pkg_test names, helpers with or
// without funcvals, exact memory-end boundaries, overflow guards, and errors.
func TestFuncTableRegistered(t *testing.T) {
	funcs := []string{
		"runtime.main",
		"p.TestA",
		"p_test.TestLongerName",
		"p.TestHelper",
		"p.TestHelperAddr",
		"p.TestSame",
		"p_test.TestSame",
		"p.TestEnd",
		"p.TestZeroEntry",
	}
	// pclnImage assigns entryOff = i+1, so PC = uint64(i+1) << 16.
	mem, ftab := pclnImage(0x100, funcs, nil)
	le := binary.LittleEndian
	// Set p.TestZeroEntry (idx 8) entryOff to 0 in both functab and _func so a
	// zeroed funcval slot cannot match.
	const zeroIdx = 8
	le.PutUint32(mem[0x100+ftab+8*zeroIdx:], 0)
	zeroFuncOff := le.Uint32(mem[0x100+ftab+8*zeroIdx+4:])
	le.PutUint32(mem[0x100+ftab+int(zeroFuncOff):], 0)

	putStr := func(off int, s string) uint64 {
		copy(mem[off:], s)
		return uint64(off)
	}
	putFV := func(off int, funcIdx int) uint64 {
		le.PutUint64(mem[off:], uint64(funcIdx+1)<<16)
		return uint64(off)
	}
	putEntry := func(off int, strPtr, strLen, fvPtr uint64) {
		le.PutUint64(mem[off:], strPtr)
		le.PutUint64(mem[off+8:], strLen)
		le.PutUint64(mem[off+16:], fvPtr)
	}

	// Valid entries: p.TestA (idx 1), p_test.TestLongerName (idx 2), p_test.TestSame (idx 6).
	putEntry(0x2000, putStr(0x3000, "TestA"), 5, putFV(0x4000, 1))
	putEntry(0x2018, putStr(0x3010, "TestLongerName"), 14, putFV(0x4008, 2))
	putEntry(0x2030, putStr(0x3030, "TestSame"), 8, putFV(0x4010, 6))

	// Valid entry at exact end boundaries: entry at len-24, fv at len-32, str at len-39.
	strEnd := len(mem) - 39
	fvEnd := len(mem) - 32
	entEnd := len(mem) - 24
	putEntry(entEnd, putStr(strEnd, "TestEnd"), 7, putFV(fvEnd, 7))

	// Helper with a funcval in memory but no {Name, F} entry must not match.
	_ = putFV(0x4018, 4)

	// Malformed entries targeting p.TestHelper (idx 3) and p.TestHelperAddr (idx 4) must not match.
	fvHelper := putFV(0x4020, 3)
	fvUnaligned := putFV(0x402c, 3) // valid PC at an unaligned offset (4-byte, not 8-byte)
	strHelper := putStr(0x3050, "TestHelper")
	strWrong := putStr(0x3070, "TestHelpeX")
	putEntry(0x2100, strHelper, 10, 0)                               // nil funcval
	putEntry(0x2118, strHelper, 10, fvUnaligned)                     // unaligned funcval holding valid PC
	putEntry(0x2130, strHelper, 10, uint64(len(mem))-7)              // funcval past end
	putEntry(0x2148, strHelper, 10, ^uint64(0)-7)                    // funcval uint64 overflow
	putEntry(0x2160, strWrong, 10, fvHelper)                         // wrong string bytes
	putEntry(0x2178, strHelper, 9, fvHelper)                         // wrong string length
	putEntry(0x2190, uint64(len(mem))-9, 10, fvHelper)               // string past end
	putEntry(0x21a8, ^uint64(0), 10, fvHelper)                       // string uint64 overflow
	putEntry(0x21c0, putStr(0x3090, "TestHelperAddr"), 14, fvHelper) // mismatched funcval PC
	putEntry(0x21d8, putStr(0x30b0, "TestZeroEntry"), 13, 0x4080)    // zero entryOff pointing to zeroed memory

	shortName := func(sym string) (string, bool) {
		for _, pfx := range []string{"p.", "p_test."} {
			if name, ok := strings.CutPrefix(sym, pfx); ok {
				return name, true
			}
		}
		return "", false
	}

	got, err := FuncTableRegistered(pclnModule(mem, 0x100, len(mem)), shortName)
	if err != nil {
		t.Fatalf("FuncTableRegistered: %v", err)
	}
	want := map[string]bool{
		"TestA":          true,
		"TestLongerName": true,
		"TestSame":       true,
		"TestEnd":        true,
	}
	if !maps.Equal(got, want) {
		t.Errorf("FuncTableRegistered = %v, want %v", got, want)
	}

	// Empty candidate selection returns nil, nil.
	none, err := funcTableRegistered(mem, func(string) (string, bool) { return "", false })
	if err != nil || len(none) != 0 {
		t.Errorf("empty shortName = %v, %v; want empty, nil", none, err)
	}

	// Bad wasm input fails closed with an error.
	if _, err := FuncTableRegistered([]byte("bad"), shortName); err == nil {
		t.Error("FuncTableRegistered(bad) = nil err, want error")
	}
}
