package compat_test

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// azblobPath is the module of the azblob entries.
const azblobPath = "github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"

// azblobShare is the version whose overlay directory the four azblob entries
// share (Module.Share).
const azblobShare = "v1.8.3"

// azblobPinFile and azblobPinSHA are the expected upstream pin of every azblob
// entry, stated independently of compat.Modules so dropping or re-keying Pin
// fails TestAzblobPin.
const (
	azblobPinFile = "internal/shared/mmf_unix.go"
	azblobPinSHA  = "d5518562d80bc073e13e3c7dda2fc3451a60fc34d7375cd5bd3e5fc7dde21e79"
)

var azblobVersions = []string{"v1.6.4", "v1.7.0", "v1.8.2", "v1.8.3"}

// azblobMmbTest is the guest test file, which goes into the overlay beside
// mmf_wasip1.go for TestAzblobMmbUnderHost alone: internal/shared is an
// internal package, so no probe module can import it, and a file of the
// package itself is the only guest that calls NewMMB and Delete directly.
const azblobMmbTest = "internal/shared/mmb_probe_test.go"

// azblobMmbGuest is azblobMmbTest: what a guest gets from the entry, in
// package shared (upstream's buffer_manager.go is the only caller).
const azblobMmbGuest = `package shared

import (
	"errors"
	"syscall"
	"testing"
)

// NewMMB returns size zero bytes, every byte of which a write reaches and a
// read returns.
func TestMmbSizeZeroBytesWriteRead(t *testing.T) {
	for _, size := range []int64{0, 1, 64 << 10} {
		m, err := NewMMB(size)
		if err != nil || len(m) != int(size) {
			t.Fatalf("NewMMB(%d): %d bytes, err %v", size, len(m), err)
		}
		for i, b := range m {
			if b != 0 {
				t.Fatalf("NewMMB(%d)[%d] = %#x, want 0", size, i, b)
			}
			m[i] = byte(i)
		}
		for i, b := range m {
			if b != byte(i) {
				t.Fatalf("NewMMB(%d)[%d] reads %#x, want %#x", size, i, b, byte(i))
			}
		}
	}
}

// A negative size is EINVAL and no buffer, as a length no mmap takes.
func TestMmbNegativeSizeEINVAL(t *testing.T) {
	for _, size := range []int64{-1, -1 << 20} {
		m, err := NewMMB(size)
		if m != nil || !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("NewMMB(%d): %d bytes, err %v; want nil, EINVAL", size, len(m), err)
		}
	}
}

// Delete leaves nil, and the same Mmb then takes a fresh buffer of the whole
// size, with none of the old bytes.
func TestMmbDeleteThenReuse(t *testing.T) {
	m, err := NewMMB(4096)
	if err != nil {
		t.Fatal(err)
	}
	for i := range m {
		m[i] = 0xff
	}
	m.Delete()
	if m != nil {
		t.Fatalf("after Delete: %d bytes, want nil", len(m))
	}
	if m, err = NewMMB(4096); err != nil || len(m) != 4096 {
		t.Fatalf("NewMMB after Delete: %d bytes, err %v", len(m), err)
	}
	for i, b := range m {
		if b != 0 {
			t.Fatalf("the reused Mmb kept its old bytes: m[%d] = %#x", i, b)
		}
	}
}

// upstream's buffer pool, the only caller: Grow fills it to the max and no
// further, every buffer is the pool's size, and Free deletes them all.
func TestMmbPoolGrowReleaseFree(t *testing.T) {
	pool := NewMMBPool(2, 4096)
	for want := 1; want <= 2; want++ {
		if n, err := pool.Grow(); err != nil || n != want {
			t.Fatalf("Grow %d: %d, %v; want %d, nil", want, n, err, want)
		}
	}
	if n, err := pool.Grow(); err != nil || n != 2 {
		t.Fatalf("Grow past the max: %d, %v; want 2, nil", n, err)
	}
	for i := 0; i < 2; i++ {
		b := <-pool.Acquire()
		if len(b) != 4096 {
			t.Fatalf("buffer %d: %d bytes, want 4096", i, len(b))
		}
		for j, v := range b {
			if v != 0 {
				t.Fatalf("buffer %d[%d] = %#x, want 0", i, j, v)
			}
		}
		pool.Release(b)
	}
	pool.Free()
	if n, err := pool.Grow(); err != nil || n != 1 {
		t.Fatalf("Grow after Free: %d, %v; want 1, nil (Free deletes every buffer)", n, err)
	}
}
`

// TestAzblobPin asserts independently of compat.Modules that every azblob
// entry pins exactly internal/shared/mmf_unix.go at its expected sha256, and
// that a wrong sha for that file refuses the overlay.
func TestAzblobPin(t *testing.T) {
	wantPin := map[string]string{azblobPinFile: azblobPinSHA}
	for _, ver := range azblobVersions {
		t.Run(ver, func(t *testing.T) {
			i := pebbleEntry(t, azblobPath, ver)
			saved := compat.Modules[i]
			if !maps.Equal(saved.Pin, wantPin) {
				t.Fatalf("azblob@%s Pin = %v, want %v", ver, saved.Pin, wantPin)
			}
			dir := x7Module(t, azblobPath, ver, azblobPath)
			bad := saved
			bad.Pin = map[string]string{azblobPinFile: strings.Repeat("0", 64)}
			compat.Modules[i] = bad
			defer func() { compat.Modules[i] = saved }()

			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if len(appliedOf(p, azblobPath)) != 0 || !strings.Contains(p.Note, "upstream sha256") || !strings.Contains(p.Note, azblobPinFile) {
				t.Errorf("wrong sha for %s: applied %d, note %q", azblobPinFile, len(appliedOf(p, azblobPath)), p.Note)
			}
		})
	}
}

// TestAzblobMmbUnderHost: at each pinned azblob version, upstream's
// internal/shared with the entry's mmf_wasip1.go and azblobMmbGuest, built
// through compat.Prepare (the layout `go test` can use), runs under the host:
// NewMMB gives size zero bytes that take writes and give reads back, a
// negative size is EINVAL, Delete leaves nil and the buffer is reused, and
// upstream's buffer pool grows, releases and frees over it.
func TestAzblobMmbUnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	compat.WithOverlayFiles(t, fstest.MapFS{
		"_overlay/" + azblobPath + "@" + azblobShare + "/" + azblobMmbTest: &fstest.MapFile{Data: []byte(azblobMmbGuest)},
	})
	for _, ver := range azblobVersions {
		t.Run(ver, func(t *testing.T) {
			// this version's entry, with the guest test added to its files
			i := pebbleEntry(t, azblobPath, ver)
			saved := compat.Modules[i]
			probe := saved
			probe.Add = append(append([]string(nil), saved.Add...), azblobMmbTest)
			compat.Modules[i] = probe
			defer func() { compat.Modules[i] = saved }()

			dir := x7Module(t, azblobPath, ver, azblobPath)
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if ap := appliedOf(p, azblobPath); p.Note != "" || len(ap) != 1 || ap[0].Version != ver || skippedFor(p, azblobPath) != 0 {
				t.Fatalf("Prepare: note %q, applied %d entries for %s, skipped %v", p.Note, len(ap), azblobPath, p.Skipped)
			}
			out := filepath.Join(t.TempDir(), "shared.test")
			args := append(append([]string{"test", "-c", "-o", out}, p.Flags()...), azblobPath+"/internal/shared")
			if b, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm"}, args...); err != nil {
				t.Fatalf("go %v: %v\n%s", args, err, b)
			}
			wasm, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			tr := runTests(t, wasm, `^TestMmb`)
			for _, want := range []string{"TestMmbSizeZeroBytesWriteRead", "TestMmbNegativeSizeEINVAL", "TestMmbDeleteThenReuse", "TestMmbPoolGrowReleaseFree"} {
				if !bytes.Contains(tr, []byte("--- PASS: "+want+" ")) {
					t.Errorf("%s did not pass:\n%s", want, tail(tr, 30))
				}
			}
		})
	}
}
