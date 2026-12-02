package host

import (
	"bytes"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// importModule builds a wasm module with only an import section. Each import
// is {module, name, kind}; kind 0 is a function of type 0, 3 a global (i32,
// const).
func importModule(imps ...[3]string) []byte {
	var sec []byte
	sec = appendULEB(sec, uint64(len(imps)))
	for _, im := range imps {
		for _, s := range im[:2] {
			sec = appendULEB(sec, uint64(len(s)))
			sec = append(sec, s...)
		}
		switch im[2] {
		case "func":
			sec = append(sec, 0, 0)
		case "global":
			sec = append(sec, 3, 0x7f, 0)
		}
	}
	m := []byte("\x00asm\x01\x00\x00\x00")
	m = append(m, 2)
	m = appendULEB(m, uint64(len(sec)))
	return append(m, sec...)
}

// TestSchedModeImports: SchedMode reads the guest's imports: only a function import
// mangosim.sched_seed means the stdoverlay sched set is built in.
func TestSchedModeImports(t *testing.T) {
	for _, c := range []struct {
		name string
		wasm []byte
		want string
	}{
		{"sched import", importModule([3]string{ImportModule, "sched_seed", "func"}), SchedRandom},
		{"after other imports", importModule([3]string{"wasi_snapshot_preview1", "fd_write", "func"}, [3]string{"env", "g", "global"}, [3]string{ImportModule, "sched_seed", "func"}), SchedRandom},
		{"other mangosim import", importModule([3]string{ImportModule, "net_listen", "func"}), ""},
		{"same name, other module", importModule([3]string{"env", "sched_seed", "func"}), ""},
		{"global of that name", importModule([3]string{ImportModule, "sched_seed", "global"}), ""},
		{"no imports", importModule(), ""},
		{"not wasm", []byte("hello world"), ""},
		{"empty", nil, ""},
	} {
		if got := SchedMode(c.wasm); got != c.want {
			t.Errorf("%s: SchedMode = %q, want %q", c.name, got, c.want)
		}
	}
	// Truncation anywhere in the section is "not applied", not a panic.
	full := importModule([3]string{"wasi_snapshot_preview1", "fd_write", "func"}, [3]string{ImportModule, "sched_seed", "func"})
	for n := 0; n < len(full); n++ {
		if got := SchedMode(full[:n]); got != "" && n < len(full)-1 {
			t.Errorf("truncated to %d of %d bytes: SchedMode = %q", n, len(full), got)
		}
	}
	// The real guest of this package does not have the set.
	if got := SchedMode(guestWasm); got != "" {
		t.Errorf("SchedMode(guestWasm) = %q, want empty", got)
	}
}

// The header has a sched key only for a guest built with the set, so every
// other trace file stays byte-identical to what it was before the field
// existed, and a header with the key parses back.
func TestHeaderSched(t *testing.T) {
	body := []byte("trace body\n")
	off := NewHeader(guestWasm, 5, []string{"-seed", "5"}, disk.Strict).Marshal(body)
	if bytes.Contains(off, []byte(`"sched"`)) {
		t.Errorf("header of a guest without the set mentions sched:\n%s", off)
	}
	on := NewHeader(importModule([3]string{ImportModule, "sched_seed", "func"}), 5, nil, disk.Strict)
	if on.Sched != SchedRandom {
		t.Fatalf("Sched = %q, want %q", on.Sched, SchedRandom)
	}
	file := on.Marshal(body)
	if !bytes.Contains(file, []byte(`"sched":"random"`)) {
		t.Errorf("header lacks sched:\n%s", file)
	}
	got, b, err := ReadTraceFile(file, TraceForRerun)
	if err != nil || got.Sched != SchedRandom || !bytes.Equal(b, body) {
		t.Fatalf("round trip: %+v %q %v", got, b, err)
	}
	// Metadata only: the guest hash pins the variant, Diff ignores the field.
	other := got
	other.Sched = ""
	if d := got.Diff(other); len(d) != 0 {
		t.Errorf("Diff compares sched: %v", d)
	}
}
