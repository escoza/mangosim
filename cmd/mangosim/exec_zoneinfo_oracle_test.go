package main

// checkZoneZip refuses a $ZONEINFO exactly when time cannot read it: each row
// below is a zip shape, and the oracle is the real time.LoadLocation, run in a
// child process with $ZONEINFO set to the file (time reads the variable once
// per process). The zones it loads, ZZ/One and ZZ/Two, are in no other
// database, so a fallback cannot hide a failure; time "fails" when one of them
// does not load, or when looking up a name the zip lacks panics.

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// zent is one entry of a test zip, written with CreateRaw so the bytes are
// exactly these (stored data, no descriptor unless flags bit 3 is set).
type zent struct {
	name   string
	data   []byte
	method uint16
	flags  uint16
	extra  []byte // in both the local header and the central directory
}

func rawZip(t *testing.T, es ...zent) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range es {
		w, err := zw.CreateRaw(&zip.FileHeader{Name: e.name, Method: e.method, Flags: e.flags, Extra: e.extra,
			CRC32: crc32.ChecksumIEEE(e.data), CompressedSize64: uint64(len(e.data)), UncompressedSize64: uint64(len(e.data))})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// cdAt returns the offset of central-directory entry i of a zip whose
// end-of-central-directory record is its last 22 bytes.
func cdAt(b []byte, i int) int {
	off := int(binary.LittleEndian.Uint32(b[len(b)-22+16:]))
	for ; i > 0; i-- {
		off += 46 + int(binary.LittleEndian.Uint16(b[off+28:])) + int(binary.LittleEndian.Uint16(b[off+30:])) + int(binary.LittleEndian.Uint16(b[off+32:]))
	}
	return off
}

// patch returns a copy of b with f applied.
func patch(b []byte, f func(b []byte) []byte) []byte { return f(append([]byte{}, b...)) }

func put2(b []byte, off int, v uint16) []byte { binary.LittleEndian.PutUint16(b[off:], v); return b }
func put4(b []byte, off int, v uint32) []byte { binary.LittleEndian.PutUint32(b[off:], v); return b }

// cdSize moves the end-of-central-directory record's directory size by d.
func cdSize(d int) func([]byte) []byte {
	return func(b []byte) []byte {
		e := len(b) - 22
		return put4(b, e+12, uint32(int(binary.LittleEndian.Uint32(b[e+12:]))+d))
	}
}

// localOf returns the offset of entry i's local file header.
func localOf(b []byte, i int) int { return int(binary.LittleEndian.Uint32(b[cdAt(b, i)+42:])) }

// timeLoads runs time.LoadLocation in a child process with $ZONEINFO=z for
// each name and returns one result per name: "ok", "err: ..." or "panic: ...".
func timeLoads(t *testing.T, z string, names []string) map[string]string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestZoneZipTimeOracleHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "ZONEINFO="+z, "MANGOSIM_ZONE_ORACLE="+strings.Join(names, ","))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("time oracle for %s: %v\n%s", z, err, out)
	}
	got := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(l, "\toracle\t"); ok {
			got[k] = v
		}
	}
	for _, n := range names {
		if got[n] == "" {
			t.Fatalf("time oracle for %s printed no result for %s:\n%s", z, n, out)
		}
	}
	return got
}

// TestZoneZipTimeOracleHelper is timeLoads' child: it runs only with
// MANGOSIM_ZONE_ORACLE set.
func TestZoneZipTimeOracleHelper(t *testing.T) {
	names := os.Getenv("MANGOSIM_ZONE_ORACLE")
	if names == "" {
		t.Skip("time oracle child; runs from timeLoads")
	}
	for _, n := range strings.Split(names, ",") {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("%s\toracle\tpanic: %v\n", n, r)
				}
			}()
			if _, err := time.LoadLocation(n); err != nil {
				fmt.Printf("%s\toracle\terr: %v\n", n, err)
				return
			}
			fmt.Printf("%s\toracle\tok\n", n)
		}()
	}
}

func TestZoneZipMatchesTime(t *testing.T) {
	goroot, cet, ny := gorootZones(t)
	gz, err := os.ReadFile(filepath.Join(goroot, "lib", "time", "zoneinfo.zip"))
	if err != nil {
		t.Fatal(err)
	}
	one := func(e zent) zent { e.name, e.data = "ZZ/One", cet; return e }
	two := func(e zent) zent { e.name, e.data = "ZZ/Two", ny; return e }
	ut := []byte{0x55, 0x54, 5, 0, 1, 0x10, 0x20, 0x30, 0x40} // extended timestamp, what the zip tool writes
	z64 := append([]byte{1, 0, 16, 0}, make([]byte, 16)...)   // zip64 extra, values filled per row
	z64fill := func(n int) []byte {                           // zip64 extra holding n as both sizes
		x := append([]byte{}, z64...)
		binary.LittleEndian.PutUint64(x[4:], uint64(n))
		binary.LittleEndian.PutUint64(x[12:], uint64(n))
		return x
	}
	stored := rawZip(t, one(zent{}), two(zent{}))
	// many: ZZ/One, 65535 empty entries, ZZ/Two. archive/zip writes the count
	// 65537 into zip64 records and 0xFFFF into the classic one time reads.
	many := func() []byte {
		es := []zent{one(zent{})}
		for i := 0; i < 65535; i++ {
			es = append(es, zent{name: fmt.Sprintf("e%d", i)})
		}
		b := rawZip(t, append(es, two(zent{}))...)
		// archive/zip also writes 0xFFFFFFFF for the classic record's
		// directory size and offset; put the real ones (from the zip64 end
		// record the locator points at) back, so time reaches the directory.
		e := len(b) - 22
		z := int(binary.LittleEndian.Uint64(b[e-20+8:]))
		put4(b, e+12, uint32(binary.LittleEndian.Uint64(b[z+40:])))
		return put4(b, e+16, uint32(binary.LittleEndian.Uint64(b[z+48:])))
	}
	sizeTwo := func(v uint32) func([]byte) []byte {
		return func(b []byte) []byte { return put4(b, cdAt(b, 1)+24, v) }
	}
	// nameByte flips byte k of entry 1's local file header's name ("ZZ/Two",
	// 6 bytes at local+30). The local-name check must compare every position:
	// one row per byte, so a comparison over a suffix of either copy of the
	// name fails the row at the byte it skips.
	nameByte := func(k int) func([]byte) []byte {
		return func(b []byte) []byte { b[localOf(b, 1)+30+k] = 'X'; return b }
	}
	for _, c := range []struct {
		name  string
		data  []byte
		names []string // zones the oracle loads; default ZZ/One, ZZ/Two
		want  string   // the refusal names this cause ("" when mounted)
		// zipRefuses: archive/zip refuses a shape time reads (an overstated
		// count or directory size); the check is stricter there by design.
		zipRefuses bool
	}{
		{name: "stored", data: stored},
		{name: "deflate (last entry)", data: rawZip(t, one(zent{}), two(zent{method: zip.Deflate})), want: `entry "ZZ/Two" uses compression method 8`},
		{name: "bzip2 method 12 (first entry)", data: rawZip(t, one(zent{method: 12}), two(zent{})), want: `entry "ZZ/One" uses compression method 12`},
		{name: "archive comment", data: zipComment(stored, "c"), want: "archive comment"},
		{name: "trailing newline", data: append(append([]byte{}, stored...), '\n'), want: "last 22 bytes"},
		{name: "64 bytes prepended", data: append(make([]byte, 64), stored...), want: "stops after 0"},
		{name: "cd size understated by the last entry", data: patch(stored, func(b []byte) []byte {
			return put4(b, len(b)-22+12, uint32(cdAt(b, 1)-cdAt(b, 0)))
		}), want: "stops after 1"},
		{name: "cd size 10 short", data: patch(stored, cdSize(-10)), want: "cut short"},
		{name: "cd size overstated within the file", data: patch(stored, cdSize(22)), zipRefuses: true},
		{name: "cd size overstated past the end", data: patch(stored, cdSize(23)), want: "not a zip time zone database"},
		{name: "zip64 entry", data: zip64EntrySize(rawZip(t, one(zent{}), two(zent{})), len(cet)), want: `entry "ZZ/One" has a 64-bit (zip64) size`},
		{name: "zip64 extra second, after a UT extra", data: patch(rawZip(t, one(zent{}), two(zent{extra: append(append([]byte{}, ut...), z64fill(len(ny))...)})), sizeTwo(0xFFFFFFFF)),
			want: `entry "ZZ/Two" has a 64-bit (zip64) size`},
		{name: "zip64 extra with classic sizes", data: rawZip(t, one(zent{extra: z64fill(len(cet))}), two(zent{}))},
		{name: "empty zip64 extra", data: rawZip(t, one(zent{extra: []byte{1, 0, 0, 0}}), two(zent{}))},
		{name: "malformed extra", data: rawZip(t, one(zent{extra: []byte{0x55, 0x54, 32, 0, 1, 2}}), two(zent{}))},
		{name: "extended timestamp extra", data: rawZip(t, one(zent{extra: ut}), two(zent{extra: ut}))},
		{name: "data descriptor", data: rawZip(t, one(zent{flags: 8}), two(zent{flags: 8}))},
		{name: "size 0xFFFFFFFE", data: patch(stored, sizeTwo(0xFFFFFFFE)), want: `entry "ZZ/Two" (4294967294 bytes`},
		{name: "size 0xFFFFFFFF", data: patch(stored, sizeTwo(0xFFFFFFFF)), want: `entry "ZZ/Two" has a 64-bit (zip64) size`},
		{name: "truncated", data: stored[:len(stored)-30], want: "not a zip time zone database"},
		{name: "entry count understated", data: patch(stored, func(b []byte) []byte { return put2(b, len(b)-22+10, 1) }), want: "not a zip time zone database"},
		{name: "local header name differs", data: patch(stored, func(b []byte) []byte { b[localOf(b, 1)+30+5] = 'X'; return b }), want: `entry "ZZ/Two" has no local file header`},
		// One row per remaining byte of entry 1's local header name: the
		// check must see every position, not a suffix (byte 5 is the row
		// above).
		{name: "local header name byte 0 differs", data: patch(stored, nameByte(0)), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header name byte 1 differs", data: patch(stored, nameByte(1)), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header name byte 2 differs", data: patch(stored, nameByte(2)), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header name byte 3 differs", data: patch(stored, nameByte(3)), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header name byte 4 differs", data: patch(stored, nameByte(4)), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header magic", data: patch(stored, func(b []byte) []byte { b[localOf(b, 1)] = 'Q'; return b }), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header name length differs", data: patch(stored, func(b []byte) []byte { return put2(b, localOf(b, 1)+26, 7) }), want: `entry "ZZ/Two" has no local file header`},
		{name: "local extra length past the end", data: patch(stored, func(b []byte) []byte { return put2(b, localOf(b, 1)+28, 0xFFFF) }), want: `entry "ZZ/Two" (`},
		{name: "local header method 8", data: patch(stored, func(b []byte) []byte { return put2(b, localOf(b, 1)+8, 8) }), want: `entry "ZZ/Two" has no local file header`},
		{name: "local header past the end", data: patch(stored, func(b []byte) []byte { return put4(b, cdAt(b, 1)+42, uint32(len(b))) }), want: `entry "ZZ/Two" has no local file header`},
		{name: "duplicate name, second compressed", data: rawZip(t, one(zent{}), one(zent{method: zip.Deflate}), two(zent{}))},
		{name: "empty entry, local extra past the end", data: patch(rawZip(t, zent{name: "ZZ/Empty"}, one(zent{}), two(zent{})),
			func(b []byte) []byte { return put2(b, localOf(b, 0)+28, 0xFFFF) })},
		{name: "65537 entries", data: many(), want: "entries past the 65535"},
		{name: "entry count overstated", data: patch(stored, func(b []byte) []byte { return put2(b, len(b)-22+10, 3) }), zipRefuses: true},
		{name: "GOROOT zoneinfo.zip", data: gz, names: []string{"Europe/Berlin", "America/New_York"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			z := filepath.Join(t.TempDir(), "zoneinfo.zip")
			if err := os.WriteFile(z, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			names := c.names
			if names == nil {
				names = []string{"ZZ/One", "ZZ/Two"}
			}
			got := timeLoads(t, z, append(names, "ZZ/Absent"))
			timeOK := !strings.HasPrefix(got["ZZ/Absent"], "panic")
			for _, n := range names {
				timeOK = timeOK && got[n] == "ok"
			}
			err := checkZoneZip(z, z)
			if c.zipRefuses {
				if !timeOK || err == nil || !strings.Contains(err.Error(), "not a zip time zone database") {
					t.Fatalf("want time to read it (%v) and archive/zip to refuse it, got %v", got, err)
				}
				return
			}
			if (err != nil) != !timeOK {
				t.Fatalf("checkZoneZip refused=%v (%v), time failed=%v (%v)", err != nil, err, !timeOK, got)
			}
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("checkZoneZip: %v, want a refusal naming %q", err, c.want)
			}
		})
	}
}
