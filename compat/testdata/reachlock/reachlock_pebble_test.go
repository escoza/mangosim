// reachlock_pebble_test.go is the guest test of the pebble v1 lock overlay
// (vfs/file_lock_wasip1.go): TestReachFixBPebbleLock copies it into a probe
// module over the module's public API. Upstream's vfs TestLock
// (file_lock_test.go) locks the file and spawns a second process that must
// fail to take it, which a guest cannot (wasip1 has no processes), and
// TestLockSameProcess is refused by the lockedFiles map before it reaches
// the flock. So: the same file under a second name, which the map does not
// know, is refused by the flock while the first lock holds it, and allowed
// once the first is released.

package main

import (
	"testing"

	"github.com/cockroachdb/pebble/vfs"
)

func TestReachPebbleLock(t *testing.T) {
	dir := t.TempDir()
	name := dir + "/LOCK"
	// The host's path walk drops "." segments, so this is the same file
	// under a name the lockedFiles map does not hold.
	alias := dir + "/./LOCK"
	l1, err := vfs.Default.Lock(name)
	if err != nil {
		t.Fatalf("first Lock: %v", err)
	}
	if _, err := vfs.Default.Lock(name); err == nil {
		t.Fatal("Lock of the same name while the first holds it succeeded")
	}
	if l, err := vfs.Default.Lock(alias); err == nil {
		l.Close()
		t.Fatal("Lock of the same file under a second name while the first holds it succeeded")
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2, err := vfs.Default.Lock(alias)
	if err != nil {
		t.Fatalf("Lock after the first was released: %v", err)
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
}
