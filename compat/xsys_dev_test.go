package compat_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// xsysDevGuest is the guest test of the overlay's device numbers and process
// umask, in the probe module's own package (they are pure overlay functions,
// so no file of the entry's package is needed, unlike azblob's internal one).
const xsysDevGuest = `package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

// Mkdev(Major(d), Minor(d)) is d again: the four fields of the Linux 64-bit
// device number (minor low 8 bits, major low 12, minor high 24, major high
// 20) tile it without overlap or a gap. The values are Linux-layout device
// numbers, small ones and ones that reach every field.
func TestXsysDevRoundTrip(t *testing.T) {
	for _, d := range []uint64{0, 1, 0x103, 0x501, 0x0ff103fe, 0x11ff001ff, 0xabcdef0123456789} {
		maj, min := unix.Major(d), unix.Minor(d)
		if got := unix.Mkdev(maj, min); got != d {
			t.Errorf("Mkdev(Major(%#x), Minor(%#x)) = %#x, want %#x", d, d, got, d)
		}
	}
}

// Known values from Linux: /dev/null is 1:3 and /dev/console 5:1, and a small
// device number is (major<<8)|minor. The big ones are makedev(259, 65534) and
// makedev(4097, 131071): a major over 4095 lives in bits 44-63, a minor over
// 255 in bits 20-43.
func TestXsysDevKnown(t *testing.T) {
	if d := unix.Mkdev(1, 3); d != 0x103 {
		t.Errorf("Mkdev(1, 3) = %#x, want 0x103 (/dev/null)", d)
	}
	if d := unix.Mkdev(5, 1); d != 0x501 {
		t.Errorf("Mkdev(5, 1) = %#x, want 0x501 (/dev/console)", d)
	}
	if maj, min := unix.Major(0x0ff103fe), unix.Minor(0x0ff103fe); maj != 259 || min != 65534 {
		t.Errorf("Major/Minor(0x0ff103fe) = %d, %d, want 259, 65534", maj, min)
	}
	if maj, min := unix.Major(0x10001ff001ff), unix.Minor(0x10001ff001ff); maj != 4097 || min != 131071 {
		t.Errorf("Major/Minor(0x10001ff001ff) = %d, %d, want 4097, 131071", maj, min)
	}
}

// Every one of the 64 single bits round-trips: the four fields of
// dev_linux.go's encoding tile the 64-bit number (minor low 8 at 0-7, major
// low 12 at 8-19, minor high 24 at 20-43, major high 20 at 44-63), so a mask
// that drops or narrows any bit — the top bit of the major's low field, bit
// 19, included — breaks the round trip of that one bit. The majors 2048 to
// 4095 set bit 11 of the major (bit 19 of the device number); for each,
// Mkdev is major<<8|minor (both under 256 and 4096), Linux's encoding, and
// Major and Minor read it back.
func TestXsysDevBits(t *testing.T) {
	for i := 0; i < 64; i++ {
		d := uint64(1) << uint(i)
		maj, min := unix.Major(d), unix.Minor(d)
		if got := unix.Mkdev(maj, min); got != d {
			t.Errorf("bit %d: Mkdev(Major/Minor(%#x)) = %#x, want %#x", i, d, got, d)
		}
	}
	for maj := uint32(2048); maj < 4096; maj++ {
		if d := unix.Mkdev(maj, 3); d != uint64(maj)<<8|3 {
			t.Errorf("Mkdev(%d, 3) = %#x, want %#x", maj, d, uint64(maj)<<8|3)
		}
		d := uint64(maj)<<8 | 3
		if gmaj, gmin := unix.Major(d), unix.Minor(d); gmaj != maj || gmin != 3 {
			t.Errorf("Major/Minor(%#x) = %d, %d, want %d, 3", d, gmaj, gmin, maj)
		}
	}
}

// Umask: the process starts at 0o022, a stock Linux process's, and set
// returns the old mask, as umask(2) does. The kernel keeps only the
// permission bits of the mask (mask & S_IRWXUGO): after Umask(0o7777) or
// Umask(-1), which keep 0o777 of themselves, Umask(0o022) returns 0o777, as
// native syscall.Umask answers on Linux. (It runs alone: it leaves 0o022 set.)
func TestXsysUmask(t *testing.T) {
	if old := unix.Umask(0o077); old != 0o022 {
		t.Errorf("Umask(0o077) = %#o, want 0o022", old)
	}
	if old := unix.Umask(0o022); old != 0o077 {
		t.Errorf("Umask(0o022) = %#o, want 0o077", old)
	}
	if old := unix.Umask(0o022); old != 0o022 {
		t.Errorf("the second Umask(0o022) = %#o, want 0o022", old)
	}
	if old := unix.Umask(0o7777); old != 0o022 {
		t.Errorf("Umask(0o7777) = %#o, want 0o022", old)
	}
	if old := unix.Umask(-1); old != 0o777 {
		t.Errorf("Umask(-1) = %#o, want 0o777 (Linux keeps mask & 0777)", old)
	}
	if old := unix.Umask(0o022); old != 0o777 {
		t.Errorf("Umask(0o022) after the extra bits = %#o, want 0o777 as Linux", old)
	}
	if old := unix.Umask(0o022); old != 0o022 {
		t.Errorf("the third Umask(0o022) = %#o, want 0o022", old)
	}
}
`

// TestXsysDevUnderHost runs xsysDevGuest under the host: the overlay's
// Major, Minor and Mkdev give Linux's device numbers (moby/go-archive's
// tarheader_unix.go and archive_unix.go convert them) and Umask tracks a
// process mask the simulated host keeps none of (kubectl's pkg/util.Umask,
// through argo-cd). Fails without the overlay (no such names), passes with it.
func TestXsysDevUnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1 and runs it under the host")
	}
	const ver = "v0.49.0"
	needModuleInfo(t, ver)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":       "module xsysprobe\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"main.go":      "package main\n\nfunc main() {}\n",
		"main_test.go": xsysDevGuest,
	})
	goRun(t, dir, "mod", "tidy")
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != "golang.org/x/sys" || len(p.Skipped) != 0 {
		t.Fatalf("Prepare: %+v", p)
	}
	out := filepath.Join(t.TempDir(), "probe.test")
	args := append(append([]string{"test", "-c", "-o", out}, p.Flags()...), ".")
	if b, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, args...); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	tr := runTests(t, wasm, `^TestXsys(Dev|Umask)`)
	for _, want := range []string{"TestXsysDevRoundTrip", "TestXsysDevKnown", "TestXsysDevBits", "TestXsysUmask"} {
		if !bytes.Contains(tr, []byte("--- PASS: "+want+" ")) {
			t.Errorf("%s did not pass:\n%s", want, tail(tr, 30))
		}
	}
}
