package main

import (
	"bytes"
	"errors"
	"fmt"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/stdoverlay"
)

// fastImportNames returns the "module.name" of every function the wasm
// imports, read from its import section (binary section 2), not from a byte
// search: a string literal, data segment or name-section entry that merely
// spells "sha256_block" is not an import. Reading the section directly
// avoids a second compile of the guest (a warm wazero CompileModule costs
// 0.2-0.47 s per process, and the host has already compiled the module).
func fastImportNames(wasm []byte) (map[string]bool, error) {
	r := &wasmReader{b: wasm}
	if err := r.header(); err != nil {
		return nil, err
	}
	imports := map[string]bool{}
	seenImport := false
	for len(r.b) > 0 {
		id, body, err := r.section()
		if err != nil {
			return nil, err
		}
		if id != 2 {
			continue
		}
		// wasm allows at most one import section, and wazero refuses a
		// second one ("invalid section order"); so does this reader, so a
		// module that does not parse here does not parse there either.
		if seenImport {
			return nil, errors.New("wasm: more than one import section")
		}
		seenImport = true
		if err := importSection(body, imports); err != nil {
			return nil, err
		}
	}
	return imports, nil
}

// wasmReader reads the wasm binary header and section framing off a byte
// slice: the 8-byte header, then sections of (id, u32 size, body). The
// import section's body is read by the shared host reader
// (host.ImportFuncNames). Every method leaves r.b at the first unread byte
// and returns an error, not a panic, on input that does not parse.
type wasmReader struct {
	b []byte // what is left to read; methods consume from the front
}

// header consumes the magic and version: \0asm followed by version 1.
func (r *wasmReader) header() error {
	if !bytes.HasPrefix(r.b, []byte("\x00asm")) {
		return errors.New("wasm: bad magic")
	}
	if len(r.b) < 8 {
		return errors.New("wasm: truncated header")
	}
	if !bytes.Equal(r.b[4:8], []byte{1, 0, 0, 0}) {
		return errors.New("wasm: unsupported version")
	}
	r.b = r.b[8:]
	return nil
}

// section consumes one section header and returns its id and body.
func (r *wasmReader) section() (id byte, body []byte, err error) {
	id, err = r.byte()
	if err != nil {
		return 0, nil, errors.New("wasm: missing section id")
	}
	n, err := r.u32()
	if err != nil {
		return 0, nil, fmt.Errorf("wasm: section %d size: %w", id, err)
	}
	if uint64(n) > uint64(len(r.b)) {
		return 0, nil, fmt.Errorf("wasm: section %d: size %d past the end (%d bytes left)", id, n, len(r.b))
	}
	body, r.b = r.b[:n], r.b[n:]
	return id, body, nil
}

// byte consumes one raw byte.
func (r *wasmReader) byte() (byte, error) {
	if len(r.b) == 0 {
		return 0, errors.New("wasm: unexpected end")
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c, nil
}

// u32 consumes an unsigned LEB128 of at most 5 bytes (a wasm u32).
func (r *wasmReader) u32() (uint32, error) {
	var n uint32
	for i := 0; i < 5; i++ {
		c, err := r.byte()
		if err != nil {
			return 0, err
		}
		if i == 4 && c > 0x0f {
			return 0, errors.New("wasm: u32 LEB128 carries bits past 32")
		}
		n |= uint32(c&0x7f) << (7 * i)
		if c < 0x80 {
			return n, nil
		}
	}
	return 0, errors.New("wasm: u32 LEB128 longer than 5 bytes")
}

// importSection reads one import section body into imports with the host's
// strict import-section reader (host.ImportFuncNames), so the rewriter and
// this command share one parser; only the functions (kind 0) are recorded.
func importSection(body []byte, imports map[string]bool) error {
	names, err := host.ImportFuncNames(body)
	if err != nil {
		return err
	}
	for n := range names {
		imports[n] = true
	}
	return nil
}

// fastApplied splits sha256 and crc32 by whether the wasm guest really
// imports their mangosim.* functions. A wasm that does not parse reports
// neither as used.
func fastApplied(wasm []byte) (used, missing []string) {
	imp, _ := fastImportNames(wasm)
	for _, f := range []struct {
		name string // short name appended to used or missing: "sha256", "crc32"
		imp  string // the mangosim.* import whose presence marks the fast path used
	}{{"sha256", "mangosim.sha256_block"}, {"crc32", "mangosim.crc32_update"}} {
		if imp[f.imp] {
			used = append(used, f.name)
		} else {
			missing = append(missing, f.name)
		}
	}
	return
}

// fastImports reports whether a wasm guest imports both fast-path functions
// (prebuilt guests too).
func fastImports(wasm []byte) bool {
	used, _ := fastApplied(wasm)
	return len(used) == 2
}

// netNote says how the guest's stock net package reaches the network: "simnet"
// when the wasm imports mangosim.sock_name (it was built with the stdoverlay net
// set, so net.Listen and net.Dial TCP, loopback included, go through the host
// and see MANGOSIM_FAULTS net faults), else "in-guest fake, no faults" (Go's own
// fake network on wasip1; only simnet sockets reach the host).
func netNote(wasm []byte) string {
	if imp, _ := fastImportNames(wasm); imp["mangosim.sock_name"] {
		return "simnet"
	}
	return "in-guest fake, no faults"
}

// wasmStdSets names the stdoverlay sets a wasm was built with, from its
// imports (fastImportNames; it needs the import section, not a byte search):
// a set is applied when the wasm imports any of the mangosim.* functions that
// identify the set (Set.Identify: imports only that set's replacements make,
// so mangosim.flock from mangosim/mmap or a compat overlay does not claim the
// syscall set). A set whose replaced package the program does not link
// imports nothing and reads as not applied. A wasm that does not parse
// reports none.
func wasmStdSets(imp map[string]bool) []string {
	var got []string
	for _, s := range stdoverlay.Sets {
		for _, name := range s.Identify() {
			if imp[name] {
				got = append(got, s.Name)
				break
			}
		}
	}
	return got
}

// hasExecSet reports whether a wasm with these imports can spawn child
// guests: it imports mangosim.proc_spawn, so it was built with the stdoverlay
// exec set.
func hasExecSet(imp map[string]bool) bool { return imp["mangosim.proc_spawn"] }

// hasCrashHelper reports whether a wasm with these imports can open a crash
// scope (crashtest.CrashRecover, RunKV, RunLog, RunQueue): it imports
// mangosim.crash_arm, the same import host.checkCrashImport checks.
func hasCrashHelper(imp map[string]bool) bool { return imp["mangosim.crash_arm"] }
