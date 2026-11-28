package checker

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/disk"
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
// every one ("n0.2"); final has those that are also the last incarnation of
// their node in the trace. The ack excuses only that incarnation's own exit
// (acked), and the missing dump only while no later incarnation of the node
// exists (final): a later one has to be judged on its own.
func RestartFailedIncarnations(trace []byte) (acked, final map[string]bool) {
	evs, _ := ParseEvents(trace)
	return restartFailedSets(restartFailedAcks(evs), lastIncarnations(trace))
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
// an `exit 1`, a `| FATAL ` or `| FAILSTOP ` guest line and a host disk line
// that returned an error (disk.IsErrorTrace: EIO, ENOSPC, EROFS or a
// pending-EIO fsync; not a LOST fsync, which reported success, nor any other
// `disk:` text), all at the exit's instant. A restart-failed ack alone is the
// guest's word; only a backed one is excused. The errno is diskErrno of the
// disk lines at the backing instants, sorted and "+"-joined when they differ
// ("EIO+ENOSPC"), so a failure carries one errno alone only when every one
// of its injected errors had it. An incarnation that is not backed is
// absent. An adapter check that knows its guest adds legs on top (the badger
// check's restartBacking requires `disk: EIO` and an `input/output error`
// FATAL).
func restartBacked(trace []byte) map[string]string {
	out := map[string]string{}
	for who, l := range startupLegs(trace) {
		errnos := map[string]bool{}
		for at := range l.exit {
			if l.backedAt(at) {
				for e := range l.disk[at] {
					errnos[e] = true
				}
			}
		}
		if len(errnos) > 0 {
			out[who] = strings.Join(slices.Sorted(maps.Keys(errnos)), "+")
		}
	}
	return out
}

// legs are one incarnation's trace lines that can back a startup failure, by
// instant (the trace time text): restartBacked's three legs.
type legs struct {
	exit  map[string]bool            // instants of an `exit 1` line
	fatal map[string]bool            // instants of a FATAL or FAILSTOP guest line
	disk  map[string]map[string]bool // per instant, the errnos of the host disk lines that returned an error (disk.IsErrorTrace)
}

// backedAt reports whether the incarnation's `exit 1`, a FATAL or FAILSTOP
// line and an injected disk error are all at the instant at (restartBacked).
// A nil l (an incarnation with no line in the trace) backs nothing.
func (l *legs) backedAt(at string) bool {
	return l != nil && l.exit[at] && l.fatal[at] && len(l.disk[at]) > 0
}

// startupLegs is the legs of each node.incarnation ("n0.2") in the trace.
func startupLegs(trace []byte) map[string]*legs {
	by := map[string]*legs{}
	for _, m := range lineRE.FindAllSubmatch(trace, -1) {
		who, at, text := "n"+string(m[2])+"."+string(m[3]), string(m[1]), string(m[4])
		l := by[who]
		if l == nil {
			l = &legs{map[string]bool{}, map[string]bool{}, map[string]map[string]bool{}}
			by[who] = l
		}
		switch {
		case text == "exit 1":
			l.exit[at] = true
		case strings.HasPrefix(text, "| FATAL "), strings.HasPrefix(text, "| FAILSTOP "):
			l.fatal[at] = true
		case disk.IsErrorTrace(text):
			if l.disk[at] == nil {
				l.disk[at] = map[string]bool{}
			}
			l.disk[at][diskErrno(text)] = true
		}
	}
	return by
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
