package checker

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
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
//     default). After an injected disk error (disk.IsErrorTrace: EIO, ENOSPC,
//     EROFS, or a pending-errseq fsync EIO), or a lost fsync followed by a
//     power loss ("disk crash:") on that node, a fail-stop is how raft is
//     meant to react (or the power loss realized the broken durability
//     contract), so such a node is not flagged. A lost fsync without a
//     subsequent power loss returns OK and leaves the page cache intact, so
//     it does not exempt the node. Real disk errors keep exempting the node
//     across later incarnations because an EIO/ENOSPC can leave latent
//     on-disk damage that an intermediate restart never reads at Open.
//
// Both apply to the servers (nodes 0..servers-1) of a trace with at least one
// "STORE kind=" line; a store that fails to open never writes its own.
func storeRules(trace []byte, servers int) []Violation {
	type inc struct {
		who               string        // "n<N>.<incarnation>"
		node, n           int           // node id; incarnation (0 = first boot)
		refused           int           // logic STOREERR lines
		firstRefused      string        // the first, with its time
		failed            string        // first panic / FATAL line
		exit              string        // exit code
		exitAt            time.Duration // virtual time of the "exit N" host line; noTime when it does not parse
		lastDiskErrBefore string        // last injected disk error on the node before the first refusal
	}
	real := false
	var order []*inc
	incs := map[string]*inc{}
	diskErr := map[int]string{} // node -> time of the last injected disk error (or realized lost-fsync crash) so far
	lostFsync := map[int]bool{} // node -> saw a lost fsync since its last power loss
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
			// host lines: an injected disk error (disk.IsErrorTrace: EIO,
			// ENOSPC, EROFS, or a pending fsync EIO), a lost fsync (which
			// returns OK and leaves the page cache intact, so it exempts the
			// node only once a subsequent "disk crash:" power loss on that
			// node can drop its unsynced state), "disk crash:", and "exit N".
			text := strings.Join(f[2:], " ")
			switch {
			case disk.IsErrorTrace(text):
				diskErr[node] = t
			case disk.IsFaultTrace(text):
				lostFsync[node] = true
			case f[2] == "disk" && len(f) > 3 && f[3] == "crash:":
				if lostFsync[node] {
					diskErr[node] = t
					lostFsync[node] = false
				}
			case f[2] == "exit" && len(f) > 3:
				if c := incs[f[1]]; c != nil {
					c.exit, c.exitAt = f[3], lineAt(t)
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
			out = append(out, violationAt(noTime, "store append refused: %s StoreLogs failed %d times with no disk error, first %s (%s)",
				c.who, c.refused, c.firstRefused, cause))
		}
		if c.n > 0 && c.failed != "" && (c.exit == "1" || c.exit == "2") {
			out = append(out, violationAt(c.exitAt, "store recovery: %s exited %s after a restart, with no disk error injected on n%d: %s",
				c.who, c.exit, c.node, c.failed))
		}
	}
	return out
}

// guestFatalRulesWith flags a server that prints "FATAL" (the guest's exit path
// for a returned error) or "panic:" (an unrecovered Go runtime panic, such as
// hashicorp/raft's GetLog/setCurrentTerm panics or etcd/raft's invariant
// panics) on its first incarnation (incarnation 0), before any injected disk
// error (disk.IsErrorTrace) hit that node. Such a server failed for a reason
// that is not the run's own disk-error injection: a planted bug the guest
// refuses, an unknown -store, a store that cannot open an empty directory, or
// an unrecovered mid-run panic. A lost fsync returns success and leaves the
// page cache intact, and incarnation 0 has seen no power loss, so a lost fsync
// never exempts it. A restart (incarnation 1 or later) is not checked here:
// storeRules judges it. A fatal or panic after an injected disk error is a
// fail-stop, which is how raft is meant to react. Only servers (nodes
// 0..servers-1) count.
//
// When am is non-nil (Check / CheckWith), an incarnation-0 "panic:" whose text
// is a raft invariant panic another node's amnesia can raise
// (peerAmnesiaPanic, such as etcd/raft's "conflict with committed entry") and
// that comes at or after any server's amnesiac boot (t >= b.t, am.tagAnyAfter)
// carries the node-amnesia tag, so it does not turn an amnesia-only seed into
// an untagged failure. Any other panic text, a panic before every amnesiac
// boot, and "FATAL" lines stay untagged.
func guestFatalRulesWith(raw []byte, servers int, am *amnesia) []Violation {
	var out []Violation
	diskErr := map[int]bool{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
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
		if node >= servers || m[2] != "0" {
			continue
		}
		if f[2] != "|" {
			if disk.IsErrorTrace(strings.Join(f[2:], " ")) {
				diskErr[node] = true
			}
			continue
		}
		if len(f) < 4 || (f[3] != "FATAL" && f[3] != "panic:") || diskErr[node] || seen[f[1]] {
			continue
		}
		seen[f[1]] = true
		tag := ""
		if f[3] == "panic:" && am != nil && peerAmnesiaPanic(strings.Join(f[4:], " ")) {
			if t, ok := trace.ParseTime(f[0]); ok {
				tag = am.tagAnyAfter(t)
			}
		}
		out = append(out, violationAt(lineAt(f[0]), "guest fatal: %s exited at %s in its first incarnation, with no disk error injected on n%d: %s%s",
			f[1], f[0], node, strings.Join(f[3:], " "), tag))
	}
	return out
}

// lineAt is the virtual time of a trace line's time field s, or noTime when s
// does not parse (trace.ParseTime), so a violation whose line time cannot be
// read is untimed rather than timed at 0.
func lineAt(s string) time.Duration {
	if t, ok := trace.ParseTime(s); ok {
		return time.Duration(t)
	}
	return noTime
}
