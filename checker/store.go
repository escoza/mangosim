package checker

import (
	"fmt"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/disk"
)

// Store rules: the crash and error contract of a real log store (the raft
// guest's -store bolt|wal, mangosim_x2 build). They only read lines that build
// writes: "STORE kind=..." when a server opens its store, and "STOREERR
// <first> <last> <io|logic> <error>" when StoreLogs fails (io: the error
// carries one of the errnos the host injects (EIO, ENOSPC, EROFS), in its
// chain or as the trailing ": "+its message in its text (raftguest
// errClass), so the disk failed the call; logic: the store refused
// the batch by itself). A trace without them (the in-repo store, every other
// guest) gets no store violations.
//
//   - store append refused: StoreLogs failed with no errno. hashicorp/raft
//     only appends the next index (it deletes a conflicting suffix first), so
//     a store that refuses such a batch is broken, and raft cannot make
//     progress on that node until it restarts (raft-wal PR #32: after a
//     failed write, every later append is "non-monotonic").
//   - store recovery: a restarted server (incarnation 1 or later) panics or
//     exits with an error although no disk error was ever injected on that
//     node: a crash alone left a store it cannot read back (raft-wal #31:
//     "sealed segment has no index block"). A crash here is a kill or a
//     power loss (with torn unsynced writes when the run has -torn, the
//     default). After an injected disk error (EIO, ENOSPC, EROFS, or a
//     lost fsync) a fail-stop is how raft is meant to react, so such a node is
//     not flagged.
//
// Both apply to the servers (nodes 0..servers-1) of a trace with at least one
// "STORE kind=" line; a store that fails to open never writes its own.
func storeRules(trace []byte, servers int) []Violation {
	type inc struct {
		who               string // "n<N>.<incarnation>"
		node, n           int    // node id; incarnation (0 = first boot)
		refused           int    // logic STOREERR lines
		firstRefused      string // the first, with its time
		failed            string // first panic / FATAL line
		exit              string // exit code
		lastDiskErrBefore string // last injected disk error on the node before the first refusal
	}
	real := false
	var order []*inc
	incs := map[string]*inc{}
	diskErr := map[int]string{} // node -> time of the last injected disk error so far
	get := func(who string, node, n int) *inc {
		c := incs[who]
		if c == nil {
			c = &inc{who: who, node: node, n: n}
			incs[who] = c
			order = append(order, c)
		}
		return c
	}
	for _, line := range strings.Split(string(trace), "\n") {
		if refusedGuest(line) {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		m := reWho.FindStringSubmatch(f[1])
		if m == nil {
			continue
		}
		node, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		if node >= servers {
			continue
		}
		t := f[0]
		if f[2] != "|" {
			// host lines: an injected disk fault (disk.FaultTraceFormats:
			// EIO, ENOSPC, EROFS, a pending fsync EIO, and a lost fsync,
			// which breaks durability, so it exempts a node too), "exit N"
			switch {
			case disk.IsFaultTrace(strings.Join(f[2:], " ")):
				diskErr[node] = t
			case f[2] == "exit" && len(f) > 3:
				if c := incs[f[1]]; c != nil {
					c.exit = f[3]
				}
			}
			continue
		}
		if len(f) < 4 {
			continue
		}
		c := get(f[1], node, n)
		switch f[3] {
		case "STORE":
			if len(f) > 4 && strings.HasPrefix(f[4], "kind=") {
				real = true
			}
		case "STOREERR":
			if len(f) > 6 && f[6] == "logic" {
				if c.refused == 0 {
					c.firstRefused = fmt.Sprintf("StoreLogs [%s..%s] at %s: %s", f[4], f[5], t, strings.Join(f[7:], " "))
					c.lastDiskErrBefore = diskErr[node]
				}
				c.refused++
			}
		case "panic:", "FATAL":
			if c.failed == "" {
				c.failed = fmt.Sprintf("%s at %s", strings.Join(f[3:], " "), t)
				if _, hit := diskErr[node]; hit {
					c.failed = "" // a fail-stop after an injected disk error
				}
			}
		}
	}
	if !real {
		return nil
	}
	var out []Violation
	for _, c := range order {
		if c.refused > 0 {
			cause := "no disk error injected on the node before it"
			if c.lastDiskErrBefore != "" {
				cause = "the last injected disk error on the node before it was at " + c.lastDiskErrBefore
			}
			out = append(out, Violationsf("store append refused: %s StoreLogs failed %d times with no disk error, first %s (%s)",
				c.who, c.refused, c.firstRefused, cause))
		}
		if c.n > 0 && c.failed != "" && (c.exit == "1" || c.exit == "2") {
			out = append(out, Violationsf("store recovery: %s exited %s after a restart, with no disk error injected on n%d: %s",
				c.who, c.exit, c.node, c.failed))
		}
	}
	return out
}

// guestFatalRules flags a server that prints "FATAL" (the guest's exit path
// for a returned error) at its first boot, before any disk fault was injected
// on that node. Such a server never joined the cluster for a reason that is
// not the run's own fault injection: a planted bug the guest refuses, an
// unknown -store, a store that cannot open an empty directory. Without this
// rule the run has no history and passes as a clean one with warnings only (a
// calibration sweep then reports bad=0). A restart (incarnation 1 or later)
// is not checked here: storeRules judges it. A fatal after an injected disk
// fault is a fail-stop, which is how raft is meant to react. Only servers
// (nodes 0..servers-1) count.
func guestFatalRules(trace []byte, servers int) []Violation {
	var out []Violation
	diskErr := map[int]bool{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(trace), "\n") {
		if refusedGuest(line) {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		m := reWho.FindStringSubmatch(f[1])
		if m == nil {
			continue
		}
		node, _ := strconv.Atoi(m[1])
		if node >= servers {
			continue
		}
		if f[2] != "|" {
			if disk.IsFaultTrace(strings.Join(f[2:], " ")) {
				diskErr[node] = true
			}
			continue
		}
		if len(f) < 4 || f[3] != "FATAL" || m[2] != "0" || diskErr[node] || seen[f[1]] {
			continue
		}
		seen[f[1]] = true
		out = append(out, Violationsf("guest fatal: %s exited at its first boot at %s, with no disk error injected on n%d: %s",
			f[1], f[0], node, strings.Join(f[3:], " ")))
	}
	return out
}
