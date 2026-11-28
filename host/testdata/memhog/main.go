// Command memhog is the test guest for host/memcap_test.go
// (Config.MemPages). Each boot sleeps -wait, allocates -touch MiB in 1 MiB blocks,
// writes every 4 KiB page of them and keeps them live, prints TOUCHED
// <MiB>, sleeps -after, then prints EXIT <code> and exits with -code; with
// -code -1 it sleeps until the run ends instead. A -touch past the cap
// makes the Go runtime's sbrk fail: the guest dies with "fatal error: out
// of memory", exit 2, before it prints TOUCHED. With -mmap it first maps
// 4 KiB of a file read-only (mangosim.mmap), so the host keeps the memory the
// mapping lives in (node.mmem). With -store it first prints the previous
// incarnation's mapped store and makes its own (storeMapped). With -slabs
// it first allocates slabs of the listed MiB sizes, touching one byte of
// each (so the host maps little of them), and prints SLABS <n>; a list
// that sums past 4 GiB dies out of memory at the wasm32 limit. With -huge
// a goroutine asks make for a slice longer than the runtime allows: it
// panics (makeslice: len out of range), exit 2, with no memory.grow.
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/mangosim/mmap"
)

func main() {
	flag.Int("id", 0, "node id (unused; every node does the same)")
	wait := flag.Duration("wait", 0, "virtual time from boot to the allocation")
	touch := flag.Int("touch", 0, "MiB to allocate, write and keep live")
	after := flag.Duration("after", time.Second, "virtual time from TOUCHED to the exit")
	code := flag.Int("code", 1, "exit code; -1 = never exit")
	mapped := flag.Bool("mmap", false, "map 4 KiB of a file read-only before the allocation")
	store := flag.Bool("store", false, "print READ <the first 6 bytes of /memhog.store>, then map it writable and store \"STORED\" into the mapping (no msync, no munmap)")
	slabs := flag.String("slabs", "", "comma-separated MiB sizes to allocate first, one byte of each touched")
	huge := flag.Bool("huge", false, "panic in a goroutine on a make longer than the runtime allows (no memory.grow)")
	flag.Parse()
	if *huge {
		n := 5 << 30
		done := make(chan []byte)
		go func() { done <- make([]byte, n) }()
		<-done
	}
	var held [][]byte
	for _, f := range strings.FieldsFunc(*slabs, func(r rune) bool { return r == ',' }) {
		mib, err := strconv.Atoi(f)
		if err != nil {
			fmt.Printf("SLABS %v\n", err)
			os.Exit(3)
		}
		b := make([]byte, mib<<20)
		b[len(b)-1] = 1
		held = append(held, b)
	}
	if *slabs != "" {
		fmt.Printf("SLABS %d\n", len(held))
	}
	if *store {
		storeMapped()
	}
	time.Sleep(*wait)
	if *mapped {
		f, err := os.OpenFile("/memhog.map", os.O_RDWR|os.O_CREATE, 0o644)
		if err == nil {
			_, err = f.WriteAt(make([]byte, 4096), 0)
		}
		var b []byte
		if err == nil {
			b, err = mmap.Map(f, 0, 4096, false)
		}
		if err != nil {
			fmt.Printf("MMAP %v\n", err)
			os.Exit(3)
		}
		fmt.Printf("MAPPED %d\n", len(b))
	}
	keep := make([][]byte, 0, *touch)
	for i := 0; i < *touch; i++ {
		b := make([]byte, 1<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = byte(i)
		}
		keep = append(keep, b)
	}
	fmt.Printf("TOUCHED %d\n", len(keep))
	time.Sleep(*after)
	if *code < 0 {
		for {
			time.Sleep(time.Hour)
		}
	}
	runtime.KeepAlive(keep)
	runtime.KeepAlive(held)
	fmt.Printf("EXIT %d\n", *code)
	os.Exit(*code)
}

// storeMapped is -store: it prints what the previous incarnation's mapped
// store left in /memhog.store (zeros on the first boot), then maps the
// file's first 4 KiB writable and stores "STORED" there, with no msync and
// no munmap: only the host's pull of a dying guest's writable mappings
// (node.pullAll) can carry the store into the page cache.
func storeMapped() {
	f, err := os.OpenFile("/memhog.store", os.O_RDWR|os.O_CREATE, 0o644)
	var st os.FileInfo
	if err == nil {
		st, err = f.Stat()
	}
	if err == nil && st.Size() < 4096 {
		_, err = f.WriteAt(make([]byte, 4096), 0)
	}
	head := make([]byte, 6)
	if err == nil {
		_, err = f.ReadAt(head, 0)
	}
	var b []byte
	if err == nil {
		b, err = mmap.Map(f, 0, 4096, true)
	}
	if err != nil {
		fmt.Printf("STORE %v\n", err)
		os.Exit(3)
	}
	fmt.Printf("READ %q\n", head)
	copy(b, "STORED")
}
