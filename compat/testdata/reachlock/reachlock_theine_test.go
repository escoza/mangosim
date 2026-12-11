// reachlock_theine_test.go is the guest test of the Yiling-J/theine-go
// v0.6.2 entry (xruntime_wasip1.go, and xruntime.go replaced by upstream's
// file with //go:build !wasip1): TestReachFixGUnderHost copies it into a probe
// module over the package's API. On wasm upstream's xruntime.CacheLineSize is
// unsafe.Sizeof(cpu.CacheLinePad{}) with an empty CacheLinePad, so the
// [CacheLineSize - 8]byte paddings overflow uintptr and the package does not
// build. The entry gives wasip1 the 64-byte cache line and the package must
// build and do a Set/Get round trip.

package main

import (
	"fmt"
	"testing"

	theine "github.com/Yiling-J/theine-go"
)

func TestReachTheine(t *testing.T) {
	c, err := theine.NewBuilder[string, int](100).Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	defer c.Close()
	if !c.Set("key", 42, 1) {
		t.Fatal("Set returned false")
	}
	v, ok := c.Get("key")
	if !ok || v != 42 {
		t.Fatalf("Get = %v, %v; want 42, true", v, ok)
	}
	fmt.Printf("REACH THEINE get=%v ok=%v\n", v, ok)
}
