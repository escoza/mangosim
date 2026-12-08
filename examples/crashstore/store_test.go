package crashstore

import (
	"fmt"
	"os"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestStoreSurvivesPowerLoss puts 20 keys, acking each one Put returned for,
// and checks after the crash that every acked key is still there. It passes
// natively (no crash is injected) and, with the fixed store, on every seed
// under mangosim exec. MANGOSIM_DEMO_BUG=1 tests the buggy store (no fsync):
// it still passes natively, and under mangosim exec it fails on the seeds
// whose crash point leaves an acked key's line in the page cache only:
//
//	MANGOSIM_DEMO_BUG=1 MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/crashstore
func TestStoreSurvivesPowerLoss(t *testing.T) {
	syncOnPut := os.Getenv("MANGOSIM_DEMO_BUG") == ""
	crashtest.CrashRecover(t,
		func(c *crashtest.Crash) { // write
			s, err := Open(c.Dir, syncOnPut)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Close()
			for i := range 20 {
				k := fmt.Sprintf("key-%02d", i)
				if err := s.Put(k); err != nil {
					t.Fatalf("Put(%s): %v", k, err)
				}
				c.Ack(k)
			}
		},
		func(c *crashtest.Crash) { // recover: a fresh Store on what survived
			s, err := Open(c.Dir, syncOnPut)
			if err != nil {
				t.Fatalf("Open after the crash: %v", err)
			}
			defer s.Close()
			for _, k := range c.Acked() {
				if !s.Has(k) {
					t.Errorf("lost acked key %s (crashed: %v)", k, c.Crashed())
				}
			}
		})
}

// TestStoreReopens is the store's round trip with no crash: what Put wrote
// is there after a reopen, and nothing else is.
func TestStoreReopens(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "b"} {
		if err := s.Put(k); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.Has("a") || !s.Has("b") || s.Has("c") {
		t.Fatalf("after reopen: a=%v b=%v c=%v", s.Has("a"), s.Has("b"), s.Has("c"))
	}
}
