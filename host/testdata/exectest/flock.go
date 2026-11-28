package main

// The "flock" mode: flock(2) between a parent and its child processes.
// On Linux a flock lock belongs to the open file description, so a child
// that opens the same file itself gets a description of its own and
// conflicts with the parent's lock; the lock a child holds is released when
// the child exits or is killed (its descriptions close). A child whose
// stdin is the parent's file (cmd.Stdin = f) has the parent's description
// itself: a lock through it is the parent's lock, and the lock stays until
// the description's last fd closes.
//
// The mode runs on mangosim (flock_wasip1.go) and natively on Linux
// (flock_linux.go), and prints the same lines on both: errors are printed
// as their class, not their OS-specific text. FLOCK_DIR is the directory
// of the lock file (default "/").

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.escoza.com/mangosim/mangosim/mmap"
)

// lockErr is err as "ok", "EAGAIN" or its text.
func lockErr(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, syscall.EAGAIN):
		return "EAGAIN"
	}
	return err.Error()
}

func flockMode() {
	dir := os.Getenv("FLOCK_DIR")
	if dir == "" {
		dir = "/"
	}
	path := filepath.Join(dir, "lockf")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		res("flock write %v", err)
		return
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		res("flock open %v", err)
		return
	}
	defer f.Close()
	try := func(how int) string { return lockErr(flock(f, how|mmap.LOCK_NB)) }
	run := func(c *exec.Cmd) string {
		out, err := c.Output()
		return fmt.Sprintf("%s exit=%v", strings.TrimSpace(string(out)), err)
	}
	child := func(args ...string) string { return run(self(args...)) }
	// inherit runs a child whose stdin is f: the same open file description
	inherit := func(args ...string) string {
		c := self(args...)
		c.Stdin = f
		return run(c)
	}
	res("flock parent ex: %s", try(mmap.LOCK_EX))
	res("flock child ex vs parent ex: %s", child("trylock", "ex", path))
	res("flock child sh vs parent ex: %s", child("trylock", "sh", path))
	res("flock parent un: %s", lockErr(flock(f, mmap.LOCK_UN)))
	res("flock child ex, free: %s", child("trylock", "ex", path))
	res("flock parent ex after child exit: %s", try(mmap.LOCK_EX))
	res("flock parent sh: %s", try(mmap.LOCK_SH))
	res("flock child sh vs parent sh: %s", child("trylock", "sh", path))
	res("flock child ex vs parent sh: %s", child("trylock", "ex", path))
	flock(f, mmap.LOCK_UN)

	// a child that holds the lock and is killed releases it
	hold := func(c *exec.Cmd) (*exec.Cmd, string) {
		out, _ := c.StdoutPipe()
		if err := c.Start(); err != nil {
			return nil, "start " + err.Error()
		}
		line, _ := bufio.NewReader(out).ReadString('\n')
		return c, strings.TrimSpace(line)
	}
	c, line := hold(self("holdlock", "ex", path))
	res("flock child says: %s", line)
	if c == nil {
		return
	}
	res("flock parent ex vs child ex: %s", try(mmap.LOCK_EX))
	c.Process.Kill()
	res("flock child wait: %v", c.Wait())
	res("flock parent ex after child kill: %s", try(mmap.LOCK_EX))

	// the parent's description, inherited as the child's stdin: one lock
	res("flock inherited child ex vs parent ex: %s", inherit("trylock", "ex", "-"))
	res("flock child ex after inherited exit: %s", child("trylock", "ex", path))
	res("flock inherited child sh converts: %s", inherit("trylock", "sh", "-"))
	res("flock child sh vs converted sh: %s", child("trylock", "sh", path))
	res("flock child ex vs converted sh: %s", child("trylock", "ex", path))
	res("flock inherited child un: %s", inherit("trylock", "un", "-"))
	res("flock child ex after inherited un: %s", child("trylock", "ex", path))
	res("flock parent ex again: %s", try(mmap.LOCK_EX))
	ic := self("holdlock", "ex", "-")
	ic.Stdin = f
	c, line = hold(ic)
	res("flock inherited holder says: %s", line)
	if c == nil {
		return
	}
	res("flock parent close: %v", f.Close())
	res("flock child ex after parent close: %s", child("trylock", "ex", path))
	c.Process.Kill()
	res("flock inherited holder wait: %v", c.Wait())
	res("flock child ex after last close: %s", child("trylock", "ex", path))
}

// lockHelper is the child side: trylock|holdlock ex|sh|un path, where the
// path "-" is stdin.
func lockHelper(args []string) {
	if len(args) != 3 {
		os.Exit(2)
	}
	f := os.Stdin
	if args[2] != "-" {
		var err error
		if f, err = os.OpenFile(args[2], os.O_RDWR, 0); err != nil {
			fmt.Println("open", err)
			os.Exit(1)
		}
	}
	how := mmap.LOCK_EX
	switch args[1] {
	case "sh":
		how = mmap.LOCK_SH
	case "un":
		how = mmap.LOCK_UN
	}
	err := flock(f, how|mmap.LOCK_NB)
	if args[0] == "trylock" {
		fmt.Println(lockErr(err))
		return // exit closes f, releasing the lock (if its last fd)
	}
	fmt.Printf("held %s\n", lockErr(err))
	time.Sleep(time.Hour) // until killed
}
