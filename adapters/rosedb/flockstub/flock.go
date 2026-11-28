// Package flock is the adapter's stand-in for github.com/gofrs/flock, wired in
// by the replace directive in ../go.mod. Upstream selects its unix
// implementation by GOOS and has none for wasip1, so under the simulator
// nutsdb's Open would fail with "unsupported operation" before doing any I/O.
// A simulated node is one process on its own disk and nothing else opens its
// data directory, so the lock is granted and tracked in memory. Only the
// methods nutsdb calls exist. nutsdb itself is unpatched. See README "flock".
package flock

import "sync"

// Flock is an in-memory advisory lock on a path.
type Flock struct {
	path   string     // the locked path, kept for identification only
	mu     sync.Mutex // guards locked
	locked bool       // true while held; zero value is unlocked
}

// New returns a lock for path.
func New(path string) *Flock { return &Flock{path: path} }

// Path returns the lock file path.
func (f *Flock) Path() string { return f.path }

// TryLock takes the lock and reports true.
func (f *Flock) TryLock() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.locked = true
	return true, nil
}

// Locked reports whether TryLock was called without a later Unlock.
func (f *Flock) Locked() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.locked
}

// Unlock releases the lock.
func (f *Flock) Unlock() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.locked = false
	return nil
}
