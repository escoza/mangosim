package host

// A minimal rewriter for Go wasip1 modules, used by the fast instantiation
// and snapshot paths (snapshot.go):
//
//   - The data section is removed. wazero applies Go's thousands of small
//     data segments one by one (about 7 ms per instance for the raft guest);
//     instead the host computes the initial memory image once and copies it
//     into each new instance (about 1 ms).
//   - Every global is exported as "mangosim.g<i>", and the internal function
//     wasm_pc_f_loop as "mangosim.pc_f_loop", so the host can read and set the
//     Go registers (SP, g, PAUSE, ...) and re-enter the Go scheduler loop of a
//     restored instance.
//
// The rewrite finds wasm_pc_f_loop and runtime.poll_oneoff in the Go
// function table (locateGoFuncs, functab.go), which is data and so in every
// build, never by the wasm name section, which `go test` strips (-s -w): a
// stripped and an unstripped build take one path.
//
// The code section is untouched, so the guest executes exactly the same
// instructions; only where the initial bytes of memory come from changes.

import (
	"bytes"
	"errors"
	"fmt"
)

type wasmInfo struct {
	stripped      []byte            // module without data section, with extra exports
	initImage     []byte            // memory contents after data segment init (length = min pages)
	minPages      uint32            // declared minimum memory
	nGlobals      int               // number of (module-defined) globals
	numImportFns  uint32            // imported functions (offset of defined function indices)
	funcIdx       map[string]uint32 // function index by name, from the wasm "name" custom section; the rewrite takes no index from it (only the tests' name-section oracle does)
	pcFPollOneoff uint64            // Go PC_F of the runtime.poll_oneoff wasmimport wrapper
	fixedSum      [32]byte          // Module.fixedSum of the module this rewrites, set only by (*Compiler).rewrite; zero from rewriteGoWasm alone, which compileGuest refuses
}

const goFuncValueOffset = 0x1000   // cmd/link/internal/wasm: PC_F = 0x1000 + defined function index
const maxWasmMemoryPages = 1 << 16 // wasm v1: a memory is at most 2^16 pages (4 GiB)

func readULEB(b []byte, p *int) (uint64, error) {
	var v uint64
	var s uint
	for {
		if *p >= len(b) {
			return 0, errors.New("leb128: eof")
		}
		c := b[*p]
		*p++
		v |= uint64(c&0x7f) << s
		if c < 0x80 {
			return v, nil
		}
		s += 7
	}
}

// readULEB32 reads an unsigned LEB128 that must fit a wasm u32: at most 5
// bytes, with the 5th in 0x0f. It keeps readULEB's eof message so callers
// that switch on strict see one error vocabulary.
func readULEB32(b []byte, p *int) (uint64, error) {
	var v uint32
	for i := 0; i < 5; i++ {
		if *p >= len(b) {
			return 0, errors.New("leb128: eof")
		}
		c := b[*p]
		*p++
		if i == 4 && c > 0x0f {
			return 0, errors.New("leb128: u32 carries bits past 32")
		}
		v |= uint32(c&0x7f) << (7 * i)
		if c < 0x80 {
			return uint64(v), nil
		}
	}
	return 0, errors.New("leb128: longer than 5 bytes")
}

func readSLEB(b []byte, p *int) (int64, error) {
	var v int64
	var s uint
	for {
		if *p >= len(b) {
			return 0, errors.New("leb128: eof")
		}
		c := b[*p]
		*p++
		v |= int64(c&0x7f) << s
		s += 7
		if c < 0x80 {
			if s < 64 && c&0x40 != 0 {
				v |= -1 << s
			}
			return v, nil
		}
	}
}

func appendULEB(b []byte, v uint64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, c|0x80)
		} else {
			return append(b, c)
		}
	}
}

func readName(b []byte, p *int) (string, error) {
	n, err := readULEB(b, p)
	if err != nil {
		return "", err
	}
	// n as uint64 only: int(n) or *p+n can wrap for a huge n (2^63+) and
	// pass the check into a negative slice bound.
	if n > uint64(len(b)-*p) {
		return "", fmt.Errorf("name: length %d runs past end (%d bytes left)", n, len(b)-*p)
	}
	s := string(b[*p : *p+int(n)])
	*p += int(n)
	return s, nil
}

func skipLimits(b []byte, p *int) (min uint64, err error) {
	if *p >= len(b) {
		return 0, errors.New("limits: eof")
	}
	flags := b[*p]
	*p++
	min, err = readULEB(b, p)
	if err != nil {
		return
	}
	if flags&1 != 0 {
		_, err = readULEB(b, p)
	}
	return
}

// skipConstExpr advances past a constant expression (terminated by 0x0b).
func skipConstExpr(b []byte, p *int) error {
	for *p < len(b) {
		op := b[*p]
		*p++
		switch op {
		case 0x0b:
			return nil
		case 0x41, 0x23: // i32.const, global.get
			if _, err := readSLEB(b, p); err != nil {
				return err
			}
		case 0x42: // i64.const
			if _, err := readSLEB(b, p); err != nil {
				return err
			}
		case 0x43:
			*p += 4
		case 0x44:
			*p += 8
		default:
			return fmt.Errorf("const expr: opcode %#x", op)
		}
	}
	return errors.New("const expr: eof")
}

// rewriteGoWasm parses a Go wasip1 module and returns the stripped module and
// what the snapshot code needs to know about it, with wasm_pc_f_loop and
// runtime.poll_oneoff located in the Go function table (tableFuncs). added
// is how many functions the host appended to the linker's module (watchGrow's
// count), which have no table entry.
func rewriteGoWasm(wasm []byte, added uint64) (*wasmInfo, error) {
	return rewriteGoWasmWith(wasm, tableFuncs(added))
}

// funcLocator returns the wasm function indices of wasm_pc_f_loop and
// runtime.poll_oneoff, from a module's walk and its info with initImage set.
// tableFuncs is the one the host uses; the tests' name-section oracle is the
// other, for hand-built modules that have no Go function table.
type funcLocator func(scan *wasmScan, info *wasmInfo) (loop, poll uint32, err error)

// rewriteGoWasmWith runs the rewrite's four passes: the section walk
// (scanSections), the initial memory image (buildInitImage), the new export
// section (locate, then buildExports) and the output module
// (assembleStripped).
func rewriteGoWasmWith(wasm []byte, locate funcLocator) (*wasmInfo, error) {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte("\x00asm")) {
		return nil, errors.New("not a wasm module")
	}
	info := &wasmInfo{funcIdx: map[string]uint32{}}
	scan, err := scanSections(wasm, info)
	if err != nil {
		return nil, err
	}
	if scan.exportSec == nil || scan.dataSec == nil {
		return nil, errors.New("module has no export or data section")
	}
	if info.initImage, err = buildInitImage(scan, info.minPages); err != nil {
		return nil, err
	}
	loop, poll, err := locate(scan, info)
	if err != nil {
		return nil, err
	}
	info.pcFPollOneoff = uint64(goFuncValueOffset + poll - info.numImportFns)
	exports, err := buildExports(scan.exportSec, info, loop)
	if err != nil {
		return nil, err
	}
	info.stripped = assembleStripped(wasm[:8], scan.secs, exports)
	return info, nil
}

// tableFuncs locates the two functions in the Go function table of the
// module's initial memory (locateGoFuncs), given the module's imported
// functions, the defined ones its function section (the last one) counts
// and the added ones among them.
func tableFuncs(added uint64) funcLocator {
	return func(scan *wasmScan, info *wasmInfo) (loop, poll uint32, err error) {
		var defined uint64
		for _, s := range scan.secs {
			if s.id == 3 {
				q := 0
				if defined, err = readULEB(s.payload, &q); err != nil {
					return 0, 0, fmt.Errorf("function section: count: %w", err)
				}
			}
		}
		return locateGoFuncs(info.initImage, info.numImportFns, defined, added)
	}
}

// wasmSection is one section of the input module.
type wasmSection struct {
	id      byte   // wasm section id (0 custom, 2 import, 5 memory, 7 export, ...)
	payload []byte // section contents after the id and size; aliases the input
}

// wasmScan is what the section walk keeps for the later passes.
type wasmScan struct {
	secs        []wasmSection // every section, in file order
	exportSec   []byte        // payload of the last export section (7); nil = none
	dataSec     []byte        // payload of the last data section (11); nil = none
	dataOff     int           // offset of dataSec's first byte in the module; valid when dataSec != nil
	dataCnt     uint64        // segment count of the data count section (12); valid when haveDataCnt
	haveDataCnt bool          // false = the module has no data count section
}

// scanSections walks every section of wasm (after the 8-byte header), records
// what the name, import, memory and global sections say in info, and keeps the
// export, data and data count sections for the later passes.
func scanSections(wasm []byte, info *wasmInfo) (*wasmScan, error) {
	scan := &wasmScan{}
	p := 8
	for p < len(wasm) {
		id := wasm[p]
		p++
		n, err := readULEB(wasm, &p)
		if err != nil {
			return nil, fmt.Errorf("section %d: %w", id, err)
		}
		if n > uint64(len(wasm)-p) {
			return nil, fmt.Errorf("section %d: size %d runs past end of module (%d bytes left)", id, n, len(wasm)-p)
		}
		payload := wasm[p : p+int(n)]
		p += int(n)
		scan.secs = append(scan.secs, wasmSection{id, payload})
		switch id {
		case 0: // custom
			err = scanCustomSection(payload, info.funcIdx)
		case 2: // import
			var fns uint32
			fns, _, _, err = scanImportSection(payload, false)
			info.numImportFns += fns
		case 5: // memory
			info.minPages, err = scanMemorySection(payload)
		case 6: // global
			info.nGlobals, err = scanGlobalSection(payload)
		case 7:
			scan.exportSec = payload
		case 11:
			scan.dataSec, scan.dataOff = payload, p-len(payload)
		case 12: // data count: exactly one ULEB, and it must match section 11
			scan.dataCnt, err = scanDataCountSection(payload)
			scan.haveDataCnt = true
		}
		if err != nil {
			return nil, err
		}
	}
	return scan, nil
}

// scanCustomSection reads a custom section; for the one named "name" it adds
// every entry of subsection 1 (function names) to funcIdx, a later entry
// winning over an earlier one. Other custom sections and subsections are
// skipped.
func scanCustomSection(payload []byte, funcIdx map[string]uint32) error {
	q := 0
	name, err := readName(payload, &q)
	if err != nil {
		return fmt.Errorf("custom section: %w", err)
	}
	if name != "name" {
		return nil
	}
	for q < len(payload) {
		sub := payload[q]
		q++
		sz, err := readULEB(payload, &q)
		if err != nil {
			return fmt.Errorf("name subsection %d: %w", sub, err)
		}
		if sz > uint64(len(payload)-q) {
			return fmt.Errorf("name subsection %d: size %d runs past end of section (%d bytes left)", sub, sz, len(payload)-q)
		}
		end := q + int(sz)
		if sub == 1 {
			cnt, err := readULEB(payload, &q)
			if err != nil {
				return fmt.Errorf("name subsection 1: count: %w", err)
			}
			for i := uint64(0); i < cnt; i++ {
				idx, err := readULEB(payload, &q)
				if err != nil {
					return fmt.Errorf("name subsection 1: entry %d: function index: %w", i, err)
				}
				fn, err := readName(payload, &q)
				if err != nil {
					return fmt.Errorf("name subsection 1: entry %d (index %d): %w", i, idx, err)
				}
				funcIdx[fn] = uint32(idx)
			}
		}
		q = end
	}
	return nil
}

// scanImportSection parses one import section body and returns how many of
// its imports are functions and how many globals, plus the "module.name" of
// every function import. It is the one import-section reader: the host's
// rewrite and cmd/mangosim's fastImportNames both call it.
//
// strict adds the checks cmd/mangosim needs and the host's frozen pre-split
// identity test forbids changing: every u32 LEB is at most 5 bytes with its
// 5th byte in 0x0f, the count is bounded by the bytes left, and no byte may
// follow the last import. The host passes false, which reproduces the
// rewriter's permissive walk byte for byte (unbounded LEB, trailing bytes
// allowed) and allocates no name map.
func scanImportSection(payload []byte, strict bool) (fns, globals uint32, funcs map[string]bool, err error) {
	q := 0
	readN := func() (uint64, error) {
		if strict {
			return readULEB32(payload, &q)
		}
		return readULEB(payload, &q)
	}
	readStr := func() (string, error) {
		n, err := readN()
		if err != nil {
			return "", err
		}
		if n > uint64(len(payload)-q) {
			return "", fmt.Errorf("name: length %d runs past end (%d bytes left)", n, len(payload)-q)
		}
		s := string(payload[q : q+int(n)])
		q += int(n)
		return s, nil
	}
	skipLim := func() error {
		if q >= len(payload) {
			return errors.New("limits: eof")
		}
		flags := payload[q]
		q++
		if _, err := readN(); err != nil {
			return err
		}
		if flags&1 != 0 {
			if _, err := readN(); err != nil {
				return err
			}
		}
		return nil
	}
	cnt, err := readN()
	if err != nil {
		return 0, 0, nil, fmt.Errorf("import section: count: %w", err)
	}
	if strict && cnt > uint64(len(payload)-q) {
		return 0, 0, nil, fmt.Errorf("import section: count %d past the end (%d bytes left)", cnt, len(payload)-q)
	}
	if strict {
		funcs = map[string]bool{}
	}
	for i := uint64(0); i < cnt; i++ {
		mod, err := readStr()
		if err != nil {
			return 0, 0, nil, fmt.Errorf("import %d: module name: %w", i, err)
		}
		field, err := readStr()
		if err != nil {
			return 0, 0, nil, fmt.Errorf("import %d: field name: %w", i, err)
		}
		if q >= len(payload) {
			return 0, 0, nil, fmt.Errorf("import %d: eof before import kind", i)
		}
		kind := payload[q]
		q++
		switch kind {
		case 0:
			if _, err := readN(); err != nil {
				return 0, 0, nil, fmt.Errorf("import %d: type index: %w", i, err)
			}
			fns++
			if strict {
				funcs[mod+"."+field] = true
			}
		case 1:
			if q >= len(payload) {
				return 0, 0, nil, fmt.Errorf("import %d: eof before table elemtype", i)
			}
			q++
			if err := skipLim(); err != nil {
				return 0, 0, nil, fmt.Errorf("import %d: table limits: %w", i, err)
			}
		case 2:
			if err := skipLim(); err != nil {
				return 0, 0, nil, fmt.Errorf("import %d: memory limits: %w", i, err)
			}
		case 3:
			if q+2 > len(payload) {
				return 0, 0, nil, fmt.Errorf("import %d: eof before global flags and type", i)
			}
			q += 2
			globals++
		default:
			return 0, 0, nil, fmt.Errorf("import %d: unknown import kind %d", i, kind)
		}
	}
	if strict && q != len(payload) {
		return 0, 0, nil, fmt.Errorf("import section: %d trailing bytes", len(payload)-q)
	}
	return fns, globals, funcs, nil
}

// ImportFuncNames returns the "module.name" of every function import in one
// import section body, refusing input that does not parse as a wasm u32
// section: a LEB over 5 bytes, a count past the bytes left, or trailing
// bytes. It is the strict reader cmd/mangosim's fastImportNames uses; the
// host's rewrite calls scanImportSection with strict=false.
func ImportFuncNames(payload []byte) (map[string]bool, error) {
	_, _, funcs, err := scanImportSection(payload, true)
	if err != nil {
		return nil, err
	}
	return funcs, nil
}

// scanMemorySection returns the minimum size in pages of the module's one
// memory.
func scanMemorySection(payload []byte) (uint32, error) {
	q := 0
	cnt, err := readULEB(payload, &q)
	if err != nil {
		return 0, fmt.Errorf("memory section: count: %w", err)
	}
	if cnt != 1 {
		return 0, fmt.Errorf("want 1 memory, have %d", cnt)
	}
	min, err := skipLimits(payload, &q)
	if err != nil {
		return 0, fmt.Errorf("memory section: %w", err)
	}
	if min > maxWasmMemoryPages {
		return 0, fmt.Errorf("memory section: %d pages exceeds the wasm maximum of %d", min, maxWasmMemoryPages)
	}
	return uint32(min), nil
}

// scanGlobalSection checks every global of a global section and returns
// their count.
func scanGlobalSection(payload []byte) (int, error) {
	q := 0
	cnt, err := readULEB(payload, &q)
	if err != nil {
		return 0, fmt.Errorf("global section: count: %w", err)
	}
	if cnt > uint64(len(payload)) {
		return 0, fmt.Errorf("global section: %d globals but only %d bytes of section payload", cnt, len(payload))
	}
	for i := uint64(0); i < cnt; i++ {
		if q+2 > len(payload) {
			return 0, fmt.Errorf("global %d: eof before valtype and mutability", i)
		}
		q += 2
		if err := skipConstExpr(payload, &q); err != nil {
			return 0, fmt.Errorf("global %d: init expr: %w", i, err)
		}
	}
	return int(cnt), nil
}

// scanDataCountSection returns the segment count a data count section
// declares; the section must hold that one ULEB and nothing else.
func scanDataCountSection(payload []byte) (uint64, error) {
	q := 0
	c12, err := readULEB(payload, &q)
	if err != nil {
		return 0, fmt.Errorf("data count section: %w", err)
	}
	if q != len(payload) {
		return 0, fmt.Errorf("data count section: %d trailing bytes after the count", len(payload)-q)
	}
	return c12, nil
}

// buildInitImage applies every segment of the data section to a zeroed memory
// of minPages pages and returns that memory: the initial image the Fast path
// copies into each instance.
func buildInitImage(scan *wasmScan, minPages uint32) ([]byte, error) {
	image := make([]byte, uint64(minPages)*65536)
	segs, err := dataSegments(scan, uint64(len(image)))
	if err != nil {
		return nil, err
	}
	for _, g := range segs {
		copy(image[g.memOff:], scan.dataSec[g.at:g.at+int(g.n)])
	}
	return image, nil
}

// dataSegment is one segment of the data section, checked by dataSegments.
type dataSegment struct {
	memOff uint64 // where its bytes go in linear memory (the segment's i32.const offset)
	at     int    // where its bytes start in the data section's payload (wasmScan.dataSec)
	n      uint64 // its length in bytes
}

// dataSegments walks the data section and returns its segments in file
// order, each one checked to be an active segment of memory 0 that lies in
// a memory of memLen bytes and in the section. A later segment that
// overlaps an earlier one wins, as in wasm's own data initialisation.
func dataSegments(scan *wasmScan, memLen uint64) ([]dataSegment, error) {
	dataSec := scan.dataSec
	q := 0
	cnt, err := readULEB(dataSec, &q)
	if err != nil {
		return nil, fmt.Errorf("data section: count: %w", err)
	}
	var segs []dataSegment
	for i := uint64(0); i < cnt; i++ {
		flags, err := readULEB(dataSec, &q)
		if err != nil {
			return nil, fmt.Errorf("data segment %d: flags: %w", i, err)
		}
		if flags != 0 {
			return nil, fmt.Errorf("data segment %d: flags %d (only active segments of memory 0 are supported)", i, flags)
		}
		if q >= len(dataSec) {
			return nil, fmt.Errorf("data segment %d: eof before offset expression", i)
		}
		if dataSec[q] != 0x41 {
			return nil, fmt.Errorf("data segment %d: offset is not i32.const", i)
		}
		q++
		off, err := readSLEB(dataSec, &q)
		if err != nil {
			return nil, fmt.Errorf("data segment %d: offset: %w", i, err)
		}
		if q >= len(dataSec) {
			return nil, fmt.Errorf("data segment %d: eof after offset expression", i)
		}
		if dataSec[q] != 0x0b {
			return nil, fmt.Errorf("data segment %d: offset expr too long", i)
		}
		q++
		n, err := readULEB(dataSec, &q)
		if err != nil {
			return nil, fmt.Errorf("data segment %d: size: %w", i, err)
		}
		if off < 0 || uint64(off) > memLen || n > memLen-uint64(off) {
			return nil, fmt.Errorf("data segment %d: offset %d size %d beyond initial memory of %d bytes", i, off, n, memLen)
		}
		if n > uint64(len(dataSec)-q) {
			return nil, fmt.Errorf("data segment %d: size %d runs past end of section (%d bytes left)", i, n, len(dataSec)-q)
		}
		segs = append(segs, dataSegment{memOff: uint64(off), at: q, n: n})
		q += int(n)
	}
	// The data section is stripped from the output and the data count
	// section is zeroed, so wazero validates neither: this walk is their
	// only check, and it must reject a segment list it did not consume
	// whole (review 1361 item 1: a dropped or extra segment is a silent
	// Fast/non-Fast divergence otherwise).
	if q != len(dataSec) {
		return nil, fmt.Errorf("data section: %d trailing bytes after %d segments", len(dataSec)-q, cnt)
	}
	if scan.haveDataCnt && scan.dataCnt != cnt {
		return nil, fmt.Errorf("data count section says %d segments, data section has %d", scan.dataCnt, cnt)
	}
	return segs, nil
}

// buildExports returns the new export section's payload: the module's own
// exports, then function loop (wasm_pc_f_loop) as "mangosim.pc_f_loop" and
// every global i as "mangosim.g<i>"; info.nGlobals must be final.
func buildExports(exportSec []byte, info *wasmInfo, loop uint32) ([]byte, error) {
	q := 0
	ecnt, err := readULEB(exportSec, &q)
	if err != nil {
		return nil, fmt.Errorf("export section: count: %w", err)
	}
	rest := exportSec[q:]
	var ne []byte
	ne = appendULEB(ne, ecnt+1+uint64(info.nGlobals))
	ne = append(ne, rest...)
	addExp := func(name string, kind byte, idx uint32) {
		ne = appendULEB(ne, uint64(len(name)))
		ne = append(ne, name...)
		ne = append(ne, kind)
		ne = appendULEB(ne, uint64(idx))
	}
	addExp("mangosim.pc_f_loop", 0, loop)
	for i := 0; i < info.nGlobals; i++ {
		addExp(fmt.Sprintf("mangosim.g%d", i), 3, uint32(i))
	}
	return ne, nil
}

// assembleStripped returns the output module: header, then every section in
// its input order, with each export section replaced by exports, each data
// section by zero segments and each data count section by a zero count.
func assembleStripped(header []byte, secs []wasmSection, exports []byte) []byte {
	out := append([]byte(nil), header...)
	for _, s := range secs {
		var payload []byte
		switch s.id {
		case 7:
			payload = exports
		case 11:
			payload = []byte{0} // zero segments
		case 12: // data count
			payload = []byte{0}
		default:
			payload = s.payload
		}
		out = append(out, s.id)
		out = appendULEB(out, uint64(len(payload)))
		out = append(out, payload...)
	}
	return out
}

// rewrite is the Fast rewrite of the module m, made once per module per
// Compiler and stamped with m's sum, which compileGuest checks. It is the
// host's one rewriteGoWasm call (TestOneGuestCompileSite). The caller holds
// c.mu.
func (c *Compiler) rewrite(m *Module) (*wasmInfo, error) {
	if err := checkModule(m); err != nil {
		return nil, err
	}
	k := m.fixedSum
	if w := c.rewrites[k]; w != nil {
		return w, nil
	}
	w, err := rewriteGoWasm(watchGrow(m.fixedBytes)) // memgrow.go: the hit at any cap; watchGrow's appended count
	if err != nil {
		return nil, err
	}
	w.fixedSum = k
	c.rewrites[k] = w
	return w, nil
}

// CanFast reports whether Config.Fast works for wasm on c: the rewrite needs
// the Go function table to name wasm_pc_f_loop and runtime.poll_oneoff
// (locateGoFuncs), which a Go wasip1 module has whatever its link flags, so a
// `go test` binary stripped of its name section is Fast too. A module that
// cannot be fast gives the same traces with Fast off, only slower. A method
// on the Compiler the runs will use, so the rewrite lands in that one's
// cache and is made once, not again on another Compiler (SPEC-compile.md).
// The module is hashed once per call (ModuleHashes); a process that holds a
// Module asks FastErrModule.
func (c *Compiler) CanFast(wasm []byte) bool {
	return c.FastErr(wasm) == nil
}

// FastErr is why Config.Fast does not work for wasm on c, nil when it does
// (CanFast). The rewrite is kept in c. The module is hashed once per call
// (ModuleHashes).
func (c *Compiler) FastErr(wasm []byte) error {
	return c.FastErrModule(loadModule(wasm))
}

// FastErrModule is FastErr of a Module made by Load: the same verdict, the
// rewrite kept in c, and no hash (ModuleHashes).
//
// Experimental: as Module.
func (c *Compiler) FastErrModule(m *Module) error {
	if err := checkModule(m); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.rewrite(m)
	return err
}

// SchedRandom is the mode name of a guest built with the stdoverlay "sched"
// set: the host's default for mangosim.sched_seed is uniform random order
// (Config.Sched "" or "random").
const SchedRandom = "random"

// SchedMode reports the run-queue order a guest was built for: "" when it
// does not import mangosim.sched_seed (the set is not applied, goroutines run
// in Go's FIFO order), else the default mode's name, SchedRandom (a run's
// Config.Sched can select another, see ParseSched). It reads the import section only, so it costs a scan of
// the section headers, and a module that does not parse reports "".
func SchedMode(wasm []byte) string {
	if importsFunc(wasm, ImportModule, "sched_seed") {
		return SchedRandom
	}
	return ""
}

// importsFunc reports whether wasm imports the function wantMod.wantName.
// It reads the import section only and never panics: a truncated or
// non-wasm module reports false.
func importsFunc(wasm []byte, wantMod, wantName string) (found bool) {
	eachImport(wasm, func(mod, name string, kind byte) bool {
		found = kind == 0 && mod == wantMod && name == wantName
		return !found
	})
	return found
}

// eachImport calls f with the module, name and kind (0 function, 1 table,
// 2 memory, 3 global) of each of wasm's imports in order, until f returns
// false. It reads the import section only and never panics: a truncated or
// non-wasm module stops the walk where it stops parsing.
func eachImport(wasm []byte, f func(mod, name string, kind byte) bool) {
	defer func() {
		_ = recover() // truncated section: not a module we can read
	}()
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte("\x00asm")) {
		return
	}
	p := 8
	for p < len(wasm) {
		id := wasm[p]
		p++
		n, err := readULEB(wasm, &p)
		if err != nil || p+int(n) > len(wasm) {
			return
		}
		payload := wasm[p : p+int(n)]
		p += int(n)
		if id != 2 {
			continue
		}
		q := 0
		cnt, _ := readULEB(payload, &q)
		for i := uint64(0); i < cnt; i++ {
			mod, err := readName(payload, &q)
			if err != nil {
				return
			}
			name, err := readName(payload, &q)
			if err != nil || q >= len(payload) {
				return
			}
			kind := payload[q]
			q++
			switch kind {
			case 0:
				readULEB(payload, &q)
			case 1:
				q++
				skipLimits(payload, &q)
			case 2:
				skipLimits(payload, &q)
			case 3:
				q += 2
			}
			if q > len(payload) || !f(mod, name, kind) {
				return
			}
		}
		return
	}
}
