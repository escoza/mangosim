package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero"
)

// wazeroImportNames is what fastImportNames did before it read the import
// section itself: a full wazero CompileModule (0.2-0.47 s per process on a
// warm cache). It stays test-only: the equivalence tests pin the parser's
// import set to it for every module the tests can assemble or build.
func wazeroImportNames(wasm []byte) (map[string]bool, error) {
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	cm, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		return nil, err
	}
	got := map[string]bool{}
	for _, f := range cm.ImportedFunctions() {
		mod, name, _ := f.Import()
		got[mod+"."+name] = true
	}
	return got, nil
}

// uleb encodes n as an unsigned LEB128 (a full encoder: the malformed-input
// tests need lengths the one-byte leb of testWasm cannot spell).
func uleb(n uint32) []byte {
	var b []byte
	for {
		c := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			c |= 0x80
		}
		b = append(b, c)
		if n == 0 {
			return b
		}
	}
}

// wsec assembles one section: id, size, body.
func wsec(id byte, body []byte) []byte {
	return append(append([]byte{id}, uleb(uint32(len(body)))...), body...)
}

// wname encodes a length-prefixed name.
func wname(s string) []byte { return append(uleb(uint32(len(s))), s...) }

// wcat concatenates byte slices, so a malformed row reads as its pieces.
func wcat(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

// impWasmHeader is the header every synthetic module below starts with.
var impWasmHeader = []byte("\x00asm\x01\x00\x00\x00")

// impFuncE, impTableE, impMemE and impGlobalE encode one complete import
// entry of their kind.
func impFuncE(mod, name string) []byte {
	return append(append(wname(mod), wname(name)...), 0x00, 0x00) // function, type 0
}

func impTableE(mod, name string) []byte {
	return append(append(wname(mod), wname(name)...), 0x01, 0x70, 0x00, 0x01) // table, funcref, limits: min 1
}

func impMemE(mod, name string, maxed bool) []byte {
	e := append(wname(mod), wname(name)...)
	if maxed {
		return append(e, 0x02, 0x01, 0x01, 0x02) // memory, limits with max: min 1 max 2
	}
	return append(e, 0x02, 0x00, 0x01) // memory, limits: min 1
}

func impGlobalE(mod, name string) []byte {
	return append(append(wname(mod), wname(name)...), 0x03, 0x7f, 0x00) // global, i32, immutable
}

// impModule assembles a module: the header, one func() type, the import
// section holding entries, and data as a passive data segment (no defined
// memory: an imported and a defined one together would be multi-memory).
func impModule(data string, entries ...[]byte) []byte {
	b := append([]byte{}, impWasmHeader...)
	b = append(b, wsec(1, []byte{1, 0x60, 0, 0})...) // one type: func()
	if len(entries) > 0 {
		body := uleb(uint32(len(entries)))
		for _, e := range entries {
			body = append(body, e...)
		}
		b = append(b, wsec(2, body)...)
	}
	if data != "" {
		seg := append([]byte{1}, wname(data)...) // passive segment
		b = append(b, wsec(11, append([]byte{1}, seg...))...)
	}
	return b
}

// eqSets reports whether two import sets hold the same names.
func eqSets(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// fmtSet prints a set sorted, so a failure line is stable.
func fmtSet(m map[string]bool) string {
	var s []string
	for k := range m {
		s = append(s, k)
	}
	slices.Sort(s)
	return "{" + strings.Join(s, " ") + "}"
}

// impRow is one equivalence row: a module the parser and wazero must read
// the same.
type impRow struct {
	name string
	wasm []byte
}

// builtWasms returns the real guests the existing tests build (the fast-path
// test guest with and without the fast path, the exec-test guest) plus the
// one committed .wasm in the tree (the viewer's recorded report guest).
func builtWasms(t *testing.T) [][]byte {
	t.Helper()
	t.Chdir("../..")
	dir := t.TempDir()
	var out [][]byte
	for i, fp := range []string{"-fastpath=true", "-fastpath=false"} {
		path := filepath.Join(dir, fmt.Sprintf("g%d.wasm", i))
		if rc, so, se := runBuild(t, "-o", path, fp, "./fastpath/testguest"); rc != 0 {
			t.Fatalf("%s: rc=%d\n%s%s", fp, rc, so, se)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	path := filepath.Join(dir, "exectest.wasm")
	if rc, so, se := runBuild(t, "-o", path, "./host/testdata/exectest"); rc != 0 {
		t.Fatalf("exectest: rc=%d\n%s%s", rc, so, se)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, b)
	if b, err := os.ReadFile(filepath.Join("viewer", "testdata", "report", "v1", "test.wasm")); err != nil {
		t.Fatal(err)
	} else {
		out = append(out, b)
	}
	return out
}

// TestFastImportNamesMatchesWazero: for every module the tests can assemble
// or build, the import-section parser returns exactly the set a wazero
// CompileModule reports (ImportedFunctions), and no error where wazero gives
// none. Real guests are built here, so the test is skipped under -short.
func TestFastImportNamesMatchesWazero(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	rows := []impRow{
		{"both fast paths", testWasm(strings.Fields("mangosim.sha256_block mangosim.crc32_update"), "")},
		{"crc32 only", testWasm([]string{"mangosim.crc32_update"}, "")},
		{"no imports", testWasm(nil, "")},
		{"wrong module", testWasm([]string{"env.sha256_block", "env.crc32_update"}, "")},
		{"many imports", testWasm([]string{"a.f1", "b.f2", "c.f3", "mangosim.proc_spawn", "wasi_snapshot_preview1.fd_write"}, "")},
		{"memory import then function", impModule("", impMemE("env", "mem", false), impFuncE("mangosim", "sha256_block"))},
		{"memory import with max then function", impModule("", impMemE("env", "mem", true), impFuncE("mangosim", "crc32_update"))},
		{"table import then function", impModule("", impTableE("env", "tab"), impFuncE("mangosim", "sha256_block"))},
		{"global import then function", impModule("", impGlobalE("env", "g"), impFuncE("mangosim", "crc32_update"))},
		{"table, global, memory, then function", impModule("", impTableE("a", "t"), impGlobalE("b", "g"), impMemE("c", "m", true), impFuncE("mangosim", "sha256_block"))},
		{"memory import only, no function", impModule("", impMemE("env", "mem", false))},
		{"function import with data spelling an import", impModule("mangosim.sha256_block", impFuncE("env", "other"))},
		{"data spells mangosim.sha256_block, no imports", impModule("mangosim.sha256_block")},
		{"empty module", impWasmHeader},
	}
	for i, w := range builtWasms(t) {
		rows = append(rows, impRow{fmt.Sprintf("built guest %d", i), w})
	}
	for _, c := range rows {
		got, err := fastImportNames(c.wasm)
		want, werr := wazeroImportNames(c.wasm)
		if werr != nil || err != nil {
			if werr == nil || err == nil {
				t.Errorf("%s: fastImportNames err %v, wazero err %v", c.name, err, werr)
			}
			continue
		}
		if !eqSets(got, want) {
			t.Errorf("%s: fastImportNames %s, wazero %s", c.name, fmtSet(got), fmtSet(want))
		}
	}
	// The data-segment point of the doc comment, asserted directly: a string
	// that merely spells an import name elsewhere is not an import.
	got, err := fastImportNames(impModule("mangosim.sha256_block"))
	if err != nil || len(got) != 0 {
		t.Errorf("data spelling an import: %s, err %v; want empty set, nil", fmtSet(got), err)
	}
}

// TestFastImportNamesMalformed: input that does not parse gives an error or
// the exact set, never a panic — and where the parser rejects, wazero
// rejects too.
func TestFastImportNamesMalformed(t *testing.T) {
	// leb6 spells a u32 as 6 LEB128 bytes: one more than the format allows.
	leb6 := []byte{0x81, 0x80, 0x80, 0x80, 0x80, 0x00}
	impSec := func(body ...[]byte) []byte { // one entry claimed, then its pieces
		return wsec(2, wcat(append([][]byte{{1}}, body...)...))
	}
	rows := []struct {
		name     string
		wasm     []byte
		want     map[string]bool // nil: an error is required
		noWazero bool            // wazero dies on this input (see the count row), so only the parser's own verdict is asserted
	}{
		{"empty", nil, nil, false},
		{"short header", []byte("\x00asm\x01\x00"), nil, false},
		{"bad magic", []byte("sha256_block crc32_update"), nil, false},
		{"wrong version", []byte("\x00asm\x02\x00\x00\x00"), nil, false},
		{"version truncated", []byte("\x00asm\x01\x00\x00"), nil, false},
		{"section size LEB 6 bytes", wcat(impWasmHeader, []byte{2}, leb6), nil, false},
		{"section size past the end", wcat(impWasmHeader, []byte{2}, uleb(9), []byte{0x01, 0x00, 0x00}), nil, false},
		// wazero is not asked to judge this one: its decodeImportSection
		// allocates from the claimed count before it validates it, and
		// 0xfffffff0 entries is a ~448 GiB makeslice (0x6ffffff900 bytes) —
		// the process is killed for out of memory (seen in a gate run), no
		// error is returned.
		{"import count past the end", wcat(impWasmHeader, wsec(2, uleb(0xfffffff0)), []byte{0x00}), nil, true},
		{"import count truncated", wcat(impWasmHeader, wsec(2, []byte{0x80})), nil, false},
		{"name LEB 6 bytes", wcat(impWasmHeader, impSec(leb6)), nil, false},
		// A 6-byte name-length LEB whose value is 1 and whose name byte
		// follows: the body is long enough that only the 5-byte bound
		// rejects it, not truncation (the 6-byte-loop mutant accepts it).
		{"name LEB 6 bytes with body", wcat(impWasmHeader, wsec(2, wcat(
			[]byte{0x01}, // one import
			[]byte{0x81, 0x80, 0x80, 0x80, 0x80, 0x00}, // module name length 1 in 6 bytes
			[]byte{'a'},
			[]byte{0x01, 'b', 0x00, 0x00}, // field "b", function, type 0
		))), nil, false},
		// A 5th LEB byte in 0x10..0x7f carries bits past 32; its low bits
		// read as a length of 0, so only the 5th-byte guard rejects it.
		{"name LEB 5th byte past 32 bits", wcat(impWasmHeader, wsec(2, wcat(
			[]byte{0x01},                         // one import
			[]byte{0x80, 0x80, 0x80, 0x80, 0x10}, // length 0 modulo 2^32
			[]byte{0x01, 'b', 0x00, 0x00},        // field "b", function, type 0
		))), nil, false},
		// An empty import section (02 01 00) is a valid module with zero
		// imports: the count bound is `>`, so zero imports at zero bytes
		// must parse (the `>=` mutant rejects it).
		{"empty import section", wcat(impWasmHeader, []byte{0x02, 0x01, 0x00}), map[string]bool{}, false},
		// Trailing bytes after the last import are refused (the
		// check-dropped mutant parses the import and ignores them).
		{"trailing bytes after the last import", wcat(impWasmHeader, wsec(2, wcat(
			uleb(1), impFuncE("mangosim", "sha256_block"), []byte{0x00},
		))), nil, false},
		// A second import section is refused (wazero rejects the order);
		// the first-only mutant reads the first and ignores the second.
		{"two import sections", wcat(impWasmHeader,
			wsec(2, uleb(0)),
			wsec(2, wcat(uleb(1), impFuncE("mangosim", "sha256_block"))),
		), nil, false},
		{"unknown import kind", wcat(impWasmHeader, impSec(wname("env"), wname("f"), []byte{0x09, 0x00})), nil, false},
		// A truncated section after the import section is still an error: the
		// parser scans every section, not only up to the imports.
		{"truncated section after imports", wcat(impModule("", impFuncE("mangosim", "sha256_block")), []byte{5, 0x7f, 0x01}), nil, false},
		// Each non-function import kind, followed by a function import: the
		// descriptor is skipped correctly and the function is read.
		{"memory then function", impModule("", impMemE("env", "mem", false), impFuncE("mangosim", "sha256_block")), map[string]bool{"mangosim.sha256_block": true}, false},
		{"memory with max then function", impModule("", impMemE("env", "mem", true), impFuncE("mangosim", "crc32_update")), map[string]bool{"mangosim.crc32_update": true}, false},
		{"table then function", impModule("", impTableE("env", "tab"), impFuncE("mangosim", "sha256_block")), map[string]bool{"mangosim.sha256_block": true}, false},
		// A table import whose limits max is the u32 boundary 0xffffffff (the
		// LEB ff ff ff ff 0f): the 5th LEB byte 0x0f is the largest allowed,
		// so only the `>= 0x0f` boundary mutant rejects this module.
		{"table limits max 0xffffffff then function", impModule("", wcat(
			wname("env"), wname("tab"),
			[]byte{0x01, 0x70, 0x01, 0x01}, uleb(0xffffffff), // table, funcref, limits: min 1, max 0xffffffff
		), impFuncE("mangosim", "sha256_block")), map[string]bool{"mangosim.sha256_block": true}, false},
		{"global then function", impModule("", impGlobalE("env", "g"), impFuncE("mangosim", "crc32_update")), map[string]bool{"mangosim.crc32_update": true}, false},
		{"table, global, memory, then function", impModule("", impTableE("a", "t"), impGlobalE("b", "g"), impMemE("c", "m", true), impFuncE("mangosim", "sha256_block")), map[string]bool{"mangosim.sha256_block": true}, false},
	}
	// One entry claimed, but only a prefix of it is in the section: each
	// field of the entry (module name length, module name, field name
	// length, field name, kind byte, type index) truncated in turn.
	entry := impFuncE("mangosim", "sha256_block")
	for k := 1; k < len(entry); k++ {
		rows = append(rows, struct {
			name     string
			wasm     []byte
			want     map[string]bool
			noWazero bool
		}{fmt.Sprintf("entry truncated after byte %d of %d", k, len(entry)),
			wcat(impWasmHeader, impSec(entry[:k])), nil, false})
	}
	for _, c := range rows {
		got, err := fastImportNames(c.wasm)
		if c.want == nil {
			if err == nil {
				t.Errorf("%s: no error, got %s", c.name, fmtSet(got))
			}
			if !c.noWazero {
				if _, werr := wazeroImportNames(c.wasm); werr == nil {
					t.Errorf("%s: wazero accepts what the parser rejects", c.name)
				}
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
			continue
		}
		if !eqSets(got, c.want) {
			t.Errorf("%s: got %s, want %s", c.name, fmtSet(got), fmtSet(c.want))
		}
	}

	// On every prefix of a valid module with imports the parser agrees with
	// wazero: a prefix cut mid-section is malformed (both reject), but a cut
	// at a section end is still a valid module (both accept, empty set).
	full := impModule("", impMemE("env", "mem", true), impFuncE("mangosim", "sha256_block"))
	for k := 0; k < len(full); k++ {
		got, err := fastImportNames(full[:k])
		want, werr := wazeroImportNames(full[:k])
		if (err == nil) != (werr == nil) {
			t.Errorf("prefix of %d of %d bytes: fastImportNames err %v, wazero err %v", k, len(full), err, werr)
			continue
		}
		if err == nil && !eqSets(got, want) {
			t.Errorf("prefix of %d of %d bytes: got %s, wazero %s", k, len(full), fmtSet(got), fmtSet(want))
		}
	}
	if got, err := fastImportNames(full); err != nil || !got["mangosim.sha256_block"] {
		t.Errorf("full module: %s, err %v", fmtSet(got), err)
	}
}
