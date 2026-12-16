// Command setuphold is the setup-hold test guest (host/setuphold_test.go).
// It calls the two setup-hold imports raw, as the crashtest Setup helper
// does, and moves the fault window with its own stdout lines, so a run can
// hold the window around a span of writes.
//
//	-mode plain  -n N  prints "=== RUN   TestWork", writes N files (a create,
//	                   a write and a sync each, all fault-eligible ops) and
//	                   prints "--- PASS: TestWork (0.00s)"
//	-mode held0  -n N  the same, with an empty hold (setup_hold then
//	                   setup_release, nothing between) right after the On
//	                   line: the writes run after the release and draw as the
//	                   plain mode's first ops do
//	-mode heldmid -n N the same, with a hold around a third of the writes:
//	                   the ops inside it reach no window, so they are counted
//	                   by no op fault stream and take no fault
//	-mode heldall -n N the same, with the hold around every write and the
//	                   release just before the verdict line: no eligible op
//	                   runs inside the window, so a forced minimum fault
//	                   (MinDisk, MANGOSIM_FAULTS_MIN=1) has nothing to take
//	-mode heldend -n N the same, with the hold never released: the run ends
//	                   with it open (Result.SetupHeld)
//	-mode cleanplain -n N the same window moves, then N files into
//	                   /tmp/s/sub, two user removes outside any hold and N
//	                   more files: the shape the two clean modes share, with
//	                   no hold
//	-mode cleanempty -n N the same, with an empty cleanup hold (cleanup_hold
//	                   then cleanup_release, nothing between) after the two
//	                   removes: no op draws or counts inside it, so the run's
//	                   faults are cleanplain's
//	-mode cleanmid -n N the same, with the cleanup hold around
//	                   os.RemoveAll("/tmp/s/sub") (N unlinks and an rmdir):
//	                   they draw and count nothing, so the removal always
//	                   succeeds and the writes after it continue the op
//	                   numbering
//	-mode cleanfirst    a file made before the On line, then the remove of
//	                   it as the window's first op, reported on
//	                   "REMOVERES ok"/"REMOVERES err ...": with
//	                   MANGOSIM_FAULTS_MIN=1 the forced fault falls on it
//	-mode cleanheldfirst the same, with the remove inside a cleanup hold: it
//	                   takes no fault and reports ok
//
// Every mode ends with a "RESULT ok" line, and the clean modes print their
// removal's outcome ("REMOVEALL ...", "REMOVERES ...") before it.
package main

import (
	"flag"
	"fmt"
	"os"
)

//go:wasmimport mangosim setup_hold
func setupHold() uint32

//go:wasmimport mangosim setup_release
func setupRelease(id, abnormal uint32)

//go:wasmimport mangosim cleanup_hold
func cleanupHold() uint32

//go:wasmimport mangosim cleanup_release
func cleanupRelease(id uint32)

func main() {
	mode := flag.String("mode", "plain", "")
	n := flag.Int("n", 150, "")
	flag.Parse()
	dir := "/tmp/s"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Println("RESULT ERR", err)
		os.Exit(1)
	}
	third := nOf(*n, 3)
	heldMain := *mode == "heldmain"
	cleanFirst := *mode == "cleanfirst" || *mode == "cleanheldfirst"
	if !heldMain && !cleanFirst {
		line("=== RUN   TestWork")
	}
	switch *mode {
	case "plain":
		write(0, *n, dir)
	case "held0":
		holdSpan(false)
		write(0, *n, dir)
	case "heldmid":
		write(0, third, dir)
		holdSpan(false)
		write(third, third, dir)
		write(2*third, *n-2*third, dir)
	case "heldall":
		id := setupHold()
		write(0, *n, dir)
		setupRelease(id, 0)
	case "heldend":
		setupHold()
		write(0, *n, dir)
	case "cleanplain", "cleanempty", "cleanmid":
		sub := dir + "/sub"
		write(0, *n, dir)
		if err := os.Mkdir(sub, 0o755); err != nil {
			fmt.Println("RESULT ERR", err)
			os.Exit(1)
		}
		write(0, *n, sub)
		for _, i := range []int{0, 1} {
			_ = os.Remove(fmt.Sprintf("%s/f%d", dir, i)) // a user remove, outside any hold
		}
		if *mode == "cleanmid" {
			id := cleanupHold()
			if err := os.RemoveAll(sub); err != nil {
				fmt.Println("REMOVEALL err", err)
			} else {
				fmt.Println("REMOVEALL ok")
			}
			cleanupRelease(id)
		} else if *mode == "cleanempty" {
			cleanupRelease(cleanupHold()) // an empty span: no op inside
		}
		write(*n, *n, dir)
	case "cleanfirst", "cleanheldfirst":
		f0 := fmt.Sprintf("%s/f0", dir)
		f, err := os.Create(f0) // before the On line: not an armed op
		if err != nil {
			fmt.Println("RESULT ERR", err)
			os.Exit(1)
		}
		_ = f.Close()
		line("=== RUN   TestWork") // the remove below is the window's first op
		var held uint32
		if *mode == "cleanheldfirst" {
			held = cleanupHold() // the remove runs inside the hold
		}
		if err := os.Remove(f0); err != nil {
			fmt.Println("REMOVERES err", err)
		} else {
			fmt.Println("REMOVERES ok")
		}
		if held != 0 {
			cleanupRelease(held)
		}
	case "heldmain":
		// The hold opens before the On line (a TestMain around m.Run): the
		// verdict keeps it and the run ends with it open.
		setupHold()
		line("=== RUN   TestWork")
		write(0, *n, dir)
	default:
		fmt.Println("RESULT ERR bad mode", *mode)
		os.Exit(1)
	}
	line("--- PASS: TestWork (0.00s)")
	fmt.Println("RESULT ok")
}

// nOf is n divided by d, at least 1.
func nOf(n, d int) int {
	if k := n / d; k > 0 {
		return k
	}
	return 1
}

// line prints one stdout line of its own: the window moves on these.
func line(s string) { fmt.Println(s) }

// holdSpan is an empty crashtest.Setup span: hold, then release by id.
func holdSpan(abnormal bool) {
	id := setupHold()
	a := uint32(0)
	if abnormal {
		a = 1
	}
	setupRelease(id, a)
}

// write makes n fault-eligible files numbered base..base+n-1: a create, a
// write and a sync each, each name once (a run's ops are the same shape
// whatever its mode, so the same seed draws the same stream). An injected
// error is ignored: this guest's work is to make the ops, not to check them,
// and exiting on the first one would cut every later draw.
func write(base, n int, dir string) {
	for i := base; i < base+n; i++ {
		f, err := os.Create(fmt.Sprintf("%s/f%d", dir, i))
		if err != nil {
			continue
		}
		_, _ = f.WriteString(fmt.Sprintf("data-%d", i))
		_ = f.Sync()
		_ = f.Close()
	}
}
