package main

// A $ZONEINFO that is a zip archive but not one time can read is refused, not
// mounted, end to end through mangosim exec: time parses $ZONEINFO itself
// (loadTzinfoFromZip in time/zoneinfo_read.go), not with archive/zip, and
// accepts less. TestZoneZipMatchesTime holds the check against the real
// reader shape by shape; this file pins the exit codes and messages.

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gorootZones returns the GOROOT and two entries of its zoneinfo.zip: CET and
// America/New_York, the zone the guest's TestZone loads. Skips if there is no
// database.
func gorootZones(t *testing.T) (goroot string, cet, ny []byte) {
	t.Helper()
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot = strings.TrimSpace(string(out))
	gz := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	if !regularFile(gz) {
		t.Skipf("no %s", gz)
	}
	zr, err := zip.OpenReader(gz)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	read := func(name string) []byte {
		for _, f := range zr.File {
			if f.Name != name {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		t.Fatalf("no %s entry in %s", name, gz)
		return nil
	}
	return goroot, read("CET"), read("America/New_York")
}

// zoneZipBytes builds a zip whose first entry is CET, with cetFh's method and
// flags, followed by America/New_York (what the guest's TestZone loads) with
// nyFh's. archive/zip writes these streaming (data descriptor after the data,
// flags bit 3), which time accepts: its local-header re-read
// (time/zoneinfo_read.go:490-497) compares only magic, method, name length and name.
func zoneZipBytes(t *testing.T, cetFh, nyFh *zip.FileHeader, cet, ny []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// Copies: the shared store/deflate headers must not reach one writer as
	// the same pointer (archive/zip rejects a duplicate FileHeader), and
	// writeZoneEntry sets Name on them.
	cetFh2, nyFh2 := *cetFh, *nyFh
	writeZoneEntry(t, zw, "CET", &cetFh2, cet)
	writeZoneEntry(t, zw, "America/New_York", &nyFh2, ny)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeZoneEntry(t *testing.T, zw *zip.Writer, name string, fh *zip.FileHeader, data []byte) {
	t.Helper()
	fh.Name = name
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
}

// zipComment appends an archive comment after the end-of-central-directory
// record (patching its length field), moving the record out of the file's
// last 22 bytes. zip.Writer cannot write one, so this patches the bytes.
func zipComment(b []byte, comment string) []byte {
	out := append([]byte{}, b[:len(b)-2]...)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(comment)))
	return append(out, comment...)
}

// zip64EntrySize patches the zip's first central-directory entry (CET) so its
// 32-bit size fields are 0xFFFFFFFF and a zip64 extra field carries the real
// size, what archive/zip writes for a >4 GiB entry.
func zip64EntrySize(b []byte, size int) []byte {
	b = append([]byte{}, b...) // patch a copy; the caller's stored zip stays mounted
	e := len(b) - 22           // the classic EOCD; the zip has no comment
	cdOff := int(binary.LittleEndian.Uint32(b[e+16:]))
	cdSize := binary.LittleEndian.Uint32(b[e+12:])
	binary.LittleEndian.PutUint32(b[cdOff+20:], 0xFFFFFFFF) // csize
	binary.LittleEndian.PutUint32(b[cdOff+24:], 0xFFFFFFFF) // uncsize
	extra := []byte{0x01, 0x00, 16, 0}                      // zip64 extra: id 0x0001, 16 bytes
	extra = binary.LittleEndian.AppendUint64(extra, uint64(size))
	extra = binary.LittleEndian.AppendUint64(extra, uint64(size))
	namelen := int(binary.LittleEndian.Uint16(b[cdOff+28:]))
	xlen := int(binary.LittleEndian.Uint16(b[cdOff+30:]))
	nameEnd := cdOff + 46 + namelen
	out := append([]byte{}, b[:nameEnd]...)
	out = append(out, extra...)
	out = append(out, b[nameEnd:]...)
	binary.LittleEndian.PutUint16(out[cdOff+30:], uint16(xlen+len(extra))) // xlen
	binary.LittleEndian.PutUint32(out[e+len(extra)+12:], cdSize+uint32(len(extra)))
	return out
}

// testZoneZip is a stored zone database: one time reads, for tests that need
// a good $ZONEINFO. deflateZoneZip carries the same CET entry compressed,
// which time refuses.
func testZoneZip(t *testing.T) []byte {
	t.Helper()
	_, cet, ny := gorootZones(t)
	return zoneZipBytes(t, store, store, cet, ny)
}

func deflateZoneZip(t *testing.T) []byte {
	t.Helper()
	_, cet, ny := gorootZones(t)
	return zoneZipBytes(t, deflate, store, cet, ny)
}

var (
	store   = &zip.FileHeader{Method: zip.Store}
	deflate = &zip.FileHeader{Method: zip.Deflate}
)

// Every zip shape that archive/zip accepts but time refuses is refused with
// exit 2 and no output, like a non-zip file (TestExecZoneinfoNotZip): the
// mount would leave the guest with no zones. The same content stored, and a
// data-descriptor zip (flags bit 3, set here explicitly so the shape does not
// depend on how archive/zip's writer streams), are still mounted: TestZone
// loads America/New_York from them, so they exit 0.
func TestExecZoneinfoUnreadableByTime(t *testing.T) {
	goroot, cet, ny := gorootZones(t)
	stored := zoneZipBytes(t, store, store, cet, ny)
	wasm := buildTestWasm(t, tzDir)
	env := func(z string) map[string]string {
		return map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir(), "GOROOT": goroot, "ZONEINFO": z}
	}
	for _, c := range []struct {
		name string
		data []byte
		want []string // stderr phrases, after the variable and the path
	}{
		{"compressed entry", zoneZipBytes(t, deflate, store, cet, ny),
			[]string{`entry "CET" uses compression method 8`, "stored (uncompressed) entries"}},
		{"compressed entry (last)", zoneZipBytes(t, store, deflate, cet, ny),
			[]string{`entry "America/New_York" uses compression method 8`, "stored (uncompressed) entries"}},
		{"archive comment", zipComment(stored, "a comment moves the end-of-central-directory record out of the file's last 22 bytes"),
			[]string{"archive comment", "last 22 bytes"}},
		{"zip64 entry size", zip64EntrySize(stored, len(cet)),
			[]string{`entry "CET" has a 64-bit (zip64) size`, "32-bit"}},
		// review 1963: these two ran the guest, which then failed (rc 1).
		{"trailing newline", append(append([]byte{}, stored...), '\n'),
			[]string{"last 22 bytes are not its end-of-central-directory record"}},
		{"64 bytes prepended", append(make([]byte, 64), stored...),
			[]string{"stops after 0", "bytes prepended"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			z := filepath.Join(t.TempDir(), "zoneinfo.zip")
			if err := os.WriteFile(z, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			rc, so, se := execMainIn(t, tzDir, wasm, env(z), "-test.run=^TestZone$")
			if rc != 2 || so != "" {
				t.Errorf("ZONEINFO=%s: exit %d with stdout %q, want the refusal exit 2 and no output:\n%s", z, rc, so, se)
			}
			for _, w := range append([]string{`mangosim exec: ZONEINFO="` + z + `"`, z}, c.want...) {
				if !strings.Contains(se, w) {
					t.Errorf("ZONEINFO=%s: stderr does not name it (%q):\n%s", z, w, se)
				}
			}
			if strings.Contains(se, "using $GOROOT/lib/time/zoneinfo.zip") {
				t.Errorf("ZONEINFO=%s: fell back to $GOROOT's database instead of refusing:\n%s", z, se)
			}
		})
	}
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"stored", stored},
		{"data descriptor", zoneZipBytes(t, &zip.FileHeader{Method: zip.Store, Flags: 0x8}, store, cet, ny)},
	} {
		t.Run(c.name, func(t *testing.T) {
			z := filepath.Join(t.TempDir(), "zoneinfo.zip")
			if err := os.WriteFile(z, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			rc, _, se := execMainIn(t, tzDir, wasm, env(z), "-test.run=^TestZone$")
			if rc != 0 {
				t.Errorf("ZONEINFO=%s: exit %d, want 0 (the zip is mounted and TestZone loads America/New_York from it):\n%s", z, rc, se)
			}
			if strings.Contains(se, "mangosim exec: warning: ZONEINFO=") {
				t.Errorf("ZONEINFO=%s: warned about a good zip:\n%s", z, se)
			}
		})
	}
}
