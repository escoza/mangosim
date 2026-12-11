package checker

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// fsyncEIO is one host fsync EIO line of the trace that names its file: the
// injected `disk: EIO fsync ino=N path=P` (host/fs.go syncDone's derr) or the
// errseq report `disk: fsync ino=N EIO (pending errseq) path=P`
// (disk.TraceFsyncPendingEIO).
type fsyncEIO struct {
	node int           // the node of the line's nN.I prefix
	inc  int           // the incarnation I of that prefix
	at   string        // the line's instant, trace time text
	t    time.Duration // the same instant as a virtual time
	path string        // the file, unquoted (trace.CutPath)
}

// fsyncEIOPath is the path of an fsync EIO line of either form, and false for
// any other text: another op or errno, a line with no path (a trace written
// before the path was traced), or a path that is not one canonical
// trace.FormatPath token ending the line.
func fsyncEIOPath(text string) (string, bool) {
	rest, ok := strings.CutPrefix(text, "disk: EIO fsync ino=")
	tail := " path="
	if !ok {
		if rest, ok = strings.CutPrefix(text, "disk: fsync ino="); !ok {
			return "", false
		}
		tail = " EIO (pending errseq) path="
	}
	i := strings.IndexByte(rest, ' ')
	if i <= 0 || strings.Trim(rest[:i], "0123456789") != "" {
		return "", false
	}
	p, ok := strings.CutPrefix(rest[i:], tail)
	if !ok {
		return "", false
	}
	path, r, ok := trace.CutPath(p)
	if !ok || r != "" {
		return "", false
	}
	return path, true
}

// fsyncEIOMark is the clause ackHasEffect appends to an ack-without-effect
// violation (SPEC.md invariant 26): ", after an fsync EIO on nN.I at Ts
// path=P", naming the latest fsync EIO line (fsyncEIOPath) that
//   - is on a node other than the acking one,
//   - lies strictly before the ack: the first kv.ok of the ack's id on the
//     acking node when there is one and it is earlier than the ack event (a
//     guest that holds its kit acks back until the dump, as badger's does),
//     else the ack event itself,
//   - and whose node shows no later incarnation (any line of an incarnation
//     above the EIO's) at or before that instant: a restart in between
//     replays the store, so the loss is not tied to that EIO.
//
// It returns nil, so nothing is ever appended, unless mode is
// disk.FsyncErrLinux: only the errseq model keeps the failed pages' state
// that the mark is for, and the zero value (posix) and any unknown mode fail
// closed. A HarnessScope ack is never marked. The clause names a file, not a
// cause: which file kinds explain a loss is a knownbug row's choice.
func fsyncEIOMark(tr []byte, evs []KitEvent, mode disk.FsyncErrMode) func(KitEvent) string {
	if mode != disk.FsyncErrLinux {
		return nil
	}
	var eios []fsyncEIO
	firstSeen := map[int]map[int]time.Duration{} // node -> incarnation -> its first line's instant
	for _, m := range lineRE.FindAllStringSubmatch(string(tr), -1) {
		if refusedGuest(m[0]) {
			continue
		}
		t, ok := traceTime(m[1])
		if !ok {
			continue
		}
		node, _ := strconv.Atoi(m[2])
		inc, _ := strconv.Atoi(m[3])
		if firstSeen[node] == nil {
			firstSeen[node] = map[int]time.Duration{}
		}
		if _, seen := firstSeen[node][inc]; !seen {
			firstSeen[node][inc] = t
		}
		if p, ok := fsyncEIOPath(m[4]); ok {
			eios = append(eios, fsyncEIO{node: node, inc: inc, at: m[1], t: t, path: p})
		}
	}
	type okKey struct {
		node int    // the acking node
		id   string // the op id (the event's id key)
	}
	okAt := map[okKey]time.Duration{} // first kv.ok per acking node and op id
	for _, e := range evs {
		k := okKey{e.Node, e.Get("id")}
		if _, seen := okAt[k]; e.Kind == "kv.ok" && k.id != "" && !seen {
			okAt[k] = e.At
		}
	}
	return func(e KitEvent) string {
		if e.Get("scope") == HarnessScope {
			return ""
		}
		at := e.At
		if t, ok := okAt[okKey{e.Node, e.Get("id")}]; ok && t < at {
			at = t
		}
		var last *fsyncEIO
		for i := range eios {
			d := &eios[i]
			if d.node == e.Node || d.t >= at || restartedBy(firstSeen[d.node], d.inc, at) {
				continue
			}
			last = d
		}
		if last == nil {
			return ""
		}
		return fmt.Sprintf(", after an fsync EIO on n%d.%d at %ss path=%s", last.node, last.inc, last.at, trace.FormatPath(last.path))
	}
}

// restartedBy reports whether a node incarnation above inc has a line at or
// before at (first maps each incarnation to its first line's instant).
func restartedBy(first map[int]time.Duration, inc int, at time.Duration) bool {
	for i, t := range first {
		if i > inc && t <= at {
			return true
		}
	}
	return false
}
