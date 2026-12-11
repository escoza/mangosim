// Package check judges one trace of the nutsdb guest (../guest). The generic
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
//     (the host kill) did not come back, and a client exit is a harness crash.
//     The one exception is a server that used up its start retries on an
//     injected EIO and said so with the harness ack "restart-failed-open": the
//     run is inconclusive (a warning; the store was never read back), but only
//     where that incarnation never printed `| SERVER up `, had no other
//     non-0/137 exit, and the trace backs the ack on place, time and site: a
//     single `exit 1` of that node and incarnation, a `| FATAL ...` line naming
//     the errno ("I/O error" or "input/output error") of the same incarnation
//     at the exit's instant, and a host EIO disk line (`disk: EIO ...` or Linux
//     `disk: fsync ino=N EIO (pending errseq)`) of the same incarnation at or
//     within restartDiskWindow (300 ms) before the exit (at or after `spawn`,
//     strictly after any prior `| RETRY ` line). An ack the trace does not back
//     is itself a restart failure, and a start that fails for another reason
//     (no ack, or no injected EIO) stays one;
//
// "no-acked-put" is the same kind of unmatched harness ack.
package check

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// Config names the nodes: 0..Servers-1 are nutsdb servers (the guest uses 1).
type Config struct {
	Servers int // number of nutsdb server nodes; the guest uses 1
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
	Effects   int  // effect events of scope nutsdb: journal entries found after the reopen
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
	// nutsdbEffect is the guest's effect line for a journal entry; the harness
	// scope has its own effect (dump-undecided) that is not an effect of a put.
	nutsdbEffect = []byte(" | EV effect scope=nutsdb ")
	nutsdbAck    = []byte(" | EV ack scope=nutsdb ")
	putInvRE     = regexp.MustCompile(`(?m) \| EV kv\.inv id=(\S+) op=put `)
	kvOKRE       = regexp.MustCompile(`(?m) \| EV kv\.ok id=(\S+)(?: |$)`)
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

// restartDiskWindow bounds how far a startup failure's exit 1 may trail the
// host EIO line that caused it, covering post-EIO cleanup syscalls (such as
// nutsdb's BucketManager Truncate rollback) under OpLat > 0 or slow-io
// (matches checker's restartDiskWindow).
const restartDiskWindow = 300 * time.Millisecond

// backing is what the trace holds for one incarnation's restart-failed ack.
type backing struct {
	exitAt string // trace timestamp of the backed `exit 1` line; "" when absent
	eioAt  string // trace timestamp of the backing host EIO line; "" when absent
	fatal  string // the FATAL text at exitAt; "" when absent
	eio    string // the host's EIO disk line text backing exitAt; "" when absent
	why    string // why the ack is not backed; "" when it is
}

// restartBacking checks that incarnation node.inc never printed "| SERVER up ",
// had no non-0/137 exit other than a single `exit 1` at an instant t at which
// that same incarnation printed a FATAL line naming an EIO errno ("I/O error"
// on stock wasip1, "input/output error" on Linux/stdoverlay), and the host
// injected an EIO disk error (`disk: EIO ...` or `disk: fsync ino=N EIO
// (pending errseq)`) into it at or within restartDiskWindow before t (at or
// after spawn, strictly after any prior `| RETRY ` line). Lines of another
// node or incarnation do not count. Every line is read through trace.Parse
// (trace.WhoLines); the exit, the FATAL and the disk line must each carry a
// prefix exactly as tracef prints it, so an edited trace cannot back an ack
// with a guessed one.
func restartBacking(tr []byte, node, inc string) backing {
	parseTime := func(s string) (time.Duration, bool) {
		sec, ns, found := strings.Cut(s, ".")
		if !found || len(ns) != 9 {
			return 0, false
		}
		n, e1 := strconv.ParseInt(sec, 10, 64)
		f, e2 := strconv.ParseInt(ns, 10, 64)
		if e1 != nil || e2 != nil || n < 0 || f < 0 || n > (math.MaxInt64-f)/int64(time.Second) {
			return 0, false
		}
		return time.Duration(n)*time.Second + time.Duration(f), true
	}
	type timed struct {
		at, text string        // trace timestamp text and payload text after who column
		t        time.Duration // parsed virtual time of at; 0 when !ok
		ok       bool          // true when at parsed cleanly into t
	}
	var hasSpawn, served bool
	var spawnT time.Duration
	var exit1s []string
	var badExit string
	var retries []time.Duration
	var fatal, eios []timed
	for _, w := range trace.WhoLines(tr) {
		wNode, wInc, _ := strings.Cut(strings.TrimPrefix(w.Who, "n"), ".")
		if wNode != node || wInc != inc {
			continue
		}
		t, ok := parseTime(w.At)
		switch {
		case w.Text == "spawn":
			if !hasSpawn && ok {
				hasSpawn, spawnT = true, t
			}
		case strings.HasPrefix(w.Text, "| SERVER up "):
			served = true
		case strings.HasPrefix(w.Text, "| RETRY "):
			if ok {
				retries = append(retries, t)
			}
		case strings.HasPrefix(w.Text, "exit "):
			switch code := strings.TrimPrefix(w.Text, "exit "); code {
			case "0", "137":
			case "1":
				exit1s = append(exit1s, w.At)
			default:
				if badExit == "" {
					badExit = fmt.Sprintf("incarnation exited with status %s at %ss", code, w.At)
				}
			}
		case disk.IsErrorTrace(w.Text):
			f := strings.Fields(w.Text)
			if f[1] == "EIO" || (f[1] == "fsync" && f[3] == "EIO") {
				eios = append(eios, timed{at: w.At, text: w.Text, t: t, ok: ok})
			}
		case strings.HasPrefix(w.Text, "| FATAL "):
			fatal = append(fatal, timed{at: w.At, text: w.Text, t: t, ok: ok})
		}
	}
	switch {
	case served:
		return backing{why: "incarnation already served (`| SERVER up `)"}
	case badExit != "":
		return backing{why: badExit}
	case len(exit1s) == 0:
		return backing{why: "no `exit 1` line for that incarnation"}
	case len(exit1s) > 1:
		return backing{why: fmt.Sprintf("multiple `exit 1` lines (%d) for that incarnation", len(exit1s))}
	}
	exitAt := exit1s[0]
	b := backing{exitAt: exitAt}
	for _, l := range fatal {
		if l.at == exitAt && (strings.Contains(l.text, "I/O error") || strings.Contains(l.text, "input/output error")) {
			b.fatal = l.text
		}
	}
	exitT, exitOK := parseTime(exitAt)
	hasRetry := false
	var lastRetryT time.Duration
	for _, rt := range retries {
		if exitOK && rt <= exitT && (!hasRetry || rt > lastRetryT) {
			hasRetry, lastRetryT = true, rt
		}
	}
	for _, l := range eios {
		if !exitOK {
			if l.at == exitAt {
				b.eioAt, b.eio = l.at, l.text
			}
			continue
		}
		if !l.ok || l.t > exitT || exitT-l.t > restartDiskWindow || (hasSpawn && l.t < spawnT) || (hasRetry && l.t <= lastRetryT) {
			continue
		}
		b.eioAt, b.eio = l.at, l.text
	}
	if b.fatal == "" {
		b.why = fmt.Sprintf("no `| FATAL ... I/O error` line at the exit's instant %ss", exitAt)
	} else if b.eio == "" {
		b.why = fmt.Sprintf("no `disk: EIO` line backing the exit at %ss", exitAt)
	}
	return b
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
	r.Stats.Effects = bytes.Count(tr, nutsdbEffect)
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

	// A server that used up its start retries on an injected EIO leaves no dump
	// to judge, so its exit 1 and the missing dump are inconclusive, not
	// violations. The ack is the guest's claim; it counts only for an
	// incarnation of a server node where restartBacking finds the exit, the
	// FATAL and the EIO at one instant. It excuses that incarnation's own exit,
	// and the missing dump while it is the node's last incarnation.
	rfAcked, rfFinal := checker.RestartFailedIncarnations(tr)
	backed := map[string]backing{}
	startupEIO := false
	for _, w := range slices.Sorted(maps.Keys(rfAcked)) {
		var n, inc int
		if _, err := fmt.Sscanf(w, "n%d.%d", &n, &inc); err != nil {
			bad("restart failure: restart-failed ack of %q is not a node.incarnation", w)
			continue
		}
		b := restartBacking(tr, strconv.Itoa(n), strconv.Itoa(inc))
		if n >= cfg.Servers {
			b.why = "not a server node"
		}
		if b.why != "" {
			bad("restart failure: %s acked restart-failed-open, but the trace does not back it: %s", w, b.why)
			continue
		}
		backed[w] = b
		startupEIO = startupEIO || (rfFinal[w] && !r.Stats.Dumped)
	}
	switch {
	case !r.Stats.Done && !r.Stats.DumpFailed:
		bad("vacuous run: the client never printed CLIENT DONE (workload did not run to its end)")
	case r.Stats.Acked == 0 && r.Stats.AckedSeen == 0 && !startupEIO:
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
	if got := bytes.Count(tr, nutsdbAck); r.Stats.Dumped && got != acked {
		bad("harness-incomplete: the dump ran but %d of the %d acked puts were released as acks", got, acked)
	}
	exits, refused := trace.Exits(tr)
	for _, l := range refused {
		r.Warnings = append(r.Warnings, fmt.Sprintf("inconclusive: exit line not read (not as the host prints it): %q", l))
	}
	for _, e := range exits {
		if e.Code == "0" || e.Code == "137" {
			continue
		}
		if b, ok := backed[e.Who]; ok && e.Node < cfg.Servers && e.Code == "1" && e.At == b.exitAt {
			when := "at the same instant"
			if b.eioAt != e.At {
				when = fmt.Sprintf("at %ss", b.eioAt)
			}
			r.Warnings = append(r.Warnings, fmt.Sprintf("inconclusive: restart failed under injected EIO: %s exited with status 1 at %ss after %q and host %q %s; that incarnation never served", e.Who, e.At, b.fatal, b.eio, when))
		} else if e.Node < cfg.Servers {
			bad("restart failure: %s exited with status %s at %ss", e.Who, e.Code, e.At)
		} else {
			bad("client crash: %s exited with status %s at %ss (harness)", e.Who, e.Code, e.At)
		}
	}
	return r
}
