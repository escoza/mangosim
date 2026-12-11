package host

// Tests for rewriteGoWasm on truncated and corrupt input (wasmrw.go): every
// cut or malformed module must produce an error, never a panic, and valid
// modules must rewrite to exactly the bytes the pre-check code produced.
//
// The byte-identity oracle is the pre-change rewriteGoWasm copied verbatim
// below as origRewriteGoWasm (plus the two pre-change helpers it used,
// origReadName and origSkipLimits; readULEB, readSLEB and appendULEB are
// unchanged by this task and shared). The spin guest's own bytes embed the
// build directory, so an absolute output hash would differ per run dir; the
// A/B comparison is exact and toolchain-independent.
//
// A second oracle, preSplitRewriteGoWasm (wasmrw_presplit_test.go), is rewriteGoWasm
// as it was before refactor step 12 split it into its passes; the split must
// match it on malformed input too (TestRewriteGoWasmSplitIdentity).

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/tetratelabs/wazero"
)

func TestRewriteGoWasmIdentity(t *testing.T) {
	// The hand-built module has no Go function table: it goes through the
	// name-section locator, the spin guest through the host's.
	for i, wasm := range [][]byte{spinGuest(t), miniGoWasm()} {
		label := []string{"spin", "miniGoWasm"}[i]
		after, err := []func([]byte) (*wasmInfo, error){rewriteUnwatched, rewriteByNames}[i](wasm)
		if err != nil {
			t.Fatalf("%s: rewriteGoWasm rejected a valid module: %v", label, err)
		}
		before, err := origRewriteGoWasm(wasm)
		if err != nil {
			t.Fatalf("%s: setup: origRewriteGoWasm: %v", label, err)
		}
		sameRewriteOut(t, label+" vs orig", before, after)
		presplit, err := preSplitRewriteGoWasm(wasm)
		if err != nil {
			t.Fatalf("%s: setup: preSplitRewriteGoWasm: %v", label, err)
		}
		sameRewriteOut(t, label+" vs presplit", presplit, after)
	}
}

// rewriteErr calls rewriteByNames (the hand-built modules have no Go
// function table) with a recover: a panic fails the test naming label, and
// the error (nil or not) comes back to the caller.
func rewriteErr(t *testing.T, wasm []byte, label string) error {
	t.Helper()
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s: rewriteGoWasm panicked: %v", label, r)
			}
		}()
		_, err = rewriteByNames(wasm)
	}()
	return err
}

// sectionCuts lists byte offsets at and around every section boundary of a
// valid module: the section id byte, the payload start and end, each ±1.
func sectionCuts(wasm []byte) []int {
	var cuts []int
	add := func(k int) {
		if 0 <= k && k < len(wasm) {
			cuts = append(cuts, k)
		}
	}
	p := 8
	for p < len(wasm) {
		idStart := p
		p++
		n, err := readULEB(wasm, &p)
		if err != nil { // not reached on a valid module
			add(idStart)
			add(p)
			break
		}
		add(idStart - 1)
		add(idStart)
		add(p - 1)
		add(p)
		add(p + int(n) - 1)
		add(p + int(n))
		if p+int(n) > len(wasm) || p+int(n) < 0 {
			break
		}
		p += int(n)
	}
	return cuts
}

func TestRewriteGoWasmTruncatedPrefixes(t *testing.T) {
	wasm := spinGuest(t)
	if _, err := rewriteUnwatched(wasm); err != nil {
		t.Fatalf("setup: whole module must rewrite: %v", err)
	}
	cutSet := map[int]bool{}
	if len(wasm) <= 20000 { // small module: every cut point, step 1
		for k := 0; k < len(wasm); k++ {
			cutSet[k] = true
		}
	} else {
		// Every section boundary and its neighbours...
		for _, k := range sectionCuts(wasm) {
			cutSet[k] = true
		}
		// ...the last 4096 bytes exhaustively, and 2000 random cut points
		// from a fixed seed (PCG is reproducible across runs).
		for k := len(wasm) - 4096; k < len(wasm); k++ {
			if k >= 0 {
				cutSet[k] = true
			}
		}
		rng := rand.New(rand.NewPCG(0x774d, 0x2000))
		for i := 0; i < 2000; i++ {
			cutSet[int(rng.UintN(uint(len(wasm))))] = true
		}
	}
	cuts := make([]int, 0, len(cutSet))
	for k := range cutSet {
		cuts = append(cuts, k)
	}
	sort.Ints(cuts)
	for _, k := range cuts {
		err := rewriteErr(t, wasm[:k], fmt.Sprintf("wasm[:%d] (len %d)", k, len(wasm)))
		if err == nil {
			t.Fatalf("wasm[:%d] (len %d): rewriteGoWasm succeeded on a truncated module", k, len(wasm))
		}
	}
}

// nameEntry is one function-index entry of a wasm name section.
type nameEntry struct {
	idx  uint64 // function index the name maps to
	name string // function name as written by the linker
}

func wasmHeader() []byte { return []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00} }

func buildSec(id byte, payload []byte) []byte {
	out := []byte{id}
	out = appendULEB(out, uint64(len(payload)))
	return append(out, payload...)
}

func uleb(v uint64) []byte { return appendULEB(nil, v) }

// wasmName is a length-prefixed wasm name field.
func wasmName(s string) []byte {
	out := uleb(uint64(len(s)))
	return append(out, s...)
}

// dataSeg is one active data segment of memory 0: flags 0, i32.const off,
// end, size, bytes.
func dataSeg(off uint32, content []byte) []byte {
	d := append([]byte{0x00, 0x41}, sleb(off)...)
	d = append(d, 0x0b)
	d = append(d, uleb(uint64(len(content)))...)
	return append(d, content...)
}

func spinNames() []nameEntry {
	return []nameEntry{{0, "wasm_pc_f_loop"}, {1, "runtime.poll_oneoff"}}
}

// buildNameCustom is a custom section named "name" whose subsection 1 maps
// each entry's name to its index.
func buildNameCustom(entries []nameEntry) []byte {
	payload := append(uleb(4), "name"...)
	var content []byte
	content = append(content, uleb(uint64(len(entries)))...)
	for _, e := range entries {
		content = append(content, uleb(e.idx)...)
		content = append(content, wasmName(e.name)...)
	}
	payload = append(payload, 1) // subsection 1: function names
	payload = append(payload, uleb(uint64(len(content)))...)
	return append(payload, content...)
}

// memOnePage is a memory section payload: one memory, flags 0, min 1 page.
var memOnePage = []byte{0x01, 0x00, 0x01}

// dataModule is a module that is valid up to its data section: name, one
// memory page, an empty export section, then the given data payload.
func dataModule(dataPayload []byte) []byte {
	w := wasmHeader()
	w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
	w = append(w, buildSec(5, memOnePage)...)
	w = append(w, buildSec(7, uleb(0))...)
	w = append(w, buildSec(11, dataPayload)...)
	return w
}

// dataAt0 is a data section payload: one active segment of 4 bytes at 0.
func dataAt0() []byte {
	d := append(uleb(1), 0x00, 0x41, 0x00, 0x0b)
	d = append(d, uleb(4)...)
	return append(d, 1, 2, 3, 4)
}

// miniGoWasm is a hand-built valid Go-shaped module: one memory page, the
// two names rewriteGoWasm needs, an export and a data section.
func miniGoWasm() []byte {
	exp := append(uleb(1), wasmName("mem")...)
	exp = append(exp, 0x02) // memory export
	exp = append(exp, uleb(0)...)
	w := wasmHeader()
	w = append(w, buildSec(5, memOnePage)...)
	w = append(w, buildSec(7, exp)...)
	w = append(w, buildSec(11, dataAt0())...)
	w = append(w, buildSec(12, []byte{0x01})...) // data count
	w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
	return w
}

func TestRewriteGoWasmValidHandBuilt(t *testing.T) {
	wasm := miniGoWasm()
	info, err := rewriteByNames(wasm)
	if err != nil {
		t.Fatalf("rewriteGoWasm(valid hand-built module): %v", err)
	}
	if info.minPages != 1 || info.nGlobals != 0 || info.numImportFns != 0 {
		t.Fatalf("minPages=%d nGlobals=%d numImportFns=%d, want 1/0/0", info.minPages, info.nGlobals, info.numImportFns)
	}
	if want := uint64(goFuncValueOffset + 1); info.pcFPollOneoff != want {
		t.Fatalf("pcFPollOneoff = %d, want %d", info.pcFPollOneoff, want)
	}
	if !bytes.Equal(info.initImage[:4], []byte{1, 2, 3, 4}) {
		t.Fatalf("initImage[0:4] = %v, want [1 2 3 4]", info.initImage[:4])
	}
	if !bytes.Contains(info.stripped, []byte("mangosim.pc_f_loop")) {
		t.Fatalf("stripped module lost the mangosim.pc_f_loop export")
	}
}

func TestRewriteGoWasmCorruptModules(t *testing.T) {
	// One malformed module per way the parser reads a length, count or byte
	// it has not checked; wantErr names the new error.
	secPastEnd := append(wasmHeader(), 0x00, 0xC8, 0x01) // section 0 claims 200 bytes
	secPastEnd = append(secPastEnd, 1, 2, 3)             // ... and 3 follow

	nameSubPastEnd := func() []byte {
		p := append(uleb(4), "name"...) // custom section named "name"
		p = append(p, 0x01)             // subsection 1 (function names)
		p = append(p, uleb(999)...)     // size 999, no content follows
		w := wasmHeader()
		w = append(w, buildSec(0, p)...)
		return w
	}()

	nameCountTooBig := func() []byte {
		p := append(uleb(4), "name"...)
		content := uleb(5) // claims 5 entries...
		entry := append(uleb(0), wasmName("f")...)
		content = append(content, entry...) // ... one present
		p = append(p, 0x01)
		p = append(p, uleb(uint64(len(content)))...)
		p = append(p, content...)
		w := wasmHeader()
		w = append(w, buildSec(0, p)...)
		w = append(w, buildSec(5, memOnePage)...)
		return w
	}()

	secUlebNeverEnds := append(wasmHeader(), 0x06, 0x80) // section 6 size starts a ULEB, module ends

	// A second name section whose subsection 0 claims 999 bytes and has
	// none: with the subsection-size check dropped the rewriter parses the
	// valid first name section and accepts the malformed module.
	nameSubPastEndSecond := func() []byte {
		broken := append(uleb(4), "name"...)
		broken = append(broken, 0x00)         // subsection 0 (skipped)
		broken = append(broken, uleb(999)...) // size 999, no content follows
		w := wasmHeader()
		w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
		w = append(w, buildSec(0, broken)...)
		w = append(w, buildSec(5, memOnePage)...)
		w = append(w, buildSec(7, uleb(0))...)
		w = append(w, buildSec(11, dataAt0())...)
		return w
	}()

	importJustNames := append(uleb(1), wasmName("a")...)        // 1 import, module "a"...
	importJustNames = append(importJustNames, wasmName("b")...) // ... field "b", then eof

	importUnknownKind := append(importJustNames, 9)

	memLimitsEOF := buildSec(5, uleb(1)) // count 1, then eof before the limits

	memPagesPayload := append(uleb(1), 0x00)                       // 1 memory, flags 0 ...
	memPagesPayload = append(memPagesPayload, uleb(0x7FFFFFFF)...) // ... min 2^31-1 pages
	memPagesTooBig := buildSec(5, memPagesPayload)

	globalCountTooBig := buildSec(6, uleb(1<<63)) // 2^63 globals, 5-byte section

	exportEmpty := func() []byte {
		w := wasmHeader()
		w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
		w = append(w, buildSec(5, memOnePage)...)
		w = append(w, buildSec(7, nil)...) // export section with no payload
		w = append(w, buildSec(11, dataAt0())...)
		return w
	}()

	dataCountUlebNeverEnds := dataModule([]byte{0x80}) // segment count ULEB never ends

	dataFlagsEOF := dataModule(uleb(1))             // segment count 1, then eof before flags
	dataOffEOF := dataModule(append(uleb(1), 0x00)) // flags 0, then eof before the offset expr

	dataOffNotConst := append(uleb(1), 0x00, 0x42, 0x00, 0x0b) // offset is i64.const
	dataOffNotConst = append(dataOffNotConst, uleb(2)...)
	dataOffNotConst = append(dataOffNotConst, 7, 8)
	dataOffNotConst = dataModule(dataOffNotConst)

	dataSizePastSec := append(dataAt0()[:5], uleb(100)...) // offset expr, size 100...
	dataSizePastSec = append(dataSizePastSec, 0xAA, 0xBB)  // ... 2 data bytes follow
	dataSizePastSec = dataModule(dataSizePastSec)

	dataNegOffset := append(uleb(1), 0x00, 0x41, 0x78, 0x0b) // offset i32.const -8
	dataNegOffset = append(dataNegOffset, uleb(4)...)
	dataNegOffset = append(dataNegOffset, 1, 2, 3, 4)
	dataNegOffset = dataModule(dataNegOffset)

	dataPastMem := append(dataAt0()[:5], uleb(70000)...) // size 70000 into a 1-page memory
	dataPastMem = append(dataPastMem, 1, 2)
	dataPastMemory := dataModule(dataPastMem)

	// --- round 1 (review 1361): the data walk's own count-and-length fields,
	// each count arm's eof, and the boundary values ---

	// goShapedModule: valid except for its import payload, so a dropped
	// import-section check shows up as an accepted module, not as an error
	// from a later section.
	goShapedModule := func(imp []byte) []byte {
		w := wasmHeader()
		w = append(w, buildSec(2, imp)...)
		w = append(w, buildSec(5, memOnePage)...)
		w = append(w, buildSec(7, uleb(0))...)
		w = append(w, buildSec(11, dataAt0())...)
		w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
		return w
	}
	impArms := func(kind byte, rest ...byte) []byte {
		p := append(uleb(1), wasmName("a")...)
		p = append(p, wasmName("b")...)
		p = append(p, kind)
		return append(p, rest...)
	}
	impKind0EOF := impArms(0)       // kind 0, eof before the type index
	impKind1EOF := impArms(1, 0x70) // kind 1, elemtype, eof before limits
	impKind2EOF := impArms(2)       // kind 2, eof before limits
	impKind3One := impArms(3, 0x7f) // kind 3, valtype, eof before mutability
	impCountEOF := []byte{0x80}     // count ULEB never ends
	globalCountEOF := []byte{0x80}  // count ULEB never ends
	// complete module with the broken global section: with the count check
	// dropped the section reads as zero globals and the module is accepted
	globalCountEOFMod := wasmHeader()
	globalCountEOFMod = append(globalCountEOFMod, buildSec(5, memOnePage)...)
	globalCountEOFMod = append(globalCountEOFMod, buildSec(6, globalCountEOF)...)
	globalCountEOFMod = append(globalCountEOFMod, buildSec(7, uleb(0))...)
	globalCountEOFMod = append(globalCountEOFMod, buildSec(11, dataAt0())...)
	globalCountEOFMod = append(globalCountEOFMod, buildSec(0, buildNameCustom(spinNames()))...)
	memPages65537 := buildSec(5, append(append(uleb(1), 0x00), uleb(maxWasmMemoryPages+1)...))

	// A complete name section first, then a second one whose subsection 1
	// claims one byte of content that is a count ULEB never ending: with the
	// count check dropped the second section reads as zero entries and the
	// module is accepted on the names of the first.
	nameSub1CountEOF := func() []byte {
		broken := append(uleb(4), "name"...)
		broken = append(broken, 0x01)       // subsection 1
		broken = append(broken, uleb(1)...) // size 1...
		broken = append(broken, 0x80)       // ... but the count ULEB never ends
		w := wasmHeader()
		w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
		w = append(w, buildSec(0, broken)...)
		w = append(w, buildSec(5, memOnePage)...)
		w = append(w, buildSec(7, uleb(0))...)
		w = append(w, buildSec(11, dataAt0())...)
		return w
	}()
	// Same shape, but the broken subsection is 0 (skipped): its size ULEB
	// never ends, and with the size-read check dropped the section parses as
	// one empty subsection.
	nameSubSizeEOF := func() []byte {
		broken := append(uleb(4), "name"...)
		broken = append(broken, 0x00, 0x80) // subsection 0, size ULEB never ends
		w := wasmHeader()
		w = append(w, buildSec(0, buildNameCustom(spinNames()))...)
		w = append(w, buildSec(0, broken)...)
		w = append(w, buildSec(5, memOnePage)...)
		w = append(w, buildSec(7, uleb(0))...)
		w = append(w, buildSec(11, dataAt0())...)
		return w
	}()

	// dataSeg is package-level (shared with the property-test modules below).
	segAt0 := func() []byte { return dataSeg(0, []byte{1, 2, 3, 4}) }

	// count says 1, two full segments present: the second would be silently
	// dropped from the initial image without the trailing-bytes check.
	twoSegsCountOne := append(uleb(1), segAt0()...)
	twoSegsCountOne = append(twoSegsCountOne, segAt0()...)

	// one segment plus a trailing byte the walk must not leave behind
	segTrailingByte := append(uleb(1), segAt0()...)
	segTrailingByte = append(segTrailingByte, 0xEE)

	// section 12 disagrees with the data section in both directions
	dataOneSegCountTwo := func() []byte {
		w := dataModule(append(uleb(1), segAt0()...))
		return append(w, buildSec(12, uleb(2))...)
	}()
	// zero data segments, so a dropped count-read check (c12 read as 0)
	// matches the data section and the module is accepted outright
	dataCount12EOF := func() []byte {
		w := assemble([]secSpec{
			{5, memOnePage}, {7, uleb(0)}, {11, uleb(0)},
			{0, buildNameCustom(spinNames())},
		})
		return append(w, buildSec(12, []byte{0x80})...)
	}()
	// the other direction: section 12 declares fewer segments than the
	// data section holds (review 1379 item 1: `!=` -> `>` survived)
	dataTwoSegsCountOne := func() []byte {
		d := append(uleb(2), segAt0()...)
		d = append(d, segAt0()...)
		return append(dataModule(d), buildSec(12, uleb(1))...)
	}()
	dataCount12Trailing := func() []byte {
		return append(dataModule(append(uleb(1), segAt0()...)), buildSec(12, []byte{0x01, 0x00})...)
	}()

	dataOffAfterEOF := dataModule(append(uleb(1), 0x00, 0x41, 0x00)) // offset expr consumed, then eof
	dataSizeEOF := dataModule(append(uleb(1), 0x00, 0x41, 0x00, 0x0b, 0xC8))

	// one global that stops after the valtype byte: without the per-entry
	// eof check the walk still errors (skipConstExpr's own eof), so this row
	// pins the check by its message.
	globalEntryEOF := assemble([]secSpec{
		{5, memOnePage}, {6, []byte{0x01, 0x7f}}, {7, uleb(0)},
		{11, append(uleb(1), dataSeg(0, []byte{1, 2, 3, 4})...)},
		{0, buildNameCustom(spinNames())},
	})

	// readName length overflows: 2^63 (the old *p+int(n) form wraps negative
	// and panics) and 2^64-1 (uint64(*p)+n wraps to 0 and passes).
	nameLenHuge := buildSec(0, append(uleb(1<<63), 0x61, 0x61))
	nameLenMax := buildSec(0, append(uleb(^uint64(0)), 0x61))

	tests := []struct {
		name    string // test name
		wasm    []byte // module bytes handed to rewriteGoWasm
		wantErr string // substring the error must contain
	}{
		{"section size runs past end of module", secPastEnd, "runs past end of module"},
		{"name subsection size runs past end", nameSubPastEnd, "name subsection 1"},
		{"name subsection size past end, later section", nameSubPastEndSecond, "name subsection 0: size"},
		{"name subsection count larger than its bytes", nameCountTooBig, "name subsection 1: entry"},
		{"section size uleb never terminates", secUlebNeverEnds, "leb128: eof"},
		{"import eof before kind", append(wasmHeader(), buildSec(2, importJustNames)...), "import 0"},
		{"import unknown kind", append(wasmHeader(), buildSec(2, importUnknownKind)...), "unknown import kind"},
		{"memory limits eof", append(wasmHeader(), memLimitsEOF...), "memory section"},
		{"global count larger than the section", append(wasmHeader(), globalCountTooBig...), "global section"},
		{"export section empty", exportEmpty, "export section"},
		{"data count uleb never terminates", dataCountUlebNeverEnds, "data section: count"},
		{"data segment flags eof", dataFlagsEOF, "data segment 0: flags"},
		{"data segment eof before offset", dataOffEOF, "eof before offset expression"},
		{"data segment offset not i32.const", dataOffNotConst, "offset is not i32.const"},
		{"data segment size runs past section", dataSizePastSec, "runs past end of section"},
		{"data segment negative offset", dataNegOffset, "beyond initial memory"},
		{"data segment past initial memory", dataPastMemory, "beyond initial memory"},
		// last: on the pre-check code this one dies in make() instead of
		// erroring, which can take the whole test process down with it
		{"memory pages over the wasm maximum", append(wasmHeader(), memPagesTooBig...), "exceeds the wasm maximum"},
		// round 1 (review 1361): count arms, the data walk's own fields,
		// and one-past-the-cap boundary rows
		{"import type index eof", goShapedModule(impKind0EOF), "import 0: type index"},
		{"import table limits eof", goShapedModule(impKind1EOF), "table limits"},
		{"import memory limits eof", goShapedModule(impKind2EOF), "memory limits"},
		{"import global flags eof", goShapedModule(impKind3One), "eof before global flags and type"},
		{"import count uleb never terminates", goShapedModule(impCountEOF), "import section: count"},
		{"global count uleb never terminates", globalCountEOFMod, "global section: count"},
		{"name subsection 1 count eof", nameSub1CountEOF, "name subsection 1: count"},
		{"name subsection size uleb eof", nameSubSizeEOF, "name subsection 0: leb128"},
		{"data count lower than segments", dataModule(twoSegsCountOne), "trailing bytes"},
		{"data trailing bytes after last segment", dataModule(segTrailingByte), "trailing bytes"},
		{"data count section disagrees", dataOneSegCountTwo, "data count section says 2 segments, data section has 1"},
		{"data count section below the data section's count", dataTwoSegsCountOne, "data count section says 1 segments, data section has 2"},
		{"data count section uleb eof", dataCount12EOF, "data count section"},
		{"data count section trailing bytes", dataCount12Trailing, "data count section"},
		{"data segment eof after offset expression", dataOffAfterEOF, "eof after offset expression"},
		{"global entry eof before mutability", globalEntryEOF, "eof before valtype and mutability"},
		{"data segment size uleb never terminates", dataSizeEOF, "data segment 0: size"},
		{"memory pages one over the wasm maximum", append(wasmHeader(), memPages65537...), "exceeds the wasm maximum"},
		{"custom section name length 2^63", append(wasmHeader(), nameLenHuge...), "runs past end"},
		{"custom section name length 2^64-1", append(wasmHeader(), nameLenMax...), "runs past end"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			err := rewriteErr(t, tt.wasm, tt.name)
			if err == nil {
				t.Fatalf("%s: rewriteGoWasm succeeded, want error containing %q", tt.name, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("%s: error %q does not contain %q", tt.name, err, tt.wantErr)
			}
		})
	}
}

// --- Round 1 (review 1361): property test over section payloads, boundary
// values, and byte identity on every guest the host tests build ---

// compilesUnderWazero returns nil when wasm is a module wazero accepts. The
// Fast path compiles the stripped output exactly this way (proc.go
// CompileModule), so this is the oracle for "the output is a valid module":
// anything wazero rejects fails loudly at instantiation, never silently.
func compilesUnderWazero(t *testing.T, wasm []byte) error {
	t.Helper()
	rt := wazero.NewRuntime(bgCtx)
	defer rt.Close(bgCtx)
	_, err := rt.CompileModule(bgCtx, wasm)
	return err
}

// secSpec is one section of a module under construction.
type secSpec struct {
	id      byte   // wasm section id
	payload []byte // section payload (framing added by assemble)
}

func assemble(secs []secSpec) []byte {
	w := wasmHeader()
	for _, s := range secs {
		w = append(w, buildSec(s.id, s.payload)...)
	}
	return w
}

// impFunc, impTable, impMem and impGlobal build one import-section entry of
// each kind; rewriteGoWasm walks all four arms.
func impFunc(mod, field string, typeIdx uint64) []byte {
	p := append(wasmName(mod), wasmName(field)...)
	p = append(p, 0x00)
	return append(p, uleb(typeIdx)...)
}

func impTable(mod, field string) []byte {
	p := append(wasmName(mod), wasmName(field)...)
	return append(p, 0x01, 0x70, 0x00, 0x01) // kind 1, funcref, limits min 1
}

func impMem(mod, field string) []byte {
	p := append(wasmName(mod), wasmName(field)...)
	return append(p, 0x02, 0x00, 0x01) // kind 2, limits min 1 page
}

func impGlobal(mod, field string) []byte {
	p := append(wasmName(mod), wasmName(field)...)
	return append(p, 0x03, 0x7f, 0x00) // kind 3, i32, immutable
}

// buildNameCustomFull is the "name" custom section with subsections 0
// (module name), 1 (function names) and 2 (local names). Subsections 1 and 2
// are padded past 128 bytes of content, so their size (and count) ULEBs are
// multi-byte and a one-byte cut can split them.
func buildNameCustomFull(module string, entries []nameEntry) []byte {
	payload := append(uleb(4), "name"...)
	sub := func(id byte, content []byte) {
		payload = append(payload, id)
		payload = append(payload, uleb(uint64(len(content)))...)
		payload = append(payload, content...)
	}
	sub(0x00, wasmName(module))
	// subsection 1 (function names): all entries first, then the count, so
	// the padding entries are part of the declared count (wazero decodes
	// this subsection too and rejects a short one).
	var fnEntries []byte
	nfns := 0
	for _, e := range entries {
		fnEntries = append(fnEntries, uleb(e.idx)...)
		fnEntries = append(fnEntries, wasmName(e.name)...)
		nfns++
	}
	for i := 0; len(fnEntries) < 130; i++ {
		fnEntries = append(fnEntries, uleb(uint64(len(entries)+i))...)
		fnEntries = append(fnEntries, wasmName(fmt.Sprintf("pad%022d", i))...)
		nfns++
	}
	var fns []byte
	fns = append(fns, uleb(uint64(nfns))...)
	fns = append(fns, fnEntries...)
	sub(0x01, fns)
	// subsection 2 (local names): one function (index 0) with many locals;
	// wazero decodes this subsection, so its structure must be real.
	var locEntries []byte
	nlocals := 0
	for i := 0; len(locEntries) < 130; i++ {
		locEntries = append(locEntries, uleb(0)...) // local index 0
		locEntries = append(locEntries, wasmName(fmt.Sprintf("local%019d", i))...)
		nlocals++
	}
	var locals []byte
	locals = append(locals, uleb(1)...) // one function with locals
	locals = append(locals, uleb(0)...) // function index 0
	locals = append(locals, uleb(uint64(nlocals))...)
	locals = append(locals, locEntries...)
	sub(0x02, locals)
	return payload
}

// propEntries are the function names rewriteGoWasm requires.
func propEntries() []nameEntry {
	return []nameEntry{{0, "wasm_pc_f_loop"}, {1, "runtime.poll_oneoff"}}
}

// propModule1 is a validator-valid module exercising every section walk
// except the memory-import arm: a memory import plus the defined memory
// section would be two memories, which no validator accepts (that arm is
// covered by propModule2 and by the "import memory limits eof" row). The
// last data segment is 200 bytes, so its size ULEB is two bytes and a cut
// can split it.
func propModule1() []secSpec {
	typ := append(uleb(1), 0x60, 0x00, 0x00) // one type: () -> ()
	var imp []byte
	imp = append(imp, uleb(3)...)
	imp = append(imp, impFunc("e", "f", 0)...)
	imp = append(imp, impTable("e", "t")...)
	imp = append(imp, impGlobal("e", "g")...)
	glob := append(uleb(2), 0x7f, 0x00, 0x41, 0x00, 0x0b) // i32.const 0
	glob = append(glob, 0x7e, 0x00, 0x42, 0x01, 0x0b)     // i64.const 1
	exp := append(uleb(1), wasmName("mem")...)
	exp = append(exp, 0x02, 0x00)
	big := make([]byte, 200)
	for i := range big {
		big[i] = byte(i)
	}
	var data []byte
	data = append(data, uleb(2)...)
	data = append(data, dataSeg(0, []byte{1, 2, 3, 4})...)
	data = append(data, dataSeg(100, big)...)
	return []secSpec{
		{1, typ}, {2, imp}, {5, memOnePage}, {6, glob}, {7, exp},
		{12, uleb(2)}, {11, data},
		{0, buildNameCustomFull("prop1", propEntries())},
	}
}

// propModule2 covers the memory-import arm: the memory is imported (so there
// is no memory section and minPages stays 0), and both data segments are
// zero-length at offset 0 so they fit the empty initial image.
func propModule2() []secSpec {
	typ := append(uleb(1), 0x60, 0x00, 0x00)
	var imp []byte
	imp = append(imp, uleb(4)...)
	imp = append(imp, impFunc("e", "f", 0)...)
	imp = append(imp, impTable("e", "t")...)
	imp = append(imp, impMem("e", "m")...)
	imp = append(imp, impGlobal("e", "g")...)
	glob := append(uleb(1), 0x7f, 0x00, 0x41, 0x00, 0x0b)
	exp := append(uleb(1), wasmName("t")...)
	exp = append(exp, 0x01, 0x00) // export the imported table
	var data []byte
	data = append(data, uleb(2)...)
	data = append(data, dataSeg(0, nil)...)
	data = append(data, dataSeg(0, nil)...)
	return []secSpec{
		{1, typ}, {2, imp}, {6, glob}, {7, exp},
		{12, uleb(2)}, {11, data},
		{0, buildNameCustomFull("prop2", propEntries())},
	}
}

// TestRewriteGoWasmSectionPayloadCuts is the review 1361 property: for every
// section whose content the rewriter walks (name custom 0, import 2, memory
// 5, global 6, data 11, data count 12), cut the payload at every byte offset
// and rewrite the section's size header to the cut length, so the framing
// stays consistent and the walk itself is what must fail. Every cut must
// error and must not panic. A cut that still parses (only the name custom
// section can lose whole trailing subsections) must produce a valid module,
// checked by compiling the stripped output with wazero, the same compile the
// Fast path does. The export and type sections are not cut: the rewriter
// copies them verbatim into the output (export entries are not walked; only
// the count is read), so wazero's compile of the stripped module rejects a
// truncated one loudly -- an error, never a silent divergence.
func TestRewriteGoWasmSectionPayloadCuts(t *testing.T) {
	walked := map[byte]bool{0: true, 2: true, 5: true, 6: true, 11: true, 12: true}
	mods := []struct {
		name string
		secs []secSpec
	}{{"defined-memory", propModule1()}, {"imported-memory", propModule2()}}
	for _, mod := range mods {
		full := assemble(mod.secs)
		info, err := rewriteByNames(full)
		if err != nil {
			t.Fatalf("%s: uncut module must rewrite: %v", mod.name, err)
		}
		if err := compilesUnderWazero(t, info.stripped); err != nil {
			t.Fatalf("%s: uncut module's stripped output must compile: %v", mod.name, err)
		}
		for i, s := range mod.secs {
			if !walked[s.id] {
				continue
			}
			for cut := 0; cut < len(s.payload); cut++ {
				secs := make([]secSpec, len(mod.secs))
				copy(secs, mod.secs)
				secs[i].payload = s.payload[:cut]
				label := fmt.Sprintf("%s: section %d cut to %d of %d bytes", mod.name, s.id, cut, len(s.payload))
				err := rewriteErr(t, assemble(secs), label)
				if err == nil {
					if s.id != 0 {
						t.Fatalf("%s: accepted a truncated section (want an error)", label)
					}
					// Only the name custom section can lose whole trailing
					// subsections to a cut; the names it needs stay in
					// subsection 1. What is accepted must still be valid.
					info, _ := rewriteByNames(assemble(secs))
					if err := compilesUnderWazero(t, info.stripped); err != nil {
						t.Fatalf("%s: accepted, but the stripped output does not compile: %v", label, err)
					}
					continue
				}
				if strings.Contains(err.Error(), "panic") {
					t.Fatalf("%s: error mentions panic: %v", label, err)
				}
			}
		}
	}
}

// TestRewriteGoWasmBoundaryValues pins the exact bounds, not just "some
// bound": the page cap at exactly 65536 (the wasm v1 maximum), a segment
// ending exactly at the end of memory, and a zero-length segment at offset
// == memory size are all valid and must be accepted.
func TestRewriteGoWasmBoundaryValues(t *testing.T) {
	t.Run("memory exactly 65536 pages", func(t *testing.T) {
		// info.initImage is 4 GiB. Left to the GC, it doubles the heap goal
		// and the tests that follow pile ~6 GiB of garbage on top before the
		// next cycle (host binary RSS 10,495,960 kB, about 10.0 GiB, at
		// GOMAXPROCS=2, job hostrss4-1113), past the CI memory cap. Collect
		// it when the subtest ends.
		t.Cleanup(debug.FreeOSMemory)
		mem := append(uleb(1), 0x00)
		mem = append(mem, uleb(maxWasmMemoryPages)...)
		w := assemble([]secSpec{
			{5, mem}, {7, uleb(0)}, {11, append(uleb(1), dataSeg(0, []byte{1, 2, 3, 4})...)},
			{0, buildNameCustom(spinNames())},
		})
		info, err := rewriteByNames(w)
		if err != nil {
			t.Fatalf("65536 pages (exactly the wasm maximum) must be accepted: %v", err)
		}
		if info.minPages != maxWasmMemoryPages || uint64(len(info.initImage)) != uint64(maxWasmMemoryPages)*65536 {
			t.Fatalf("minPages=%d initImage=%d bytes, want %d pages / %d bytes",
				info.minPages, len(info.initImage), maxWasmMemoryPages, uint64(maxWasmMemoryPages)*65536)
		}
	})
	t.Run("segment ends exactly at memory end", func(t *testing.T) {
		w := assemble([]secSpec{
			{5, memOnePage}, {7, uleb(0)}, {11, append(uleb(1), dataSeg(65532, []byte{9, 9, 9, 9})...)},
			{0, buildNameCustom(spinNames())},
		})
		info, err := rewriteByNames(w)
		if err != nil {
			t.Fatalf("a segment ending exactly at the end of memory must be accepted: %v", err)
		}
		if !bytes.Equal(info.initImage[65532:], []byte{9, 9, 9, 9}) {
			t.Fatalf("initImage tail = %v, want [9 9 9 9]", info.initImage[65532:])
		}
	})
	t.Run("zero-length segment at memory end", func(t *testing.T) {
		w := assemble([]secSpec{
			{5, memOnePage}, {7, uleb(0)}, {11, append(uleb(1), dataSeg(65536, nil)...)},
			{0, buildNameCustom(spinNames())},
		})
		if _, err := rewriteByNames(w); err != nil {
			t.Fatalf("a zero-length segment at offset == memory size must be accepted: %v", err)
		}
	})
}

// guestsAB is every guest package the host tests build: every guest under
// host/testdata plus the three outside it (review 1361 checked ten; refactor
// step 12 PR 12.2 added the other fourteen under host/testdata).
// syscalltest needs the stdoverlay syscall set, so guestWasmFor builds it
// through syscallWasm.
var guestsAB = []string{
	"./testdata/accmode", "./testdata/calllat", "./testdata/crcloop",
	"./testdata/diskstate", "./testdata/exectest", "./testdata/fsyncretry",
	"./testdata/killfsync", "./testdata/linuxfs", "./testdata/loopback",
	"./testdata/memhog",
	"./testdata/netrealism", "./testdata/osyncshort", "./testdata/partdrop",
	"./testdata/seekshut", "./testdata/spin", "./testdata/spinmix",
	"./testdata/spinwrite", "./testdata/supervisor", "./testdata/syscalltest",
	"./testdata/walmarker", "./testdata/walrecover", "./testdata/yieldlong",
	"../disk/probeguest", "../mangosim/mmap/probeguest", "../simnet/udpprobe",
}

var (
	// guestsMu guards guestsWasm: the built guest bytes, cached so -count
	// runs do not rebuild them.
	guestsMu   sync.Mutex
	guestsWasm = map[string][]byte{}
)

func guestWasmFor(t *testing.T, pkg string) []byte {
	t.Helper()
	guestsMu.Lock()
	w := guestsWasm[pkg]
	guestsMu.Unlock()
	if w != nil {
		return w
	}
	if pkg == "./testdata/syscalltest" {
		w = syscallWasm(t)
	} else {
		w = buildWasm(t, pkg)
	}
	guestsMu.Lock()
	guestsWasm[pkg] = w
	guestsMu.Unlock()
	return w
}

// sameRewriteOut fails t unless before and after describe the same rewrite.
func sameRewriteOut(t *testing.T, label string, before, after *wasmInfo) {
	t.Helper()
	if !bytes.Equal(before.stripped, after.stripped) {
		t.Fatalf("%s: stripped output changed (%d vs %d bytes)", label, len(before.stripped), len(after.stripped))
	}
	if !bytes.Equal(before.initImage, after.initImage) {
		t.Fatalf("%s: initImage changed (%d vs %d bytes)", label, len(before.initImage), len(after.initImage))
	}
	if before.minPages != after.minPages || before.nGlobals != after.nGlobals ||
		before.numImportFns != after.numImportFns || before.pcFPollOneoff != after.pcFPollOneoff {
		t.Fatalf("%s: info fields changed: before(minPages=%d nGlobals=%d numImportFns=%d pcFPollOneoff=%d) "+
			"after(minPages=%d nGlobals=%d numImportFns=%d pcFPollOneoff=%d)", label,
			before.minPages, before.nGlobals, before.numImportFns, before.pcFPollOneoff,
			after.minPages, after.nGlobals, after.numImportFns, after.pcFPollOneoff)
	}
	if len(before.funcIdx) != len(after.funcIdx) {
		t.Fatalf("%s: funcIdx size changed (%d vs %d)", label, len(before.funcIdx), len(after.funcIdx))
	}
	for k, v := range before.funcIdx {
		if got, ok := after.funcIdx[k]; !ok || got != v {
			t.Fatalf("%s: funcIdx[%q] = %d (present %v), want %d", label, k, got, ok, v)
		}
	}
	// The field checks above name what differs; this one holds every
	// field, so a field added to wasmInfo later is compared too.
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("%s: wasmInfo differs in a field the checks above do not name", label)
	}
}

// TestRewriteGoWasmGuestsIdentity A/Bs the pre-change parser against the
// current one on every guest the host tests build: valid modules must come
// out byte-identical (stripped module, initial image and every info field).
func TestRewriteGoWasmGuestsIdentity(t *testing.T) {
	for _, pkg := range guestsAB {
		pkg := pkg
		t.Run(strings.NewReplacer("/", "_", ".", "_").Replace(pkg), func(t *testing.T) {
			wasm := guestWasmFor(t, pkg)
			before, err := origRewriteGoWasm(wasm)
			if err != nil {
				t.Fatalf("setup: origRewriteGoWasm: %v", err)
			}
			after, err := rewriteUnwatched(wasm)
			if err != nil {
				t.Fatalf("rewriteGoWasm rejected a valid guest: %v", err)
			}
			sameRewriteOut(t, pkg+" vs orig", before, after)
			presplit, err := preSplitRewriteGoWasm(wasm)
			if err != nil {
				t.Fatalf("setup: preSplitRewriteGoWasm: %v", err)
			}
			sameRewriteOut(t, pkg+" vs presplit", presplit, after)
		})
	}
}

// rewriteCase is one module fed to both rewriters by
// TestRewriteGoWasmSplitIdentity.
type rewriteCase struct {
	label string // which module and which change, for the failure message
	wasm  []byte // the module bytes
}

// splitCorpus is the split pin's input: each hand-built module (valid ones,
// one with two import sections, one with repeated function names, one with
// no name section) whole, cut at every byte, with every byte replaced by
// each of mutantBytes, and with each of its sections duplicated by a second
// copy whose payload differs (dupSectionVariants: the walk keeps the last
// of two same-id sections, and that must hold for every id it records, not
// just import and name); the spin guest whole, cut at and around every
// section boundary, and with each of the first 16 bytes of every section
// (id, size, payload start) set to 0x00 and to 0xff. The exact 65536-page
// memory cap is left to TestRewriteGoWasmBoundaryValues: here it would hold
// two 4 GiB images at once.
func splitCorpus(t *testing.T) []rewriteCase {
	t.Helper()
	mutantBytes := []byte{0x00, 0x01, 0x02, 0x7f, 0x80, 0xff}
	var cs []rewriteCase
	// Two import sections: the imported function counts add up.
	twoImports := propModule1()
	for i, s := range twoImports {
		if s.id == 2 {
			twoImports = append(twoImports[:i+1:i+1], twoImports[i:]...)
			break
		}
	}
	// A name repeated within a name section and across two of them: the
	// last entry wins.
	repeatedNames := wasmHeader()
	repeatedNames = append(repeatedNames, buildSec(0, buildNameCustom([]nameEntry{
		{0, "wasm_pc_f_loop"}, {1, "runtime.poll_oneoff"}, {2, "wasm_pc_f_loop"}}))...)
	repeatedNames = append(repeatedNames, buildSec(0, buildNameCustom([]nameEntry{{3, "runtime.poll_oneoff"}}))...)
	repeatedNames = append(repeatedNames, buildSec(5, memOnePage)...)
	repeatedNames = append(repeatedNames, buildSec(7, uleb(0))...)
	repeatedNames = append(repeatedNames, buildSec(11, dataAt0())...)
	hand := []rewriteCase{
		{"miniGoWasm", miniGoWasm()},
		{"propModule1", assemble(propModule1())},
		{"propModule2", assemble(propModule2())},
		{"dataAt0 module", dataModule(dataAt0())},
		{"two import sections", assemble(twoImports)},
		{"repeated names", repeatedNames},
	}
	for _, h := range hand {
		if _, err := preSplitRewriteGoWasm(h.wasm); err != nil {
			t.Fatalf("setup: %s must rewrite whole: %v", h.label, err)
		}
	}
	// No name section, so the export pass fails: a mutated data section
	// fails the image pass too, and the image error must come first.
	noNames := wasmHeader()
	noNames = append(noNames, buildSec(5, memOnePage)...)
	noNames = append(noNames, buildSec(7, uleb(0))...)
	noNames = append(noNames, buildSec(11, dataAt0())...)
	hand = append(hand, rewriteCase{"no name section", noNames})
	for _, h := range hand {
		cs = append(cs, h)
		for k := 0; k < len(h.wasm); k++ {
			cs = append(cs, rewriteCase{fmt.Sprintf("%s[:%d]", h.label, k), h.wasm[:k]})
		}
		for i := range h.wasm {
			for _, b := range mutantBytes {
				if h.wasm[i] == b {
					continue
				}
				w := append([]byte(nil), h.wasm...)
				w[i] = b
				cs = append(cs, rewriteCase{fmt.Sprintf("%s[%d]=%#x", h.label, i, b), w})
			}
		}
	}
	cs = append(cs, dupSectionVariants(t, hand)...)
	spin := spinGuest(t)
	cs = append(cs, rewriteCase{"spin", spin})
	for _, k := range sectionCuts(spin) {
		if k >= 0 && k <= len(spin) {
			cs = append(cs, rewriteCase{fmt.Sprintf("spin[:%d]", k), spin[:k]})
		}
	}
	for p := 8; p < len(spin); {
		start := p
		p++
		n, err := readULEB(spin, &p)
		if err != nil {
			t.Fatalf("setup: spin guest section at %d: %v", start, err)
		}
		for i := start; i < start+16 && i < len(spin); i++ {
			for _, b := range []byte{0x00, 0xff} {
				if spin[i] == b {
					continue
				}
				w := append([]byte(nil), spin...)
				w[i] = b
				cs = append(cs, rewriteCase{fmt.Sprintf("spin[%d]=%#x", i, b), w})
			}
		}
		p += int(n)
	}
	return cs
}

// moduleSections splits a whole module into its sections. It fails the test
// on a module that does not parse whole; every hand-built corpus module
// does (the corpus setup just rewrote all of them but "no name section",
// which fails in the export pass, after the walk).
func moduleSections(t *testing.T, wasm []byte) []secSpec {
	t.Helper()
	var secs []secSpec
	p := 8
	for p < len(wasm) {
		id := wasm[p]
		p++
		n, err := readULEB(wasm, &p)
		if err != nil {
			t.Fatalf("setup: section %d at %d: %v", id, p, err)
		}
		if n > uint64(len(wasm)-p) {
			t.Fatalf("setup: section %d: size %d runs past the module end", id, n)
		}
		secs = append(secs, secSpec{id, wasm[p : p+int(n)]})
		p += int(n)
	}
	return secs
}

// dupSectionPayload builds the payload of a section's second copy: a value
// the section walk records differently from orig, so a variant with both
// sections tells the two apart whichever of them the walk keeps. Ids the
// walk only copies to the output (type, table, element, code, ...) get orig
// plus one byte: both copies pass through verbatim either way.
func dupSectionPayload(id byte, orig []byte) []byte {
	q := 0
	switch id {
	case 0: // custom "name": the two names the rewrite needs, at index 100
		return buildNameCustom([]nameEntry{{100, "wasm_pc_f_loop"}, {101, "runtime.poll_oneoff"}})
	case 2: // import: one function import
		return impFunc("dup", "f", 0)
	case 5: // memory: one page more than orig (one fewer at the cap)
		min := uint64(1)
		if cnt, err := readULEB(orig, &q); err == nil && cnt == 1 {
			if m, err := skipLimits(orig, &q); err == nil {
				min = m
			}
		}
		if min < maxWasmMemoryPages {
			min++
		} else {
			min--
		}
		return append(append(uleb(1), 0x00), uleb(min)...)
	case 6: // global: one more i32.const 0 global than orig declares
		cnt, err := readULEB(orig, &q)
		if err != nil {
			cnt = 0
		}
		dup := uleb(cnt + 1)
		for i := uint64(0); i <= cnt; i++ {
			dup = append(dup, 0x7f, 0x00, 0x41, 0x00, 0x0b)
		}
		return dup
	case 7: // export: the same entries, count one higher
		ecnt, err := readULEB(orig, &q)
		if err != nil {
			// orig's count does not parse: one well-formed memory export
			return append(append(uleb(1), wasmName("d")...), 0x02, 0x00)
		}
		return append(uleb(ecnt+1), orig[q:]...)
	case 11: // data: one 4-byte segment at 0, different bytes than dataAt0
		return append(uleb(1), dataSeg(0, []byte{9, 9, 9, 9})...)
	case 12: // data count: one more segment than orig declares
		c12, err := readULEB(orig, &q)
		if err != nil {
			c12 = 0
		}
		return uleb(c12 + 1)
	}
	return append(append([]byte(nil), orig...), 0x00)
}

// dupWantIDs is the section ids the walk records: every one of them must
// get at least one duplicated variant, so the corpus keeps its "two of id
// X" input for each (dupSectionVariants fails the setup when one does not,
// for example because a hand-built module was dropped or the loop skips
// the id). Ids outside the list are not an error: the hand-built modules
// hold other sections too, and their variants keep being built.
var dupWantIDs = []byte{0, 2, 5, 6, 7, 11, 12}

// dupSectionVariants is the review 2519 B1 corpus transform: for every
// hand-built module and every section of it, a variant with a second copy
// of that section, inserted right after the original, whose payload
// differs (dupSectionPayload). scanSections keeps the last of two same-id
// sections (exportSec, dataSec, dataCnt, minPages, nGlobals), and funcIdx
// and numImportFns accumulate across copies; the oracle does the same. So
// every section id the walk records -- 0, 2, 5, 6, 7, 11 and 12 across
// these modules -- gets a "two of id X" input, and a walk that keeps the
// first (or records them in another order) diverges from the oracle here
// instead of passing single-section modules unnoticed.
func dupSectionVariants(t *testing.T, hand []rewriteCase) []rewriteCase {
	t.Helper()
	var cs []rewriteCase
	duped := map[byte]bool{}
	for _, h := range hand {
		secs := moduleSections(t, h.wasm)
		for i, s := range secs {
			dup := dupSectionPayload(s.id, s.payload)
			if bytes.Equal(dup, s.payload) {
				t.Fatalf("setup: %s: section %d duplicate payload equals the original", h.label, s.id)
			}
			variant := append(secs[:i+1:i+1], secSpec{s.id, dup})
			variant = append(variant, secs[i+1:]...)
			cs = append(cs, rewriteCase{
				fmt.Sprintf("%s: section %d (#%d) duplicated", h.label, s.id, i),
				assemble(variant),
			})
			duped[s.id] = true
		}
	}
	for _, id := range dupWantIDs {
		if !duped[id] {
			t.Fatalf("setup: no hand-built module gave a duplicated section %d: the \"two of id %d\" input is gone; add a module with that section or fix the loop", id, id)
		}
	}
	return cs
}

// rewriteRecover is rewrite(wasm) with a panic turned into an error that
// says so, so the comparison below reports it instead of dying.
func rewriteRecover(rewrite func([]byte) (*wasmInfo, error), wasm []byte) (info *wasmInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			info, err = nil, fmt.Errorf("PANIC: %v", r)
		}
	}()
	return rewrite(wasm)
}

// TestRewriteGoWasmSplitIdentity pins rewriteGoWasm to its pre-split body
// (preSplitRewriteGoWasm) on every input of splitCorpus: the same error
// text, or no error and the same wasmInfo (sameRewriteOut). Unlike the A/B
// against origRewriteGoWasm it covers the error paths, which a split can
// reorder or reword without touching any valid module's output.
func TestRewriteGoWasmSplitIdentity(t *testing.T) {
	cs := splitCorpus(t)
	nErr, nTab := 0, 0
	spinImports := moduleTable(t, spinGuest(t)).info.numImportFns
	for _, c := range cs {
		want, wantErr := rewriteRecover(preSplitRewriteGoWasm, c.wasm)
		if wantErr != nil && strings.HasPrefix(wantErr.Error(), "PANIC") {
			t.Fatalf("%s: preSplitRewriteGoWasm panicked: %v", c.label, wantErr)
		}
		got, gotErr := rewriteRecover(rewriteByNames, c.wasm)
		if (wantErr == nil) != (gotErr == nil) || (wantErr != nil && wantErr.Error() != gotErr.Error()) {
			t.Fatalf("%s: error %v, want %v", c.label, gotErr, wantErr)
		}
		// The host's locator (the Go function table) on the same module:
		// never a panic, and where both locators succeed on a module with
		// the guest's imported-function count, the same rewrite. (A
		// mutation that changes that count leaves the name section's
		// absolute indices stale; the table's are imports + entry.)
		tab, tabErr := rewriteRecover(rewriteUnwatched, c.wasm)
		if tabErr != nil && strings.HasPrefix(tabErr.Error(), "PANIC") {
			t.Fatalf("%s: rewriteGoWasm: %v", c.label, tabErr)
		}
		if tabErr == nil && gotErr == nil && tab.numImportFns == spinImports {
			nTab++
			sameRewriteOut(t, c.label+" (table vs names)", got, tab)
		}
		if wantErr != nil {
			nErr++
			continue
		}
		sameRewriteOut(t, c.label, want, got)
	}
	// Vacuity guard: the corpus must reach both outcomes.
	if nErr == 0 || nErr == len(cs) {
		t.Fatalf("corpus of %d modules gave %d errors: want both outcomes", len(cs), nErr)
	}
	if nTab == 0 {
		t.Fatal("no module of the corpus rewrote by both locators")
	}
	t.Logf("%d modules, %d rejected with the same error, %d accepted with the same output, %d of them by the table too", len(cs), nErr, len(cs)-nErr, nTab)
}

// --- Byte-identity oracle: the pre-change code, frozen verbatim from
// origin/main e45c7c35. Only renamed; every unchecked slice is deliberate.

func origReadName(b []byte, p *int) (string, error) {
	n, err := readULEB(b, p)
	if err != nil {
		return "", err
	}
	if *p+int(n) > len(b) {
		return "", errors.New("name: eof")
	}
	s := string(b[*p : *p+int(n)])
	*p += int(n)
	return s, nil
}

func origSkipLimits(b []byte, p *int) (min uint64, err error) {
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

func origRewriteGoWasm(wasm []byte) (*wasmInfo, error) {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte("\x00asm")) {
		return nil, errors.New("not a wasm module")
	}
	info := &wasmInfo{funcIdx: map[string]uint32{}}
	out := append([]byte(nil), wasm[:8]...)
	var exportSec []byte
	var dataSec []byte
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
			return nil, err
		}
		payload := wasm[p : p+int(n)]
		p += int(n)
		secs = append(secs, sec{id, payload})
		q := 0
		switch id {
		case 0: // custom
			name, err := origReadName(payload, &q)
			if err != nil {
				return nil, err
			}
			if name != "name" {
				break
			}
			for q < len(payload) {
				sub := payload[q]
				q++
				sz, _ := readULEB(payload, &q)
				end := q + int(sz)
				if sub == 1 {
					cnt, _ := readULEB(payload, &q)
					for i := uint64(0); i < cnt; i++ {
						idx, _ := readULEB(payload, &q)
						fn, err := origReadName(payload, &q)
						if err != nil {
							return nil, err
						}
						info.funcIdx[fn] = uint32(idx)
					}
				}
				q = end
			}
		case 2: // import
			cnt, _ := readULEB(payload, &q)
			for i := uint64(0); i < cnt; i++ {
				if _, err := origReadName(payload, &q); err != nil {
					return nil, err
				}
				if _, err := origReadName(payload, &q); err != nil {
					return nil, err
				}
				kind := payload[q]
				q++
				switch kind {
				case 0:
					readULEB(payload, &q)
					info.numImportFns++
				case 1:
					q++
					origSkipLimits(payload, &q)
				case 2:
					origSkipLimits(payload, &q)
				case 3:
					q += 2
				}
			}
		case 5: // memory
			cnt, _ := readULEB(payload, &q)
			if cnt != 1 {
				return nil, fmt.Errorf("want 1 memory, have %d", cnt)
			}
			min, err := origSkipLimits(payload, &q)
			if err != nil {
				return nil, err
			}
			info.minPages = uint32(min)
		case 6: // global
			cnt, _ := readULEB(payload, &q)
			info.nGlobals = int(cnt)
		case 7:
			exportSec = payload
		case 11:
			dataSec = payload
		}
	}
	if exportSec == nil || dataSec == nil {
		return nil, errors.New("module has no export or data section")
	}
	// initial memory image
	info.initImage = make([]byte, uint64(info.minPages)*65536)
	q := 0
	cnt, _ := readULEB(dataSec, &q)
	for i := uint64(0); i < cnt; i++ {
		flags, _ := readULEB(dataSec, &q)
		if flags != 0 {
			return nil, fmt.Errorf("data segment %d: flags %d (only active segments of memory 0 are supported)", i, flags)
		}
		if dataSec[q] != 0x41 {
			return nil, fmt.Errorf("data segment %d: offset is not i32.const", i)
		}
		q++
		off, err := readSLEB(dataSec, &q)
		if err != nil {
			return nil, err
		}
		if dataSec[q] != 0x0b {
			return nil, fmt.Errorf("data segment %d: offset expr too long", i)
		}
		q++
		n, _ := readULEB(dataSec, &q)
		if int(off)+int(n) > len(info.initImage) {
			return nil, fmt.Errorf("data segment %d beyond initial memory", i)
		}
		copy(info.initImage[off:], dataSec[q:q+int(n)])
		q += int(n)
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
	ecnt, _ := readULEB(exportSec, &q)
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
