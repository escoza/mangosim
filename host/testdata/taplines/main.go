// Command taplines writes two files with lines of stdout between them, for
// the host's disk-tap tests (disktap_test.go): file a, the line "LINE one",
// file b, the lines "LINE two" and "LINE three", then an unterminated tail
// ("TAIL") and a sleep until the host's stop time ends the run. With -loop
// it instead prints "TICK" and sleeps 100ms of virtual time, over and over:
// two nodes then wake together every 100ms, and the scheduler picks between
// them. With -node <string>, before anything else, it writes /d/who holding
// the string and syncs it with /d: two nodes running the guest with
// different -node values then hold different durable disks, and a power
// loss keeps /d/who and loses a and b.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"
)

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func write(p, s string) {
	must(os.WriteFile(p, []byte(s), 0o644))
}

func main() {
	loop := flag.Bool("loop", false, "print TICK and sleep 100ms, forever")
	node := flag.String("node", "", "write /d/who holding this string, synced, first")
	flag.Parse()
	must(os.MkdirAll("/d", 0o755))
	if *node != "" {
		f, err := os.Create("/d/who")
		must(err)
		_, err = f.Write([]byte(*node))
		must(err)
		must(f.Sync())
		d, err := os.Open("/d")
		must(err)
		must(d.Sync())
		must(f.Close())
	}
	if *loop {
		for {
			fmt.Println("TICK")
			time.Sleep(100 * time.Millisecond)
		}
	}
	write("/d/a", "AAA")
	fmt.Println("LINE one")
	write("/d/b", "BBB")
	fmt.Println("LINE two")
	fmt.Println("LINE three")
	_, err := os.Stdout.WriteString("TAIL") // no newline: flushed at exit, never a line
	must(err)
	time.Sleep(time.Hour)
}
