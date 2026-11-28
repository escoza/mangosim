// Command supervisor is the test guest for the supervisor restart
// (host/supervisor_test.go, Config.Supervisor). Each boot counts itself in
// /boots (fsynced, so a kill or power loss keeps it) and prints BOOT <n>,
// counting from 0. A node listed in -exit whose boot is below -exits (or
// any boot with -exits -1) sleeps -after, prints EXIT <code> and exits with
// -code; every other boot sleeps until the run ends.
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(3)
	}
}

// boot reads, increments and persists the boot count; it returns the count
// before this boot.
func boot() int {
	n := 0
	if b, err := os.ReadFile("/boots"); err == nil {
		n, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	f, err := os.Create("/boots")
	must(err)
	_, err = fmt.Fprintf(f, "%d\n", n+1)
	must(err)
	must(f.Sync())
	must(f.Close())
	d, err := os.Open("/")
	must(err)
	must(d.Sync())
	d.Close()
	return n
}

func main() {
	id := flag.Int("id", 0, "node id")
	exit := flag.String("exit", "0", "comma-separated node ids that exit")
	after := flag.Duration("after", time.Second, "virtual time from boot to the exit")
	code := flag.Int("code", 1, "exit code")
	exits := flag.Int("exits", 1, "boots that exit, counting from the first; -1 = every boot")
	flag.Parse()
	n := boot()
	fmt.Printf("BOOT %d\n", n)
	listed := false
	for _, s := range strings.Split(*exit, ",") {
		if s == strconv.Itoa(*id) {
			listed = true
		}
	}
	if listed && (*exits < 0 || n < *exits) {
		time.Sleep(*after)
		fmt.Printf("EXIT %d\n", *code)
		os.Exit(*code)
	}
	for {
		time.Sleep(time.Hour)
	}
}
