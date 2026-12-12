package check

import (
	"regexp"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/trace"
)

// ---- trace line regexes and parse helpers ----

// killAfterAlt is killRE's alternation of the deferred kills' death lines
// after their "KILL" (trace.KillAfter: " \(after fsync\)| \(after disk
// op\)"), each quoted, with a leading "|" for the power-loss branch before
// it. It draws nothing.
func killAfterAlt() string {
	var b strings.Builder
	for _, m := range trace.KillAfter {
		b.WriteString("|" + regexp.QuoteMeta(strings.TrimPrefix(m, "KILL")))
	}
	return b.String()
}

var (
	exitRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+exit (\d+)$`)
	doneRE = regexp.MustCompile(`CLIENT DONE puts (\d+) acked (\d+) recv (\d+) dups (\d+) other (\d+)`)
	dumpRE = regexp.MustCompile(`CLIENT dump drained `)
	failRE = regexp.MustCompile(`CLIENT dump FAILED puts (\d+) acked (\d+)`)
	// The guest's effect and ack lines for a message; the harness scope has its
	// own events (dump-undecided, dump-failed) that are not a message's.
	nsqEffect = []byte(" | EV effect scope=nsq ")
	nsqAck    = []byte(" | EV ack scope=nsq ")
	pubInvRE  = regexp.MustCompile(`(?m) \| EV pub\.inv id=(\S+)`)
	pubOKRE   = regexp.MustCompile(`(?m) \| EV pub\.ok id=(\S+)`)
	// The same pub.inv line with its time. Groups: time, op id.
	pubInvAtRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n\d+\.\d+\s+\| EV pub\.inv id=(\S+)`)
	// nsqd's own log line when the channel's disk queue refused a message with
	// an IO error: the topic had handed the message on and it is gone. An
	// injected EIO and a full disk's ENOSPC both land here. Groups: time, node,
	// incarnation, nsqd's message id, the errno text.
	putDropRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd .*failed to put msg\((\w+)\) to channel\(\S+\) - .*(input/output error|no space left on device)`)
	// The guest's consume window: from its start line to its decision line.
	// The stuck state line (dumpStuckRE) is a decision line too: it closes the
	// window the put-drop excuse reads. Groups: time, node, acked count.
	dumpStartRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| CLIENT dump start acked (\d+)$`)
	// The dump outcomes: every outcome the guest can decide, and the ones
	// other than stuck, both built from one list so they cannot drift.
	dumpDecideRE = dumpOutcomeRE("drained", "timeout", "failed", "stuck")
	dumpEndRE    = dumpOutcomeRE("drained", "timeout", "failed")
	// The guest's stuck-depth decision, well formed: the backlog that held and
	// the messages still missing. Groups: time, node, depth, missing.
	dumpStuckRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| CLIENT dump stuck depth=(\d+) missing=(\d+)$`)
	// Any stuck state line, well formed or not: a line that starts a stuck
	// decision but does not match dumpStuckRE is malformed, and fails closed.
	// Groups: time, node.
	dumpStuckAnyRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| CLIENT dump stuck`)
	// The client's last line: a stuck line after it is out of place. Groups:
	// time, node.
	clientEndRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| CLIENT DONE `)
	// One delivered message: nsqd's id and the body (the guest's op id, quoted
	// by mangosim.Event while it holds non-printable bytes, as a torn record's
	// zero fill does). Groups: time, nsqd's id, the body as printed.
	recvRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n\d+\.\d+\s+\| EV recv nid=(\S+) id=(.*)$`)
	// nsqd starting a disk queue whose metadata read failed with an IO error:
	// go-diskqueue logs it and starts the queue empty. Groups: time, node,
	// queue name.
	metaEIORE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| nsqd ERROR: DISKQUEUE\((\S+)\) failed to retrieveMetaData - .*input/output error`)
	// nsqd starting a disk queue whose metadata file does not parse
	// (go-diskqueue v1.1.0 retrieveMetaData: fmt.Fscanf over the renamed
	// <queue>.diskqueue.meta.dat, whose pages a power loss dropped after the
	// failed fsync of its temp file): the three errors Fscanf returns on a
	// token that is no integer, on a file cut short and on an empty one. Any
	// other reason is not this shape (fail closed). Groups: time, node,
	// queue name.
	metaTornRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| nsqd ERROR: DISKQUEUE\((\S+)\) failed to retrieveMetaData - (?:expected integer|unexpected EOF|EOF)$`)
	// The host's trace of an injected EIO on a read (host/fs.go fileRead's
	// derr): the fault the guest's read syscall hit, with the inode and the
	// offset of the first faulting byte, logged before the error the guest
	// then prints. Groups: time, node, incarnation, inode, offset.
	eioReadRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+disk: EIO read ino=(\d+) off=(\d+)(?: path=((?:"(?:[^"\\]|\\.)*"|[^\s"]+)))?$`)
	// go-diskqueue's ioLoop failing to read a record of a queue's data file
	// (diskqueue.go readOne): the read returned an input/output error, and
	// handleReadError then abandons the file. Groups: time, node,
	// incarnation, queue name, read position, the file's path as logged.
	readErrRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd ERROR: DISKQUEUE\((\S+)\) reading at (\d+) of (\S+) - read \S+: input/output error$`)
	// handleReadError after such a read: it renames the file .bad and jumps
	// to the next, so what the file still held is lost. Groups: time, node,
	// incarnation, queue name, the bad file's path as logged (the abandoned
	// file's path plus ".bad").
	readJumpRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd WARNING: DISKQUEUE\((\S+)\) jump to next file and saving bad file as (\S+)$`)
	// The host's trace of an injected EIO on a fsync (host/fs.go fsync,
	// disk.TraceEIO with op "fsync ino=N"), logged before the error the
	// guest then prints. Groups: time, node, incarnation.
	eioFsyncRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+disk: EIO fsync ino=\d+(?: path=((?:"(?:[^"\\]|\\.)*"|[^\s"]+)))?$`)
	// go-diskqueue's sync of its write file failing (diskqueue.go sync,
	// logged by writeOne and ioLoop as "failed to sync - <err>"): os.File.Sync's
	// error spells the op "sync" and the data file's path. The metadata file's
	// errors read "open", "write" or "rename" (its own Sync error is
	// dropped), so the "sync" op names a data file. Groups: time, node,
	// incarnation, queue name, the file's path as logged.
	syncErrRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd ERROR: DISKQUEUE\((\S+)\) failed to sync - sync (\S+): input/output error$`)
	// readOne reading a zero message size (diskqueue.go readOne: a size
	// outside [minMsgSize, maxMsgSize]; zero is what a hole of lost pages
	// reads as), after which handleReadError abandons the file. Groups: time,
	// node, incarnation, queue name, read position, the file's path as logged.
	readZeroRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd ERROR: DISKQUEUE\((\S+)\) reading at (\d+) of (\S+) - invalid message read size \(0\)$`)
	// checkTailCorruption once the queue's reader reaches its writer ("data
	// loss, resetting 0..."): the whole queue depth at that moment. It bounds
	// from above what the queue's read errors dropped — not an exact count: it
	// also counts written-but-never-acked records and depth an earlier power
	// loss cut, and in a multi-file queue it is logged at the jump that reaches
	// the writer, after every earlier read error of that queue, or not at all
	// (diskqueue.go 539-558, 597). Groups: time, node, incarnation, queue
	// name, depth.
	readDepthRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd ERROR: DISKQUEUE\((\S+)\) positive depth at tail \((\d+)\), data loss, resetting 0\.\.\.$`)
	// go-diskqueue on a restart whose metadata write position is behind the
	// file's size: it skips to a new file and the reader salvages the old one.
	// Groups: time, node, incarnation, queue name, the file's path as logged,
	// write position, file size.
	skipRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd WARNING: DISKQUEUE\((\S+)\) (\S+) metadata writePos (\d+) < file size of (\d+), skipping to new file`)
	// go-diskqueue's writer opening one of a queue's data files (diskqueue.go
	// writeOne: every open logs the file — the first write after every
	// (re)start, and every roll). These lines are the queue's write-file
	// timeline on the node: the file each acked message went into. Groups:
	// time, node, incarnation, queue name, the file's path as logged.
	writeOpenRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+\| nsqd INFO: DISKQUEUE\((\S+)\): writeOne\(\) opened (\S+)$`)
	// nsqd creating the guest's channel, which the consume phase subscribes
	// (the guest has no channel before it). Groups: time, node.
	newChanRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| nsqd INFO: TOPIC\(t\): new channel\(ch\)`)
	// The host's step of a node's clocks (host/faults.go): the realtime offset
	// it adds is the node's (host realOff), kept across restarts. Groups: time,
	// node.
	clockStepRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+CLOCK STEP `)
	// The host's kill of a process: a plain kill (SIGKILL), a power loss, or a
	// power loss on an already-down process (host/sim.go kill's dead path,
	// which crashes the disk whatever the process state). Groups: time, node,
	// incarnation.
	// killRE: a kill takes effect at "KILL", "KILL (power loss...)", or, for
	// a kill that found the process in a disk latency wait, at its death
	// line, one of trace.KillAfter (host/sim.go dieKilled; killAfterAlt);
	// its trace.KillDeferred line at the plan instant does not match: the
	// process is still up then.
	killRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+KILL( \(power loss(?:, process down)?\)` + killAfterAlt() + `)?$`)
	// The host's start of a process (host/sim.go spawn). Groups: time, node.
	spawnRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+spawn$`)
	// One host line, of a node or of the network: time, source ("net" or
	// "nN.N"), text. The guest's own output ("| ...") is not one.
	hostLineRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) (net|sim|n\d+\.\d+)\s+([^|\s].*)$`)
	// The host lines that cannot fail a publish attempt or delay its ok past
	// netBound, whole, by source (quietWindow): a segment or SYN arrival, a
	// segment or SYN dropped once and resent after RTO (latencyOp; netBound
	// counts the RTO), a dial and its refusal, an accept, a listen, a slow
	// disk (it delays an fsync, it fails nothing) and a clock step
	// (steppedSince judges a server's).
	quietNetRE = wholeRE(`conn=\d+ (?:deliver \d+B [0-9a-f]+ to n\d+\.\d+|SYN arrived at n\d+:\d+)|drop (?:seg|SYN) n\d+->n\d+ \(retransmit after \S+\)`)
	// A power loss of an already-down process is quiet too: the process is
	// down, so no publish attempt runs on it (one to its port refuses at
	// dial, itself quiet), and the disk crash of a down node fails no
	// attempt; whatever took the process down logged its own loud line.
	quietNodeRE = wholeRE(`dial n\d+:\d+ (?:refused|conn=\d+ fd=\d+ syn@\S+)|accept conn=\d+ fd=\d+|listen n\d+:\d+ fd=\d+|SLOW DISK x\d+ until \S+|CLOCK STEP .*|KILL \(power loss, process down\)`)
	// The pub.ok time of an op id, and the op id that a kit loss names.
	pubOKAtRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n\d+\.\d+\s+\| EV pub\.ok id=(\S+)$`)
	lossIDRE  = regexp.MustCompile(`^ack-without-effect: "([^"]+)" \(scope "nsq"\)`)
	// The guest's publish op id, "c<connection>-<seq>" (guest/main.go loop).
	// Groups: the connection's text, the seq.
	opRE = regexp.MustCompile(`^(c\d+)-(\d+)$`)
	// One trace line: time, node, incarnation, text.
	lineRE = regexp.MustCompile(`(?m)^(\d+\.\d{9})\s+n(\d+)\.(\d+)\s+(.*)$`)
	// The guest's FATAL line when start() failed nsqd's LoadMetadata or
	// PersistMetadata (nsq v1.3.0 nsqd/nsqd.go readOrEmpty, writeSyncFile and
	// the rename) on an injected EIO or a full disk's ENOSPC. Groups: the path
	// the syscall named (a rename's second path), the errno text.
	metaFatalRE = wholeRE(`\| FATAL failed to (?:load|persist) metadata - (?:failed to read metadata from \S+ - )?(?:open|read|write|sync|rename) (?:\S+ )?(/data/\S+): (input/output error|no space left on device)`)
	// The guest's FATAL when the data directory's creation hit the injected
	// EIO, or the full disk's ENOSPC (disk states' spaceErr fails a mkdir):
	// runServer's os.MkdirAll("/data") is the first startup step, before
	// nsqd.New. Groups: the path the syscall named, the errno text.
	mkdirFatalRE = wholeRE(`\| FATAL mkdir (/data): (input/output error|no space left on device)`)
	// The metadata paths an excused startup failure may name: nsqd.dat, its
	// PersistMetadata tmp file, and a disk queue's meta.dat (or its tmp file).
	metaPathRE = wholeRE(`/data/(?:nsqd\.dat|[^/\s]+\.diskqueue\.meta\.dat)(?:\.\d+\.tmp)?`)
	// nsqd's topic message-id generator stops on a clock that went backwards
	// (host clock step); a PUB then blocks and the workload cannot finish.
	guidRE = regexp.MustCompile(`failed to create guid - time has gone backwards`)
)

const (
	nsqLossPrefix = "ack-without-effect:"
	// mkdirEIO is the host's trace text, whole, of the injected EIO on the
	// data directory's creation, the one op mkdirFatalRE's step fails on
	// ("data" is the guest's spelling of /data at the wasi edge).
	mkdirEIO = "disk: EIO mkdir data"
	// mkdirENOSPC is the full disk's form of mkdirEIO: the host's trace text
	// of the ENOSPC on the data directory's creation (a mkdir always can take
	// ENOSPC on a full disk: disk states' spaceErr passes Mkdir true).
	mkdirENOSPC = "disk: ENOSPC mkdir data"
	// eioText and enospcText are the guest's spellings of the two errnos the
	// ENOSPC arms extend, the texts putDropRE and metaFatalRE capture.
	eioText      = "input/output error"
	enospcText   = "no space left on device"
	undecidedAck = `"dump-undecided" (scope "harness")`
	failedAck    = `"dump-failed" (scope "harness")`
	notDrained   = "harness-incomplete: the consume phase did not drain"
	// consumeUndecided prefixes the warnings of an undecided consume (one
	// inconclusive class in the nsq target's record).
	consumeUndecided = "consume undecided: "
	// consumeStuck prefixes the warnings of a consume that decided "stuck":
	// its own WCLASS, never clean and never "consume undecided".
	consumeStuck = "consume stuck: "
	// startupEIO prefixes the warning of a vacuous run in which no server
	// incarnation outlived an injected startup EIO (startupFailed): its own
	// WCLASS, inconclusive.
	startupEIO = "startup failed on an injected EIO: "
	// noAckedPutAck is the guest's harness ack for a run with no acked publish
	// (guest/main.go, acked == 0): never matched by an effect, so the kit
	// reports it as an ack-without-effect.
	noAckedPutAck = `"no-acked-put" (scope "harness")`
	// vacuousNoAck is Check's violation for an end line with nothing acked.
	vacuousNoAck = "vacuous run: no publish was acknowledged"
)

// dumpOutcomeRE builds a dump decision-line regex over the named outcomes (a
// decision line ends with a space before its detail). dumpDecideRE takes all
// the outcomes the guest can decide, dumpEndRE every one but stuck, so the
// two lists cannot drift apart; the uppercase "CLIENT dump FAILED" accounting
// line that every not-drained outcome also prints matches neither (it has no
// time and node prefix and no lowercase outcome).
func dumpOutcomeRE(outcomes ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.\d+\s+\| CLIENT dump (?:` + strings.Join(outcomes, "|") + `) `)
}

// wholeRE compiles p as a whole-match pattern, ^(?:p)$. The two metadata
// excuse regexes are built through it, so neither anchor can be dropped alone.
func wholeRE(p string) *regexp.Regexp {
	return regexp.MustCompile(`^(?:` + p + `)$`)
}

// secs reads a trace timestamp ("12.216323760") as nanoseconds.
func secs(b []byte) int64 {
	s, ns, _ := strings.Cut(string(b), ".")
	a, _ := strconv.ParseInt(s, 10, 64)
	c, _ := strconv.ParseInt(ns, 10, 64)
	return a*1e9 + c
}

// atoi10 parses b as a base-10 int, 0 when it does not parse (the regexes
// guarantee digits).
func atoi10(b []byte) int {
	n, _ := strconv.Atoi(string(b))
	return n
}
