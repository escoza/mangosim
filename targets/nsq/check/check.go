// Package check judges one trace of the nsq guest (adapters/nsq/guest). The generic part
// is the K2 kit run by checker.CheckKit: ack-has-effect (a PUB that nsqd
// acknowledged is delivered to a consumer after the recovery) and at-most-once
// (the guest emits one effect per distinct message id; duplicate deliveries are
// legal under nsq's at-least-once and are counted, never emitted twice). On top
// of it Check adds what the kit cannot know about this harness:
//
//   - vacuity: a run where the client did not print "CLIENT DONE" or nothing
//     was acknowledged checks nothing, so it is a violation, never a pass;
//   - harness-incomplete: the consume phase never drained (nsqd was down, or
//     restarted while delivering, or did not deliver within the window), so
//     durability was not observed. The guest holds the kit acks back until the
//     outcome of the consume phase; the harness ack "dump-undecided" is open
//     from the client's start until then, and a failed consume is one unmatched
//     harness ack "dump-failed", so the kit reports one ack-without-effect for
//     the run, not one per acked PUB; Check names the cause once more as
//     "harness-incomplete". A consume that gave up, or a run that stopped
//     before the consume decided, is inconclusive (Warnings, see undecided);
//     a consume that decided the server's backlog stuck ("CLIENT dump
//     stuck") is inconclusive under its own class (consume stuck); an ack
//     count that does not add up stays a violation;
//   - phantom delivery: a message body that the client never published. One
//     shape is excused (excusePhantom): a power loss cut the topic queue's
//     last record, the ext4 crash profile kept the file's size over zeros past
//     the cut, and the restart (skip line) delivered that torn record
//     (tornRecord has the exact shape);
//   - restart failure: a server process that exits with anything but 0 or 137
//     (the host kill) did not come back, and a client exit is a harness crash.
//     One exit 1 is excused (startupMetaEIO): nsqd's fail-stop on an injected
//     EIO, or a full disk's ENOSPC, against its metadata, or against the data
//     directory's mkdir, during that restart, before Main listened;
//   - excused losses (Report.Excused): nsq's documented caveat for
//     --mem-queue-size 0 is an OS or IO subsystem failure. A lost message that
//     a power loss (caveats.lost), a metadata read error on its queue
//     (caveats.metaLost), the torn metadata a failed fsync of the queue's
//     metadata temp file and a power loss after it left (caveats.metaTornLost:
//     the parse error the restarted nsqd logs, for a message acked before that
//     power loss and held then) or a data-file read error on the queue that
//     held it (caveats.readLost: only a message the trace's write-file lines
//     place in the abandoned file and that the trace does not show t's reader
//     past (passed), at most K of them, K the tail depth go-diskqueue logged
//     for that one error; or caveats.syncLost: a failed fsync of the
//     topic's data file, the node's next power loss and a zero-size read of
//     that file, for a message acked into it before that power loss whose
//     record no later write acked before the failed sync shows fsynced) covers,
//     between its ack and the consume decision, and one
//     loss per put drop of an undelivered message inside the consume window
//     (putDrops: an IO error, or a no space left on device drop the host
//     itself traced an ENOSPC for — a full disk is the IO subsystem refusing
//     writes), are excused;
//   - stall: nsqd whose guid generator saw the clock go backwards stopped
//     serving, so a run that did not finish is inconclusive, not vacuous;
//   - startup failed (startupFailed): a run that ended with nothing acked, in
//     which every server incarnation with a line before the client's end line
//     died of an excused startup EIO or ENOSPC (startupMetaEIO) before Main listened, is
//     inconclusive: no server could serve, so nothing was checked. A server
//     incarnation in that window that is not such an exit (one that listened,
//     hung, or was killed) keeps the vacuity a violation.
//
// "no-acked-put" is the same kind of unmatched harness ack.
package check

import (
	"bytes"
	"fmt"
	"strconv"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// Config names the nodes: 0..Servers-1 are nsqd servers (the guest uses 1),
// and carries the network the run used.
type Config struct {
	Servers int // number of nsqd server nodes; the guest uses 1
	// Net is the run's network config (targets/nsq passes scenario.Config's).
	// The torn-phantom excuse bounds a segment's latency by it (netBound);
	// the zero value has no latency floor and excuses no phantom.
	Net host.NetConfig
}

// Stats summarise the workload, for the run line and the sanity checks.
type Stats struct {
	// Ops is the publish op ids invoked as the trace records them (a pub.inv),
	// so a run cut short still counts them; zero means the workload did nothing.
	Ops   int
	Puts  int // publish op ids invoked, from "CLIENT DONE"
	Acked int // publish op ids acknowledged, as the client reports at its end
	// AckedSeen is the publish op ids acknowledged as the trace records them at
	// the ack (a pub.ok for a pub.inv), so a run cut short still counts them.
	AckedSeen int
	Recv      int  // distinct message ids the consumer received
	Dups      int  // redeliveries of an id already received (legal: at least once)
	Phantom   int  // received bodies that were never published
	Done      bool // the client printed "CLIENT DONE"
	Effects   int  // effect events of scope nsq: distinct messages delivered at the consume
	Drained   bool // the consume phase decided ("CLIENT dump drained")
	// DumpFailed is "CLIENT dump FAILED": the client gave up on the consume
	// phase within its window; Puts and Acked are then read from that line.
	DumpFailed bool
}

// Report is the result of checking one trace.
type Report struct {
	Violations []checker.Violation // broken invariants, each with its class fixed where it was made; empty = ok
	Warnings   []string            // the run could not be fully checked: inconclusive
	Kit        *checker.KitReport  // the kit's verdict on the trace (K2 checks)
	Stats      Stats               // workload counters for the run line
	// Excused are kit losses (see excuse), phantom deliveries of a torn tail
	// (see excusePhantom) and restart failures (see startupMetaEIO) that nsq's
	// documented OS or IO subsystem caveat covers, each with its reason in
	// brackets. They are listed, not hidden, and are not Violations.
	Excused []string
}

func (r *Report) OK() bool { return len(r.Violations) == 0 }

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
	// Precedence is Summarize's contract: a violation wins over a warning.
	v := checker.Summarize(checker.VerdictOK, nil, nil)
	if !r.OK() {
		v = checker.Summarize(checker.VerdictBad, checker.Texts(r.Violations), r.Classes())
	} else if len(r.Warnings) > 0 {
		v = checker.Summarize(checker.VerdictInconclusive, r.Warnings, nil)
	}
	return fmt.Sprintf("ops=%d puts=%d acked=%d (in trace %d) recv=%d dups=%d effects=%d drained=%v done=%v: %s",
		s.Ops, s.Puts, s.Acked, s.AckedSeen, s.Recv, s.Dups, s.Effects, s.Drained, s.Done, v)
}

// Check runs every check on a trace.
func Check(trace []byte, cfg Config) *Report {
	if cfg.Servers == 0 {
		cfg.Servers = 1
	}
	r := &Report{}
	r.Kit = checker.CheckKit(trace, checker.KitConfig{})
	r.Violations = append(r.Violations, r.Kit.Violations...)
	r.Warnings = append(r.Warnings, r.Kit.Warnings...)
	r.Stats.Effects = bytes.Count(trace, nsqEffect)
	bad := func(f string, a ...any) { r.Violations = append(r.Violations, checker.Violationsf(f, a...)) }

	if m := doneRE.FindSubmatch(trace); m != nil {
		r.Stats.Done = true
		r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
		r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		r.Stats.Recv, _ = strconv.Atoi(string(m[3]))
		r.Stats.Dups, _ = strconv.Atoi(string(m[4]))
		r.Stats.Phantom, _ = strconv.Atoi(string(m[5]))
	}
	r.Stats.Ops, r.Stats.AckedSeen = pubCounts(trace)
	r.Stats.Drained = dumpRE.Match(trace)
	if m := failRE.FindSubmatch(trace); m != nil {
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
		bad(vacuousNoAck)
	}
	// A run cut short before the client's end line still has its acks in the
	// trace: they count, so a run that stops before the consume phase is never
	// read as "nothing to check".
	acked := max(r.Stats.Acked, r.Stats.AckedSeen)
	if !r.Stats.Drained && (r.Stats.Done || r.Stats.DumpFailed || r.Stats.AckedSeen > 0) {
		bad("harness-incomplete: the consume phase did not drain (failed=%v), so durability of the %d acked publishes was not observed; look for the server's FATAL/exit lines or a -stop before the dump",
			r.Stats.DumpFailed, acked)
	}
	if r.Stats.Done && r.Stats.Acked != r.Stats.AckedSeen {
		bad("harness-incomplete: the client reports %d acked publishes but the trace records %d", r.Stats.Acked, r.Stats.AckedSeen)
	}
	// A consume phase that drained releases one ack per acked publish. Fewer
	// means the client died or the run stopped between the drain and the acks,
	// and the kit would match nothing.
	if got := bytes.Count(trace, nsqAck); r.Stats.Drained && got != acked {
		bad("harness-incomplete: the consume drained but %d of the %d acked publishes were released as acks", got, acked)
	}
	if r.Stats.Phantom > 0 {
		bad("phantom-delivery: the consumer received %d message bodies that the client never published", r.Stats.Phantom)
	}
	excused, whys := r.exits(trace, cfg.Servers)
	if r.Stats.Done && r.Stats.Acked == 0 && r.Stats.AckedSeen == 0 && startupOnly(trace, cfg.Servers, excused) {
		r.startupFailed(whys)
	}
	// A stuck consume is its own inconclusive class. The guest prints
	// "CLIENT dump stuck depth=N missing=M" when a live, connected server's
	// backlog held non-zero and unmoving for the stuck window with messages
	// still missing (guest drain.step): nothing more will arrive, so the
	// missing ids are not a loss this run can name, and the run is
	// inconclusive, never clean and never "consume undecided". The line
	// counts only in its place and shape (stuckWhy); any other shape is one
	// the guest cannot print, and fails closed: the harness classes keep the
	// undecided prefix and a consume stuck warning says why.
	consumeClass := consumeUndecided
	if dumpStuckAnyRE.Match(trace) {
		if why := stuckWhy(trace, cfg.Servers); why == "" {
			consumeClass = consumeStuck
		} else {
			r.Warnings = append(r.Warnings, consumeStuck+why+", so the run fails closed")
		}
	}
	if !r.Stats.Drained && (r.Stats.DumpFailed || !r.Stats.Done) {
		r.undecided(consumeClass)
	}
	r.excuse(trace, cfg.Servers)
	r.excusePhantom(trace, cfg)

	if !r.Stats.Done && guidRE.Match(trace) {
		r.stall()
	}
	return r
}
