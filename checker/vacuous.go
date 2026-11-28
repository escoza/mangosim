package checker

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// UsageExit is the exit code of a Go program whose flags did not parse (the
// flag package's ExitOnError) and of an unrecovered panic. A node that
// exits with it before the first client op never ran the workload.
const UsageExit = 2

// VacuousNoOps is the vacuous reason of a run whose clients completed no op
// of any kind (Report.ClientOps == 0).
const VacuousNoOps = "vacuous: the client completed 0 ops of any kind (raft H ops, kit kv.* ops or acks with an outcome), so no check had a workload to judge"

// HarnessScope is the ack scope a harness uses for its own signals (an ack
// with no effect, to force an ack-has-effect violation); kitClientOps does
// not count such an ack as a client op.
const HarnessScope = "harness"

// RestartFailedPrefix starts the id of a HarnessScope ack that a guest emits
// when its server exits at start on an injected disk error (EIO), such as
// "restart-failed-sync". AckHasEffect reports it as a warning (the run is
// inconclusive: the store was never read back), not as ack-without-effect,
// and excuses the client's later unmatched "dump-failed" ack.
const RestartFailedPrefix = "restart-failed-"

// dumpFailedID is the id of the harness ack a client emits when the final
// dump of the store did not return.
const dumpFailedID = "dump-failed"

// kitClientOps counts the client ops that the kit events record as
// completed: a kv op (a well-formed kv.inv, the first with its id, whose id
// later gets kv.ok, kv.fail or kv.info) and an ack outside HarnessScope.
// Server-side kinds (effect, state, lease.*, fence.accept) and kinds outside
// the kit are not client ops. first is the virtual ns of the earliest
// counted op's invocation (its kv.inv, or the ack); math.MaxInt64 when n is 0.
func kitClientOps(evs []KitEvent) (n int, first int64) {
	first = math.MaxInt64
	calls := map[string]int64{} // kv.inv id -> call ns, until its outcome
	seen := map[string]bool{}   // kv.inv ids invoked so far
	for _, e := range evs {
		switch e.Kind {
		case "kv.inv":
			id, op := e.Get("id"), e.Get("op")
			if id != "" && !seen[id] && (op == "put" || op == "get") {
				calls[id] = int64(e.At)
			}
			seen[id] = true
		case "kv.ok", "kv.fail", "kv.info":
			if call, ok := calls[e.Get("id")]; ok {
				delete(calls, e.Get("id"))
				n, first = n+1, min(first, call)
			}
		case "ack":
			if e.Get("scope") != HarnessScope {
				n, first = n+1, min(first, int64(e.At))
			}
		}
	}
	return n, first
}

// vacuousReasons says why a run exercised no workload, so that a clean
// verdict on it would be no evidence: its clients completed no op of any
// kind (ops == 0: Report.ClientOps), or a node exited with UsageExit at or before the first op's invocation
// (firstCall, virtual ns), as a guest given a flag it does not define does.
// A node that exits 2 after the first op (a panic under a fault) is a
// finding for the other rules, not a vacuous run, and so is an exit 2 that
// an injected disk error on the same incarnation already preceded at or
// before its time (diskFaultFirst: a fault whose error the call saw — a
// lost fsync reports success and cannot be the cause): a store that fails
// its first write panics at boot (bbolt's "failed to save current term"),
// which is a fail-stop, not a usage error, and the run stays judged. Host
// exit lines are "<t> n<N>.<inc> exit <code>", without the " | " of guest
// output, so a guest cannot print one. Empty when the run had a workload.
func vacuousReasons(tr []byte, ops int, firstCall int64) []string {
	var out []string
	if ops == 0 {
		out = append(out, VacuousNoOps)
		firstCall = math.MaxInt64
	}
	diskFault := diskFaultFirst(tr)
	for _, line := range strings.Split(string(tr), "\n") {
		f := strings.Fields(line)
		if len(f) != 4 || f[2] != "exit" || f[3] != strconv.Itoa(UsageExit) || reWho.FindStringSubmatch(f[1]) == nil {
			continue
		}
		// An exit time that does not parse cannot show the exit came after
		// the first op: it counts as before (the run stays vacuous, never
		// passes on a malformed field), and the reason quotes it raw.
		t, ok := trace.ParseTime(f[0])
		if ok && t > firstCall {
			continue
		}
		// The fail-stop exemption needs the exit time parsed: an unparseable
		// one cannot show the fault preceded the exit either.
		if ok {
			if d, hit := diskFault[f[1]]; hit && d <= t {
				continue
			}
		}
		when := f[0]
		if ok {
			when = time.Duration(t).String()
		}
		out = append(out, fmt.Sprintf("vacuous: %s exited %d at %v, before the first client op (a usage or flag error, or a startup panic: see its output)",
			f[1], UsageExit, when))
	}
	return out
}

// diskFaultFirst returns, per incarnation ("n<N>.<inc>" as the trace prints
// it), the earliest virtual ns of an injected disk-error host line
// ("<t> nN.i  disk: ..."): the allowlist disk.IsErrorTrace (every
// disk.FaultTraceFormats entry but a lost fsync, which reports success to
// the guest and so cannot have failed the call that panicked it), the same
// one checker.restartfail reads. Guest output cannot fake one (its lines
// carry " | " before any text), and a fault line whose time does not parse
// is not kept: it cannot show it preceded an exit.
func diskFaultFirst(tr []byte) map[string]int64 {
	first := map[string]int64{}
	for _, line := range strings.Split(string(tr), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || reWho.FindStringSubmatch(f[1]) == nil || !disk.IsErrorTrace(strings.Join(f[2:], " ")) {
			continue
		}
		t, ok := trace.ParseTime(f[0])
		if !ok {
			continue
		}
		if old, seen := first[f[1]]; !seen || t < old {
			first[f[1]] = t
		}
	}
	return first
}
