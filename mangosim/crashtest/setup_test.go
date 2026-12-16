package crashtest

import (
	"runtime"
	"testing"
)

// setupTB is a TB for native Setup tests: it records nothing and its Fatalf
// leaves the way t.Fatal does, by Goexit.
type setupTB struct {
	t   *testing.T
	dir string
}

func (b *setupTB) Helper()               {}
func (b *setupTB) Logf(string, ...any)   {}
func (b *setupTB) Fatalf(string, ...any) { runtime.Goexit() }
func (b *setupTB) TempDir() string       { return b.dir }

// TestSetupRunsOnce: Setup runs f once and returns.
func TestSetupRunsOnce(t *testing.T) {
	calls := 0
	Setup(&setupTB{t: t, dir: t.TempDir()}, func() { calls++ })
	if calls != 1 {
		t.Fatalf("Setup ran f %d times, want once", calls)
	}
}

// TestSetupPanicsUnchanged: a panic out of f comes back with its value, as
// the caller sees it.
func TestSetupPanicsUnchanged(t *testing.T) {
	got := func() (r any) {
		defer func() { r = recover() }()
		Setup(&setupTB{t: t, dir: t.TempDir()}, func() { panic("boom in setup") })
		return nil
	}()
	if got != "boom in setup" {
		t.Fatalf("Setup turned f's panic into %v, want the value unchanged", got)
	}
}

// TestSetupGoexit: f's Goexit (t.Fatal, t.Skip) ends the caller as t.Fatal
// does, and Setup's deferred release runs first.
func TestSetupGoexit(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		Setup(&setupTB{t: t, dir: t.TempDir()}, func() { runtime.Goexit() })
		t.Error("the Goexit did not end the goroutine")
	}()
	<-done
}
