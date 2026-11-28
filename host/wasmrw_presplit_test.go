package host

// The split oracle for rewriteGoWasm (wasmrw.go), kept in its own file so
// wasmrw_test.go stays under R17's size limit. TestRewriteGoWasmIdentity,
// TestRewriteGoWasmGuestsIdentity and TestRewriteGoWasmSplitIdentity
// (wasmrw_test.go) compare rewriteGoWasm with it.

import (
	"bytes"
	"errors"
	"fmt"
)

// preSplitRewriteGoWasm is rewriteGoWasm as it was before refactor step 12
// split it into its passes, frozen verbatim from origin/main 48428fde. Only
// renamed. It calls the same readULEB, readSLEB, appendULEB, readName,
// skipLimits and skipConstExpr as rewriteGoWasm, which the split leaves
// unchanged. Unlike origRewriteGoWasm it has every bounds check, so it is
// the oracle on malformed input too: errors must match by text.
func preSplitRewriteGoWasm(wasm []byte) (*wasmInfo, error) {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte("\x00asm")) {
		return nil, errors.New("not a wasm module")
	}
	info := &wasmInfo{funcIdx: map[string]uint32{}}
	out := append([]byte(nil), wasm[:8]...)
	var exportSec []byte
	var dataSec []byte
	var dataCnt uint64 // section 12's declared segment count; valid when haveDataCnt
	var haveDataCnt bool
	type sec struct {
		id      byte
		payload []byte
	}
	var secs []sec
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
		secs = append(secs, sec{id, payload})
		q := 0
		switch id {
		case 0: // custom
			name, err := readName(payload, &q)
			if err != nil {
				return nil, fmt.Errorf("custom section: %w", err)
			}
			if name != "name" {
				break
			}
			for q < len(payload) {
				sub := payload[q]
				q++
				sz, err := readULEB(payload, &q)
				if err != nil {
					return nil, fmt.Errorf("name subsection %d: %w", sub, err)
				}
				if sz > uint64(len(payload)-q) {
					return nil, fmt.Errorf("name subsection %d: size %d runs past end of section (%d bytes left)", sub, sz, len(payload)-q)
				}
				end := q + int(sz)
				if sub == 1 {
					cnt, err := readULEB(payload, &q)
					if err != nil {
						return nil, fmt.Errorf("name subsection 1: count: %w", err)
					}
					for i := uint64(0); i < cnt; i++ {
						idx, err := readULEB(payload, &q)
						if err != nil {
							return nil, fmt.Errorf("name subsection 1: entry %d: function index: %w", i, err)
						}
						fn, err := readName(payload, &q)
						if err != nil {
							return nil, fmt.Errorf("name subsection 1: entry %d (index %d): %w", i, idx, err)
						}
						info.funcIdx[fn] = uint32(idx)
					}
				}
				q = end
			}
		case 2: // import
			cnt, err := readULEB(payload, &q)
			if err != nil {
				return nil, fmt.Errorf("import section: count: %w", err)
			}
			for i := uint64(0); i < cnt; i++ {
				if _, err := readName(payload, &q); err != nil {
					return nil, fmt.Errorf("import %d: module name: %w", i, err)
				}
				if _, err := readName(payload, &q); err != nil {
					return nil, fmt.Errorf("import %d: field name: %w", i, err)
				}
				if q >= len(payload) {
					return nil, fmt.Errorf("import %d: eof before import kind", i)
				}
				kind := payload[q]
				q++
				switch kind {
				case 0:
					if _, err := readULEB(payload, &q); err != nil {
						return nil, fmt.Errorf("import %d: type index: %w", i, err)
					}
					info.numImportFns++
				case 1:
					if q >= len(payload) {
						return nil, fmt.Errorf("import %d: eof before table elemtype", i)
					}
					q++
					if _, err := skipLimits(payload, &q); err != nil {
						return nil, fmt.Errorf("import %d: table limits: %w", i, err)
					}
				case 2:
					if _, err := skipLimits(payload, &q); err != nil {
						return nil, fmt.Errorf("import %d: memory limits: %w", i, err)
					}
				case 3:
					if q+2 > len(payload) {
						return nil, fmt.Errorf("import %d: eof before global flags and type", i)
					}
					q += 2
				default:
					return nil, fmt.Errorf("import %d: unknown import kind %d", i, kind)
				}
			}
		case 5: // memory
			cnt, err := readULEB(payload, &q)
			if err != nil {
				return nil, fmt.Errorf("memory section: count: %w", err)
			}
			if cnt != 1 {
				return nil, fmt.Errorf("want 1 memory, have %d", cnt)
			}
			min, err := skipLimits(payload, &q)
			if err != nil {
				return nil, fmt.Errorf("memory section: %w", err)
			}
			if min > maxWasmMemoryPages {
				return nil, fmt.Errorf("memory section: %d pages exceeds the wasm maximum of %d", min, maxWasmMemoryPages)
			}
			info.minPages = uint32(min)
		case 6: // global
			cnt, err := readULEB(payload, &q)
			if err != nil {
				return nil, fmt.Errorf("global section: count: %w", err)
			}
			if cnt > uint64(len(payload)) {
				return nil, fmt.Errorf("global section: %d globals but only %d bytes of section payload", cnt, len(payload))
			}
			for i := uint64(0); i < cnt; i++ {
				if q+2 > len(payload) {
					return nil, fmt.Errorf("global %d: eof before valtype and mutability", i)
				}
				q += 2
				if err := skipConstExpr(payload, &q); err != nil {
					return nil, fmt.Errorf("global %d: init expr: %w", i, err)
				}
			}
			info.nGlobals = int(cnt)
		case 7:
			exportSec = payload
		case 11:
			dataSec = payload
		case 12: // data count: exactly one ULEB, and it must match section 11
			c12, err := readULEB(payload, &q)
			if err != nil {
				return nil, fmt.Errorf("data count section: %w", err)
			}
			if q != len(payload) {
				return nil, fmt.Errorf("data count section: %d trailing bytes after the count", len(payload)-q)
			}
			dataCnt, haveDataCnt = c12, true
		}
	}
	if exportSec == nil || dataSec == nil {
		return nil, errors.New("module has no export or data section")
	}
	// initial memory image
	info.initImage = make([]byte, uint64(info.minPages)*65536)
	q := 0
	cnt, err := readULEB(dataSec, &q)
	if err != nil {
		return nil, fmt.Errorf("data section: count: %w", err)
	}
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
		if off < 0 || uint64(off) > uint64(len(info.initImage)) || n > uint64(len(info.initImage))-uint64(off) {
			return nil, fmt.Errorf("data segment %d: offset %d size %d beyond initial memory of %d bytes", i, off, n, len(info.initImage))
		}
		if n > uint64(len(dataSec)-q) {
			return nil, fmt.Errorf("data segment %d: size %d runs past end of section (%d bytes left)", i, n, len(dataSec)-q)
		}
		copy(info.initImage[off:], dataSec[q:q+int(n)])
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
	if haveDataCnt && dataCnt != cnt {
		return nil, fmt.Errorf("data count section says %d segments, data section has %d", dataCnt, cnt)
	}
	// new export section
	loop, ok := info.funcIdx["wasm_pc_f_loop"]
	if !ok {
		return nil, errors.New("no wasm_pc_f_loop in name section (not a Go wasm module?)")
	}
	poll, ok := info.funcIdx["runtime.poll_oneoff"]
	if !ok {
		return nil, errors.New("no runtime.poll_oneoff in name section")
	}
	info.pcFPollOneoff = uint64(goFuncValueOffset + poll - info.numImportFns)
	q = 0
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
	for _, s := range secs {
		var payload []byte
		switch s.id {
		case 7:
			payload = ne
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
	info.stripped = out
	return info, nil
}
