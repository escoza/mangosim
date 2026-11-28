// Command probeguest exercises mangosim's mapping registry and flock table
// from a wasip1 guest (host/mmap_test.go runs it). Each -case prints
// "OK <case>" or "FAIL <case>: ..." lines.
//
//	-case coherence   writes through another fd, truncate and O_TRUNC are
//	                  visible in a read-only mapping at the next instruction
//	-case writable    stores into a writable mapping are seen by pread on
//	                  another fd, by a second mapping after a host call, and
//	                  survive munmap
//	-case durable     phase 1: a synced store and an unsynced store, then
//	                  wait to be killed; phase 2 (next incarnation): print
//	                  the file
//	-case flock       LOCK_EX/LOCK_SH conflicts, LOCK_UN, release on close,
//	                  and a blocking request that waits in virtual time
//	-case refused     mmap calls the access mode refuses (and an invalid
//	                  offset) leave nothing registered or filled
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"go.escoza.com/mangosim/mangosim/mmap"
)

var failed bool

func check(c string, ok bool, f string, a ...any) {
	if !ok {
		failed = true
		fmt.Printf("FAIL %s: %s\n", c, fmt.Sprintf(f, a...))
	}
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func open(p string, fl int) *os.File {
	f, err := os.OpenFile(p, fl, 0o644)
	must(err)
	return f
}

// mmapCall is rawMmap through a normal Go frame. Off wasip1 the rawMmap stub
// (raw_other.go) is panic-only, and staticcheck's IR takes such a call as
// never returning: everything after the first rawMmap call in refused is then
// unreachable for it, and the later uses of ro and wo read as dead stores
// (SA4006). On wasip1 this is the same host call.
func mmapCall(fd int32, off int64, length, ptr, prot uint32) uint32 {
	return rawMmap(fd, off, length, ptr, prot)
}

func main() {
	c := flag.String("case", "coherence", "coherence | writable | durable | flock | refused")
	flag.Parse()
	must(os.MkdirAll("/d", 0o755))
	switch *c {
	case "coherence":
		coherence()
	case "writable":
		writable()
	case "durable":
		durable()
	case "flock":
		flockCase()
	case "refused":
		refused()
	}
	if !failed {
		fmt.Println("OK", *c)
	}
}

func zero(b []byte) bool { return bytes.Count(b, []byte{0}) == len(b) }

func coherence() {
	const c = "coherence"
	f1 := open("/d/f", os.O_RDWR|os.O_CREATE)
	_, err := f1.WriteAt([]byte("hello"), 0)
	must(err)
	m, err := mmap.Map(f1, 0, 8192, false)
	must(err)
	check(c, string(m[:5]) == "hello" && zero(m[5:]), "initial %q", m[:8])

	f2 := open("/d/f", os.O_RDWR)
	_, err = f2.WriteAt([]byte("WORLD"), 2)
	must(err)
	// No yield, no other call: the next instruction reads the slice.
	check(c, string(m[:7]) == "heWORLD", "after pwrite on another fd %q", m[:8])

	_, err = f2.WriteAt([]byte("tail"), 6000) // grows the file past the mapping's old EOF
	must(err)
	check(c, string(m[6000:6004]) == "tail" && zero(m[7:6000]), "after growing write %q", m[6000:6004])

	_, err = f2.Seek(0, 2)
	must(err)
	_, err = f2.Write([]byte("END")) // write(2) at the current offset
	must(err)
	check(c, string(m[6004:6007]) == "END", "after write %q", m[6004:6007])

	m2, err := mmap.Map(f2, 4096, 4096, false) // a second mapping at an offset
	must(err)
	check(c, string(m2[6000-4096:6007-4096]) == "tailEND", "offset mapping %q", m2[6000-4096:6007-4096])

	must(f2.Truncate(3))
	check(c, string(m[:3]) == "heW" && zero(m[3:]) && zero(m2), "after truncate %q", m[:8])

	f3 := open("/d/f", os.O_RDWR|os.O_TRUNC)
	check(c, zero(m), "after O_TRUNC %q", m[:8])
	_, err = f3.WriteAt([]byte("x"), 4100)
	must(err)
	check(c, m[4100] == 'x' && m2[4] == 'x', "both mappings after write %q %q", m[4100], m2[4])

	must(mmap.Unmap(m2))
	_, err = f3.WriteAt([]byte("y"), 4100)
	must(err)
	check(c, m2[4] == 'x' && m[4100] == 'y', "an unmapped slice no longer follows the file")
	check(c, errors.Is(mmap.Unmap(m2), syscall.EINVAL), "double unmap")
	must(mmap.Unmap(m))
}

func writable() {
	const c = "writable"
	f1 := open("/d/w", os.O_RDWR|os.O_CREATE)
	_, err := f1.WriteAt(bytes.Repeat([]byte("a"), 16), 0)
	must(err)
	w, err := mmap.Map(f1, 0, 32, true)
	must(err)
	r, err := mmap.Map(f1, 0, 32, false)
	must(err)
	copy(w[2:], "ZZ")
	w[20] = 'q' // past EOF: not part of the file (SIGBUS territory on Linux)
	f2 := open("/d/w", os.O_RDWR)
	buf := make([]byte, 32)
	k, _ := f2.ReadAt(buf, 0)
	check(c, k == 16 && string(buf[:k]) == "aaZZaaaaaaaaaaaa", "pread sees the store: %q", buf[:k])
	check(c, string(r[:16]) == "aaZZaaaaaaaaaaaa", "second mapping after a host call: %q", r[:16])
	_, err = f2.WriteAt([]byte("BB"), 3) // overlaps the store: the write wins where they overlap
	must(err)
	check(c, string(w[:16]) == "aaZBBaaaaaaaaaaa" && string(r[:16]) == "aaZBBaaaaaaaaaaa", "after pwrite %q %q", w[:16], r[:16])
	st, _ := f2.Stat()
	check(c, st.Size() == 16, "a store past EOF changed the size: %d", st.Size())
	w[0] = 'M'
	must(mmap.Unmap(w))
	k, _ = f2.ReadAt(buf, 0)
	check(c, string(buf[:k]) == "MaZBBaaaaaaaaaaa", "after munmap %q", buf[:k])
	must(mmap.Unmap(r))
}

// durable: the host power-cuts (or kills) the node at 500ms.
func durable() {
	if b, err := os.ReadFile("/d/dur"); err == nil {
		fmt.Printf("READ %s\n", b)
		return
	}
	f := open("/d/dur", os.O_RDWR|os.O_CREATE)
	_, err := f.Write([]byte("0000000000"))
	must(err)
	must(f.Sync())
	d, err := os.Open("/d")
	must(err)
	must(d.Sync())
	m, err := mmap.Map(f, 0, 10, true)
	must(err)
	copy(m, "SYNCED")
	must(mmap.Sync(m))
	fmt.Println("SYNCED")
	copy(m[6:], "LOST")
	fmt.Println("STORED")
	time.Sleep(time.Hour)
}

func flockCase() {
	const c = "flock"
	a := open("/d/lock", os.O_RDWR|os.O_CREATE)
	b := open("/d/lock", os.O_RDWR)
	must(mmap.Flock(a, mmap.LOCK_EX|mmap.LOCK_NB))
	must(mmap.Flock(a, mmap.LOCK_EX|mmap.LOCK_NB)) // re-lock by the holder
	check(c, errors.Is(mmap.Flock(b, mmap.LOCK_EX|mmap.LOCK_NB), syscall.EAGAIN), "EX vs EX")
	check(c, errors.Is(mmap.Flock(b, mmap.LOCK_SH|mmap.LOCK_NB), syscall.EAGAIN), "SH vs EX")
	must(mmap.Flock(a, mmap.LOCK_SH)) // downgrade
	must(mmap.Flock(b, mmap.LOCK_SH|mmap.LOCK_NB))
	check(c, errors.Is(mmap.Flock(a, mmap.LOCK_EX|mmap.LOCK_NB), syscall.EAGAIN), "upgrade with another SH holder")
	must(mmap.Flock(b, mmap.LOCK_UN))
	must(mmap.Flock(a, mmap.LOCK_EX|mmap.LOCK_NB)) // upgrade, now alone
	must(a.Close())                                // close releases
	must(mmap.Flock(b, mmap.LOCK_EX|mmap.LOCK_NB))

	// A blocking request waits (in virtual time) for the holder.
	other := open("/d/lock", os.O_RDWR)
	go func() {
		time.Sleep(50 * time.Millisecond)
		b.Close()
	}()
	t0 := time.Now()
	must(mmap.Flock(other, mmap.LOCK_EX))
	waited := time.Since(t0)
	check(c, waited >= 50*time.Millisecond && waited < 60*time.Millisecond, "blocking flock waited %v", waited)
	fmt.Printf("WAITED %v\n", waited.Round(time.Millisecond))

	// Case A (checked against Linux): a failed SH->EX upgrade drops the
	// SH lock, so another description's EX|NB then succeeds.
	x := open("/d/lock2", os.O_RDWR|os.O_CREATE)
	y := open("/d/lock2", os.O_RDWR)
	must(mmap.Flock(x, mmap.LOCK_SH|mmap.LOCK_NB))
	must(mmap.Flock(y, mmap.LOCK_SH|mmap.LOCK_NB))
	check(c, errors.Is(mmap.Flock(x, mmap.LOCK_EX|mmap.LOCK_NB), syscall.EAGAIN), "upgrade against another SH")
	check(c, mmap.Flock(y, mmap.LOCK_EX|mmap.LOCK_NB) == nil, "EX after the other's failed upgrade (Linux: the failed upgrade released its SH)")
	check(c, errors.Is(mmap.Flock(x, mmap.LOCK_SH|mmap.LOCK_NB), syscall.EAGAIN), "x holds nothing now")
	must(mmap.Flock(y, mmap.LOCK_UN))

	// Case B (checked against Linux): two SH holders both ask for a
	// blocking EX; one wins at once, the other gets it after the release.
	must(mmap.Flock(x, mmap.LOCK_SH|mmap.LOCK_NB))
	must(mmap.Flock(y, mmap.LOCK_SH|mmap.LOCK_NB))
	got := make(chan time.Duration, 2)
	t1 := time.Now()
	for _, h := range []*os.File{x, y} {
		go func() {
			must(mmap.Flock(h, mmap.LOCK_EX))
			got <- time.Since(t1)
			time.Sleep(10 * time.Millisecond)
			must(mmap.Flock(h, mmap.LOCK_UN))
		}()
	}
	first, second := <-got, <-got
	check(c, first < time.Millisecond, "first blocking EX took %v (Linux: immediate)", first)
	check(c, second >= 10*time.Millisecond && second < 20*time.Millisecond, "second blocking EX took %v", second)
	fmt.Printf("UPGRADES %v %v\n", first.Round(time.Millisecond), second.Round(time.Millisecond))
}

// refusedBuf is the memory the raw calls name; a global, so it stays put and
// reachable while the host may write into it.
var refusedBuf = make([]byte, 16)

// refused: an mmap the access mode refuses (EACCES) fails before it is
// registered or pushed. The raw import is called so the buffer is ours: a
// mapping that leaked into the registry would fill refusedBuf at once, follow
// later writes to the file, and make the valid mapping at the same address
// below fail as an overlap. An invalid offset is EINVAL even where the mode
// would also refuse (Linux checks it first).
func refused() {
	const c = "refused"
	ptr := uint32(uintptr(unsafe.Pointer(&refusedBuf[0])))
	n := uint32(len(refusedBuf))
	rw := open("/d/r", os.O_RDWR|os.O_CREATE)
	_, err := rw.WriteAt([]byte("hello"), 0)
	must(err)
	ro := open("/d/r", os.O_RDONLY)
	wo := open("/d/r", os.O_WRONLY)
	const rd, wr = 1, 2
	check(c, syscall.Errno(mmapCall(int32(ro.Fd()), 0, n, ptr, rd|wr)) == syscall.EACCES, "writable map of O_RDONLY")
	check(c, syscall.Errno(mmapCall(int32(wo.Fd()), 0, n, ptr, rd)) == syscall.EACCES, "map of O_WRONLY")
	check(c, syscall.Errno(mmapCall(int32(wo.Fd()), 0, n, ptr, rd|wr)) == syscall.EACCES, "writable map of O_WRONLY")
	check(c, syscall.Errno(mmapCall(int32(ro.Fd()), -1, n, ptr, rd|wr)) == syscall.EINVAL, "negative offset of O_RDONLY")
	check(c, zero(refusedBuf), "a refused map filled the buffer: %q", refusedBuf)
	_, err = rw.WriteAt([]byte("XYZ"), 0)
	must(err)
	check(c, zero(refusedBuf), "a refused map follows the file: %q", refusedBuf)
	if e := mmapCall(int32(rw.Fd()), 0, n, ptr, rd|wr); e != 0 {
		check(c, false, "valid map at the same address: errno %d (a refused map was left registered)", e)
	} else {
		check(c, bytes.HasPrefix(refusedBuf, []byte("XYZlo")), "valid map content %q", refusedBuf)
	}
}
