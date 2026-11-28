// Command guest is one node of the wal example. Node 1 appends numbered
// records to a log, restarting after each power loss; node 0 does nothing
// (kills never hit node 0, so the test keeps a node the faults leave alone).
package main

import (
	"bytes"
	"flag"
	"fmt"
	"time"

	"go.escoza.com/mangosim/examples/wal"
)

// payload is record number i: 700 bytes, so it spans two 512-byte sectors.
func payload(i int) []byte {
	return bytes.Repeat([]byte(fmt.Sprintf("record-%06d;", i)), 700/14+1)[:700]
}

func main() {
	id := flag.Int("id", 0, "node id")
	fixed := flag.Bool("fixed", false, "verify checksums in recovery")
	flag.Parse()
	if *id == 0 {
		time.Sleep(time.Hour)
	}
	l, recs, err := wal.Open("/data", *fixed)
	if err != nil {
		fmt.Println("VIOLATION wal open:", err)
		return
	}
	for i, r := range recs {
		if !bytes.Equal(r, payload(i+1)) {
			fmt.Printf("VIOLATION wal: recovered record %d is not what was appended (torn payload returned as data)\n", i+1)
			break
		}
	}
	fmt.Printf("RECOVERED %d\n", len(recs))
	for i := len(recs) + 1; ; i++ {
		if err := l.Append(payload(i)); err != nil {
			fmt.Println("VIOLATION wal append:", err)
			return
		}
		time.Sleep(2 * time.Millisecond)
		if i%4 == 0 { // group commit: fsync every fourth record, then acknowledge
			if err := l.Sync(); err != nil {
				fmt.Println("VIOLATION wal sync:", err)
				return
			}
			fmt.Printf("ACKED %d\n", i)
		}
	}
}
