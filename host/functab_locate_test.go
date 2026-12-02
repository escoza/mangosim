package host

// Tests of the Fast rewrite's function lookup in the Go function table
// (locateGoFuncs, functab.go; tableFuncs, wasmrw.go): the table-derived
// indices are the name section's on every guest (the name section is the
// independent oracle, nameSectionFuncs), a stripped build rewrites and runs
// Fast with the same output, and every damaged table fails closed.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// nameSectionFuncs is the lookup the rewrite made before it read the Go
// function table, kept as the tests' oracle and as the locator of the
// hand-built modules, which have no table: the two indices from the wasm
// name section, with its error texts.
func nameSectionFuncs(_ *wasmScan, info *wasmInfo) (loop, poll uint32, err error) {
	loop, ok := info.funcIdx["wasm_pc_f_loop"]
	if !ok {
		return 0, 0, errors.New("no wasm_pc_f_loop in name section (not a Go wasm module?)")
	}
	poll, ok = info.funcIdx["runtime.poll_oneoff"]
	if !ok {
		return 0, 0, errors.New("no runtime.poll_oneoff in name section")
	}
	return loop, poll, nil
}

// rewriteByNames is the rewrite with the name-section oracle as its locator.
func rewriteByNames(wasm []byte) (*wasmInfo, error) {
	return rewriteGoWasmWith(wasm, nameSectionFuncs)
}

// rewriteUnwatched is the host's rewrite of a module watchGrow has not
// touched (no function appended).
func rewriteUnwatched(wasm []byte) (*wasmInfo, error) {
	return rewriteGoWasm(wasm, 0)
}

// tableOf is a module's walk, info (with initImage) and function-section
// count, for the tests that call locateGoFuncs on its memory directly.
type tableOf struct {
	info    *wasmInfo // scanSections' info; initImage set
	defined uint64    // the function section's count
	h       int       // offset of the pcHeader in info.initImage
}

// moduleTable walks wasm and builds its initial memory, failing t on error.
func moduleTable(t *testing.T, wasm []byte) tableOf {
	t.Helper()
	info := &wasmInfo{funcIdx: map[string]uint32{}}
	scan, err := scanSections(wasm, info)
	if err != nil {
		t.Fatal(err)
	}
	if info.initImage, err = buildInitImage(scan, info.minPages); err != nil {
		t.Fatal(err)
	}
	var defined uint64
	for _, s := range scan.secs {
		if s.id == 3 {
			q := 0
			defined, _ = readULEB(s.payload, &q)
		}
	}
	h, err := findPCHeader(info.initImage)
	if err != nil {
		t.Fatal(err)
	}
	return tableOf{info, defined, h}
}

// nameSecSpelling reports whether ns is the name section's spelling of the
// table name tab: the linker writes '_' for '·' and for some bytes ('/',
// ':', '(', '*', ')', ...), so after the '·', each byte is equal or '_'.
func nameSecSpelling(tab, ns string) bool {
	tab = strings.ReplaceAll(tab, "·", "_")
	if len(tab) != len(ns) {
		return false
	}
	for j := 0; j < len(tab); j++ {
		if tab[j] != ns[j] && ns[j] != '_' {
			return false
		}
	}
	return true
}

// nameSecByIndex is every entry of the name section's function names
// (subsection 1) by index, duplicate names included (funcIdx keeps one
// index per name).
func nameSecByIndex(t *testing.T, wasm []byte) map[uint32]string {
	t.Helper()
	byIdx := map[uint32]string{}
	for p := 8; p < len(wasm); {
		id := wasm[p]
		p++
		n, _ := readULEB(wasm, &p)
		payload := wasm[p : p+int(n)]
		p += int(n)
		q := 0
		if id != 0 {
			continue
		}
		if name, _ := readName(payload, &q); name != "name" {
			continue
		}
		for q < len(payload) {
			sub := payload[q]
			q++
			sz, _ := readULEB(payload, &q)
			end := q + int(sz)
			if sub == 1 {
				cnt, _ := readULEB(payload, &q)
				for k := uint64(0); k < cnt; k++ {
					idx, _ := readULEB(payload, &q)
					fn, err := readName(payload, &q)
					if err != nil {
						t.Fatal(err)
					}
					byIdx[uint32(idx)] = fn
				}
			}
			q = end
		}
	}
	return byIdx
}

// TestLocateGoFuncsMatchesNames (row 1): on every guest the host tests
// build, unstripped, table entry i names the function the name section puts
// at wasm index imports+i, for every i, the table has one entry per defined
// function, and the two located indices are the name section's.
func TestLocateGoFuncsMatchesNames(t *testing.T) {
	mods := map[string][]byte{"../guest": guestWasm}
	for _, pkg := range guestsAB {
		mods[pkg] = guestWasmFor(t, pkg)
	}
	for pkg, wasm := range mods {
		tb := moduleTable(t, wasm)
		byIdx := nameSecByIndex(t, wasm)
		var i uint64
		bad := 0
		err := walkFuncTable(tb.info.initImage, tb.h, func(name string, _ uint64) {
			idx := tb.info.numImportFns + uint32(i)
			if ns, ok := byIdx[idx]; !ok || !nameSecSpelling(name, ns) {
				if bad++; bad <= 3 {
					t.Errorf("%s: table entry %d is %q, the name section's index %d is %q", pkg, i, name, idx, ns)
				}
			}
			i++
		})
		if err != nil || i != tb.defined || i == 0 {
			t.Fatalf("%s: walk %v; %d table entries, %d defined functions", pkg, err, i, tb.defined)
		}
		loop, poll, err := locateGoFuncs(tb.info.initImage, tb.info.numImportFns, tb.defined, 0)
		wl, wp, werr := nameSectionFuncs(nil, tb.info)
		if err != nil || werr != nil || loop != wl || poll != wp {
			t.Fatalf("%s: located (%d, %d, %v), name section (%d, %d, %v)", pkg, loop, poll, err, wl, wp, werr)
		}
		if bad > 0 {
			t.Fatalf("%s: %d of %d entries differ", pkg, bad, i)
		}
		t.Logf("%s: %d functions, %d imports, wasm_pc_f_loop %d, runtime.poll_oneoff %d", pkg, i, tb.info.numImportFns, loop, poll)
	}
}

// buildStripped builds pkg for wasip1 linked as `go test` links: -s -w, no
// name section (asserted).
func buildStripped(t *testing.T, pkg string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "s.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-ldflags=-s -w", "-o", out, pkg)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(moduleTable(t, b).info.funcIdx); n != 0 {
		t.Fatalf("%s built -s -w still names %d functions", pkg, n)
	}
	return b
}

// withoutCustom is wasm with every custom section (id 0) dropped.
func withoutCustom(t *testing.T, wasm []byte) []byte {
	t.Helper()
	out := append([]byte(nil), wasm[:8]...)
	for p := 8; p < len(wasm); {
		start := p
		p++
		n, err := readULEB(wasm, &p)
		if err != nil {
			t.Fatal(err)
		}
		p += int(n)
		if wasm[start] != 0 {
			out = append(out, wasm[start:p]...)
		}
	}
	return out
}

// TestRewriteStripped (row 3): the guest less its custom sections (what -s
// -w changes in a module) rewrites, through the host's watch as Fast runs
// do, to the unstripped module's name-section rewrite less its custom
// sections: the same pc_f_loop export, pcFPollOneoff and initial image. A
// real -s -w build (whose build info, in data, records the flag) rewrites
// with the same pcFPollOneoff and is Fast.
func TestRewriteStripped(t *testing.T) {
	want, err := rewriteGoWasmWith(watched(t, guestWasm, 1), nameSectionFuncs)
	if err != nil {
		t.Fatal(err)
	}
	noCustom := withoutCustom(t, guestWasm)
	if n := len(moduleTable(t, noCustom).info.funcIdx); n != 0 {
		t.Fatalf("setup: %d names left", n)
	}
	got, err := rewriteGoWasm(watchGrow(noCustom))
	if err != nil {
		t.Fatalf("guest without custom sections: %v", err)
	}
	if !bytes.Equal(withoutCustom(t, got.stripped), withoutCustom(t, want.stripped)) {
		t.Fatal("the stripped module's rewrite differs from the unstripped one's outside custom sections")
	}
	if got.pcFPollOneoff != want.pcFPollOneoff || !bytes.Equal(got.initImage, want.initImage) {
		t.Fatalf("pcFPollOneoff %#x, image equal %v; want %#x", got.pcFPollOneoff, bytes.Equal(got.initImage, want.initImage), want.pcFPollOneoff)
	}
	stripped := buildStripped(t, "../guest")
	built, err := rewriteGoWasm(watchGrow(stripped))
	if err != nil || built.pcFPollOneoff != want.pcFPollOneoff || !DefaultCompiler().CanFast(stripped) {
		t.Fatalf("-s -w build: %v, pcFPollOneoff %#x (want %#x), CanFast %v", err, built.pcFPollOneoff, want.pcFPollOneoff, DefaultCompiler().CanFast(stripped))
	}
}

// watched is watchGrow(wasm), failing t unless it appended want functions.
func watched(t *testing.T, wasm []byte, want uint64) []byte {
	t.Helper()
	out, added := watchGrow(wasm)
	if added != want {
		t.Fatalf("watchGrow appended %d functions, want %d", added, want)
	}
	return out
}

// withMemoryMax is wasm with its memory declared with a maximum of 65536
// pages: a module watchGrow does not fit, so it appends nothing.
func withMemoryMax(t *testing.T, wasm []byte) []byte {
	t.Helper()
	out := append([]byte(nil), wasm[:8]...)
	for p := 8; p < len(wasm); {
		start := p
		id := wasm[p]
		p++
		n, err := readULEB(wasm, &p)
		if err != nil {
			t.Fatal(err)
		}
		payload := wasm[p : p+int(n)]
		p += int(n)
		if id != 5 {
			out = append(out, wasm[start:p]...)
			continue
		}
		q := 1 // one memory
		if payload[0] != 1 || payload[q] != 0 {
			t.Fatalf("setup: memory section %x", payload)
		}
		q++
		min, _ := readULEB(payload, &q)
		mem := append([]byte{1, 1}, uleb(min)...)
		out = append(out, buildSec(5, append(mem, uleb(maxWasmMemoryPages)...))...)
	}
	return out
}

// TestLocateGoFuncsAddedCount: the table count must be exactly the defined
// count less the functions the host appended: -1, 0 and +1 around it, with 0
// and with 1 appended, only 0 locates. End to end, the watched spin guest
// (1 appended) and one watchGrow does not fit (0 appended) are Fast, and
// either module with the other count is refused.
func TestLocateGoFuncsAddedCount(t *testing.T) {
	spin := spinGuest(t)
	tb := moduleTable(t, spin)
	for _, added := range []uint64{0, 1} {
		for _, d := range []int64{-1, 0, 1} {
			n := uint64(int64(tb.defined+added) + d)
			_, _, err := locateGoFuncs(tb.info.initImage, tb.info.numImportFns, n, added)
			if (err == nil) != (d == 0) {
				t.Errorf("added %d, defined %d (table %d): err %v", added, n, tb.defined, err)
			}
		}
	}
	w := watched(t, spin, 1)
	if _, err := rewriteGoWasm(w, 1); err != nil {
		t.Fatalf("watched spin, 1 appended: %v", err)
	}
	if _, err := rewriteGoWasm(w, 0); err == nil || !strings.Contains(err.Error(), "functions, the module defines") {
		t.Fatalf("watched spin taken as unwatched: %v", err)
	}
	if _, err := rewriteGoWasm(spin, 1); err == nil || !strings.Contains(err.Error(), "functions, the module defines") {
		t.Fatalf("unwatched spin taken as watched: %v", err)
	}
	unfit := withMemoryMax(t, spin)
	if got := watched(t, unfit, 0); !bytes.Equal(got, unfit) {
		t.Fatal("watchGrow changed the module with a memory maximum")
	}
	if err := DefaultCompiler().FastErr(unfit); err != nil {
		t.Fatalf("spin with a memory maximum (0 appended): %v", err)
	}
	if err := DefaultCompiler().FastErr(spin); err != nil {
		t.Fatalf("spin (1 appended): %v", err)
	}
}

// TestFastEqualsSlowStripped (row 4): the guest linked -s -w gives the same
// trace bytes with Fast on and off, with faults and kills, and the same as
// the unstripped build's.
func TestFastEqualsSlowStripped(t *testing.T) {
	stripped := buildStripped(t, "../guest")
	for _, seed := range []uint64{2, 7} {
		c := cfg(seed, false, true)
		slow, err := Run(stripped, c)
		if err != nil {
			t.Fatal(err)
		}
		c.Fast = true
		fast, err := Run(stripped, c)
		if err != nil {
			t.Fatal(err)
		}
		traceDiff(t, fmt.Sprintf("seed %d stripped: fast vs slow", seed), slow.Trace, fast.Trace)
		traceDiff(t, fmt.Sprintf("seed %d: stripped fast vs unstripped fast", seed), run(t, c).Trace, fast.Trace)
	}
}

// setEntryOff sets function i's entryOff, in its functab entry and in its
// _func alike (walkFuncTable requires the two to agree).
func setEntryOff(mem []byte, h int, i int, v uint32) {
	ftab := h + int(binary.LittleEndian.Uint64(mem[h+pcHeaderOffs+32:]))
	binary.LittleEndian.PutUint32(mem[ftab+8*i:], v)
	f := ftab + int(binary.LittleEndian.Uint32(mem[ftab+8*i+4:]))
	binary.LittleEndian.PutUint32(mem[f:], v)
}

// funcAt returns the _func address of each function, in table order.
func funcAt(t *testing.T, mem []byte, h int) (fs []uint64, names []string) {
	t.Helper()
	if err := walkFuncTable(mem, h, func(name string, f uint64) { fs, names = append(fs, f), append(names, name) }); err != nil {
		t.Fatal(err)
	}
	return fs, names
}

// TestLocateGoFuncsFailsClosed (row 7): every damage to the table's shape
// is an error, never a guessed index, on the spin guest's memory.
func TestLocateGoFuncsFailsClosed(t *testing.T) {
	tb := moduleTable(t, spinGuest(t))
	mem0, h, imports, defined := tb.info.initImage, tb.h, tb.info.numImportFns, tb.defined
	if _, _, err := locateGoFuncs(mem0, imports, defined, 0); err != nil {
		t.Fatalf("setup: the undamaged table: %v", err)
	}
	fs, names := funcAt(t, mem0, h)
	idx := map[string]int{}
	for i, n := range names {
		idx[n] = i
	}
	loopI, pollI := idx["wasm_pc_f_loop"], idx["runtime.poll_oneoff"]
	nameOff := func(m []byte, i int) []byte { return m[fs[i]+4 : fs[i]+8] }
	rename := func(m []byte, name, to string) {
		k := bytes.Index(m, []byte(name+"\x00"))
		if k < 0 || bytes.Count(m, []byte(name+"\x00")) != 1 || len(to) != len(name) {
			t.Fatalf("setup: %q is in memory %d times", name, bytes.Count(m, []byte(name+"\x00")))
		}
		copy(m[k:], to)
	}
	for _, c := range []struct {
		name    string              // the damage
		defined uint64              // the function count passed; 0 = the module's
		damage  func(m []byte)      // applied to a copy of the memory
		want    string              // in the error
		cut     func([]byte) []byte // the memory passed, if not the damaged copy
	}{
		{"no header", 0, func(m []byte) { m[h] ^= 0xff }, "no Go function table", nil},
		{"two headers", 0, func(m []byte) {
			end := (len(m) - pcHeaderSize) &^ 7
			copy(m[end:end+pcHeaderSize], m[h:h+pcHeaderSize])
		}, "2 valid headers", nil},
		{"wasm_pc_f_loop missing", 0, func(m []byte) { rename(m, "wasm_pc_f_loop", "wasm_pc_f_loox") }, "no wasm_pc_f_loop", nil},
		{"runtime.poll_oneoff missing", 0, func(m []byte) { rename(m, "runtime.poll_oneoff", "runtime.poll_oneofx") }, "no runtime.poll_oneoff", nil},
		{"wasm_pc_f_loop twice", 0, func(m []byte) { copy(nameOff(m, 0), nameOff(m, loopI)) }, "wasm_pc_f_loop at functions 0 and", nil},
		{"runtime.poll_oneoff twice", 0, func(m []byte) { copy(nameOff(m, len(fs)-1), nameOff(m, pollI)) }, "runtime.poll_oneoff at functions", nil},
		{"one function fewer defined", defined - 1, func([]byte) {}, "the module defines", nil},
		{"one function more defined", defined + 1, func([]byte) {}, "the module defines", nil},
		{"index out of range: loop past the defined functions", uint64(loopI), func([]byte) {}, "the module defines", nil},
		{"first entryOff not 0x1000", 0, func(m []byte) {
			for i := range fs {
				setEntryOff(m, h, i, uint32(goFuncValueOffset+1+i))
			}
		}, "function 0 (", nil},
		{"gap in entryOff", 0, func(m []byte) {
			for i := len(fs) / 2; i < len(fs); i++ {
				setEntryOff(m, h, i, uint32(goFuncValueOffset+1+i))
			}
		}, fmt.Sprintf("function %d (", len(fs)/2), nil},
		{"low bits set: loop's entryOff in full-PC form", 0, func(m []byte) { setEntryOff(m, h, loopI, uint32(goFuncValueOffset+loopI)<<16) }, "(wasm_pc_f_loop) has entryOff", nil},
		{"low bits set: poll's entryOff with bit 16", 0, func(m []byte) { setEntryOff(m, h, pollI, uint32(goFuncValueOffset+pollI)|1<<16) }, "(runtime.poll_oneoff) has entryOff", nil},
		{"low bits set: last entryOff one high", 0, func(m []byte) { setEntryOff(m, h, len(fs)-1, uint32(goFuncValueOffset+len(fs))) }, "has entryOff", nil},
		{"truncated memory", 0, func([]byte) {}, "runs past memory", func(m []byte) []byte {
			ftab := h + int(binary.LittleEndian.Uint64(m[h+pcHeaderOffs+32:]))
			return m[:ftab+8*len(fs)/2]
		}},
	} {
		m := append([]byte(nil), mem0...)
		c.damage(m)
		if c.cut != nil {
			m = c.cut(m)
		}
		d := defined
		if c.defined != 0 {
			d = c.defined
		}
		loop, poll, err := locateGoFuncs(m, imports, d, 0)
		if err == nil || !strings.Contains(err.Error(), c.want) || loop != 0 || poll != 0 {
			t.Errorf("%s: (%d, %d, %v), want an error with %q", c.name, loop, poll, err, c.want)
		}
	}
}

// TestLocateGoFuncsEntryOffBoundary (row 7, the entry check's two sides):
// entry k's entryOff is goFuncValueOffset+k and nothing else. For the first,
// a middle and the last entry, the value itself is accepted (and locates the
// same two indices) and the value one below and one above are refused at
// function k. The function count is untouched, so only the offset guard
// decides. A check that refuses only one side fails the other's rows.
func TestLocateGoFuncsEntryOffBoundary(t *testing.T) {
	tb := moduleTable(t, spinGuest(t))
	mem0, h, imports, defined := tb.info.initImage, tb.h, tb.info.numImportFns, tb.defined
	wantLoop, wantPoll, err := locateGoFuncs(mem0, imports, defined, 0)
	if err != nil {
		t.Fatalf("setup: the undamaged table: %v", err)
	}
	fs, _ := funcAt(t, mem0, h)
	for _, e := range []struct {
		which string
		k     int
	}{{"first", 0}, {"middle", len(fs) / 2}, {"last", len(fs) - 1}} {
		for _, d := range []int{-1, 0, 1} {
			m := append([]byte(nil), mem0...)
			setEntryOff(m, h, e.k, uint32(int(goFuncValueOffset)+e.k+d))
			loop, poll, err := locateGoFuncs(m, imports, defined, 0)
			name := fmt.Sprintf("%s entry %d, entryOff %+d from its value", e.which, e.k, d)
			if d == 0 {
				if err != nil || loop != wantLoop || poll != wantPoll {
					t.Errorf("%s: (%d, %d, %v), want (%d, %d, nil)", name, loop, poll, err, wantLoop, wantPoll)
				}
				continue
			}
			if want := fmt.Sprintf("function %d (", e.k); err == nil || !strings.Contains(err.Error(), want) || loop != 0 || poll != 0 {
				t.Errorf("%s: (%d, %d, %v), want an error with %q", name, loop, poll, err, want)
			}
		}
	}
}

// damageName returns wasm with the one NUL-terminated name in its data
// renamed to the same-length to: a table the rewrite refuses and the Go
// runtime does not read outside tracebacks.
func damageName(t *testing.T, wasm []byte, name, to string) []byte {
	t.Helper()
	old := []byte(name + "\x00")
	if n := bytes.Count(wasm, old); n != 1 || len(to) != len(name) {
		t.Fatalf("setup: %q is in the module %d times", name, n)
	}
	return bytes.Replace(wasm, old, []byte(to+"\x00"), 1)
}

// TestFailClosedSlowPath (row 7, end to end): a stripped guest whose table
// lacks either name is not Fast (CanFast false, a Fast run is an error, not a
// guess), and its non-Fast run gives the trace the undamaged build gives
// Fast.
func TestFailClosedSlowPath(t *testing.T) {
	stripped := buildStripped(t, "../guest")
	c := cfg(2, false, true)
	c.Fast = true
	want, err := Run(stripped, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range [][2]string{{"wasm_pc_f_loop", "wasm_pc_f_loox"}, {"runtime.poll_oneoff", "runtime.poll_oneofx"}} {
		bad := damageName(t, stripped, d[0], d[1])
		if DefaultCompiler().CanFast(bad) {
			t.Fatalf("%s renamed: CanFast is true", d[0])
		}
		c.Fast = true
		if _, err := Run(bad, c); err == nil || !strings.Contains(err.Error(), "no "+d[0]) {
			t.Fatalf("%s renamed: a Fast run gave %v, want the table's error", d[0], err)
		}
		c.Fast = false
		got, err := Run(bad, c)
		if err != nil {
			t.Fatal(err)
		}
		traceDiff(t, d[0]+" renamed, slow vs undamaged fast", want.Trace, got.Trace)
	}
}

// TestRewriteTableTruncated: the host's rewrite of a prefix of the spin
// guest is an error, never a panic, unless the prefix drops only custom
// sections (the name section among them): then it is the whole module's
// rewrite less those sections, with the same image and pcFPollOneoff.
func TestRewriteTableTruncated(t *testing.T) {
	wasm := spinGuest(t)
	whole, err := rewriteUnwatched(wasm)
	if err != nil {
		t.Fatal(err)
	}
	// customFrom[k]: k is a section boundary and every section from it on
	// is custom.
	customFrom := map[int]bool{len(wasm): true}
	var starts []int
	for p := 8; p < len(wasm); {
		starts = append(starts, p)
		p++
		n, _ := readULEB(wasm, &p)
		p += int(n)
	}
	for i := len(starts) - 1; i >= 0 && wasm[starts[i]] == 0; i-- {
		customFrom[starts[i]] = true
	}
	ok := 0
	for _, k := range append(sectionCuts(wasm), len(wasm)-1) {
		got, err := rewriteRecover(rewriteUnwatched, wasm[:k])
		if err != nil && strings.HasPrefix(err.Error(), "PANIC") {
			t.Fatalf("wasm[:%d]: %v", k, err)
		}
		if (err == nil) != customFrom[k] {
			t.Fatalf("wasm[:%d] (len %d, custom sections only after it: %v): err %v", k, len(wasm), customFrom[k], err)
		}
		if err == nil {
			ok++
			if !bytes.Equal(withoutCustom(t, got.stripped), withoutCustom(t, whole.stripped)) || got.pcFPollOneoff != whole.pcFPollOneoff || !bytes.Equal(got.initImage, whole.initImage) {
				t.Fatalf("wasm[:%d]: the rewrite differs from the whole module's", k)
			}
		}
	}
	if ok == 0 {
		t.Fatal("no prefix dropped only custom sections: the guest has no custom section after its data?")
	}
}
