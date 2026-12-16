// reachlock_gofrsflock_test.go is the guest test of the gofrs/flock v0.8.1
// overlay (flock_unix.go): TestReachGofrsFlock copies it into a probe module
// over the module's public API. Upstream's own flock_internal_test.go is the
// same check (a second TryLock of the file fails while the first holds it),
// but its test is named Test, as is the gocheck suite of flock_test.go beside
// it, which needs gopkg.in/check.v1, a module a probe cannot keep; so neither
// can be run alone. The locks here are the host's flock table
// (host/MMAP.md), not a no-op: a second Flock on the file is refused while the
// first holds it, a blocking Lock waits for the holder, and Unlock releases.

package main

import (
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestReachGofrsFlock(t *testing.T) {
	name := t.TempDir() + "/LOCK"
	first := flock.New(name)
	if ok, err := first.TryLock(); !ok || err != nil {
		t.Fatalf("first TryLock: ok %v, err %v", ok, err)
	}
	if !first.Locked() {
		t.Fatal("Locked is false after TryLock succeeded")
	}
	// A second Flock on the same file: refused without an error, as
	// upstream's Test requires, and its handle is closed again (Path and
	// Locked are the public view of it).
	second := flock.New(name)
	if ok, err := second.TryLock(); ok || err != nil {
		first.Unlock()
		t.Fatalf("TryLock while another Flock holds the file: ok %v, err %v", ok, err)
	}
	if second.Locked() || second.Path() != name {
		t.Fatalf("the refused Flock: Locked %v, Path %q", second.Locked(), second.Path())
	}
	// The holder's exclusive lock refuses a shared one too.
	if ok, err := second.TryRLock(); ok || err != nil {
		first.Unlock()
		t.Fatalf("TryRLock while another Flock holds the file exclusively: ok %v, err %v", ok, err)
	}
	// A blocking Lock waits: the holder gives the lock up later, on this
	// one thread, while the waiter sleeps between its tries.
	done := make(chan error, 1)
	go func() { done <- second.Lock() }()
	time.Sleep(20 * time.Millisecond)
	select {
	case err := <-done:
		first.Unlock()
		t.Fatalf("Lock returned while the file was held: %v", err)
	default:
	}
	if err := first.Unlock(); err != nil {
		t.Fatalf("Unlock of the holder: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Lock after the holder unlocked: %v", err)
	}
	if first.Locked() {
		t.Fatal("the first Flock is still Locked after its Unlock")
	}
	// The second now holds it: a third is refused until it unlocks.
	third := flock.New(name)
	if ok, _ := third.TryLock(); ok {
		third.Unlock()
		t.Fatal("TryLock succeeded while the waiting Lock's Flock holds the file")
	}
	if err := second.Unlock(); err != nil {
		t.Fatalf("Unlock of the second: %v", err)
	}
	if ok, err := third.TryLock(); !ok || err != nil {
		t.Fatalf("TryLock after every holder unlocked: ok %v, err %v", ok, err)
	}
	if err := third.Unlock(); err != nil {
		t.Fatal(err)
	}
	// Shared locks: two Flock objects hold the file at once, and an
	// exclusive one is refused until both give it up.
	r1, r2 := flock.New(name), flock.New(name)
	if ok, err := r1.TryRLock(); !ok || err != nil {
		t.Fatalf("first TryRLock: ok %v, err %v", ok, err)
	}
	if ok, err := r2.TryRLock(); !ok || err != nil {
		r1.Unlock()
		t.Fatalf("second TryRLock while the first reader holds the file: ok %v, err %v", ok, err)
	}
	if !r1.RLocked() {
		t.Fatal("RLocked is false after TryRLock succeeded")
	}
	if ok, err := flock.New(name).TryLock(); ok || err != nil {
		t.Fatalf("TryLock while two readers hold the file: ok %v, err %v", ok, err)
	}
	r1.Unlock()
	r2.Unlock()
	w := flock.New(name)
	if ok, err := w.TryLock(); !ok || err != nil {
		t.Fatalf("TryLock after the readers unlocked: ok %v, err %v", ok, err)
	}
	// Unlock of a Flock that holds nothing is a no-op, as upstream's is.
	if err := first.Unlock(); err != nil {
		t.Fatalf("Unlock of a Flock that holds no lock: %v", err)
	}
	if err := w.Unlock(); err != nil {
		t.Fatal(err)
	}
}
