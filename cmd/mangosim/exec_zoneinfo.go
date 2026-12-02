package main

import (
	"archive/zip"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ---- time zone database ----

// execZoneinfo is the time zone database to give the guest: src is the host
// file ($ZONEINFO if it names a readable zip file, else $GOROOT/lib/time/
// zoneinfo.zip, with a warning when $ZONEINFO was set: natively
// time.LoadLocation falls back to it too) and guest is where to mount it: <GOROOT>/lib/time/zoneinfo.zip,
// the last place time.LoadLocation looks on wasip1 (there are no platform
// zoneinfo directories, time/zoneinfo_wasip1.go). <GOROOT> is the path the
// guest's runtime.GOROOT() returns with no GOROOT in its environment, i.e. the
// toolchain root baked into the test binary by the linker, which is $GOROOT as
// go test sets it for -exec programs (else go env GOROOT). Setting an
// environment variable instead would move the guest heap and change every
// trace hash. A $ZONEINFO that names a readable file which is not a zip
// archive is an error, not a mount: time reads $ZONEINFO as a zip
// (time/zoneinfo_read.go), so the guest would silently run with no zones.
// src is "" when there is nothing to mount. warn, if not "",
// is for mangosim exec to print. src is absolute whatever form $ZONEINFO or
// $GOROOT takes (go accepts a relative GOROOT; zoneAbs): it is the report's
// zoneinfo_src, printed after a cd on the replay line (replayZoneinfo).
func execZoneinfo(getenv func(string) string) (src, guest, warn string, err error) {
	root := getenv("GOROOT")
	if root == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, cerr := exec.CommandContext(ctx, "go", "env", "GOROOT").Output(); cerr == nil {
			root = strings.TrimSpace(string(out))
		}
	}
	if root == "" {
		return "", "", "", nil
	}
	guest = filepath.ToSlash(filepath.Join(root, "lib", "time", "zoneinfo.zip"))
	z := getenv("ZONEINFO")
	if z != "" {
		if abs, aerr := filepath.Abs(z); aerr == nil && regularFile(abs) {
			if zerr := checkZoneZip(z, abs); zerr != nil {
				return "", "", "", zerr
			}
			return abs, guest, "", nil
		}
	}
	gz, gerr := zoneAbs(filepath.Join(root, "lib", "time", "zoneinfo.zip"))
	if gerr == nil && regularFile(gz) {
		if z != "" {
			warn = fmt.Sprintf("ZONEINFO=%q does not name a readable file from the package directory (go test runs mangosim exec there, so a relative path resolves against it); using $GOROOT/lib/time/zoneinfo.zip (%s), as time.LoadLocation does natively", z, gz)
		}
		return gz, guest, warn, nil
	}
	if z != "" {
		warn = fmt.Sprintf("ZONEINFO=%q does not name a readable file from the package directory, and $GOROOT/lib/time/zoneinfo.zip is missing too: no time zone database is mounted", z)
	}
	return "", "", warn, nil
}

// zoneAbs is a time zone database's host path made absolute: every printer
// of a replay line (writeExecTrace, shrinkExecCmd) prints the path after a
// cd, which moves a relative one to a missing file, or another one. "" (no
// database) stays ""; a path that cannot be made absolute (os.Getwd failed)
// is not offered: err is filepath.Abs's.
func zoneAbs(z string) (abs string, err error) {
	if z == "" {
		return "", nil
	}
	return filepath.Abs(z)
}

// checkZoneZip refuses a $ZONEINFO whose file time cannot read as a zone
// database. time parses $ZONEINFO with its own reader (loadTzinfoFromZip,
// time/zoneinfo_read.go:403-509), not with archive/zip, and accepts less:
// archive/zip finds the end record behind trailing bytes or a comment,
// compensates for prepended bytes, ignores the directory size and resolves
// zip64 sizes, and time does none of that. So archive/zip decides only
// whether the file is a zip at all (TestExecZoneinfoNotZip), and zoneZipWalk,
// a port of time's reader, decides whether time loads every entry
// (TestZoneZipMatchesTime). Mounting a file time cannot read would leave the
// guest with no zones and no error. name is the raw variable value for the
// error, path the file it resolves to.
func checkZoneZip(name, path string) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("ZONEINFO=%q names %s, which is not a zip time zone database (time reads $ZONEINFO as a zip archive, so the guest would silently run with no zones): %v", name, path, err)
	}
	comment := zr.Comment
	zr.Close()
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("ZONEINFO=%q names %s: %v", name, path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("ZONEINFO=%q names %s: %v", name, path, err)
	}
	if why := zoneZipWalk(f, fi.Size(), comment); why != "" {
		return fmt.Errorf("ZONEINFO=%q names %s, %s, so the guest would silently run with no zones", name, path, why)
	}
	return nil
}

// zoneZipWalk walks the zip in r (size bytes) the way time's
// loadTzinfoFromZip does and returns why time cannot load one of its entries,
// or "" when it loads them all. It takes time's offsets as given (no
// compensation for prepended bytes), its 16-bit entry count and its slicing:
// a step where time returns an error, reads past the end of the file or would
// panic is a refusal. Only the first entry of a name counts, as time stops at
// it. comment is archive/zip's reading of the archive comment, used only to
// name the cause. It never panics (TestZoneZipWalkTotal, FuzzZoneZipWalk).
func zoneZipWalk(r io.ReaderAt, size int64, comment string) string {
	const (
		zecheader = 0x06054b50 // end of central directory
		zcheader  = 0x02014b50 // central directory entry
		zheader   = 0x04034b50 // local file header
	)
	get2 := func(b []byte) int { return int(binary.LittleEndian.Uint16(b)) }
	get4 := func(b []byte) int64 { return int64(binary.LittleEndian.Uint32(b)) }
	// inFile reports whether time's preadn of n bytes at off succeeds: a
	// zero-length read succeeds at any offset (it seeks and reads nothing).
	inFile := func(n, off int64) bool { return n == 0 || off+n <= size }
	read := func(n, off int64) []byte {
		if !inFile(n, off) {
			return nil
		}
		b := make([]byte, n)
		if _, err := r.ReadAt(b, off); err != nil {
			return nil
		}
		return b
	}
	eocd := read(22, size-22) // zoneinfo_read.go:419-421
	if eocd == nil || get4(eocd) != zecheader {
		if comment != "" {
			return "a zip archive with an archive comment: time reads a $ZONEINFO zip's end-of-central-directory record from the file's last 22 bytes, which a comment moves"
		}
		return "whose last 22 bytes are not its end-of-central-directory record (bytes after the record?): time reads the record from there"
	}
	n, cdSize, cdOff := get2(eocd[10:]), get4(eocd[12:]), get4(eocd[16:]) // :423-425
	cd := read(cdSize, cdOff)                                             // :427-430
	if cd == nil {
		return fmt.Sprintf("whose central directory (offset %d, %d bytes, as its end-of-central-directory record gives them) runs past the end of the file: time reads it there", cdOff, cdSize)
	}
	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		if len(cd) < 4 || get4(cd) != zcheader { // :456-458
			return fmt.Sprintf("whose end-of-central-directory record counts %d entries, but time's walk of the central directory at offset %d (%d bytes) stops after %d (bytes prepended to the archive, or a directory size that leaves entries out)", n, cdOff, cdSize, i)
		}
		if len(cd) < 46 || len(cd) < 46+get2(cd[28:])+get2(cd[30:])+get2(cd[32:]) { // :459-466
			return fmt.Sprintf("whose central directory entry %d is cut short by the directory size (%d bytes at offset %d): time's reader would panic slicing it", i, cdSize, cdOff)
		}
		meth, usize, namelen, off := get2(cd[10:]), get4(cd[24:]), get2(cd[28:]), get4(cd[42:])
		zname := string(cd[46 : 46+namelen])
		cd = cd[46+namelen+get2(cd[30:])+get2(cd[32:]):]
		if seen[zname] {
			continue
		}
		seen[zname] = true
		if meth != 0 { // :470-472
			return fmt.Sprintf("whose entry %q uses compression method %d: time reads a $ZONEINFO zip's stored (uncompressed) entries only", zname, meth)
		}
		lh := read(int64(30+namelen), off) // :490-497
		if lh == nil || get4(lh) != zheader || get2(lh[8:]) != meth || get2(lh[26:]) != namelen || string(lh[30:]) != zname {
			return fmt.Sprintf("whose entry %q has no local file header at offset %d that matches its central directory entry (time compares magic, method, name length and name there)", zname, off)
		}
		data := off + 30 + int64(namelen) + int64(get2(lh[28:]))
		if !inFile(usize, data) { // :498-503
			if usize == 0xFFFFFFFF {
				return fmt.Sprintf("whose entry %q has a 64-bit (zip64) size: time reads a $ZONEINFO zip's entry sizes as 32-bit fields (0xFFFFFFFF here), and that many bytes run past the end of the file", zname)
			}
			return fmt.Sprintf("whose entry %q (%d bytes at offset %d) runs past the end of the file", zname, usize, data)
		}
	}
	if len(cd) >= 4 && get4(cd) == zcheader {
		return fmt.Sprintf("with entries past the %d its end-of-central-directory record counts (time reads the count as 16 bits and never reaches them)", n)
	}
	return ""
}

func regularFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}
