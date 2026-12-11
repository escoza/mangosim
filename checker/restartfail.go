package checker

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
)

const (
	// restartDiskWindow is the maximum virtual time a startup failure's exit 1
	// (or RETRY line) may trail its injected disk error, covering post-EIO
	// cleanup syscalls (e.g. nutsdb's BucketManager Truncate rollback) under
	// OpLat > 0 or slow-io (up to 99x scale at OpLat <= 2ms -> <= 297ms) while
	// staying strictly below the guests' 500ms retry sleep. A disk error
	// strictly before the exit backs it only when the exit's FATAL names an
	// injected errno or is a FAILSTOP (legs.errnoAt); at the exit's instant
	// any FATAL or FAILSTOP is enough.
	restartDiskWindow = 300 * time.Millisecond
	// retryCutoffWindow is the maximum virtual time a supervised restart's
	// StopAt or host-kill exit 137 may trail its last backed RETRY line and
	// still count as cut off mid-retry (500ms retry sleep plus slow-io open).
	retryCutoffWindow = 1 * time.Second
	// retryLinePrefix marks a guest startup retry line (badger, nutsdb).
	retryLinePrefix = "| RETRY "
)

// whoRE is the node.incarnation that starts a trace line (a spawn, an exit, a
// guest line or an EV line).
var whoRE = regexp.MustCompile(`(?m)^\d+\.\d{9}\s+n(\d+)\.(\d+)\s`)

// lastIncarnations is, per node, the highest incarnation that appears on any
// trace line. A respawn shows as a spawn line, so a node whose later
// incarnation exited without printing an EV line still counts.
func lastIncarnations(trace []byte) map[int]int {
	last := map[int]int{}
	for _, m := range whoRE.FindAllSubmatch(trace, -1) {
		n, _ := strconv.Atoi(string(m[1]))
		inc, _ := strconv.Atoi(string(m[2]))
		if cur, ok := last[n]; !ok || inc > cur {
			last[n] = inc
		}
	}
	return last
}

// lastNonCutoffIncarnations is lastIncarnations with trailing supervised-restart
// incarnations that were cut off mid-retryEIO (legs.isRetryCutoff) excluded:
// such an incarnation never came up, never failed on its own, and was ended by
// StopAt or a host kill while still retrying injected disk errors, so it does
// not strip final status from an earlier restart-failed incarnation.
func lastNonCutoffIncarnations(trace []byte) map[int]int {
	all := map[int][]int{}
	seen := map[string]bool{}
	for _, m := range whoRE.FindAllSubmatch(trace, -1) {
		who := "n" + string(m[1]) + "." + string(m[2])
		if seen[who] {
			continue
		}
		seen[who] = true
		n, _ := strconv.Atoi(string(m[1]))
		inc, _ := strconv.Atoi(string(m[2]))
		all[n] = append(all[n], inc)
	}
	by, maxT := startupLegsWithMax(trace)
	last := map[int]int{}
	for n, incs := range all {
		slices.Sort(incs)
		top := incs[len(incs)-1]
		for i := len(incs) - 1; i >= 0; i-- {
			who := "n" + strconv.Itoa(n) + "." + strconv.Itoa(incs[i])
			if !by[who].isRetryCutoff(maxT) {
				top = incs[i]
				break
			}
		}
		last[n] = top
	}
	return last
}

// restartFailedAcks are the HarnessScope acks with the RestartFailedPrefix.
func restartFailedAcks(evs []KitEvent) []KitEvent {
	var out []KitEvent
	for _, e := range evs {
		if e.Kind == "ack" && e.Get("scope") == HarnessScope && strings.HasPrefix(e.Get("id"), RestartFailedPrefix) {
			out = append(out, e)
		}
	}
	return out
}

// RestartFailedIncarnations returns the incarnations that named a startup
// failure under an injected disk error with a restart-failed ack: acked has
// every one ("n0.2"); final has those that are also the last non-cutoff
// incarnation of their node in the trace. The ack excuses only that
// incarnation's own exit (acked), and the missing dump only while no later
// incarnation of the node exists outside a trailing mid-retry cutoff (final):
// any other later incarnation has to be judged on its own.
func RestartFailedIncarnations(trace []byte) (acked, final map[string]bool) {
	evs, _ := ParseEvents(trace)
	return restartFailedSets(restartFailedAcks(evs), lastNonCutoffIncarnations(trace))
}

func restartFailedSets(acks []KitEvent, last map[int]int) (acked, final map[string]bool) {
	acked, final = map[string]bool{}, map[string]bool{}
	for _, e := range acks {
		acked[e.Who()] = true
		if e.Inc >= last[e.Node] {
			final[e.Who()] = true
		}
	}
	return acked, final
}

// lineRE is one trace line: time, node.incarnation, text.
var lineRE = regexp.MustCompile(`(?m)^(\d+\.\d{9})\s+n(\d+)\.(\d+)\s+(.*)$`)

// restartBacked maps each node.incarnation ("n0.2") whose trace shows a
// startup failure under an injected disk error to the errno of that error:
// an `exit 1`, a `| FATAL ` or `| FAILSTOP ` guest line at the exit's instant,
// and a host disk line that returned an error (disk.IsErrorTrace: EIO, ENOSPC,
// EROFS or a pending-EIO fsync; not a LOST fsync, which reported success, nor
// any other `disk:` text) at or within restartDiskWindow before the exit (at
// or after spawn, and strictly after any prior `| RETRY ` line). A disk line
// strictly before the exit's instant backs it only when a line at the exit's
// instant names the injected error (legs.errnoAt: a FAILSTOP, or a FATAL whose
// text carriesInjectedErrno): a failure for another reason that lands inside
// the window is the server's own, not the disk's. An
// incarnation that already printed serverUpLine ("| SERVER up ") or has any
// unbacked non-0/137 exit is never backed. A restart-failed ack alone is the
// guest's word; only a backed one is excused. The errno is diskErrno of the
// backing disk lines, sorted and "+"-joined when they differ ("EIO+ENOSPC"),
// so a failure carries one errno alone only when every one of its injected
// errors had it. An incarnation that is not backed is absent. An adapter check
// that knows its guest adds legs on top (the badger and nutsdb checks require
// their errnos and matching FATAL text).
func restartBacked(trace []byte) map[string]string {
	out := map[string]string{}
	for who, l := range startupLegs(trace) {
		if l.hasUnbackedExit() {
			continue
		}
		errnos := map[string]bool{}
		for at := range l.exit1 {
			if l.served && !l.failstop[at] {
				continue
			}
			for e := range l.diskErrnosAt(at) {
				errnos[e] = true
			}
		}
		if len(errnos) > 0 {
			out[who] = strings.Join(slices.Sorted(maps.Keys(errnos)), "+")
		}
	}
	return out
}

// diskErrLine is one host injected disk-error trace line of an incarnation.
type diskErrLine struct {
	at    string        // trace timestamp text
	t     time.Duration // parsed virtual time of at; 0 when !ok
	ok    bool          // true when at parsed cleanly into t
	errno string        // diskErrno of the line ("EIO", "ENOSPC", "EROFS")
}

// exitRec is one host exit line of an incarnation.
type exitRec struct {
	at   string        // trace timestamp text
	t    time.Duration // parsed virtual time of at; 0 when !ok
	ok   bool          // true when at parsed cleanly into t
	code string        // exit status text ("0", "1", "2", "137", ...)
}

// legs are one incarnation's trace lines that back (or disqualify) a startup
// failure or a cut-off startup retry: restartBacked and isRetryCutoff.
type legs struct {
	hasSpawn bool            // true once a host "spawn" line was seen for this incarnation
	spawnT   time.Duration   // virtual time of the first spawn line; 0 when !hasSpawn
	served   bool            // true when this incarnation printed serverUpLine ("| SERVER up ")
	hasEV    bool            // true when this incarnation printed any "| EV " line
	exits    []exitRec       // all host "exit <code>" lines of this incarnation, in trace order
	exit1    map[string]bool // instants of an `exit 1` line
	fatal    map[string]bool // instants of a FATAL or FAILSTOP guest line
	failstop map[string]bool // instants of a FAILSTOP guest line (pebble's deliberate fail-stop)
	errnoAt  map[string]bool // instants of a FAILSTOP line, or of a FATAL line whose text names an injected errno (carriesInjectedErrno)
	retries  []time.Duration // parsed virtual times of "| RETRY " lines of this incarnation
	kills    map[string]bool // instants of a hostKill line on this incarnation
	disk     []diskErrLine   // host disk.IsErrorTrace lines of this incarnation, in trace order
}

// diskErrnosAt returns the injected disk errnos backing an `exit 1` at instant
// at, or nil when at is not backed: requires an `exit 1` and a FATAL/FAILSTOP
// at the exact instant at, and at least one host disk error at or within
// restartDiskWindow before at (at or after spawn, strictly after any prior
// RETRY line). A disk error at at itself backs with any FATAL; one strictly
// before at backs only when errnoAt[at] holds (a FAILSTOP, or a FATAL naming an
// injected errno), so a failure that names another cause is not excused by an
// earlier injected error the guest got past.
func (l *legs) diskErrnosAt(at string) map[string]bool {
	if l == nil || !l.exit1[at] || !l.fatal[at] {
		return nil
	}
	exitT, ok := traceTime(at)
	if !ok {
		errnos := map[string]bool{}
		for _, d := range l.disk {
			if d.at == at {
				errnos[d.errno] = true
			}
		}
		return errnos
	}
	hasRetry := false
	var lastRetryT time.Duration
	for _, rt := range l.retries {
		if rt <= exitT && (!hasRetry || rt > lastRetryT) {
			hasRetry, lastRetryT = true, rt
		}
	}
	errnos := map[string]bool{}
	for _, d := range l.disk {
		if !d.ok || d.t > exitT || exitT-d.t > restartDiskWindow {
			continue
		}
		if l.hasSpawn && d.t < l.spawnT {
			continue
		}
		if hasRetry && d.t <= lastRetryT {
			continue
		}
		if d.t < exitT && !l.errnoAt[at] {
			continue
		}
		errnos[d.errno] = true
	}
	return errnos
}

// backedAt reports whether the incarnation's `exit 1`, a FATAL or FAILSTOP
// line at at, and a backing injected disk error hold (restartBacked): one at
// at, or one within restartDiskWindow before it when errnoAt[at] holds
// (diskErrnosAt, the one place the rule lives).
// A nil l (an incarnation with no line in the trace) backs nothing.
func (l *legs) backedAt(at string) bool {
	return len(l.diskErrnosAt(at)) > 0
}

// hasUnbackedExit reports whether any exit line of this incarnation has a
// status other than 0 or 137 that is not a single backed exit 1.
func (l *legs) hasUnbackedExit() bool {
	exit1s := 0
	for _, e := range l.exits {
		if e.code == "0" || e.code == "137" {
			continue
		}
		if e.code != "1" || !l.backedAt(e.at) {
			return true
		}
		exit1s++
	}
	return exit1s > 1
}

// isRetryCutoff reports whether this incarnation was still retrying startup
// under injected disk errors when StopAt (maxTraceT) or a host kill ended it
// with exit 137. The trace has to show the whole startup as one unbroken
// retry chain, so that a startup that hung (a liveness bug) is never read as
// cut off, even when a disk error lands just before StopAt: a spawn line; no
// serverUpLine, FATAL/FAILSTOP or EV line; only exit 137 lines, the last at
// maxTraceT or at a host kill's instant; each gap of the chain (spawn, every
// RETRY line in time order, the exit) at most retryCutoffWindow; every RETRY
// line backed by a host disk error at or within restartDiskWindow before it
// (at or after spawn, strictly after the previous RETRY); and, with no RETRY
// line, a host disk error at or within restartDiskWindow before the exit (at
// or after spawn).
func (l *legs) isRetryCutoff(maxTraceT time.Duration) bool {
	if l == nil || !l.hasSpawn || l.served || l.hasEV || len(l.fatal) > 0 || len(l.exits) == 0 {
		return false
	}
	var exit137 exitRec
	for _, e := range l.exits {
		if e.code != "137" || !e.ok {
			return false
		}
		exit137 = e
	}
	if !l.kills[exit137.at] && exit137.t < maxTraceT {
		return false
	}
	prev, afterRetry := l.spawnT, false
	for _, rt := range slices.Sorted(slices.Values(l.retries)) {
		if rt > exit137.t || rt-prev > retryCutoffWindow || !l.diskErrIn(prev, afterRetry, rt) {
			return false
		}
		prev, afterRetry = rt, true
	}
	if exit137.t-prev > retryCutoffWindow {
		return false
	}
	return afterRetry || l.diskErrIn(prev, false, exit137.t)
}

// diskErrIn reports whether a parsed host disk error of this incarnation lies
// at or within restartDiskWindow before end and after from (strictly after
// when strict, at or after otherwise).
func (l *legs) diskErrIn(from time.Duration, strict bool, end time.Duration) bool {
	for _, d := range l.disk {
		if d.ok && d.t <= end && end-d.t <= restartDiskWindow && d.t >= from && (!strict || d.t > from) {
			return true
		}
	}
	return false
}

// startupLegs is the legs of each node.incarnation ("n0.2") in the trace.
func startupLegs(trace []byte) map[string]*legs {
	by, _ := startupLegsWithMax(trace)
	return by
}

// startupLegsWithMax parses every node.incarnation's legs and the trace's
// maximum parsed timestamp (StopAt on a full run).
func startupLegsWithMax(trace []byte) (map[string]*legs, time.Duration) {
	by := map[string]*legs{}
	var maxT time.Duration
	for _, line := range strings.Split(string(trace), "\n") {
		if sp := strings.IndexByte(line, ' '); sp > 0 {
			if t, ok := traceTime(line[:sp]); ok && t > maxT {
				maxT = t
			}
		}
		m := lineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		who, at, text := "n"+m[2]+"."+m[3], m[1], m[4]
		l := by[who]
		if l == nil {
			l = &legs{exit1: map[string]bool{}, fatal: map[string]bool{}, failstop: map[string]bool{}, errnoAt: map[string]bool{}, kills: map[string]bool{}}
			by[who] = l
		}
		t, ok := traceTime(at)
		switch {
		case text == "spawn":
			if !l.hasSpawn && ok {
				l.hasSpawn, l.spawnT = true, t
			}
		case strings.HasPrefix(text, serverUpLine):
			l.served = true
		case strings.HasPrefix(text, "| EV "):
			l.hasEV = true
		case strings.HasPrefix(text, retryLinePrefix):
			if ok {
				l.retries = append(l.retries, t)
			}
		case hostKill(text):
			l.kills[at] = true
		case strings.HasPrefix(text, "exit "):
			code := strings.TrimPrefix(text, "exit ")
			l.exits = append(l.exits, exitRec{at: at, t: t, ok: ok, code: code})
			if code == "1" {
				l.exit1[at] = true
			}
		case strings.HasPrefix(text, "| FAILSTOP "):
			l.fatal[at] = true
			l.failstop[at] = true
			l.errnoAt[at] = true // pebble prints FAILSTOP only on EIO or ENOSPC
		case strings.HasPrefix(text, "| FATAL "):
			l.fatal[at] = true
			if carriesInjectedErrno(text) {
				l.errnoAt[at] = true
			}
		case disk.IsErrorTrace(text):
			l.disk = append(l.disk, diskErrLine{at: at, t: t, ok: ok, errno: diskErrno(text)})
		}
	}
	return by, maxT
}

// diskErrno is the errno of a host disk line that returned an error
// (disk.IsErrorTrace): its second field ("EIO", "ENOSPC", "EROFS"), or the
// fourth of a pending-EIO fsync ("disk: fsync ino=N EIO (pending errseq)").
func diskErrno(text string) string {
	f := strings.Fields(text)
	if f[1] == "fsync" {
		return f[3]
	}
	return f[1]
}
