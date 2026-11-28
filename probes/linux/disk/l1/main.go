// Command l1 is litmus L1: does real Linux ever
// leave a file at its appended size with zeros in the appended bytes, after a journal commit and
// no fsync of the file? It is the sequence behind sim rule sizeAhead (disk/disk.go, tearOrdered).
// The driver is ../run.sh with one of the probe.L1* variants;
// ../replay builds the crash states at every flush point and mark after "setup".
//
//	t=0   create base/f, write L1Prefix bytes, fsync f, fsync base/      mark "base"
//	      append L1Tail bytes to f with one write(), no fsync            mark "appended"
//	      l1_commit: create base/g, write, fsync g (commits the transaction holding f's inode)
//	      l1_wait:   sleep L1WaitSecs (the periodic commit, commit=5, dirty_expire 30 s)
//	      l1_ctl:    fsync f (control: full data must be durable)
//	                                                                     mark "committed"
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

const id = "l1"

func main() {
	root := flag.String("dir", "", "mount point of the filesystem under test")
	variant := flag.String("variant", "", "one of "+probe.L1Commit+", "+probe.L1Wait+", "+probe.L1Ctl)
	markCmd := flag.String("markcmd", "", "shell command with one %s (the mark name) that logs a mark")
	flag.Parse()
	if !probe.IsL1(*variant) {
		probe.Fail(id, fmt.Errorf("unknown variant %q", *variant))
		os.Exit(1)
	}
	if err := run(*root, *variant, *markCmd); err != nil {
		probe.Fail(id, err)
		os.Exit(1)
	}
	probe.Done(id)
}

func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func run(root, variant, markCmd string) error {
	if root == "" || markCmd == "" {
		return fmt.Errorf("-dir and -markcmd are required")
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
	data := probe.L1Data()
	f, err := os.OpenFile(filepath.Join(base, probe.L1File), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(data[:probe.L1Prefix]); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := syncDir(base); err != nil {
		return err
	}
	if err := mark("base"); err != nil {
		return err
	}
	// One write() of L1Tail bytes at EOF, which ends inside the already mapped page 12 block.
	if _, err := f.Write(data[probe.L1Prefix:]); err != nil {
		return err
	}
	if err := mark("appended"); err != nil {
		return err
	}
	switch variant {
	case probe.L1Commit:
		g, err := os.OpenFile(filepath.Join(base, probe.L1Other), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		defer g.Close()
		if _, err := g.Write(bytes.Repeat([]byte{'G'}, 4096)); err != nil {
			return err
		}
		if err := g.Sync(); err != nil {
			return err
		}
	case probe.L1Wait:
		time.Sleep(time.Duration(probe.L1WaitSecs * float64(time.Second)))
	case probe.L1Ctl:
		if err := f.Sync(); err != nil {
			return err
		}
	}
	if err := mark("committed"); err != nil {
		return err
	}
	probe.Emit(id, "done", variant, "f_bytes", len(data))
	return nil
}
