package fastpath

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// sha256Pad is Go's padding of an n-byte message, for driving Block by hand.
func sha256Pad(msg []byte) []byte {
	p := append([]byte(nil), msg...)
	p = append(p, 0x80)
	for len(p)%64 != 56 {
		p = append(p, 0)
	}
	return binary.BigEndian.AppendUint64(p, uint64(len(msg))*8)
}

var iv = [8]uint32{0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19}

// Block over a padded message from the IV is SHA-256, in one call or in any
// split at block boundaries, and a trailing partial block is ignored.
func TestSHA256Block(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var s SHA256
	for _, n := range []int{0, 1, 55, 56, 63, 64, 65, 119, 120, 1000, 4096, 100003} {
		msg := make([]byte, n)
		for i := range msg {
			msg[i] = byte(r.Uint32())
		}
		want := sha256.Sum256(msg)
		p := sha256Pad(msg)
		for _, split := range []int{len(p), 64, 128, 640} {
			h := iv
			for off := 0; off < len(p); off += split {
				end := min(off+split, len(p))
				chunk := p[off:end]
				if end < len(p) {
					chunk = p[off : end+5] // 5 bytes of the next block: ignored
				}
				s.Block(&h, chunk)
			}
			var got [32]byte
			for i, w := range h {
				binary.BigEndian.PutUint32(got[4*i:], w)
			}
			if got != want {
				t.Fatalf("n=%d split=%d: %x, want %x", n, split, got, want)
			}
		}
	}
	h := iv
	s.Block(&h, make([]byte, 63))
	if h != iv {
		t.Errorf("a partial block changed the state")
	}
}

func TestCRC32Update(t *testing.T) {
	p := []byte("The quick brown fox jumps over the lazy dog, many times over.")
	for _, poly := range []uint32{IEEE, Castagnoli} {
		tab := crc32.MakeTable(poly)
		for _, c0 := range []uint32{0, 0xdeadbeef} {
			got, ok := CRC32Update(poly, c0, p)
			if want := crc32.Update(c0, tab, p); !ok || got != want {
				t.Errorf("poly %#x crc %#x: %#x %v, want %#x", poly, c0, got, ok, want)
			}
		}
	}
	if _, ok := CRC32Update(crc32.Koopman, 0, p); ok {
		t.Errorf("Koopman accepted")
	}
}

// fakeGoroot copies every pinned file of the running toolchain into a fresh
// GOROOT/src and returns the GOROOT.
func fakeGoroot(t *testing.T) string {
	t.Helper()
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, f := range append(append([]File(nil), Files...), Deps...) {
		b, err := os.ReadFile(filepath.Join(goroot, "src", filepath.FromSlash(f.Rel)))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, "src", filepath.FromSlash(f.Rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// Write refuses, with an error naming the version, the file and the way out,
// and writing nothing, a GOROOT in which any pinned file (replaced or relied
// on) has changed or is missing; the unmodified copy is accepted.
func TestWriteRefusesUnpinned(t *testing.T) {
	good := fakeGoroot(t)
	if err := stdoverlay.Check(good, "fake", stdoverlay.Fastpath); err != nil {
		t.Fatalf("unmodified copy refused: %v", err)
	}
	if len(Deps) == 0 {
		t.Fatal("no Deps pinned")
	}
	for _, f := range append(append([]File(nil), Files...), Deps...) {
		for _, how := range []string{"edit", "missing"} {
			root := fakeGoroot(t)
			p := filepath.Join(root, "src", filepath.FromSlash(f.Rel))
			if how == "edit" {
				b, _ := os.ReadFile(p)
				if err := os.WriteFile(p, append(b, "\n// a future Go\n"...), 0o644); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "ov")
			b, err := Write(Options{Go: fakeGo(t, root, "/nonexistent/modcache", "go9.99")}, out)
			if err == nil {
				t.Errorf("%s %s: accepted", f.Rel, how)
				continue
			}
			msg := err.Error()
			if !strings.Contains(msg, "go9.99") || !strings.Contains(msg, filepath.FromSlash(f.Rel)) || !strings.Contains(msg, "without the fast path") {
				t.Errorf("%s %s: unclear error: %v", f.Rel, how, err)
			}
			if b.Overlay != "" {
				t.Errorf("%s %s: overlay %q returned with the error", f.Rel, how, b.Overlay)
			}
			if _, err := os.Stat(filepath.Join(out, "overlay.json")); err == nil {
				t.Errorf("%s %s: overlay.json written", f.Rel, how)
			}
		}
	}
	out := filepath.Join(t.TempDir(), "ov")
	if b, err := Write(Options{Go: fakeGo(t, good, "/nonexistent/modcache", "fake")}, out); err != nil || b.Overlay == "" {
		t.Fatalf("good copy: %+v %v", b, err)
	}
}

// goTool is the go command running this test; goenv.Tool fails the test
// when there is no go on PATH.
func goTool(t *testing.T) string {
	t.Helper()
	p, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The overlay sources exist for every replaced file and carry the
// threshold line that HostMin rewrites; the upstream files of this
// toolchain are a known version.
func TestOverlayFiles(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	if err := stdoverlay.Check(goroot, runtime.Version(), stdoverlay.Fastpath); err != nil {
		t.Error(err)
	}
	for _, f := range Files {
		src, err := stdoverlay.Source(stdoverlay.Fastpath, f.Rel)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(src, []byte(hostMinLine)) {
			t.Errorf("%s: no %q", f.Rel, hostMinLine)
		}
		up, err := os.ReadFile(filepath.Join(goroot, "src", filepath.FromSlash(f.Rel)))
		if err != nil {
			t.Fatal(err)
		}
		if h := stdoverlay.Sum(up); !slices.Contains(f.Hashes(), h) {
			t.Errorf("%s: upstream sha256 %s not in %v", f.Rel, h, f.Hashes())
		}
	}
}

// Write's overlay maps the GOROOT (or shadow GOROOT) path of each file, and
// a shadow GOROOT's real directories are exactly the paths to them.
func TestWriteShadow(t *testing.T) {
	out := t.TempDir()
	b, err := Write(Options{Go: goTool(t), Shadow: true, HostMin: 1}, out)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Shadow || b.Go != filepath.Join(out, "goroot", "bin", "go") {
		t.Fatalf("%+v", b)
	}
	for _, rel := range []string{"src", "src/hash", "src/hash/crc32", "src/crypto/internal/fips140/sha256"} {
		if fi, err := os.Lstat(filepath.Join(out, "goroot", rel)); err != nil || !fi.IsDir() {
			t.Errorf("%s: not a real directory (%v)", rel, err)
		}
	}
	for _, rel := range []string{"bin", "pkg", "src/net", "src/hash/fnv", "src/hash/crc32/crc32.go"} {
		if fi, err := os.Lstat(filepath.Join(out, "goroot", rel)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: not a symlink (%v)", rel, err)
		}
	}
	src, err := os.ReadFile(filepath.Join(out, "files", "hash", "crc32", "crc32_otherarch.go"))
	if err != nil || !bytes.Contains(src, []byte("const hostMin = 1\n")) {
		t.Errorf("HostMin not applied (%v)", err)
	}
}

func build(t *testing.T, b *Build, out string) []byte {
	t.Helper()
	gocmd, env := goTool(t), []string{}
	args := []string{"build", "-trimpath", "-buildvcs=false", "-o", out}
	if b != nil {
		gocmd, env = b.Go, b.Env
		args = append(args, b.Flags()...)
	}
	cmd := exec.Command(gocmd, append(args, "./testguest")...)
	cmd.Env = append(append(os.Environ(), env...), "GOOS=wasip1", "GOARCH=wasm")
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	w, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// A shadow GOROOT with an empty overlay builds the same bytes as the real
// GOROOT, so the shadow itself changes nothing; with the overlay the bytes
// differ (the fast path is in).
func TestShadowGorootSameBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	dir := t.TempDir()
	b, err := Write(Options{Go: goTool(t), Shadow: true}, filepath.Join(dir, "ov"))
	if err != nil {
		t.Fatal(err)
	}
	plain := build(t, nil, filepath.Join(dir, "plain.wasm"))
	fast := build(t, &b, filepath.Join(dir, "fast.wasm"))
	if bytes.Equal(plain, fast) {
		t.Fatal("overlay had no effect")
	}
	if err := os.WriteFile(b.Overlay, []byte(`{"Replace":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if shadow := build(t, &b, filepath.Join(dir, "shadow.wasm")); !bytes.Equal(plain, shadow) {
		t.Fatal("a shadow GOROOT without the overlay built different bytes")
	}
}
