package host

import (
	"testing"
)

// Warm compiles the guest once on its Compiler. A Fast Warm leaves a ready
// runtime in the pool, so a second Fast Warm through the same Compiler
// compiles nothing. A non-Fast run compiles on every run (Compiles counts
// the CompileModule call even when wazero's cache serves it), so each
// non-Fast Warm moves Compiles by one (SPEC-compile.md).
func TestWarmCaches(t *testing.T) {
	t.Run("fast", func(t *testing.T) {
		c := privateCompiler(t)
		before := c.Compiles()
		if err := Warm(guestWasm, true, c); err != nil {
			t.Fatal(err)
		}
		if d := c.Compiles() - before; d != 1 {
			t.Fatalf("Compiles moved by %d over a Fast Warm, want 1 (Warm compiled the guest)", d)
		}
		base := c.Compiles()
		if err := Warm(guestWasm, true, c); err != nil {
			t.Fatal(err)
		}
		if d := c.Compiles() - base; d != 0 {
			t.Fatalf("Compiles moved by %d over a second Fast Warm, want 0 (the first left a ready runtime in the pool)", d)
		}
	})
	t.Run("reference", func(t *testing.T) {
		c := privateCompiler(t)
		for i := 1; i <= 2; i++ {
			before := c.Compiles()
			if err := Warm(guestWasm, false, c); err != nil {
				t.Fatal(err)
			}
			if d := c.Compiles() - before; d != 1 {
				t.Fatalf("Compiles moved by %d over non-Fast Warm %d, want 1 (each non-Fast run compiles)", d, i)
			}
		}
	})
}

// Warm reports the guest's error instead of caching it silently.
func TestWarmBadWasm(t *testing.T) {
	c := privateCompiler(t)
	if err := Warm([]byte("not wasm"), false, c); err == nil {
		t.Fatal("Warm of a non-module returned nil, want the compile error")
	}
}
