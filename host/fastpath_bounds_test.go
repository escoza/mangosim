package host

import (
	"bytes"
	"testing"
	"time"
)

// leb is the unsigned LEB128 of v.
func leb(v uint32) []byte {
	var b []byte
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, c|0x80)
			continue
		}
		return append(b, c)
	}
}

// sleb is the signed LEB128 of the int32 with the bits of v.
func sleb(v uint32) []byte {
	x := int64(int32(v))
	var b []byte
	for {
		c := byte(x & 0x7f)
		x >>= 7
		if (x == 0 && c&0x40 == 0) || (x == -1 && c&0x40 != 0) {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

func section(id byte, body ...[]byte) []byte {
	b := bytes.Join(body, nil)
	return append(append([]byte{id}, leb(uint32(len(b)))...), b...)
}

func name(s string) []byte { return append(leb(uint32(len(s))), s...) }

// callWasm assembles a wasm module with one page of memory whose _start
// calls the import mangosim.<imp> (sha256_block: 3 i32 arguments; crc32_update:
// 4) with args and drops the result.
func callWasm(imp string, args ...uint32) []byte {
	i32 := byte(0x7f)
	sha := []byte{0x60, 3, i32, i32, i32, 1, i32}
	crc := []byte{0x60, 4, i32, i32, i32, i32, 1, i32}
	start := []byte{0x60, 0, 0}
	impIdx := byte(0)
	if imp == "crc32_update" {
		impIdx = 1
	}
	body := []byte{0} // no locals
	for _, a := range args {
		body = append(body, append([]byte{0x41}, sleb(a)...)...) // i32.const
	}
	body = append(body, 0x10, impIdx, 0x1a, 0x0b) // call imp; drop; end
	m := []byte("\x00asm\x01\x00\x00\x00")
	m = append(m, section(1, []byte{3}, sha, crc, start)...)
	m = append(m, section(2, []byte{2},
		name(ImportModule), name("sha256_block"), []byte{0, 0},
		name(ImportModule), name("crc32_update"), []byte{0, 1})...)
	m = append(m, section(3, []byte{1, 2})...)    // one function, of type 2
	m = append(m, section(5, []byte{1, 0, 1})...) // one memory, min 1 page
	m = append(m, section(7, []byte{2}, name("memory"), []byte{2, 0}, name("_start"), []byte{0, 2})...)
	m = append(m, section(10, []byte{1}, leb(uint32(len(body))), body)...)
	return m
}

// A bad pointer or length from the guest never makes the host read or write
// outside guest memory and never crashes the host process. The call panics
// inside the host function, wazero turns the panic into the guest's error,
// and the node logs "error ..." and exits 255 (the run itself returns
// normally); the hash is not computed. A call inside memory is the control.
func TestFastpathBadPointer(t *testing.T) {
	const page = 65536
	max := ^uint32(0)
	ieee := uint32(0xedb88320)
	for _, c := range []struct {
		name string
		imp  string
		args []uint32
		ok   bool
	}{
		{"sha ok", "sha256_block", []uint32{0, 64, 64}, true},
		{"sha ok empty at end", "sha256_block", []uint32{0, page, 0}, true},
		{"crc ok", "crc32_update", []uint32{ieee, 0, 64, 64}, true},
		{"sha state past end", "sha256_block", []uint32{page - 16, 0, 64}, false},
		{"sha state wraps uint32", "sha256_block", []uint32{max - 15, 0, 64}, false},
		{"sha pointer past end", "sha256_block", []uint32{0, page, 64}, false},
		{"sha pointer in range, length past end", "sha256_block", []uint32{0, 64, page}, false},
		{"sha pointer+length wraps uint32", "sha256_block", []uint32{0, 64, max - 10}, false},
		{"sha pointer near max", "sha256_block", []uint32{0, max, 64}, false},
		{"sha pointer and length max", "sha256_block", []uint32{0, max, max}, false},
		{"crc pointer past end", "crc32_update", []uint32{ieee, 0, page, 1}, false},
		{"crc length past end", "crc32_update", []uint32{ieee, 0, 1, page}, false},
		{"crc pointer+length wraps uint32", "crc32_update", []uint32{ieee, 0, max - 3, 8}, false},
		{"crc pointer and length max", "crc32_update", []uint32{ieee, 0, max, max}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := Run(callWasm(c.imp, c.args...), Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: time.Minute, Net: DefaultNet()}})
			if err != nil {
				t.Fatalf("Run returned an error (the host should survive a guest's bad pointer): %v", err)
			}
			tr := string(r.Trace)
			if c.ok {
				if !bytes.Contains(r.Trace, []byte("exit 0")) || r.FastCalls != 1 {
					t.Fatalf("control call: calls=%d\n%s", r.FastCalls, tr)
				}
				return
			}
			if r.FastCalls != 0 || r.FastBytes != 0 {
				t.Errorf("hashed %d bytes in %d calls from a bad range", r.FastBytes, r.FastCalls)
			}
			if !bytes.Contains(r.Trace, []byte("outside guest memory")) || !bytes.Contains(r.Trace, []byte("exit 255")) {
				t.Errorf("want the node to log the error and exit 255:\n%s", tr)
			}
		})
	}
}
