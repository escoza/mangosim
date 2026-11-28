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
	if !r.Stats.Dumped && (r.Stats.Done || r.Stats.DumpFailed || r.Stats.AckedSeen > 0) {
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
		if e.Node < cfg.Servers {
			bad("restart failure: %s exited with status %s at %ss", e.Who, e.Code, e.At)
		} else {
			bad("client crash: %s exited with status %s at %ss (harness)", e.Who, e.Code, e.At)
		}
	}
	return r
}
