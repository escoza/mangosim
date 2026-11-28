package bboltadapter

import (
	"encoding/binary"
	"testing"
)

// TestDBPageSize4096: the guest opens bbolt with no Options.PageSize, so
// bbolt uses os.Getpagesize(); under mangosim that is Linux's 4096 (the
// stdoverlay syscall set), not wasm's 64 KiB. Both meta pages of the
// server's DB, read from its final disk, are at 4096-byte strides and
// record pageSize 4096, and the file is a whole number of 4096-byte pages.
//
// bbolt's meta page: a 16-byte page header (id u64, flags u16, count u16,
// overflow u32), then magic u32 = 0xED0CDAED, version u32 = 2, pageSize u32,
// little-endian on amd64, arm64 and wasm.
func TestDBPageSize4096(t *testing.T) {
	out, r := run(t, 1, opts(t, 0, ""))
	if !r.Stats.Done || r.Stats.Acked == 0 {
		t.Fatalf("vacuous run: %s", r.Summary())
	}
	fs := out.Result.Disks[0] // node 0 is the server
	in, e := fs.Lookup(fs.Root(), "data/my.db")
	if e != 0 {
		t.Fatalf("lookup data/my.db on node 0: errno %d", e)
	}
	b := fs.Peek(in)
	const want = 4096
	if len(b) < 2*want || len(b)%want != 0 {
		t.Fatalf("my.db is %d bytes, want a positive multiple of %d holding both metas", len(b), want)
	}
	for i := 0; i < 2; i++ {
		m := b[i*want:]
		if id, flags := binary.LittleEndian.Uint64(m[0:]), binary.LittleEndian.Uint16(m[8:]); id != uint64(i) || flags != 0x04 {
			t.Errorf("page at %d: id %d flags %#x, want id %d and the meta flag 0x04", i*want, id, flags, i)
		}
		if magic, ver, ps := binary.LittleEndian.Uint32(m[16:]), binary.LittleEndian.Uint32(m[20:]), binary.LittleEndian.Uint32(m[24:]); magic != 0xED0CDAED || ver != 2 || ps != want {
			t.Errorf("meta %d: magic %#x version %d pageSize %d, want 0xed0cdaed 2 %d", i, magic, ver, ps, want)
		}
	}
}
