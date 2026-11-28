// Command walrecover is the slow-io positive control's guest
// (host/slowio_test.go): an examples/wal log whose recovery must finish
// under a deadline sized for zero-cost I/O. It creates the log (-records
// records, synced), then every -period re-opens it -rounds times, timing
// each wal.Open (mkdir, open, directory fsync, stat, the recovery read) on
// the guest's monotonic clock, and prints "RECOVER <records> <ns>". A
// recovery slower than -deadline prints "VIOLATION recovery took <d>,
// deadline <d>": the invariant a disk-call latency (ReadLat, WriteLat,
// OpLat, or a slow-io window over them) breaks and zero-cost I/O never
// does. Then "DONE".
package main

import (
	"bytes"
	"flag"
	"fmt"
	"time"

	"go.escoza.com/mangosim/examples/wal"
)

func main() {
	records := flag.Int("records", 8, "records the log holds")
	rounds := flag.Int("rounds", 40, "recoveries to time")
	period := flag.Duration("period", 50*time.Millisecond, "sleep between recoveries")
	deadline := flag.Duration("deadline", 400*time.Microsecond, "recovery deadline")
	flag.Parse()
	l, recs, err := wal.Open("/data", true)
	if err != nil {
		fmt.Println("ERR open:", err)
		return
	}
	for i := len(recs); i < *records; i++ {
		if err := l.Append(bytes.Repeat([]byte{byte('a' + i%26)}, 700)); err != nil {
			fmt.Println("ERR append:", err)
			return
		}
	}
	if err := l.Sync(); err != nil {
		fmt.Println("ERR sync:", err)
		return
	}
	for r := 0; r < *rounds; r++ {
		time.Sleep(*period)
		t0 := time.Now()
		_, recs, err := wal.Open("/data", true)
		took := time.Since(t0)
		if err != nil {
			fmt.Println("ERR recover:", err)
			return
		}
		fmt.Println("RECOVER", len(recs), took.Nanoseconds())
		if took > *deadline {
			fmt.Printf("VIOLATION recovery took %v, deadline %v\n", took, *deadline)
		}
	}
	fmt.Println("DONE")
}
