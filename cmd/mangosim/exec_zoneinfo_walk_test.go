package main

// zoneZipWalk is total: it returns a verdict, never panics, on any bytes, where
// time's reader panics on some (a central directory cut inside an entry).

import (
	"bytes"
	"strings"
	"testing"
)

func walkNoPanic(t testing.TB, b []byte) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zoneZipWalk panicked on %d bytes %x: %v", len(b), b, r)
		}
	}()
	zoneZipWalk(bytes.NewReader(b), int64(len(b)), "")
}

// Every prefix of a two-entry zip, every byte from its first central
// directory entry to the end set to 0x00 and to 0xFF, and every directory
// size and offset the end record can give within reach of the file.
func TestZoneZipWalkTotal(t *testing.T) {
	_, cet, ny := gorootZones(t)
	stored := rawZip(t, zent{name: "ZZ/One", data: cet}, zent{name: "ZZ/Two", data: ny})
	for i := 0; i <= len(stored); i++ {
		walkNoPanic(t, stored[:i])
		walkNoPanic(t, stored[len(stored)-i:])
	}
	for i := cdAt(stored, 0); i < len(stored); i++ {
		for _, v := range []byte{0, 0xFF} {
			walkNoPanic(t, patch(stored, func(b []byte) []byte { b[i] = v; return b }))
		}
	}
	e := len(stored) - 22
	for v := 0; v <= len(stored)+1; v++ {
		walkNoPanic(t, patch(stored, func(b []byte) []byte { return put4(b, e+12, uint32(v)) }))
		walkNoPanic(t, patch(stored, func(b []byte) []byte { return put4(b, e+16, uint32(v)) }))
	}
	if why := zoneZipWalk(bytes.NewReader(stored), int64(len(stored)), ""); why != "" {
		t.Fatalf("the unpatched zip is refused: %s", why)
	}
}

// The walk's own verdicts on shapes archive/zip refuses before checkZoneZip
// reaches the walk (so TestZoneZipMatchesTime cannot show them).
func TestZoneZipWalkCauses(t *testing.T) {
	_, cet, ny := gorootZones(t)
	stored := rawZip(t, zent{name: "ZZ/One", data: cet}, zent{name: "ZZ/Two", data: ny})
	for _, c := range []struct {
		name string
		data []byte
		want string
	}{
		{"not a zip", []byte("a text file that is not a zip archive at all"), "last 22 bytes are not"},
		{"shorter than an end record", []byte("PK"), "last 22 bytes are not"},
		{"directory past the end", patch(stored, cdSize(23)), "central directory (offset"},
		{"entry count overstated", patch(stored, func(b []byte) []byte { return put2(b, len(b)-22+10, 3) }), "counts 3 entries, but time's walk"},
		{"empty zip", rawZip(t), ""},
	} {
		why := zoneZipWalk(bytes.NewReader(c.data), int64(len(c.data)), "")
		if (why == "") != (c.want == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: zoneZipWalk = %q, want %q", c.name, why, c.want)
		}
	}
}

func FuzzZoneZipWalk(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte("PK\x05\x06\x00\x00\x00\x00\x01\x00\x01\x00\x2e\x00\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) { walkNoPanic(t, b) })
}
