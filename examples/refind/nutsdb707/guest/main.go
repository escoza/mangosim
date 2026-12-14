// Command guest runs the nutsdb707 workload once, with no power loss, in a
// temporary directory, and prints every acknowledged key the store does not
// give back after a clean reopen.
//
//	go run ./guest
//
// Without a power loss nothing is lost on either build: the builds differ
// only in what a crash leaves behind, which is what the module's test checks
// under mangosim exec (README.md).
package main

import (
	"fmt"
	"io"
	"os"

	"nutsdb707"
)

func main() {
	os.Exit(run(os.Stdout))
}

// run writes the workload's transactions in a new temporary directory, then
// reports to w what Recover finds. It returns 0 when every acknowledged key
// is there, 1 when one is lost and 2 when a step failed.
func run(w io.Writer) int {
	dir, err := os.MkdirTemp("", "nutsdb707-")
	if err != nil {
		fmt.Fprintf(w, "temp dir: %v\n", err)
		return 2
	}
	defer os.RemoveAll(dir)
	var acked []string
	err = nutsdb707.Write(dir, func(k string) { acked = append(acked, k) })
	if err != nil {
		fmt.Fprintf(w, "write: %v\n", err)
		return 2
	}
	lost, err := nutsdb707.Recover(dir, acked)
	if err != nil {
		fmt.Fprintf(w, "recover: %v\n", err)
		return 2
	}
	for _, k := range lost {
		fmt.Fprintf(w, "LOST %s\n", k)
	}
	if len(lost) > 0 {
		return 1
	}
	fmt.Fprintf(w, "ok: %d acknowledged keys recovered\n", len(acked)+1)
	return 0
}
