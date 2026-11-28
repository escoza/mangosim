// Command crcloop is the fastpath-and-SpinYield probe guest
// (host/spinyield_test.go TestSpinYieldFastpathSameTrace): a pure-compute
// loop of 1100 crc32.ChecksumIEEE calls and then 1100 sha256.Sum256 calls,
// each over a 4 KiB buffer, with no host call in between, then one RESULT
// line. Built with the fastpath overlay, every one of those calls is a
// mangosim.* host import; each loop alone is over spinYieldAfter (1024).
package main

import (
	"crypto/sha256"
	"fmt"
	"hash/crc32"
)

func main() {
	buf := make([]byte, 4096)
	for i := range buf {
		buf[i] = byte(i * 7)
	}
	var c uint32
	for i := 0; i < 1100; i++ {
		buf[0] = byte(i)
		c ^= crc32.ChecksumIEEE(buf)
	}
	var h [32]byte
	for i := 0; i < 1100; i++ {
		buf[1] = byte(i)
		h = sha256.Sum256(buf)
	}
	fmt.Printf("RESULT crc=%08x sha=%x\n", c, h[:8])
}
