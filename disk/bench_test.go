package disk

import (
	"bytes"
	"testing"
)

// Benchmarks for the B2 carve-out (ops/code-of-code.md §B2): writeAt is on
// the fd_write path, walk resolves every guest path, and the symlink-and-
// times PR adds work to both (one bool test per component; two compares
// before a write's stored-time clear). ns/op is provisional — no benchmark
// box is named since dell; the A/B against origin/main lives in the PR
// body. Both benches run with no stored time and no faults, the shape
// every guest has today.

func BenchmarkWriteAt(b *testing.B) {
	fs := newFS(Mode{}, 1)
	in, e := fs.Open(fs.Root(), "a", OpenFlags{Create: true, Write: true})
	if e != OK {
		b.Fatal(e)
	}
	p := bytes.Repeat([]byte("x"), 4096)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if n, e := fs.WriteAt(in, p, 0); e != OK || n != len(p) {
			b.Fatalf("write: %d, %v", n, e)
		}
	}
}

func BenchmarkWalk(b *testing.B) {
	fs := newFS(Mode{}, 1)
	for _, d := range []string{"a", "a/b", "a/b/c"} {
		if e := fs.Mkdir(fs.Root(), d); e != OK {
			b.Fatal(e)
		}
	}
	if _, e := fs.Open(fs.Root(), "a/b/c/d", OpenFlags{Create: true, Write: true}); e != OK {
		b.Fatal(e)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, e := fs.Lookup(fs.Root(), "a/b/c/d"); e != OK {
			b.Fatal(e)
		}
	}
}
