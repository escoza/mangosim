package check

// The late leg of the FAILSTOP excuse for a stop that names the failed fsync
// itself (check.go's incarnation.syncStopCause, seed 7978's shape): the host
// stamps the fault line at the fsync's completion (host/fs.go syncInode traces
// after the latency wait), so the 33 ms between "disk: EIO fsync ino=13" at
// 4.896 s and the FAILSTOP at 4.929 s are pebble.Open returning its error, stretched by the run's
// slow-disk fault (factor 50; late-opensync-eio-seed7978.faults.json) — not time blocked
// in the faulted call. The stop is excused past failStopWindow only through
// the causal tie: the stop text is "sync <path>: <errno of the kind>", the
// fault is an fsync of that kind, and the incarnation traced no other line of
// its own between it and the stop. Every broken tie keeps the restart failure.
// Mutants: S1 the fsync requirement on the fault dropped, S2 the
// no-line-in-between condition dropped, S3 the kind (errno) match
// dropped, S4 the "sync <path>" requirement dropped, S5 the incarnation
// scoping dropped — each of those fails a row here, and window_test.go's rows
// still hold with stops that name no failed sync. S6 (the fault-at-or-before-
// stop order, f.at <= at) survives every row but is equivalent, kept as
// defense in depth mirroring walStopCause's own order check: S6a (dropping
// the check) is subsumed by S2, because the FAILSTOP line itself counts as a
// traced line of the incarnation, so a fault traced after the stop carries
// faultAt.guest >= guestBefore+1 and already fails S2's guard; S6b (<= turned
// into <) never changes a verdict, because a kind fault at exactly the stop's
// time makes faultGap 0, and the window leg at the caller (check.go, the
// `gap <= int64(failStopWindow) ||` short-circuit) excuses the stop before
// syncStopCause is consulted.

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	lateSyncFault = "disk: EIO fsync ino=13"
	lateSyncStop  = "FAILSTOP io=eio open: open /data: sync /data/temporary.000008.dbtmp: input/output error"
)

// lateSyncTr is seed 7978's shape: an fsync fault, a gap of virtual time with
// no server line in it (between adds one), then a stop gap after the fault.
func lateSyncTr(fault, between, stop string, code int, gap time.Duration) []byte {
	tr := started(0)
	tr.raw("n0.0", fault)
	if between != "" {
		tr.t += gap/2 - time.Millisecond
		tr.say("n0.0", between)
		tr.t += gap/2 - time.Millisecond
	} else {
		tr.t += gap - time.Millisecond
	}
	tr.say("n0.0", stop)
	if strings.HasPrefix(stop, "FAILSTOP io=") {
		tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-"+strings.Fields(stop)[1][3:])
	}
	tr.raw("n0.0", fmt.Sprintf("exit %d", code))
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// The late stop naming the failed sync is excused through the tie, whatever
// the gap: the fault line is stamped at the fsync's completion, so virtual
// time in between is the guest's error path, which the trace cannot show.
func TestLateSyncFailStopExcused(t *testing.T) {
	for name, c := range map[string]struct {
		fault, stop string
		code        int
		gap         time.Duration
	}{
		"open eio (seed 7978's shape)": {lateSyncFault, lateSyncStop, 1, 33044191 * time.Nanosecond},
		"fatal eio naming the sync": {lateSyncFault,
			"FAILSTOP io=eio fatal: pebble: fatal commit error: sync /data/000002.log: input/output error", 1, 68 * time.Millisecond},
		"a minute later":  {lateSyncFault, lateSyncStop, 1, time.Minute},
		"on the far side": {lateSyncFault, lateSyncStop, 1, failStopWindow + time.Minute},
		"enospc naming the sync": {"disk: ENOSPC fsync ino=4",
			"FAILSTOP io=enospc open: open /data: sync /data/OPTIONS-000019: no space left on device", 1, 15 * time.Millisecond},
	} {
		r := check(t, lateSyncTr(c.fault, "", c.stop, c.code, c.gap))
		wantOK(t, name, r)
		if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 || r.Stats.StopGaps[0] != c.gap {
			t.Fatalf("%s: stats %s", name, r.Summary())
		}
	}
}

// Every tie of the late sync excuse, broken in turn: the exit stays a restart
// failure.
func TestLateSyncFailStopNotExcused(t *testing.T) {
	for name, tr := range map[string][]byte{
		// S2: the guest printed a line between the fault and the stop, so the
		// fault's error was already handled and the stop has another cause.
		"guest line in between (S2)": lateSyncTr(lateSyncFault, "PEBBLE flush ok", lateSyncStop, 1, 33*time.Millisecond),
		// S3: the errno the stop names is the other kind's.
		"the other kind's errno (S3)": lateSyncTr(lateSyncFault, "",
			"FAILSTOP io=eio open: open /data: sync /data/temporary.000008.dbtmp: no space left on device", 1, 33*time.Millisecond),
		// S1: a failed write never surfaces as a failed sync.
		"a write fault (S1)": lateSyncTr("disk: EIO write ino=13 off=0 len=99 landed=9", "", lateSyncStop, 1, 33*time.Millisecond),
		// S4: the stop names a write, or no path at all.
		"the stop names a write (S4)": lateSyncTr(lateSyncFault, "",
			"FAILSTOP io=eio fatal: pebble: fatal commit error: write /data/000002.log: input/output error", 1, 33*time.Millisecond),
		"the stop names no path (S4)": lateSyncTr(lateSyncFault, "",
			"FAILSTOP io=eio open: open /data: input/output error", 1, 33*time.Millisecond),
		// S3: the fault nearest the stop is an fsync of the other kind; only a
		// fault of the stop's own kind backs it.
		"an enospc fsync before an eio stop (S3)": kindMismatchTr(),
		// S5: the fault was traced in an earlier incarnation of the node (with
		// no line of either incarnation between it and the stop, so only the
		// incarnation scoping tells them apart).
		"the fault in an earlier incarnation (S5)": earlierIncFaultTr(),
		// The open path exits 1; exit 2 is another path's code.
		"the open stop exiting 2": lateSyncTr(lateSyncFault, "", lateSyncStop, 2, 33*time.Millisecond),
	} {
		wantClass(t, name, check(t, tr), "restart failure")
	}
}

// kindMismatchTr: an eio write fault 50 ms before the stop (past the window,
// so the late legs decide it), an enospc fsync 15 ms before the stop with no
// guest line after it, and an eio stop naming a failed sync with the eio
// errno. The enospc fsync is the nearest fault to the stop; pairing it with
// the eio stop (mutant S3 drops f.kind != kind) is the only wrong excuse
// available here.
func kindMismatchTr() []byte {
	tr := started(0)
	tr.raw("n0.0", "disk: EIO write ino=9 off=0 len=99 landed=9")
	tr.t += 34*time.Millisecond - time.Millisecond
	tr.raw("n0.0", "disk: ENOSPC fsync ino=4")
	tr.t += 15*time.Millisecond - time.Millisecond
	tr.say("n0.0", lateSyncStop)
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-eio")
	tr.raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// earlierIncFaultTr: the eio fsync fault in n0.0, which never exits (no line
// of any incarnation between it and the stop), and the stop in n0.1. Only the
// incarnation scoping keeps n0.1's exit a restart failure: pooling the node's
// faults (mutant S5 keys the incarnations by node) backs the stop.
func earlierIncFaultTr() []byte {
	tr := started(0)
	tr.raw("n0.0", lateSyncFault)
	tr.t += 33*time.Millisecond - time.Millisecond
	tr.say("n0.1", lateSyncStop)
	tr.ev("n0.1", "ack", "scope", "harness", "id", "restart-failed-eio")
	tr.raw("n0.1", "exit 1")
	tr.say("n0.2", "SERVER up nosync false")
	return tr.dumped("n0.2", ids...).bytes()
}

// The stop text is read strictly (namesFailedSync): only os.PathError's exact
// "sync <path>: <errno>", byte for byte, names the failed fsync. Every
// malformed shape keeps the restart failure with the matching fault 33 ms
// before the stop — past failStopWindow, so the text is the only tie that
// could excuse it — and the real multi-word errno shapes stay excused.
func TestLateSyncStopTextShapes(t *testing.T) {
	for name, stop := range map[string]string{
		// The path field must end in ":": without it the stop mentions the
		// file but names no failed call on it.
		"no colon after the path": "FAILSTOP io=eio open: open /data: sync /data/temporary.000008.dbtmp input/output error",
		// The errno must be the whole rest: trailing text is another error.
		"trailing text after the errno": "FAILSTOP io=eio open: open /data: sync /data/temporary.000008.dbtmp: input/output error extra",
		// A relative path names nothing the host's faulted file could be.
		"a relative path": "FAILSTOP io=eio open: open /data: sync data/temporary.000008.dbtmp: input/output error",
		// "/" is not a file pebble fsyncs; a stop naming it is not the fault's.
		"the bare root path": "FAILSTOP io=eio open: open /data: sync /: input/output error",
		// A colon inside the path splits the field: the path os.PathError
		// prints holds none, so this names no file it could have printed.
		"a colon in the path": "FAILSTOP io=eio open: open /data: sync /data/x:junk: input/output error",
		// The verb is exactly "sync": the fsync syscall's wrapper prints
		// "sync", and nothing that ends in "sync" (fsync, datasync) counts.
		"the fsync verb": "FAILSTOP io=eio open: open /data: fsync /data/temporary.000008.dbtmp: input/output error",
		// os.PathError separates the verb from the path with one space, not
		// a tab: this is not a shape it prints.
		"a tab in place of the verb's space": "FAILSTOP io=eio open: open /data: sync\t/data/temporary.000008.dbtmp: input/output error",
		// A body ending at the verb names no file at all.
		"sync as the last token": "FAILSTOP io=eio open: open /data: sync",
	} {
		wantClass(t, name, check(t, lateSyncTr(lateSyncFault, "", stop, 1, 33*time.Millisecond)), "restart failure")
	}
	// The excused shapes: the multi-word errno is the whole rest of the body.
	for name, c := range map[string]struct{ fault, stop string }{
		"seed 7978's stop": {lateSyncFault, lateSyncStop},
		"a five-word enospc errno": {"disk: ENOSPC fsync ino=4",
			"FAILSTOP io=enospc open: open /data: sync /data/OPTIONS-000019: no space left on device"},
	} {
		wantOK(t, name, check(t, lateSyncTr(c.fault, "", c.stop, 1, 33*time.Millisecond)))
	}
}

// The strict read is pinned as a property, not only as rows (review r2, X1:
// a colon in the path field survived every row): every single-byte
// insertion, deletion and substitution over seed 7978's stop text — the
// alphabet covers the separators os.PathError prints (space, tab, colon),
// the path separator and a word byte — must produce a body on which
// namesFailedSync and an oracle written independently of it (an anchored
// regexp over the same rule) agree. Most far-field edits keep the stop
// excused and the near-field ones (a dropped or doubled separator, a colon
// in the path, a trailing byte) refuse it; the counts at the end pin that
// both kinds occur, so the comparison cannot pass vacuously.
func TestLateSyncStopTextProperty(t *testing.T) {
	const errno = "input/output error" // started()'s eio errtext
	oracle := regexp.MustCompile(`(^| )sync (/[^\s:]+): ` + regexp.QuoteMeta(errno) + `$`)
	text := lateSyncStop
	variants := map[string]string{"pristine": text}
	for i := 0; i <= len(text); i++ {
		for _, b := range []byte{' ', '\t', ':', '/', 'x'} {
			variants[fmt.Sprintf("insert %q at %d", rune(b), i)] = text[:i] + string(b) + text[i:]
		}
	}
	for i := 0; i < len(text); i++ {
		variants[fmt.Sprintf("delete at %d", i)] = text[:i] + text[i+1:]
		for _, b := range []byte{' ', '\t', ':', '/', 'x'} {
			if text[i] == b {
				continue
			}
			variants[fmt.Sprintf("sub %q at %d", rune(b), i)] = text[:i] + string(b) + text[i+1:]
		}
	}
	accepted, rejected := 0, 0
	for name, v := range variants {
		want := oracle.MatchString(v)
		if got := namesFailedSync(v, errno); got != want {
			t.Errorf("%s (%q): namesFailedSync=%v, oracle=%v", name, v, got, want)
			continue
		}
		if want {
			accepted++
		} else {
			rejected++
		}
	}
	if accepted == 0 || rejected == 0 {
		t.Fatalf("vacuous: %d accepted, %d rejected of %d variants", accepted, rejected, len(variants))
	}
	t.Logf("%d variants: %d accepted, %d rejected", len(variants), accepted, rejected)
}

// A trace without the guest's "SERVER errtext" line fails closed: the checker
// cannot verify that the errno the stop names is the fault kind's, so the
// tie's text half is unverifiable and the stop keeps the window bound. The
// stop-ends-at-colon-space row is the shape a dropped empty-errno guard
// would excuse (an empty errno pairs with the empty rest after ": "); the
// guard lives twice, in syncStopCause and again in namesFailedSync, each
// half redundant with the other (S6-style defense in depth: dropping either
// one alone cannot move a verdict, and this row kills the double drop).
func TestLateSyncNoErrtextFailClosed(t *testing.T) {
	for name, stop := range map[string]string{
		"the stop names the errno":   lateSyncStop,
		"the stop ends at the colon": "FAILSTOP io=eio open: open /data: sync /data/temporary.000008.dbtmp:",
		"the stop ends colon-space":  "FAILSTOP io=eio open: open /data: sync /data/temporary.000008.dbtmp: ",
	} {
		tr := mutate(lateSyncTr(lateSyncFault, "", stop, 1, 33*time.Millisecond), func(l string) []string {
			if strings.Contains(l, "SERVER errtext") {
				return nil // a trace the guest never printed its errno texts on
			}
			return []string{l}
		})
		wantClass(t, name, check(t, tr), "restart failure")
	}
}

// lateSyncFaultOrderTr: three eio faults around the stop, in the given order,
// 20 ms apart with the stop 20 ms after the last — "g" an fsync whose tie a
// guest line right after it breaks, "w" a write fault (same kind, never an
// fsync tie), "m" the fsync with nothing between it and the stop. Only "m"
// can back the stop, whatever position it sits in: the loop over the
// incarnation's faults must weigh every fault, not just the first or the last
// of them (harness checklist item 16). "g" must precede "m" — its guest line
// would break "m"'s tie too — so the matching fault walks the middle and both
// ends of the list.
func lateSyncFaultOrderTr(order ...string) []byte {
	tr := started(0)
	for _, el := range order {
		switch el {
		case "g":
			tr.raw("n0.0", lateSyncFault)
			tr.t += time.Millisecond
			tr.say("n0.0", "PEBBLE flush ok")
		case "w":
			tr.raw("n0.0", "disk: EIO write ino=9 off=0 len=99 landed=9")
		case "m":
			tr.raw("n0.0", lateSyncFault)
		}
		tr.t += 18 * time.Millisecond
	}
	tr.say("n0.0", lateSyncStop)
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-eio")
	tr.raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// The matching fault in every position it can take: the stop stays excused
// whether the backing fault is the loop's first, middle or last candidate.
func TestLateSyncMatchingFaultPosition(t *testing.T) {
	for name, order := range map[string][]string{
		"the matching fault between two others": {"g", "m", "w"},
		"the matching fault last of three":      {"g", "w", "m"},
		"the matching fault before a write":     {"m", "w"},
	} {
		r := check(t, lateSyncFaultOrderTr(order...))
		wantOK(t, name, r)
		if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 {
			t.Fatalf("%s: stats %s", name, r.Summary())
		}
	}
}

// lateSyncHostTr: the fault and the stop of the late sync tie with a host
// line of the incarnation (no "| " column: a lost fsync, an EROFS fault)
// before the fault or between it and the stop.
func lateSyncHostTr(host string, before bool) []byte {
	tr := started(0)
	if before {
		tr.raw("n0.0", host)
		tr.t += 16 * time.Millisecond
		tr.raw("n0.0", lateSyncFault)
	} else {
		tr.raw("n0.0", lateSyncFault)
		tr.t += 16 * time.Millisecond
		tr.raw("n0.0", host)
	}
	tr.t += 16 * time.Millisecond
	tr.say("n0.0", lateSyncStop)
	tr.ev("n0.0", "ack", "scope", "harness", "id", "restart-failed-eio")
	tr.raw("n0.0", "exit 1")
	tr.say("n0.1", "SERVER up nosync false")
	return tr.dumped("n0.1", ids...).bytes()
}

// The tie-break counts every traced line of the incarnation but injected
// fault lines, host lines like guest-printed ones: a host line between the
// fault and the stop (the incarnation was traced doing something else after
// the fault) breaks the tie in both shapes the host prints without a "| "
// column; a host line before the fault does not — the fault's own count
// already includes it.
func TestLateSyncHostLineBreaksTie(t *testing.T) {
	for name, host := range map[string]string{
		"a lost fsync in between":   "disk: fsync ino=7 LOST",
		"an EROFS fault in between": "disk: EROFS write ino=5 off=0 len=9",
	} {
		wantClass(t, name, check(t, lateSyncHostTr(host, false)), "restart failure")
	}
	r := check(t, lateSyncHostTr("disk: fsync ino=7 LOST", true))
	wantOK(t, "the lost fsync before the fault", r)
	if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 {
		t.Fatalf("the lost fsync before the fault: stats %s", r.Summary())
	}
}

// Real seed 7978 (xfs, fsync EIO faults, slowdisk in the mix): pebble.Open's
// fsync of its temporary OPTIONS file failed at 4.896 s, the FAILSTOP came at
// 4.929 s — 33 ms later, with no server line in between, all of it in Open's
// error path under the slow-disk fault (factor 50). A restart failure on
// origin/main; the sync tie excuses it with the gap recorded. Mutants: S2, a
// server line planted between the fault and the stop (with the stop moved to
// the fatal site: the open tie of openstop_test.go would excuse the open-site
// one on the same fault whatever came between), breaks the tie.
func TestRealLateOpenSyncIsFailStop(t *testing.T) {
	tr := load(t, "late-opensync-eio-seed7978.txt.gz")
	r := Check(tr, Config{Servers: 1})
	wantOK(t, "seed 7978", r)
	if r.Stats.FailStops != 1 || len(r.Stats.StopGaps) != 1 || r.Stats.StopGaps[0] != 33044191*time.Nanosecond {
		t.Fatalf("seed 7978: stats %s", r.Summary())
	}
	// S2: a server line between the fault and the stop is another traced act
	// of the incarnation: the sync tie is gone and the exit is a restart
	// failure. The stop moves to the fatal site for this row, because the
	// open tie (openstop_test.go) excuses the open-site stop on the fault
	// that hit the open whatever lines came between the two.
	planted := mutate(tr, func(l string) []string {
		if strings.Contains(l, "disk: EIO fsync ino=13") {
			return []string{l, "4.900000000 n0.1  | PEBBLE flush ok"}
		}
		if strings.Contains(l, " | FAILSTOP io=eio open: ") {
			return []string{strings.Replace(l, "open: ", "fatal: ", 1)}
		}
		return []string{l}
	})
	if r := Check(planted, Config{Servers: 1}); !hasClass(r, "restart failure") {
		t.Fatalf("seed 7978 with a guest line in between excused: %s %v", r.Summary(), r.Violations)
	}
}
