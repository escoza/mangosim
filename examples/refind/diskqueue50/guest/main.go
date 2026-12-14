// Command guest runs the diskqueue50 workload once, with no power loss, in a
// temporary directory, and prints every acknowledged message that the topic
// and the channel do not give back.
//
//	go run ./guest        # after arm
//	go run ./guest -bug   # bug arm
//
// Without a power loss neither arm loses a message: the arms differ only in
// what a crash leaves behind, which is what the module's test checks under
// mangosim exec (README.md).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"diskqueue50"
)

func main() {
	bug := flag.Bool("bug", false, "leave the channel's meta.dat to its Close (the bug arm)")
	flag.Parse()
	os.Exit(run(*bug, os.Stdout))
}

// run transfers the workload's messages in a new temporary directory, then
// reports to w what a reopen of both queues finds. It returns 0 when every
// acknowledged message is there, 1 when one is lost and 2 when a step failed.
func run(bug bool, w io.Writer) int {
	arm := diskqueue50.AfterArm
	if bug {
		arm = diskqueue50.BugArm
	}
	dir, err := os.MkdirTemp("", "diskqueue50-")
	if err != nil {
		fmt.Fprintf(w, "temp dir: %v\n", err)
		return 2
	}
	defer os.RemoveAll(dir)
	var acked []string
	err = diskqueue50.Transfer(dir, arm, func(m string) { acked = append(acked, m) })
	if err != nil {
		fmt.Fprintf(w, "transfer (%s arm): %v\n", arm, err)
		return 2
	}
	lost, err := diskqueue50.Lost(dir, acked)
	if err != nil {
		fmt.Fprintf(w, "recover (%s arm): %v\n", arm, err)
		return 2
	}
	for _, m := range lost {
		fmt.Fprintf(w, "LOST %s\n", m)
	}
	if len(lost) > 0 {
		return 1
	}
	fmt.Fprintf(w, "ok %s arm: %d acknowledged messages recovered\n", arm, len(acked))
	return 0
}
