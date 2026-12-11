// Package check judges one trace of the pebble guest (../guest). The generic
// part is the K2 kit run by checker.CheckKit: ack-has-effect (an acknowledged
// write, set or delete, is in the journal after the close and reopen at the
// dump), at-most-once and kv-linearizable (the client's gets and writes,
// including the final reads after the reopen; a delete is a put of the empty
// value). On top of it Check adds what the kit cannot know about this harness:
//
//   - vacuity: a run where the client did not print "CLIENT DONE" or nothing
//     was acknowledged checks nothing, so it is a violation, never a pass;
//   - harness-incomplete: the dump never ran, so durability was not observed
//     (the bbolt harness's rule; acks are counted from the trace at kv.ok);
//   - batch-atomicity: the dump found one sub-op of a two-op batch and not the
//     other ("BATCH TORN"; the kit sees the guest's unmatched harness ack);
//   - restart failure: a server process that exits with anything but 0 or 137
//     (the host kill), and a client exit is a harness crash;
//   - fail-stop on an injected disk error: the exception to the above. Pebble
//     ends the process on a failed commit or WAL rotation by design. A server
//     exit 1 or 2 is excused when the same incarnation had a host-injected
//     disk fault of the same kind (EIO or ENOSPC) at most failStopWindow
//     (10 ms) before the FAILSTOP line, or later than that only through the
//     WAL (incarnation.walStopCause: the FAILSTOP text and a walerr line of
//     that kind name the same file path, and that walerr came within
//     failStopWindow of the fault; pebble's async WAL writer surfaces a failed
//     WAL write's error only at the next commit, seed 2478: 68 ms after the
//     fault), or when the stop names the failed fsync itself
//     (incarnation.syncStopCause: the stop text is "sync <path>: <errno of the
//     kind>", the fault is an fsync of that kind, and the incarnation traced
//     no other line of its own between it and the stop, host lines included —
//     the fault line is stamped at the fsync's completion, host/fs.go
//     syncInode, so a slow error path after the return prints far later, seed
//     7978: 33 ms), or when the stop is Open's own (incarnation.openStopCause:
//     the stop's site is "open" and the same incarnation was injected a fault
//     of that kind inside pebble.Open, between its "SERVER open begin" and its
//     "SERVER open done" — Open's teardown after a fault on its temporary
//     OPTIONS file prints the stop 69-138 ms later, seeds 516612, 517023 and
//     517170), and the
//     exit code is the one of the path that named the stop (failStops):
//     the guest's "FAILSTOP io=<cause> fatal|open:" exits 1, its
//     "FAILSTOP io=<cause> panic:" (a recovered handler panic) exits 2, and
//     a runtime panic exits 2 and is excused only when the panicking
//     goroutine's panic was called by rotateWAL at db.go:2822/2835 with a
//     WAL fault (the guest's "PEBBLE walerr" line) of that kind at most
//     rotateWindow before it. The same holds for pebble's fsyncgate panic at
//     atomicfs.(*Marker).Move marker.go:231 (the manifest marker's directory
//     fsync failed): the raising frame is Marker.Move, the panic text is the
//     errno text of the kind, and an injected fsync fault of that kind came at
//     most rotateWindow before; it is checked before the Open case, since an
//     Open replay's flush can raise it. Any other runtime panic inside
//     pebble.Open, or after a FAILSTOP from the open path, is
//     open-teardown-panic, never excused. Each server node's state at the dump
//     cutoff (dumpCutoff: the earliest of "CLIENT dump FAILED", the
//     HarnessScope "dump-failed" ack, and "CLIENT DONE") is built only from
//     exit lines strictly before that instant and "SERVER up" lines at or
//     before it (when bounded; the kit's tie, checker/dumpfailed.go
//     serverNotDown: a ready line at the cutoff's own instant is up and an
//     exit at it is not, so a tie fails closed): a restarted incarnation
//     counts as up only once it prints "SERVER up" (after pebble.Open and
//     Listen), not on spawn or open-path lines. If the dump never ran and a
//     server's incarnation at dumpCutoff died in open-teardown-panic (with no
//     later incarnation reaching "SERVER up" at or before dumpCutoff), the
//     missing read-back is a warning on top of that one violation, not
//     harness-incomplete. An excused exit is counted (Stats.FailStops). If the
//     store was read back later (the dump ran) the run is judged in full, and
//     the kit's (#376) restart-failed warning that the dump closed is dropped;
//     if a server's incarnation at dumpCutoff fail-stopped (with no later
//     incarnation reaching "SERVER up" at or before dumpCutoff) and the dump
//     never ran, the run is inconclusive (a warning), and the kit's unmatched
//     harness acks "dump-failed" and "restart-failed-<cause>" are moved to
//     that warning. A "SERVER up" line after dumpCutoff, an exit at or after
//     it, or a restart still inside pebble.Open at dumpCutoff does not change
//     a node's state at the cutoff (an exit at or after dumpCutoff leaves the
//     server up through the dump window, so harness-incomplete and
//     dump-failed stand; a restart that has not reached "SERVER up" at or
//     before dumpCutoff does not undo an earlier fail-stop or teardown).
//     In a vacuous run a restart-failed ack is moved to its "vacuous run"
//     violation. Either way a restart-failed ack is moved only when every
//     incarnation that sent it ended in such a fail-stop (or the teardown
//     after a FAILSTOP) on an injected <cause> of the same errno, as the kit
//     moves only a backed one; an unbacked ack stays ack-without-effect.
//     Nothing else is excused.
//   - read before WAL sync, lost at power loss: the kit's kv-linearizable
//     models a Sync put as visible only once durable, but pebble publishes a
//     batch before its WAL fsync returns (v2.1.7 commit.go:174-178), so a
//     power loss in that window drops a record a get may already have read.
//     When the kit reports kv linearizability, Check drops each put that was
//     pending (info, never acked) when a power loss hit its server
//     incarnation, has no effect in the dump and whose unique value some get
//     returned (a pending delete: some get returned the key absent), and the
//     gets that returned it, then re-checks the history
//     (linexcuse.go). Linearizable: a warning names the cause instead of the
//     violation; not linearizable: the violation stands, unchanged. An acked
//     put is never dropped, nor a put whose value is in the dump, nor a put
//     pending at a kill without power loss, and a get that returned another
//     put's value stays.
package check

import (
	"bytes"
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
)

// Config names the nodes: 0..Servers-1 are pebble servers (the guest uses 1).
type Config struct {
	Servers int // number of pebble server nodes; the guest uses 1
}

// Stats summarise the workload, for the run line and the sanity checks.
type Stats struct {
	Puts  int // write op ids invoked (batch sub-ops counted), from "CLIENT DONE"
	Acked int // write op ids acknowledged, as the client reports at its end
	// AckedSeen is the write op ids acknowledged as the trace records them at
	// the ack (a kv.ok for a kv.inv op=put), so a run cut short still counts them.
	AckedSeen int
	Gets      int  // gets issued
	Done      bool // the client printed "CLIENT DONE"
	Effects   int  // effect events of scope pebble: journal entries found after the reopen
	Dumped    bool // the reopen at the dump succeeded ("CLIENT dump journal=N")
	// DumpFailed is "CLIENT dump FAILED": the client gave up on the dump within
	// its window; Puts and Acked are then read from that line.
	DumpFailed bool
	// Flushes, Compactions and WALs count pebble's own event lines (every
	// incarnation): the pressure the run put on flush, compaction and WAL
	// rotation. RecycledWALs is the WALs created over a recycled file.
	Flushes, Compactions, WALs, RecycledWALs int
	FailStops                                int // server exits excused as a fail-stop on an injected disk error
	// StopGaps is, per excused FAILSTOP exit, the time from its causing fault
	// to the FAILSTOP line (a rotateWAL panic, bounded by rotateWindow, has none).
	StopGaps []time.Duration
}

// Report is the result of checking one trace.
type Report struct {
	Violations []checker.Violation // broken invariants, each with its class fixed where it was made; empty = ok
	Warnings   []string            // the run could not be fully checked: inconclusive
	Kit        *checker.KitReport  // the kit's verdict on the trace (K2 checks)
	Stats      Stats               // workload counters for the run line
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
	v := "ok"
	if !r.OK() {
		v = fmt.Sprintf("%d violation(s): %s", len(r.Violations), strings.Join(r.Classes(), ", "))
	} else if len(r.Warnings) > 0 {
		v = "INCONCLUSIVE: " + r.Warnings[0]
	}
	return fmt.Sprintf("puts=%d acked=%d (in trace %d) gets=%d effects=%d dumped=%v done=%v flushes=%d compactions=%d wals=%d (recycled %d) failstops=%d stopgaps=%v: %s",
		s.Puts, s.Acked, s.AckedSeen, s.Gets, s.Effects, s.Dumped, s.Done, s.Flushes, s.Compactions, s.WALs, s.RecycledWALs, s.FailStops, s.StopGaps, v)
}

var (
	doneRE    = regexp.MustCompile(`CLIENT DONE puts (\d+) acked (\d+) gets (\d+)`)
	dumpRE    = regexp.MustCompile(`CLIENT dump journal=(\d+)`)
	failRE    = regexp.MustCompile(`CLIENT dump FAILED puts (\d+) acked (\d+)`)
	errtextRE = regexp.MustCompile(`\| SERVER errtext eio="([^"]+)" enospc="([^"]+)"`)
	// lineRE splits a trace line into time, node, incarnation and the rest.
	lineRE           = regexp.MustCompile(`^(\d+\.\d{9}) n(\d+)\.(\d+)\s+(.*)$`)
	pebbleEffect     = []byte(" | EV effect scope=pebble ")
	pebbleAck        = []byte(" | EV ack scope=pebble ")
	batchTorn        = []byte(" | BATCH TORN ")
	putInvRE         = regexp.MustCompile(`(?m) \| EV kv\.inv id=(\S+) op=put `)
	kvOKRE           = regexp.MustCompile(`(?m) \| EV kv\.ok id=(\S+)(?: |$)`)
	kitRestartWarnRE = regexp.MustCompile(`^inconclusive: "(restart-failed-(?:eio|enospc))" \(scope "harness"\) by `)
	excusedAckRE     = regexp.MustCompile(`^ack-without-effect: "(dump-failed|restart-failed-(?:eio|enospc))" \(scope "harness"\)`)
	flushLine        = []byte(" | PEBBLE flush ok")
	compactLine      = []byte(" | PEBBLE compaction ok")
	walLine          = []byte(" | PEBBLE wal created recycled ")
	walRecycled      = []byte(" | PEBBLE wal created recycled true")
	failStopLine     = "FAILSTOP io="
	walErrLine       = "PEBBLE walerr "
	// exitRE matches a host exit line's text (lineRE's rest group).
	exitRE = regexp.MustCompile(`^exit (\d+)$`)
	// serverUpLine is the guest's ready-to-serve line prefix (guest/main.go,
	// printed after pebble.Open and Listen).
	serverUpLine = "| SERVER up nosync "
)

// ackedSeen counts the write op ids that have a kv.ok in the trace: the acks
// as they happened, independent of the client's own end-of-run counters.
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

// faultKind is "eio" or "enospc" for a host disk error line, else "".
func faultKind(rest string) string {
	if !disk.IsErrorTrace(rest) {
		return ""
	}
	f := strings.Fields(rest)
	switch {
	case f[1] == "ENOSPC":
		return "enospc"
	case f[1] == "EIO" || (f[1] == "fsync" && f[3] == "EIO"):
		return "eio"
	}
	return ""
}

// faultAt is an injected disk fault or a guest-printed WAL error, at its time.
type faultAt struct {
	at    int64  // trace time, ns
	kind  string // "eio" or "enospc"
	fsync bool   // the faulted op is an fsync; false = any other op (write, open, ...), which never excuses a Marker.Move panic
	// opening is true when the fault was injected while the incarnation was
	// inside pebble.Open (between its "SERVER open begin" and "SERVER open
	// done", incarnation.opening at the fault's line); false = before Open
	// began, after it finished, or in an incarnation that never printed the
	// lines. openStopCause reads it; always false, and unused, on walErrs
	// entries.
	opening bool
	// guest is incarnation.guestLines as of this fault line: the count of the
	// incarnation's traced lines (host lines included) before it, injected
	// fault lines excepted. syncStopCause compares it with the count at the
	// stop, so nothing the incarnation traced came in between. Always 0, and
	// unused, on walErrs entries.
	guest int
	// text is a walerr line's own text (after "PEBBLE walerr "), which names
	// the file path the failed WAL op was on; "" on an injected fault line.
	text string
}

// incarnation is what one server process left in the trace.
type incarnation struct {
	faults  []faultAt // injected disk faults traced so far
	walErrs []faultAt // "PEBBLE walerr" lines (a failed op on a WAL file) carrying an errno text
	// guestLines is the count of this incarnation's traced lines read so far:
	// every line of its "n<node>.<inc>" but an injected disk fault line —
	// host lines (a lost fsync, an EROFS fault, a spawn) count like
	// guest-printed ones. 0 = none. syncStopCause reads it to tie a stop to a
	// fault with nothing in between.
	guestLines int
	// site and cause are the first stop the guest named with a FAILSTOP line:
	// site "fatal", "open" or "panic", cause the injected fault kind it names
	// (traced earlier in this incarnation); "" = none named.
	site, cause string
	// stopGap is the time from the nearest earlier fault of the FAILSTOP's
	// kind to its line; cause is set only when it is at most failStopWindow.
	stopGap int64
	opening bool  // between "SERVER open begin" and "SERVER open done": inside pebble.Open
	panicAt int64 // time of the first runtime "panic:" / "fatal error:" line; -1 = none
	// teardown: the runtime panic came while opening, or after the guest named
	// a FAILSTOP on the open path.
	teardown bool
	// The panicking goroutine's block: the first "goroutine N [" header after
	// the panic line, up to the next header or blank line.
	block      int    // 0 = before its header, 1 = inside it, 2 = past it
	sawPanic   bool   // the block's "panic(" frame was seen
	caller     string // the function frame right below it: the one that called panic
	callerFile string // that frame's file:line line
	// top and topFile are the block's first frame and its file:line: the panic
	// frame is elided from a panic raised by a plain panic(err) call, so the
	// raising function is first. "" = the block was not read or had no frame
	// (never excused); topFile "" = no file:line followed the frame.
	top, topFile string
	panicText    string // the text after "panic: " on the first panic line; "" = no panic line read yet (or an empty text, never an errno)
	// faultedBeforePanic: an injected disk fault of any kind was already traced
	// (in trace order, so a same-ns fault line after the panic line is not one)
	// when the first panic line was read.
	faultedBeforePanic bool
}

// Exit verdicts failStops reports besides an excused cause.
const openTeardownPanic = "open-teardown"

// markerFrame and markerSite are pebble's deliberate fail-stop on a failed
// directory fsync while it moves the manifest marker (vfs/atomicfs marker.go:231,
// "Fsync errors are unrecoverable", fsyncgate), reached from a flush or a
// compaction. It is a designed panic like rotateWAL's, not Open's teardown even
// when the flush was started by the Open replay.
const (
	markerFrame = "github.com/cockroachdb/pebble/v2/vfs/atomicfs.(*Marker).Move("
	markerSite  = "/marker.go:231 "
)

// rotateFrame and rotateSites are pebble's deliberate panic on a failed WAL
// close or create (pebble v2.1.7 db.go:2822 and 2835). The runtime then often
// dies of "sync: unlock of unlocked mutex" while unwinding and prints the error
// value as a bare pointer, so the errno text is lost; the frame that called
// panic names the site.
const rotateFrame = "github.com/cockroachdb/pebble/v2.(*DB).rotateWAL("

var rotateSites = []string{"/db.go:2822 ", "/db.go:2835 "}

// rotateWindow bounds the time from the injected fault to the rotateWAL panic.
// The failing WAL op returns its error at once and rotateWAL panics on it, so
// the fault, the guest's walerr line and the panic share the trace time in
// every recorded case (0 ns in the c5-eio seeds); a WAL op slowed by the disk
// model is traced at its completion, so the window needs no room for latency.
const rotateWindow = 10 * time.Millisecond

// failStopWindow bounds the time from the injected fault to a FAILSTOP line
// (fatal, open and panic paths alike). Pebble returns the failed op's error at
// once and the guest prints the line while unwinding it, so the fault and the
// line share the trace time. Measured over the c5-eio arm, seeds 1-100: 224
// FAILSTOP lines (open-path ones among them, seeds 32, 33, 47, 49), gap 0 ns
// in 224 of 224. The bound is rotateWindow's 10 ms, a little above that
// maximum: a fault longer before the stop than that did not cause it. The
// exceptions are a failed WAL write, whose error pebble's async WAL writer
// surfaces only at the next commit (seed 2478: 68 ms after the fault): such a
// stop is excused past the window only by incarnation.walStopCause, which ties
// it to the fault through the guest's walerr line and the file path both name,
// or by incarnation.syncStopCause: a stop that names the failed fsync itself
// with no guest line in between. The fault line is stamped at the fsync's
// completion (host/fs.go syncInode traces after the latency wait), so such a
// gap is time the guest spent in the error path after the return, not time
// blocked in the faulted call (seed 7978: 33 ms of pebble.Open's cleanup under
// a slow-disk fault) — or by incarnation.openStopCause: a stop whose site is
// "open" with a fault of its kind injected while the incarnation was opening,
// with no upper bound either, because that gap is pebble.Open's own teardown
// of the failed open, of which the trace shows no line (seed 516612: the
// ENOSPC on the temporary OPTIONS file's write at 6.619 s, the FAILSTOP at
// 6.694 s, 75 ms later).
const failStopWindow = 10 * time.Millisecond

// exitVerdict is how failStops judges one incarnation's exit.
type exitVerdict struct {
	cause string // "eio" or "enospc": excused, when the exit code is code
	code  string // the exit code the path that named the stop ends with
	gap   int64  // ns from the causing fault to the FAILSTOP line; -1 = none
	// class is openTeardownPanic for a runtime panic inside pebble.Open or
	// after its FAILSTOP; never excused.
	class string
	// named is, for openTeardownPanic, the injected cause its FAILSTOP named
	// in time (incarnation.cause); "" = none. It backs that incarnation's
	// restart-failed ack (harnessAckExplained), never its exit.
	named string
	// site is, for openTeardownPanic, the panicking goroutine's raising
	// frame as incarnation.raisingSite prints it ("" = the block was not
	// read). The violation carries it so a registry row can tell one
	// teardown panic from another.
	site string
	// text is, for openTeardownPanic, the first panic line's text (after
	// "panic: ", verbatim). The violation carries it so a registry row can
	// tell a nil dereference from another panic at the same frame.
	text string
}

// nsAt parses a trace time "S.NNNNNNNNN" (lineRE's first group) to ns.
func nsAt(s string) int64 {
	sec, frac, _ := strings.Cut(s, ".")
	a, _ := strconv.ParseInt(sec, 10, 64)
	b, _ := strconv.ParseInt(frac, 10, 64)
	return a*1e9 + b
}

// rotateCause is the fault kind a rotateWAL panic is excused by, or "": the
// panicking goroutine's own panic was called by rotateWAL at one of its two
// sites, and an injected fault of kind k and then a walerr line of kind k came
// in this incarnation, both at most rotateWindow before the panic line.
func (in *incarnation) rotateCause() string {
	if in.panicAt < 0 || !strings.HasPrefix(in.caller, rotateFrame) {
		return ""
	}
	site := false
	for _, s := range rotateSites {
		site = site || strings.Contains(in.callerFile+" ", s)
	}
	if !site {
		return ""
	}
	for _, f := range in.faults {
		if f.at > in.panicAt || in.panicAt-f.at > int64(rotateWindow) {
			continue
		}
		for _, w := range in.walErrs {
			if w.kind == f.kind && w.at >= f.at && w.at <= in.panicAt {
				return f.kind
			}
		}
	}
	return ""
}

// raisingSite is the panicking goroutine's raising frame as "<func> (<file:line>)":
// the frame that called panic, or the first frame when the panic frame is elided
// (markerCause reads the same frame). The module path and the module version are
// dropped from both, so it is stable across pebble versions; "" = no frame was read.
func (in *incarnation) raisingSite() string {
	frame, file := in.top, in.topFile
	if in.sawPanic {
		frame, file = in.caller, in.callerFile
	}
	if frame == "" {
		return ""
	}
	if i := strings.LastIndex(frame, "("); i > 0 {
		frame = frame[:i] // the argument list
	}
	frame = strings.TrimPrefix(frame, "github.com/cockroachdb/pebble/v2/")
	if f := strings.Fields(file); len(f) > 0 {
		return frame + " (" + f[0][strings.LastIndex(f[0], "/")+1:] + ")"
	}
	return frame
}

// markerCause is the fault kind a Marker.Move panic is excused by, or "": the
// panicking goroutine's raising frame is Marker.Move at marker.go:231 (the
// frame that called panic, or the first frame when the panic frame is elided),
// the panic text is the errno text of kind k, and an injected fsync fault of
// kind k came in this incarnation at most rotateWindow before the panic line.
func (in *incarnation) markerCause(eioText, enospcText string) string {
	if in.panicAt < 0 {
		return ""
	}
	frame, file := in.top, in.topFile
	if in.sawPanic {
		frame, file = in.caller, in.callerFile
	}
	if !strings.HasPrefix(frame, markerFrame) || !strings.Contains(file+" ", markerSite) {
		return ""
	}
	kind := ""
	switch {
	case eioText != "" && strings.HasSuffix(in.panicText, ": "+eioText):
		kind = "eio"
	case enospcText != "" && strings.HasSuffix(in.panicText, ": "+enospcText):
		kind = "enospc"
	default:
		return ""
	}
	for _, f := range in.faults {
		if f.kind == kind && f.fsync && f.at <= in.panicAt && in.panicAt-f.at <= int64(rotateWindow) {
			return kind
		}
	}
	return ""
}

// stackLine reads one line of the panicking goroutine's dump.
func (in *incarnation) stackLine(body string) {
	switch {
	case in.block == 0:
		if strings.HasPrefix(body, "goroutine ") && strings.HasSuffix(body, ":") {
			in.block = 1
		}
	case in.block == 1:
		switch {
		case body == "" || strings.HasPrefix(body, "goroutine "):
			in.block = 2
		case strings.HasPrefix(body, "\t"): // a frame's file:line
			if in.top != "" && in.topFile == "" {
				in.topFile = strings.TrimSpace(body)
			}
			if in.caller != "" && in.callerFile == "" {
				in.callerFile = strings.TrimSpace(body)
			}
		case in.sawPanic && in.caller == "":
			in.caller = body
		case strings.HasPrefix(body, "panic("):
			in.sawPanic = true
		}
		if in.top == "" && in.block == 1 && body != "" && !strings.HasPrefix(body, "\t") && !strings.HasPrefix(body, "goroutine ") {
			in.top = body
		}
	}
}

// failStops reads the trace in order and returns, per "n<node>.<inc>", the
// verdict on that incarnation's exit. An exit is excused (cause set) only when
// its code is the one of the path that named the stop: a FAILSTOP from
// pebble's Fatalf ("fatal") or the open path ("open") exits 1, one from the
// guest's recovered handler panic ("panic") exits 2, and a runtime panic called
// by rotateWAL (rotateCause) exits 2. A FAILSTOP needs a fault of the kind it
// names traced earlier in the incarnation. A runtime panic inside pebble.Open
// or after a FAILSTOP on the open path is openTeardownPanic when the
// incarnation had an injected fault: never excused, its own class.
func failStops(trace []byte, servers int) map[string]exitVerdict {
	var eioText, enospcText string
	if m := errtextRE.FindSubmatch(trace); m != nil {
		eioText, enospcText = string(m[1]), string(m[2])
	}
	incs := map[string]*incarnation{}
	out := map[string]exitVerdict{}
	for _, line := range strings.Split(string(trace), "\n") {
		m := lineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if node, _ := strconv.Atoi(m[2]); node >= servers {
			continue
		}
		who, at, rest := "n"+m[2]+"."+m[3], nsAt(m[1]), m[4]
		in := incs[who]
		if in == nil {
			in = &incarnation{panicAt: -1, stopGap: -1}
			incs[who] = in
		}
		// seq is the incarnation's traced-line count before this line (host
		// lines included, injected fault lines excepted): a fault line
		// remembers it, and syncStopCause compares a stop's own count with
		// the fault's, so nothing the incarnation traced came in between.
		seq := in.guestLines
		if faultKind(rest) == "" {
			in.guestLines++
		}
		if k := faultKind(rest); k != "" {
			f := strings.Fields(rest)
			isFsync := f[1] == "fsync" || (len(f) > 2 && f[2] == "fsync")
			in.faults = append(in.faults, faultAt{at: at, kind: k, fsync: isFsync, opening: in.opening, guest: in.guestLines})
			continue
		}
		if strings.HasPrefix(rest, "exit ") {
			out[who] = in.verdict(eioText, enospcText)
			continue
		}
		body, ok := strings.CutPrefix(rest, "| ")
		if !ok {
			continue
		}
		switch body {
		case "SERVER open begin":
			in.opening = true
		case "SERVER open done":
			in.opening = false
		}
		if in.panicAt >= 0 {
			in.stackLine(body)
			continue
		}
		if w, ok := strings.CutPrefix(body, walErrLine); ok {
			switch {
			case eioText != "" && strings.HasSuffix(w, ": "+eioText):
				in.walErrs = append(in.walErrs, faultAt{at: at, kind: "eio", text: w})
			case enospcText != "" && strings.HasSuffix(w, ": "+enospcText):
				in.walErrs = append(in.walErrs, faultAt{at: at, kind: "enospc", text: w})
			}
			continue
		}
		if c, ok := strings.CutPrefix(body, failStopLine); ok {
			c, where, _ := strings.Cut(c, " ")
			where, _, _ = strings.Cut(where, ":")
			if gap := in.faultGap(c, at); in.site == "" && (c == "eio" || c == "enospc") && gap >= 0 {
				in.site, in.stopGap = where, gap
				if gap <= int64(failStopWindow) || in.walStopCause(c, at, body) ||
					in.syncStopCause(c, at, body, eioText, enospcText, seq) ||
					in.openStopCause(where, c, at) {
					in.cause = c
				}
			}
			continue
		}
		// A runtime panic line, nested ones tab-indented ("\tpanic: ...").
		if b := strings.TrimLeft(body, "\t "); strings.HasPrefix(b, "panic: ") || strings.HasPrefix(b, "fatal error: ") {
			in.panicAt = at
			in.faultedBeforePanic = len(in.faults) > 0
			in.panicText = strings.TrimPrefix(b, "panic: ")
			in.teardown = in.opening || in.site == "open"
		}
	}
	return out
}

// faultGap is the time from the nearest fault of the kind at or before at to
// at, -1 if there is none.
func (in *incarnation) faultGap(kind string, at int64) int64 {
	gap := int64(-1)
	for _, f := range in.faults {
		if g := at - f.at; f.kind == kind && g >= 0 && (gap < 0 || g < gap) {
			gap = g
		}
	}
	return gap
}

// pathSet is the set of absolute file paths s names: the space-separated
// tokens that start with "/", their trailing ":" trimmed. Pebble names its
// files by absolute path in this guest ("/data/000015.log").
func pathSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.Fields(s) {
		if f = strings.TrimSuffix(f, ":"); strings.HasPrefix(f, "/") {
			out[f] = true
		}
	}
	return out
}

// walStopCause reports whether a FAILSTOP line of kind k at at, later than
// failStopWindow after every injected fault of that kind, is still such a
// fault's own stop surfacing late: pebble's async WAL writer hands a failed
// WAL write's error to the next commit, which can be much later than the
// window (seed 2478: the fault at 7.339 s, the FAILSTOP at 7.407 s). The tie
// needs all three of: the FAILSTOP text names an absolute file path, a guest
// "PEBBLE walerr" line of kind k names the same path (so the faulted file is
// a WAL file: the guest prints walerr only for WAL ops), and that walerr came
// within failStopWindow of the injected fault of kind k at or before it — the
// error pebble logged for that fault. Everything else keeps the window bound.
// The stop itself has no upper bound after the walerr (the next commit that
// surfaces the error can be arbitrarily later); the tie holds because the stop
// names the same WAL path with the same errno, which an unrelated later stop
// does not.
func (in *incarnation) walStopCause(kind string, at int64, stopText string) bool {
	stops := pathSet(stopText)
	if len(stops) == 0 {
		return false
	}
	for _, f := range in.faults {
		if f.kind != kind || f.at > at {
			continue
		}
		for _, w := range in.walErrs {
			if w.kind == kind && w.at >= f.at && w.at-f.at <= int64(failStopWindow) && w.at <= at {
				for p := range pathSet(w.text) {
					if stops[p] {
						return true
					}
				}
			}
		}
	}
	return false
}

// syncStopCause reports whether a FAILSTOP line of kind k at at, later than
// failStopWindow after every injected fault of that kind, is still such a
// fault's own stop surfacing late: the stop's text names the failed fsync
// itself — "sync <absolute path>: <errno text of k>", os.PathError's format
// for fsync, read strictly by namesFailedSync — and the incarnation traced
// an fsync fault of kind k at or before the stop with no other traced line
// of that incarnation in between, host lines (a lost fsync, an EROFS fault)
// like guest-printed ones (guestBefore is the incarnation's line count as
// read before the FAILSTOP line; faultAt.guest is the fault's own). The host
// stamps the fault line at the
// fsync's completion (host/fs.go syncInode traces after the latency wait), so
// the gap is not time blocked in the faulted call: it is what the guest did
// with the returned error before printing the stop. Seed 7978: pebble.Open
// hit the EIO on its temporary OPTIONS file's fsync at 4.896 s and printed
// the FAILSTOP at 4.929 s, 33 ms later — Open returning its error, stretched
// by the run's slow-disk fault (factor 50) — with no server line in between. The tie is causal, not
// temporal, so it has no upper bound, like walStopCause's: the stop names the
// failed fsync call itself with the fault's errno, and the incarnation traced
// nothing else in between that could be the stop's cause. A stop after the
// guest printed or the host traced other lines following the fault, a fault
// of another kind or of another op (a failed write surfaces as
// "write <path>: ...", never "sync"), a fault after the stop, a stop naming
// no failed sync, or a trace without the guest's errtext line (the errno
// pairing cannot be verified: fail closed) keeps the window bound.
func (in *incarnation) syncStopCause(kind string, at int64, stopBody, eioText, enospcText string, guestBefore int) bool {
	errno := eioText
	if kind == "enospc" {
		errno = enospcText
	}
	if errno == "" || !namesFailedSync(stopBody, errno) {
		return false
	}
	for _, f := range in.faults {
		if f.kind == kind && f.fsync && f.at <= at && f.guest == guestBefore {
			return true
		}
	}
	return false
}

// openStopCause reports whether an "open:" FAILSTOP line of kind k at at,
// later than failStopWindow after every injected fault of that kind, is still
// such a fault's own stop surfacing late: the stop's site is "open" (the
// guest's FAILSTOP text "open:", the error pebble.Open itself returned), and
// this incarnation — the same one that printed the stop — was injected a fault
// of kind k while it was opening, between its "SERVER open begin" and its
// "SERVER open done" (faultAt.opening; an open that fails never prints
// "done"), at or before the stop. The tie is causal, not temporal, so it has
// no upper bound, like walStopCause's and syncStopCause's: after a fault hits
// Open's create of its temporary OPTIONS file ("temporary.NNNNNN.dbtmp"), the
// error Open unwinds is printed only at the end of its teardown, 69-138 ms of
// virtual time later (sweep sw-pebble-enospc-1119: seed 516612, 75 ms; 517023,
// 115 ms; 517170, 69 and 138 ms), and neither other late leg covers that stop:
// the fault is a write on no WAL file, so no walerr line ever names it
// (walStopCause), and the stop's text names a write, never a failed fsync
// (syncStopCause). A stop of any other site (fatal, panic), a fault of the
// other kind, a fault outside this incarnation or outside its open window, or
// a fault after the stop keeps the window bound.
func (in *incarnation) openStopCause(site, kind string, at int64) bool {
	if site != "open" {
		return false
	}
	for _, f := range in.faults {
		if f.kind == kind && f.opening && f.at <= at {
			return true
		}
	}
	return false
}

// namesFailedSync reports whether a FAILSTOP body names a failed fsync of a
// file, os.PathError's format "sync <path>: <errno>" read strictly, byte for
// byte: the verb is the word "sync" at the body's start or after exactly one
// space (not "fsync" or any other *sync verb, not glued to another word, not
// after a tab), the path is absolute, longer than "/" and holds no space, no
// tab and no colon, the ": " before the errno and the space before the path
// are the single spaces os.PathError prints, and the errno text of the fault
// kind is the whole rest of the body — nothing after it, no trailing space
// or tab, no doubled space (strings.Fields, which an earlier version of this
// rule split the body on, normalises those; os.PathError never prints them).
// A stop naming a write, an open, a relative, bare-root or colon-bearing
// path, or carrying anything after the errno is not one; neither is a body
// that ends at the verb ("... sync"), which names no file.
// TestLateSyncStopTextProperty pins this against an independent oracle over
// every single-byte edit of seed 7978's stop text.
func namesFailedSync(body, errno string) bool {
	if errno == "" || !strings.HasSuffix(body, errno) {
		return false
	}
	rest := strings.TrimSuffix(body, errno) // ends at the ": " before the errno
	if !strings.HasSuffix(rest, ": ") {
		return false
	}
	rest = rest[:len(rest)-len(": ")] // ...<verb> <path>
	// The path holds no space, so it is everything after the body's last
	// space; a body with none has no verb/path split at all.
	i := strings.LastIndexByte(rest, ' ')
	if i < 0 {
		return false
	}
	verb, path := rest[:i], rest[i+1:]
	if verb != "sync" && !strings.HasSuffix(verb, " sync") {
		return false
	}
	return strings.HasPrefix(path, "/") && len(path) > 1 &&
		!strings.ContainsAny(path, ": \t\n\f\r")
}

// verdict judges the exit of the incarnation as read so far.
func (in *incarnation) verdict(eioText, enospcText string) exitVerdict {
	if c := in.markerCause(eioText, enospcText); c != "" {
		// Checked before the teardown case: the panic is pebble's own fail-stop
		// whichever goroutine, Open's replay flush or a later one, raised it.
		return exitVerdict{cause: c, code: "2", gap: -1}
	}
	switch {
	case in.panicAt >= 0 && in.teardown:
		// A fault must precede the panic in the trace (a same-ns fault line
		// after the panic line does not count): the class needs an
		// Open error, and a fault traced after the panic cannot have caused
		// it. Without one the exit is an
		// unexplained restart failure, not this class.
		if in.faultedBeforePanic {
			return exitVerdict{class: openTeardownPanic, code: "2", gap: -1, named: in.cause, site: in.raisingSite(), text: in.panicText}
		}
		return exitVerdict{gap: -1}
	case in.panicAt >= 0:
		// A runtime panic ends the process with 2 whatever was named before
		// it; only rotateWAL's own panic is excused.
		return exitVerdict{cause: in.rotateCause(), code: "2", gap: -1}
	case in.site == "fatal" || in.site == "open":
		return exitVerdict{cause: in.cause, code: "1", gap: in.stopGap}
	case in.site == "panic":
		return exitVerdict{cause: in.cause, code: "2", gap: in.stopGap}
	}
	return exitVerdict{gap: -1}
}

// end is how a server incarnation ended, as far as the trace shows. Only
// endStopped and endTorn explain a dump that never ran.
type end int

const (
	endUp      end = iota // SERVER up and no exit line: up at the cutoff/stop
	endExited             // exit 0 or 137 (a kill, a power loss, the host's stop)
	endFailed             // a restart failure: its own violation
	endStopped            // a fail-stop excused on an injected disk error
	endTorn               // open-teardown-panic
)

// last is a server node's latest observed state up to dumpCutoff (or the end
// of the trace when unbounded). A later incarnation replaces it only on its
// SERVER up line (ready to serve, after pebble.Open and Listen) or on its
// exit, so a spawned incarnation still in Open does not clear an earlier
// fail-stop or teardown, and nothing of an earlier incarnation carries over.
type last struct {
	inc int // the incarnation number, the <inc> of "n<node>.<inc>"
	end end // state of inc; endUp = SERVER up with no exit line
}

// dumpCutoff is the earliest virtual time (ns) at which the client gave up on
// the dump or finished without one: the earliest of "CLIENT dump FAILED", a
// HarnessScope "dump-failed" ack, and "CLIENT DONE". A server exit at or after
// this instant cannot explain why the dump failed (matching
// checker/dumpfailed.go's strict at < dump.At), and a "SERVER up" line at this
// instant counts as up (its at <= dump.At). ok is false when none of those
// lines appear (e.g. a run cut short before the dump phase).
func dumpCutoff(trace []byte) (at int64, ok bool) {
	update := func(t int64) {
		if !ok || t < at {
			at, ok = t, true
		}
	}
	for _, line := range strings.Split(string(trace), "\n") {
		m := lineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		body, hasBody := strings.CutPrefix(m[4], "| ")
		if !hasBody {
			continue
		}
		if failRE.MatchString(body) || doneRE.MatchString(body) {
			update(nsAt(m[1]))
		}
	}
	evs, _ := checker.ParseEvents(trace)
	for _, e := range evs {
		if e.Kind == "ack" && e.Get("scope") == checker.HarnessScope && e.Get("id") == "dump-failed" {
			update(int64(e.At))
		}
	}
	return at, ok
}

// serverExits judges every exit line in trace order (excused fail-stops are
// counted in r.Stats, the rest go to bad) and computes each server node's
// state at dumpCutoff (from SERVER up lines at or before dumpCutoff and exit
// lines strictly before it when bounded, or all SERVER up and exit lines when
// unbounded; the kit's tie, so a ready line at the cutoff's own instant is up):
// endTorn if one node's incarnation at the cutoff ended in
// open-teardown-panic, else endStopped if one node's fail-stopped, else endUp
// (its state explains no missing dump).
// backed has "n<node>.<inc>/<cause>" for every server exit that was an
// excused fail-stop on an injected fault of that cause, or an
// open-teardown-panic after a FAILSTOP that named one in time: the
// incarnations whose restart-failed ack of that cause the trace backs.
func (r *Report) serverExits(trace []byte, cfg Config, bad func(string, ...any)) (unread end, backed map[string]bool) {
	stops := failStops(trace, cfg.Servers)
	cutoff, bounded := dumpCutoff(trace)
	backed = map[string]bool{}
	lasts := map[int]last{} // per server node, from SERVER up lines at or before cutoff and exit lines strictly before it when bounded; absent = no such line
	for _, line := range strings.Split(string(trace), "\n") {
		m := lineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		at, rest := m[1], m[4]
		// An exit line counts only strictly before the cutoff (the kit's
		// serverNotDown: an exit at the ack's instant is not down); a SERVER up
		// line counts at the cutoff's own instant too (the kit's "a ready line
		// at the ack's instant is up"), so a tie fails closed as in the kit.
		before := !bounded || nsAt(at) < cutoff
		byCutoff := !bounded || nsAt(at) <= cutoff
		node, _ := strconv.Atoi(m[2])
		inc, _ := strconv.Atoi(m[3])
		l, seen := lasts[node]
		if strings.HasPrefix(rest, serverUpLine) {
			if byCutoff && node < cfg.Servers && (!seen || inc > l.inc) {
				lasts[node] = last{inc: inc, end: endUp}
			}
			continue
		}
		em := exitRE.FindStringSubmatch(rest)
		if em == nil {
			continue
		}
		code, who := em[1], "n"+m[2]+"."+m[3]
		e := endExited
		switch v := stops[who]; {
		case code == "0" || code == "137":
		case node >= cfg.Servers:
			bad("client crash: %s exited with status %s at %ss (harness)", who, code, at)
		case v.class == openTeardownPanic && code == v.code:
			bad("open-teardown-panic: %s panicked at %ss inside pebble.Open, or after its open path named an injected disk error, raised at %s with panic text %q (an Open that fails must return its error, not panic)", who, at, cmp.Or(v.site, "an unread frame"), v.text)
			e = endTorn
			if v.named != "" {
				backed[who+"/"+v.named] = true
			}
		case v.class == "" && v.cause != "" && code == v.code:
			backed[who+"/"+v.cause] = true
			r.Stats.FailStops++
			if v.gap >= 0 {
				r.Stats.StopGaps = append(r.Stats.StopGaps, time.Duration(v.gap))
			}
			e = endStopped
		default:
			bad("restart failure: %s exited with status %s at %ss", who, code, at)
			e = endFailed
		}
		if before && node < cfg.Servers && (!seen || inc >= l.inc) {
			lasts[node] = last{inc: inc, end: e}
		}
	}
	unread = endUp
	for n := 0; n < cfg.Servers; n++ {
		if e := lasts[n].end; e == endTorn || (e == endStopped && unread != endTorn) {
			unread = e
		}
	}
	return unread, backed
}

// unbackedAcks is the set of harness "restart-failed-<cause>" ack ids that
// some incarnation sent without a backed fail-stop on an injected <cause>
// (serverExits' backed).
func unbackedAcks(trace []byte, backed map[string]bool) map[string]bool {
	evs, _ := checker.ParseEvents(trace)
	out := map[string]bool{}
	for _, e := range evs {
		id := e.Get("id")
		cause, ok := strings.CutPrefix(id, checker.RestartFailedPrefix)
		if ok && e.Kind == "ack" && e.Get("scope") == checker.HarnessScope && !backed[e.Who()+"/"+cause] {
			out[id] = true
		}
	}
	return out
}

// harnessAckExplained reports whether the kit's violation v is an unmatched
// harness ack that the run's ending explains, so Check may move it to the
// unread warning or the vacuous verdict. It is the kit's rule for these acks
// (AckHasEffect: only a backed restart-failed ack is excused; an unbacked one
// is an ordinary unmatched ack and excuses nothing), with pebble's backing,
// which knows the errno and its exit-2 paths (serverExits' backed):
//   - "dump-failed" when stopped: a server node's state at dumpCutoff is
//     fail-stopped or died in Open's teardown (strictly before the dump
//     failed, with no later incarnation reaching SERVER up at or before it:
//     the unread warning's condition);
//   - "restart-failed-<cause>" when no incarnation sent it unbacked
//     (unbackedAcks).
//
// excusedAckRE admits no other id; anything else is not explained. The kit's
// "store unreadable" lines (checker SPEC.md invariant 25) follow the
// "dump-failed" violation and go with it: explained exactly when it is.
func harnessAckExplained(v string, unbacked map[string]bool, stopped bool) bool {
	m := excusedAckRE.FindStringSubmatch(v)
	switch {
	case strings.HasPrefix(v, "store unreadable: "):
		return stopped
	case m == nil:
		return false
	case m[1] == "dump-failed":
		return stopped
	}
	return !unbacked[m[1]]
}

// Check runs every check on a trace.
func Check(trace []byte, cfg Config) *Report {
	if cfg.Servers == 0 {
		cfg.Servers = 1
	}
	r := &Report{}
	r.Kit = checker.CheckKit(trace, checker.KitConfig{})
	// The kit (#376) reads every "restart-failed-<cause>" ack as "the store
	// was never read back". In this guest the dump closes the ack with an
	// effect of the same id once it read the store back; that warning is
	// then false and is dropped. Without the dump or the effect it stays.
	dumped := dumpRE.Match(trace)
	for _, w := range r.Kit.Warnings {
		if m := kitRestartWarnRE.FindStringSubmatch(w); m != nil && dumped && bytes.Contains(trace, []byte(" | EV effect scope=harness id="+m[1]+"\n")) {
			continue
		}
		r.Warnings = append(r.Warnings, w)
	}
	r.Stats.Effects = bytes.Count(trace, pebbleEffect)
	r.Stats.Flushes = bytes.Count(trace, flushLine)
	r.Stats.Compactions = bytes.Count(trace, compactLine)
	r.Stats.WALs = bytes.Count(trace, walLine)
	r.Stats.RecycledWALs = bytes.Count(trace, walRecycled)
	var own []checker.Violation
	bad := func(f string, a ...any) { own = append(own, checker.Violationsf(f, a...)) }

	if m := doneRE.FindSubmatch(trace); m != nil {
		r.Stats.Done = true
		r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
		r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		r.Stats.Gets, _ = strconv.Atoi(string(m[3]))
	}
	r.Stats.AckedSeen = ackedSeen(trace)
	r.Stats.Dumped = dumpRE.Match(trace)
	if m := failRE.FindSubmatch(trace); m != nil {
		r.Stats.DumpFailed = true
		if !r.Stats.Done {
			r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
			r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		}
	}

	unread, backed := r.serverExits(trace, cfg, bad)

	vacuous := true
	switch {
	case !r.Stats.Done && !r.Stats.DumpFailed:
		bad("vacuous run: the client never printed CLIENT DONE (workload did not run to its end)")
	case r.Stats.Acked == 0 && r.Stats.AckedSeen == 0:
		bad("vacuous run: no put was acknowledged")
	default:
		vacuous = false
	}
	acked := max(r.Stats.Acked, r.Stats.AckedSeen)
	// unreadWarn is the warning for a dump that never ran because a server node
	// was fail-stopped or torn at dumpCutoff; "" = none (a missing dump is then
	// harness-incomplete).
	unreadWarn := ""
	if !r.Stats.Dumped && (r.Stats.Done || r.Stats.DumpFailed || r.Stats.AckedSeen > 0) {
		switch unread {
		case endTorn:
			// The open-teardown-panic violation already reports the run; the missing
			// read-back is its consequence, so it is a warning, not a second class.
			unreadWarn = fmt.Sprintf("inconclusive: the last server incarnation died in pebble.Open's teardown (open-teardown-panic) and was not restarted before the dump; durability of the %d acked writes was not observed", acked)
		case endStopped:
			unreadWarn = fmt.Sprintf("inconclusive: the server fail-stopped on an injected disk error and did not come back before the dump; durability of the %d acked writes was not observed", acked)
		default:
			bad("harness-incomplete: the dump never ran (dump failed=%v), so durability of the %d acked writes was not observed; look for the server's FATAL/exit lines or a -stop before the dump",
				r.Stats.DumpFailed, acked)
		}
	}
	// The kit's verdict, less the harness acks the run's ending explains
	// (harnessAckExplained: a dump-failed next to the unread warning, a
	// restart-failed-<cause> only from incarnations whose fail-stop on an
	// injected <cause> is backed). They are moved to the warning or the
	// vacuous verdict, so they are dropped only when one of the two is given.
	// Any other unmatched ack (an unbacked restart-failed, dump-undecided, a
	// pebble write) stays, as in the bbolt, badger and nutsdb checkers.
	unbacked := unbackedAcks(trace, backed)
	// The read-before-WAL-sync excuse (linexcuse.go) is decided once, on the
	// first kv-linearizability violation it meets; its warning then replaces
	// every one of them, or none.
	var linWarn string
	linTried := false
	for _, v := range r.Kit.Violations {
		if (unreadWarn != "" || vacuous) && harnessAckExplained(v.Text(), unbacked, unreadWarn != "") {
			continue
		}
		if v.Class() == "kv linearizability" {
			if !linTried {
				linTried = true
				linWarn = readBeforeSyncExcuse(trace, cfg)
			}
			if linWarn != "" {
				continue // dropped from the history; the warning names the cause
			}
		}
		r.Violations = append(r.Violations, v)
	}
	if linWarn != "" {
		r.Warnings = append(r.Warnings, linWarn)
	}
	if unreadWarn != "" {
		r.Warnings = append(r.Warnings, unreadWarn)
	}
	if r.Stats.Done && r.Stats.Acked != r.Stats.AckedSeen {
		bad("harness-incomplete: the client reports %d acked writes but the trace records %d", r.Stats.Acked, r.Stats.AckedSeen)
	}
	if got := bytes.Count(trace, pebbleAck); r.Stats.Dumped && got != acked {
		bad("harness-incomplete: the dump ran but %d of the %d acked writes were released as acks", got, acked)
	}
	if i := bytes.Index(trace, batchTorn); i >= 0 {
		line := trace[i+len(batchTorn):]
		if j := bytes.IndexByte(line, '\n'); j >= 0 {
			line = line[:j]
		}
		bad("batch-atomicity: the dump found part of a two-op batch (%d torn), first: %s", bytes.Count(trace, batchTorn), line)
	}
	r.Violations = append(r.Violations, own...)
	return r
}
