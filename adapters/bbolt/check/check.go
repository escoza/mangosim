// Package check judges one trace of the bbolt guest (../guest). The generic
// part is the K2 kit run by checker.CheckKit: ack-has-effect (an acknowledged
// put is in the journal after the close and reopen at the dump), at-most-once
// and kv-linearizable (the client's gets and puts, including the two final
// reads after the reopen). On top of it Check adds what the kit cannot know
// about this harness:
//
//   - vacuity: a run where the client did not print "CLIENT DONE" or nothing
//     was acknowledged checks nothing, so it is a violation, never a pass;
//   - harness-incomplete: the dump never ran (the server was down or did not
//     reopen when the client asked, or the run stopped first), so durability
//     was not observed. Acked puts are counted from the trace at their ack
//     (kv.ok), not only from the client's end line. The guest holds the kit
//     acks back until the dump's outcome; the harness ack "dump-undecided" is open
//     from the client's start until then, and a failed dump is one unmatched
//     harness ack "dump-failed", so the kit reports one ack-without-effect for
//     the run, not one per acked put; Check names the cause once more as
//     "harness-incomplete";
//   - restart failure: a server process that exits with anything but 0 or 137
//     (the host kill) did not come back, and a client exit is a harness crash;
//   - restart failed under injected EIO: the exception to the two above. The
//     guest names a startup that failed on a disk error (syscall.EIO) with the
//     harness ack "restart-failed-<sync|write|open>" (checker.RestartFailedPrefix)
//     before it exits 1. Then the server's exit 1 and the missing dump are the
//     expected consequence of the injected fault (a real disk error persists per
//     sector, so a retry would hit it again; the guest does not retry), and Check
//     reports one warning (inconclusive), not a violation. The ack covers the
//     incarnation that emitted it: its own exit 1, and the missing dump only
//     while it is the last incarnation of its node. A later incarnation that
//     exits or fails for another reason is judged on its own (a violation).
//     Nothing else is excused: any other exit status, a client exit, a Tx.Check failure or a
//     dump that ran and lost an acked put stay violations.
//
// "no-acked-put" is the same kind of unmatched harness ack.
package check

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/trace"
)

// Config names the nodes: 0..Servers-1 are bbolt servers (the guest uses 1).
type Config struct {
	Servers int // number of bbolt server nodes; the guest uses 1
}

// Stats summarise the workload, for the run line and the sanity checks.
type Stats struct {
	Puts  int // put op ids invoked, from "CLIENT DONE"
	Acked int // put op ids acknowledged, as the client reports at its end
	// AckedSeen is the put op ids acknowledged as the trace records them at the
	// ack (a kv.ok for a kv.inv op=put), so a run cut short still counts them.
	AckedSeen int
	Gets      int  // gets issued
	Done      bool // the client printed "CLIENT DONE"
	Effects   int  // effect events of scope bbolt: journal entries found after the reopen
	Dumped    bool // the reopen at the dump succeeded ("CLIENT dump journal=N")
	// DumpFailed is "CLIENT dump FAILED": the client gave up on the dump within
	// its window; Puts and Acked are then read from that line.
	DumpFailed bool
}

// Report is the result of checking one trace.
type Report struct {
	Violations []checker.Violation // broken invariants, each with its class fixed where it was made; empty = ok
	Warnings   []string            // the run could not be fully checked: inconclusive
	Kit        *checker.KitReport  // the kit's verdict on the trace (K2 checks)
	Stats      Stats               // workload counters for the run line
}

func (r *Report) OK() bool { return len(r.Violations) == 0 }

// Inconclusive: no violation, but something could not be checked.
func (r *Report) Inconclusive() bool { return r.OK() && len(r.Warnings) > 0 }

// Classes are the distinct violation classes in first-occurrence order.
func (r *Report) Classes() []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range r.Violations {
		if c := v.Class(); !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func (r *Report) Summary() string {
	s := r.Stats
	v := "ok"
	if !r.OK() {
		v = fmt.Sprintf("%d violation(s): %s", len(r.Violations), strings.Join(r.Classes(), ", "))
	} else if r.Inconclusive() {
		v = "INCONCLUSIVE: " + r.Warnings[0]
	}
	return fmt.Sprintf("puts=%d acked=%d (in trace %d) gets=%d effects=%d dumped=%v done=%v: %s",
		s.Puts, s.Acked, s.AckedSeen, s.Gets, s.Effects, s.Dumped, s.Done, v)
}

var (
	doneRE = regexp.MustCompile(`CLIENT DONE puts (\d+) acked (\d+) gets (\d+)`)
	dumpRE = regexp.MustCompile(`CLIENT dump journal=(\d+)`)
	failRE = regexp.MustCompile(`CLIENT dump FAILED puts (\d+) acked (\d+)`)
	// bboltEffect is the guest's effect line for a journal entry; the harness
	// scope has its own effect (dump-undecided) that is not an effect of a put.
	bboltEffect = []byte(" | EV effect scope=bbolt ")
	bboltAck    = []byte(" | EV ack scope=bbolt ")
	checkFail   = []byte(" | CHECK FAIL ")
	putInvRE    = regexp.MustCompile(`(?m) \| EV kv\.inv id=(\S+) op=put `)
	kvOKRE      = regexp.MustCompile(`(?m) \| EV kv\.ok id=(\S+)(?: |$)`)
)

// ackedSeen counts the put op ids that have a kv.ok in the trace: the acks as
// they happened, independent of the client's own end-of-run counters.
func ackedSeen(trace []byte) int {
	puts := map[string]bool{}
	for _, m := range putInvRE.FindAllSubmatch(trace, -1) {
		puts[string(m[1])] = true
	}
	n := 0
	for _, m := range kvOKRE.FindAllSubmatch(trace, -1) {
		if id := string(m[1]); puts[id] {
			n++
			delete(puts, id) // an op id is acked once
		}
	}
	return n
}

// anyServer reports whether one of the incarnations ("n<node>.<inc>") is a
// server node (below servers).
func anyServer(who map[string]bool, servers int) bool {
	for w := range who {
		var n, inc int
		if _, err := fmt.Sscanf(w, "n%d.%d", &n, &inc); err == nil && n < servers {
			return true
		}
	}
	return false
}

// Check runs every check on a trace.
func Check(tr []byte, cfg Config) *Report {
	if cfg.Servers == 0 {
		cfg.Servers = 1
	}
	r := &Report{}
	r.Kit = checker.CheckKit(tr, checker.KitConfig{})
	r.Violations = append(r.Violations, r.Kit.Violations...)
	r.Warnings = append(r.Warnings, r.Kit.Warnings...)
	r.Stats.Effects = bytes.Count(tr, bboltEffect)
	bad := func(f string, a ...any) { r.Violations = append(r.Violations, checker.Violationsf(f, a...)) }

	if m := doneRE.FindSubmatch(tr); m != nil {
		r.Stats.Done = true
		r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
		r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		r.Stats.Gets, _ = strconv.Atoi(string(m[3]))
	}
	r.Stats.AckedSeen = ackedSeen(tr)
	r.Stats.Dumped = dumpRE.Match(tr)
	if m := failRE.FindSubmatch(tr); m != nil {
		r.Stats.DumpFailed = true
		if !r.Stats.Done {
			r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
			r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		}
	}

	// A server that exited at start on an injected EIO leaves no dump to judge:
	// the missing dump and the server's exit 1 are inconclusive, not violations.
	// The ack covers its own incarnation only: its exit 1 (acked), and the
	// missing dump while no later incarnation of the node exists (final). A
	// later incarnation that fails for another reason is judged on its own.
	rfAcked, rfFinal := checker.RestartFailedIncarnations(tr)
	startupEIO := anyServer(rfFinal, cfg.Servers) && !r.Stats.Dumped
	switch {
	case !r.Stats.Done && !r.Stats.DumpFailed:
		bad("vacuous run: the client never printed CLIENT DONE (workload did not run to its end)")
	case r.Stats.Acked == 0 && r.Stats.AckedSeen == 0:
		bad("vacuous run: no put was acknowledged")
	}
	// A run cut short before the client's end line still has its acks in the
	// trace: they count, so a run that stops before the dump is never read as
	// "nothing to check".
	acked := max(r.Stats.Acked, r.Stats.AckedSeen)
	if !r.Stats.Dumped && (r.Stats.Done || r.Stats.DumpFailed || r.Stats.AckedSeen > 0) && !startupEIO {
		bad("harness-incomplete: the dump never ran (dump failed=%v), so durability of the %d acked puts was not observed; look for the server's FATAL/exit lines or a -stop before the dump",
			r.Stats.DumpFailed, acked)
	}
	if r.Stats.Done && r.Stats.Acked != r.Stats.AckedSeen {
		bad("harness-incomplete: the client reports %d acked puts but the trace records %d", r.Stats.Acked, r.Stats.AckedSeen)
	}
	// A dump that ran releases one ack per acked put. Fewer means the client died
	// or the run stopped between the dump and the acks, and the kit would match
	// nothing.
	if got := bytes.Count(tr, bboltAck); r.Stats.Dumped && got != acked {
		bad("harness-incomplete: the dump ran but %d of the %d acked puts were released as acks", got, acked)
	}
	// bbolt's own Tx.Check found a structural problem after a (re)open. The kit
	// sees the matching harness ack; this names the class and the first line.
	if i := bytes.Index(tr, checkFail); i >= 0 {
		line := tr[i+len(checkFail):]
		if j := bytes.IndexByte(line, '\n'); j >= 0 {
			line = line[:j]
		}
		bad("consistency-check: bbolt Tx.Check reported a problem after reopen (%d line(s)), first: %s",
			bytes.Count(tr, checkFail), line)
	}
	exits, refused := trace.Exits(tr)
	for _, l := range refused {
		r.Warnings = append(r.Warnings, fmt.Sprintf("inconclusive: exit line not read (not as the host prints it): %q", l))
	}
	for _, e := range exits {
		if e.Code == "0" || e.Code == "137" {
			continue
		}
		// The exit is judged with its own incarnation's ack, whether or not a
		// later incarnation got to the dump: the dump's verdict is the dump's
		// (ack-without-effect still applies to a put it lost).
		if e.Node < cfg.Servers && e.Code == "1" && rfAcked[e.Who] {
			r.Warnings = append(r.Warnings, fmt.Sprintf("inconclusive: restart failed under injected EIO: %s exited with status 1 at %ss; that incarnation never served", e.Who, e.At))
		} else if e.Node < cfg.Servers {
			bad("restart failure: %s exited with status %s at %ss", e.Who, e.Code, e.At)
		} else {
			bad("client crash: %s exited with status %s at %ss (harness)", e.Who, e.Code, e.At)
		}
	}
	return r
}
