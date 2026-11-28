// Package cachemutex is gallery example (e): a single-node in-process cache,
// GetOrLoad, that loads a missing key from a backing store once and shares
// the value. The invariant: however many goroutines ask for a key at once,
// the store is read once per key, and every caller gets the same value.
//
// PLANTED BUG (Cache.Fixed == false): a check-then-act race across a mutex
// release. GetOrLoad looks the key up under the lock, unlocks, loads, locks
// again and stores. Two goroutines that both miss both load, get different
// values, and the later store overwrites the earlier one. The window holds
// no blocking call: Go (and mangosim's default scheduler) runs a goroutine until
// it blocks, so the second goroutine never runs inside it. mangosim finds the
// bug only with goroutine yields (-yield, the stdoverlay `yield` set), which
// add a seeded runtime.Gosched at each Lock and Unlock. The fix holds the
// lock across the load.
package cachemutex

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Store is the backing store. Load returns a generation number that grows
// with each read of a key, so a second read of the same key is visible as a
// different value.
type Store struct {
	mu    sync.Mutex     // guards gens and loads
	gens  map[string]int // reads served so far, per key; nil until the first Load
	loads int            // reads served so far, all keys
}

// Load reads key. It does not block: the value is in memory, like a computed one.
func (s *Store) Load(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gens == nil {
		s.gens = map[string]int{}
	}
	s.gens[key]++
	s.loads++
	return s.gens[key]
}

// Loads is the number of reads the store has served.
func (s *Store) Loads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads
}

// Cache is the cache. Fixed selects the load that holds the lock.
type Cache struct {
	Fixed bool   // hold the lock across the load (the fix) when true
	Store *Store // backing store; New makes a fresh one

	mu sync.Mutex     // guards m; held across Store.Load only when Fixed
	m  map[string]int // cached value per key; empty means nothing loaded yet
}

// New returns an empty cache over a fresh store.
func New(fixed bool) *Cache { return &Cache{Fixed: fixed, Store: &Store{}, m: map[string]int{}} }

// GetOrLoad returns the cached value of key, loading it first if it is absent.
func (c *Cache) GetOrLoad(key string) int {
	if c.Fixed {
		c.mu.Lock()
		defer c.mu.Unlock()
		if v, ok := c.m[key]; ok {
			return v
		}
		v := c.Store.Load(key)
		c.m[key] = v
		return v
	}
	c.mu.Lock()
	v, ok := c.m[key]
	c.mu.Unlock() // BUG: the miss is acted on after the lock is gone
	if ok {
		return v
	}
	v = c.Store.Load(key)
	c.mu.Lock()
	c.m[key] = v // overwrites what a concurrent caller stored
	c.mu.Unlock()
	return v
}

// State is the cache's final state as one line: the store's read count and
// each key's cached value. Two runs that end in the same State agree.
func (c *Cache) State() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]string, 0, len(c.m))
	for k := range c.m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "loads=%d", c.Store.Loads())
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%d", k, c.m[k])
	}
	return b.String()
}
