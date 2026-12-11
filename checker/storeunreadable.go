package checker

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
)

// openFatal and openDumpErr are the guest lines of a store that would not
// open: the kit guests wrap the open error as "open <dir>: %w" and print
// "FATAL <err>" before they exit 1 (restart form), or print "DUMPERR <err>"
// when the dump's reopen fails while the server is up (dump form; badger and
// nutsdb guests). A DUMPERR of another step ("close: ...", "read journal:
// ...") is not an open failure.
const (
	openFatal   = "| FATAL open "
	openDumpErr = "| DUMPERR open "
	dumpErrLine = "| DUMPERR "
)

// injectedErrnoTexts are the messages of the errnos the host injects (EIO,
// ENOSPC, EROFS; disk.FaultTraceFormats), in both spellings Go's errnos
// have: Linux's and wasip1's (raftguest/storeerrclass.go, which computes the
// same set from syscall.Errno). An open error whose text holds one of them,
// in any case, is the disk's error, not the store's own: the text leg of
// storeUnreadable.
var injectedErrnoTexts = []string{
	"input/output error", "i/o error",
	"no space left on device",
	"read-only file system",
}

// carriesInjectedErrno reports whether text holds an injected errno's
// message (injectedErrnoTexts), compared case-insensitively.
func carriesInjectedErrno(text string) bool {
	low := strings.ToLower(text)
	for _, m := range injectedErrnoTexts {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// unreadRecord is one server incarnation's failed open of its store.
type unreadRecord struct {
	who  string        // "n0.3"
	node int           // the server's node id
	at   string        // the open failure's instant, trace time text
	t    time.Duration // the same instant as a virtual time
	form string        // "restart" (FATAL open + exit 1) or "dump reopen" (DUMPERR open)
	text string        // the guest's error text, from "open " on
}

// storeUnreadable is the "store unreadable" violations of a run whose
// client acked "dump-failed" (dumpFailedAck): per server node, in node
// order, at most one, for a server whose state at the ack is an open of its
// store that failed with the store's own error (SPEC.md invariant 25).
// ackHasEffect prints them right after the dump-failed ack-without-effect
// violation and nowhere else, so the class never stands alone and never
// changes a verdict.
//
// A record is in force at the ack when the restart form or the dump form
// below holds for its node: restart form, the latest incarnation that printed
// serverUpLine at or before the ack or exited strictly before it is an
// `exit 1` at an instant with a FATAL open line of the same incarnation, and
// that incarnation printed no serverUpLine at or before it; dump form, the
// latest incarnation of the node with a line strictly before the ack has as
// its last DUMPERR line before the ack a DUMPERR open line. A record is the
// store's own error when its text names no injected errno
// (carriesInjectedErrno), the host injected no disk error into that
// incarnation at its instant (disk.IsErrorTrace), and the incarnation sent no
// restart-failed ack (restartFailedAcks, backed or not).
func storeUnreadable(trace []byte, evs []KitEvent) []Violation {
	dump, ok := dumpFailedAck(evs)
	if !ok {
		return nil
	}
	rfa := map[string]bool{}
	for _, e := range restartFailedAcks(evs) {
		rfa[e.Who()] = true
	}
	type inc struct {
		up      []time.Duration            // instants of its serverUpLine
		fatal   map[string]string          // instant -> first FATAL open text
		diskAt  map[string]bool            // instants of an injected disk error
		dumpErr *unreadRecord              // its last DUMPERR line strictly before the ack (form "dump reopen" when an open one)
		exitAt  map[string]map[string]bool // instant -> exit statuses
	}
	type state struct {
		inc    int    // the incarnation whose line set this state
		exitAt string // the exit line's instant (trace time text); "" when up
		status string // the text after "exit "; "" when up
	}
	type diskErr struct {
		t     time.Duration // the injected error's instant as a virtual time
		at    string        // the same instant, trace time text
		errno string        // diskErrno of the line ("EIO", "ENOSPC", "EROFS")
	}
	incs := map[string]*inc{}
	now := map[int]state{}          // node -> state in force at the ack (the forms above)
	lastBefore := map[int]int{}     // node -> latest incarnation with a line strictly before the ack
	diskErrs := map[int][]diskErr{} // node -> its injected disk errors in trace order
	for _, m := range lineRE.FindAllStringSubmatch(string(trace), -1) {
		at, text := m[1], m[4]
		node, _ := strconv.Atoi(m[2])
		n, _ := strconv.Atoi(m[3])
		if node == dump.Node || refusedGuest(m[0]) {
			continue
		}
		t, inRange := traceTime(at)
		if !inRange {
			continue
		}
		who := "n" + m[2] + "." + m[3]
		c := incs[who]
		if c == nil {
			c = &inc{fatal: map[string]string{}, diskAt: map[string]bool{}, exitAt: map[string]map[string]bool{}}
			incs[who] = c
		}
		if t < dump.At {
			if cur, seen := lastBefore[node]; !seen || n > cur {
				lastBefore[node] = n
			}
		}
		up := strings.HasPrefix(text, serverUpLine)
		status, exited := strings.CutPrefix(text, "exit ")
		switch {
		case up:
			c.up = append(c.up, t)
		case exited:
			if c.exitAt[at] == nil {
				c.exitAt[at] = map[string]bool{}
			}
			c.exitAt[at][status] = true
		case strings.HasPrefix(text, openFatal):
			if _, dup := c.fatal[at]; !dup {
				c.fatal[at] = strings.TrimPrefix(text, "| FATAL ")
			}
		case strings.HasPrefix(text, dumpErrLine) && t < dump.At:
			c.dumpErr = &unreadRecord{who: who, node: node, at: at, t: t, text: strings.TrimPrefix(text, dumpErrLine)}
			if strings.HasPrefix(text, openDumpErr) {
				c.dumpErr.form = "dump reopen"
			}
		case disk.IsErrorTrace(text):
			c.diskAt[at] = true
			diskErrs[node] = append(diskErrs[node], diskErr{t, at, diskErrno(text)})
		}
		var s state
		switch {
		case exited && t < dump.At:
			s = state{inc: n, exitAt: at, status: status}
		case up && t <= dump.At:
			s = state{inc: n}
		default:
			continue
		}
		if cur, seen := now[node]; !seen || s.inc >= cur.inc {
			now[node] = s
		}
	}
	var recs []unreadRecord
	for _, node := range slices.Sorted(maps.Keys(lastBefore)) {
		var r *unreadRecord
		if s, ok := now[node]; ok && s.status == "1" {
			who := "n" + strconv.Itoa(node) + "." + strconv.Itoa(s.inc)
			c := incs[who]
			t, _ := traceTime(s.exitAt)
			fatal, has := c.fatal[s.exitAt]
			served := slices.ContainsFunc(c.up, func(u time.Duration) bool { return u <= t })
			if has && !served {
				r = &unreadRecord{who: who, node: node, at: s.exitAt, t: t, form: "restart", text: fatal}
			}
		}
		if r == nil {
			who := "n" + strconv.Itoa(node) + "." + strconv.Itoa(lastBefore[node])
			if d := incs[who].dumpErr; d != nil && d.form != "" {
				r = d
			}
		}
		if r == nil || carriesInjectedErrno(r.text) || incs[r.who].diskAt[r.at] || rfa[r.who] {
			continue
		}
		recs = append(recs, *r)
	}
	var out []Violation
	for _, r := range recs {
		cause := "no disk error injected on n" + strconv.Itoa(r.node) + " before it"
		for _, d := range diskErrs[r.node] {
			if d.t < r.t {
				cause = "the last injected disk error on n" + strconv.Itoa(r.node) + " before it was " + d.errno + " at " + d.at
			}
		}
		out = append(out, violationAt(r.t, "store unreadable: %s could not open its store at %s (%s): %s (%s)", r.who, r.at, r.form, r.text, cause))
	}
	return out
}
