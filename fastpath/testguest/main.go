// Command testguest prints SHA-256, SHA-224 and CRC-32 (IEEE, Castagnoli,
// Koopman) results over inputs of every size around the fast-path
// thresholds, chunked writes, unaligned slices and a 1 MiB buffer, then one
// "SUM <sha256 of everything>" line. fastpath's tests run it natively, as a
// guest built without the overlay and as one built with it: all three must
// print the same lines.
//
// -mode bench times the same calls per size with the guest clock (run with
// WallClockLeak) and prints "BENCH <op> <size> <ns/op>" lines.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"flag"
	"fmt"
	"hash"
	"hash/crc32"
	"os"
	"time"
)

func data(n int) []byte {
	b := make([]byte, n)
	x := uint64(0x9e3779b97f4a7c15)
	for i := range b {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		b[i] = byte(x)
	}
	return b
}

var sizes = []int{0, 1, 3, 15, 16, 17, 31, 32, 33, 55, 56, 63, 64, 65, 100, 119, 120, 127, 128, 129, 191, 192, 255, 256, 257, 511, 512, 1000, 1023, 1024, 4095, 4096, 4097, 65536, 65537}

func main() {
	mode := flag.String("mode", "check", "check or bench")
	flag.Parse()
	if *mode == "bench" {
		bench()
		return
	}
	all := sha256.New()
	out := func(format string, a ...any) {
		s := fmt.Sprintf(format, a...)
		fmt.Println(s)
		all.Write([]byte(s))
	}
	buf := data(1<<20 + 7)
	cast := crc32.MakeTable(crc32.Castagnoli)
	koop := crc32.MakeTable(crc32.Koopman)
	for _, off := range []int{0, 1, 3} { // unaligned starts
		for _, n := range sizes {
			p := buf[off : off+n]
			out("off=%d n=%d sha256=%x sha224=%x ieee=%08x ieeeT=%08x cast=%08x koop=%08x", off, n,
				sha256.Sum256(p), sha256.Sum224(p), crc32.ChecksumIEEE(p), crc32.Checksum(p, crc32.IEEETable),
				crc32.Checksum(p, cast), crc32.Checksum(p, koop))
		}
	}
	// Streaming: chunk sizes that leave partial blocks behind, and a running
	// CRC continued from a non-zero value.
	for _, chunk := range []int{1, 7, 63, 64, 65, 100, 1000, 4096, 65537} {
		hs := []hash.Hash{sha256.New(), sha256.New224(), crc32.NewIEEE(), crc32.New(cast)}
		c := uint32(0xdeadbeef)
		for i := 0; i < 300000; i += chunk {
			p := buf[i:min(i+chunk, 300000)]
			for _, h := range hs {
				h.Write(p)
			}
			c = crc32.Update(c, cast, p)
		}
		out("chunk=%d sha256=%x sha224=%x ieee=%x cast=%x cont=%08x", chunk, hs[0].Sum(nil), hs[1].Sum(nil), hs[2].Sum(nil), hs[3].Sum(nil), c)
	}
	// State marshaling round trip in the middle of a stream.
	h := sha256.New()
	h.Write(buf[:1000])
	st, _ := h.(interface{ MarshalBinary() ([]byte, error) }).MarshalBinary()
	h2 := sha256.New()
	h2.(interface{ UnmarshalBinary([]byte) error }).UnmarshalBinary(st)
	h2.Write(buf[1000:5000])
	out("marshal sha256=%x", h2.Sum(nil))
	m := hmac.New(sha256.New, buf[:77])
	m.Write(buf[77:9000])
	out("hmac=%x", m.Sum(nil))
	out("1MiB sha256=%x ieee=%08x cast=%08x", sha256.Sum256(buf), crc32.ChecksumIEEE(buf), crc32.Checksum(buf, cast))
	fmt.Printf("SUM %x\n", all.Sum(nil))
}

func bench() {
	buf := data(1 << 20)
	cast := crc32.MakeTable(crc32.Castagnoli)
	time.Sleep(time.Millisecond) // a first yield, so boot is not in the timings
	var sink uint32
	for _, n := range []int{16, 32, 64, 128, 256, 512, 1024, 4096, 65536, 1 << 20} {
		reps := max(1, (64<<20)/n/4) // about 16 MiB per row, at least one call
		if n < 256 {
			reps = 200000
		}
		p := buf[:n]
		row := func(op string, f func()) {
			t0 := time.Now()
			for i := 0; i < reps; i++ {
				f()
			}
			d := time.Since(t0)
			fmt.Printf("BENCH %s %d %.1f\n", op, n, float64(d.Nanoseconds())/float64(reps))
		}
		var dig hash.Hash = sha256.New()
		row("sha256", func() { dig.Reset(); dig.Write(p); sink += uint32(len(dig.Sum(nil))) }) // Write: block over n&^63, Sum: one or two more
		row("crc32ieee", func() { sink += crc32.ChecksumIEEE(p) })
		row("crc32c", func() { sink += crc32.Checksum(p, cast) })
	}
	fmt.Fprintln(os.Stderr, sink)
}
