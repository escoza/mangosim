// Package memcapbig is the fixture of TestExecMemCapCreep: a heap that
// really grows to wasm32's 4 GiB linear memory limit, which costs
// gigabytes of host memory (MANGOSIM_MEMCAP_BIG=1 only). Built for wasip1
// only.
package memcapbig

import "testing"

var held [][]byte // the slabs, kept live

// TestCreep: 256 MiB slabs, each touched at one byte, until the heap
// reaches 4 GiB.
func TestCreep(t *testing.T) {
	for range 17 {
		b := make([]byte, 256<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
}
