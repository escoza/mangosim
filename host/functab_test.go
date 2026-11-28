package host

import (
	"encoding/binary"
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
