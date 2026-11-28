// Command b5 is the litmus of the B5 pilot: the
// file operations nutsdb's guest (adapters/nutsdb/guest) does to its data directory before the
// power loss of sim seed 3 (7.52 s), replayed on a real kernel under dm-log-writes. The driver is
// ../run.sh with the variant probe.B5Variant; ../replay builds the crash states and inspects them.
//
// The sequence (the sim has no per-syscall trace; this is read from nutsdb's code and the
// seed's EV kv.inv times, see the pilot file):
//
//	t=0       create base/bucket.Meta, write B5MetaLen bytes ('B'), no fsync, no directory fsync
//	          (both buckets in one tx; nutsdb never syncs this file)
//	t=2.0 s + i*interval, i < puts
//	          write 100 bytes to the end of base/0.dat and fsync it (SyncEnable put)
//	marks     "p<i>" after every 25th fsync, then "n<s>" at each -marks second after t=0
//
// Every state asked about is after the "setup" mark, which follows a durable empty base/.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

const id = "b5"

func main() {
	root := flag.String("dir", "", "mount point of the filesystem under test")
	variant := flag.String("variant", probe.B5Variant, "must be "+probe.B5Variant)
	marks := flag.String("marks", "7.52,20,35,45", "comma-separated seconds after t=0 at which to take a mark n<s>")
	markCmd := flag.String("markcmd", "", "shell command with one %s (the mark name) that logs a mark")
	puts := flag.Int("puts", 150, "number of appended+fsynced records")
	interval := flag.Duration("interval", 36*time.Millisecond, "time between puts (first put at 2 s)")
	flag.Parse()
	if *variant != probe.B5Variant {
		probe.Fail(id, fmt.Errorf("unknown variant %q", *variant))
		os.Exit(1)
	}
	if err := run(*root, *marks, *markCmd, *puts, *interval); err != nil {
		probe.Fail(id, err)
		os.Exit(1)
	}
	probe.Done(id)
}

func run(root, marks, markCmd string, puts int, interval time.Duration) error {
	if root == "" || markCmd == "" {
		return fmt.Errorf("-dir and -markcmd are required")
	}
	var at []time.Duration
	for _, s := range strings.Split(marks, ",") {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f < 0 {
			return fmt.Errorf("bad mark %q", s)
		}
		at = append(at, time.Duration(f*float64(time.Second)))
	}
	mark := func(name string) error {
		out, err := exec.Command("sh", "-c", fmt.Sprintf(markCmd, name)).CombinedOutput()
		if err != nil {
			return fmt.Errorf("mark %s: %v: %s", name, err, out)
		}
		return nil
	}
	base := filepath.Join(root, "base")
	if err := os.Mkdir(base, 0o755); err != nil {
		return err
	}
	if out, err := exec.Command("sync", "-f", root).CombinedOutput(); err != nil {
		return fmt.Errorf("sync -f: %v: %s", err, out)
	}
	if err := mark("setup"); err != nil {
		return err
	}
	t0 := time.Now()
	sleepTo := func(d time.Duration) {
		if w := time.Until(t0.Add(d)); w > 0 {
			time.Sleep(w)
		}
	}
	meta, err := os.OpenFile(filepath.Join(base, probe.B5MetaFile), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer meta.Close()
	if _, err := meta.Write(probe.B5Meta()); err != nil {
		return err
	}
	dat, err := os.OpenFile(filepath.Join(base, probe.B5DatFile), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer dat.Close()
	rec := bytes.Repeat([]byte{'D'}, 100)
	var off int64
	type ev struct {
		at   time.Duration // offset from t0 at which the event fires
		name string        // "put<i>" for an append+fsync, "n<s>" for a mark
	}
	var evs []ev
	for i := 0; i < puts; i++ {
		evs = append(evs, ev{2*time.Second + time.Duration(i)*interval, fmt.Sprintf("put%d", i)})
	}
	for _, a := range at {
		evs = append(evs, ev{a, fmt.Sprintf("n%g", a.Seconds())})
	}
	// Merge by time (stable: puts before a mark at the same instant).
	for i := 1; i < len(evs); i++ {
		for j := i; j > 0 && evs[j].at < evs[j-1].at; j-- {
			evs[j], evs[j-1] = evs[j-1], evs[j]
		}
	}
	for _, e := range evs {
		sleepTo(e.at)
		if strings.HasPrefix(e.name, "put") {
			if _, err := dat.WriteAt(rec, off); err != nil {
				return err
			}
			off += int64(len(rec))
			if err := dat.Sync(); err != nil {
				return err
			}
			i, _ := strconv.Atoi(e.name[3:])
			if i%25 != 24 {
				continue
			}
			e.name = fmt.Sprintf("p%d", i)
		}
		if err := mark(e.name); err != nil {
			return err
		}
		probe.Emit(id, "mark", e.name, "elapsed_ms", time.Since(t0).Milliseconds(), "dat_bytes", off)
	}
	return nil
}
