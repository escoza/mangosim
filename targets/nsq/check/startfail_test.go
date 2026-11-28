package check

// A restart that fails nsqd's startup metadata step on an injected EIO is
// nsqd's fail-stop on an IO subsystem failure (README promises table, row 2),
// so its exit 1 is excused (startupMetaEIO). The fixtures are real sweep-row
// runs on this guest, recorded by TestRecordFixtures in ../main_test.go:
// meta-persist-eio (seed 1165, an EIO on the write of nsqd.dat's tmp file) and
// meta-sync-eio (seed 1282, an EIO on its fsync). Each negative case edits the
// 1165 trace in one place; the positive controls show that the same trace with
// another accepted form of each leg is excused, so no negative passes
// vacuously.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// The lines of seed 1165's failed restart n0.2, verbatim from the fixture.
const (
	at1165    = "12.590392819 n0.2  "
	eio1165   = at1165 + "disk: EIO write ino=421 off=0 len=74 landed=0"
	fatal1165 = at1165 + "| FATAL failed to persist metadata - write /data/nsqd.dat.3067383607083629360.tmp: input/output error"
	exit1165  = at1165 + "exit 1"
	id1165    = at1165 + "| nsqd INFO: ID: 1"
	whyStart  = "failed its startup metadata step on "
)

func restartFailures(r *Report) (kept, excused int) {
	for _, e := range r.Excused {
		if strings.HasPrefix(e, "restart failure: ") {
			excused++
		}
	}
	return violations(r, "restart failure"), excused
}

// The two recorded failures are excused, each with its own site and errno, and
// nothing else in either run is.
func TestStartupMetaEIOIsExcused(t *testing.T) {
	for _, c := range []struct{ name, site, eio string }{
		{"meta-persist-eio", "on /data/nsqd.dat.3067383607083629360.tmp (injected disk: EIO write ino=421", "at 12.590392819s"},
		{"meta-sync-eio", "on /data/nsqd.dat.1647094798283395171.tmp (injected disk: EIO fsync ino=129", "at 6.121189942s"},
	} {
		r := Check(join(load(t, c.name)), Config{Servers: 1})
		kept, excused := restartFailures(r)
		if !r.OK() || kept != 0 || excused != 1 || len(r.Excused) != 1 {
			t.Fatalf("%s: want ok with one excused restart failure; got %s / %v / %v", c.name, r.Summary(), r.Violations, r.Excused)
		}
		if e := r.Excused[0]; !strings.Contains(e, "n0.2 "+whyStart) || !strings.Contains(e, c.site) || !strings.Contains(e, c.eio) {
			t.Fatalf("%s: excuse names the wrong site: %s", c.name, e)
		}
	}
}

// Checklist item 10: the excuse is bound to the failing incarnation (place),
// before its Main (time), and to an EIO on a metadata path (site). Every edit
// below keeps the exit 1 and must keep it a restart failure.
func TestStartupMetaEIOIsPlaceTimeAndSiteBound(t *testing.T) {
	ls := load(t, "meta-persist-eio")
	moved := func(from, to string) []string { return replace(ls, eio1165, strings.Replace(eio1165, from, to, 1)) }
	fatal := func(text string) []string { return replace(ls, fatal1165, at1165+text) }
	cases := []struct {
		name  string
		lines []string
	}{
		{"no injected EIO", dropLines(ls, eio1165)},
		{"ENOSPC, not EIO", moved("disk: EIO ", "disk: ENOSPC ")},
		{"a LOST fsync reported success", replace(ls, eio1165, at1165+"disk: fsync ino=421 LOST")},
		{"the EIO on another node", moved("n0.2 ", "n1.0 ")},
		{"the EIO on an earlier incarnation", moved("n0.2 ", "n0.1 ")},
		{"the EIO after the FATAL", after(dropLines(ls, eio1165), fatal1165, eio1165)},
		{"after Main listened", after(ls, id1165, at1165+"| nsqd INFO: TCP: listening on 0.0.0.0:4150")},
		{"a data file, not metadata", fatal("| FATAL failed to persist metadata - write /data/t.diskqueue.000000.dat: input/output error")},
		{"another startup step", fatal("| FATAL failed to instantiate nsqd - open /data/nsqd.dat: input/output error")},
		{"a FATAL that is not the metadata step", fatal("| FATAL listen tcp 0.0.0.0:4150: input/output error")},
		{"not an IO error", fatal("| FATAL failed to persist metadata - write /data/nsqd.dat.3067383607083629360.tmp: no space left on device")},
		{"a metadata parse error", fatal("| FATAL failed to load metadata - failed to parse metadata in /data/nsqd.dat - unexpected end of JSON input")},
		{"a path outside the data dir", fatal("| FATAL failed to persist metadata - write /tmp/nsqd.dat.1.tmp: input/output error")},
		{"exit 2, not exit 1", replace(ls, exit1165, at1165+"exit 2")},
	}
	for _, c := range cases {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the restart failure kept; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
	// Positive controls: the other accepted form of each leg is excused.
	controls := []struct {
		name  string
		lines []string
	}{
		{"as recorded", ls},
		{"a pending-EIO fsync", replace(ls, eio1165, at1165+"disk: fsync ino=421 EIO (pending errseq)")},
		{"a disk queue's meta.dat", fatal("| FATAL failed to persist metadata - write /data/t:ch.diskqueue.meta.dat.12.tmp: input/output error")},
		{"the LoadMetadata read", fatal("| FATAL failed to load metadata - failed to read metadata from /data/nsqd.dat - read /data/nsqd.dat: input/output error")},
		{"the PersistMetadata rename", fatal("| FATAL failed to persist metadata - rename /data/nsqd.dat.1.tmp /data/nsqd.dat: input/output error")},
		{"Main listened on another node", after(ls, id1165, "12.590392819 n1.0  | nsqd INFO: TCP: listening on 0.0.0.0:4150")},
	}
	for _, c := range controls {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 0 || excused != 1 {
			t.Errorf("control %s: want the restart failure excused; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
}

// A second failed restart in the same run is judged on its own: the excuse of
// n0.2 does not cover an exit 1 of n0.3 without its own EIO.
func TestStartupMetaEIOIsPerIncarnation(t *testing.T) {
	ls := load(t, "meta-persist-eio")
	ls = append(ls, "19.000000000 n0.9  spawn", "19.000000000 n0.9  | FATAL failed to persist metadata - write /data/nsqd.dat.5.tmp: input/output error", "19.000000000 n0.9  exit 1")
	r := Check(join(ls), Config{Servers: 1})
	if kept, excused := restartFailures(r); kept != 1 || excused != 1 || !strings.Contains(r.Violations[0].Text(), "n0.9") {
		t.Fatalf("want n0.2 excused and n0.9 kept; got %v / %v", r.Violations, r.Excused)
	}
}

// A full disk is the IO subsystem refusing writes, the same caveat the EIO
// form answers to: the FATAL's ENOSPC shape is excused the same way, and bound
// the same way — to the incarnation's last host disk error before the FATAL,
// which must be an ENOSPC for an ENOSPC FATAL (an EIO for an EIO FATAL). Every
// negative keeps the restart failure; the controls show the ENOSPC form
// excused and the recorded EIO form unchanged (the regression row).
func TestStartupMetaENOSPCIsExcusedAndBound(t *testing.T) {
	ls := load(t, "meta-persist-eio")
	enospc1165 := strings.Replace(eio1165, "disk: EIO ", "disk: ENOSPC ", 1) // the same write, as a full disk fails it
	fatalENOSPC := strings.Replace(fatal1165, "input/output error", "no space left on device", 1)
	swap := func() []string { return replace(replace(ls, eio1165, enospc1165), fatal1165, fatalENOSPC) }
	cases := []struct {
		name  string
		lines []string
	}{
		{"the ENOSPC FATAL with no host error at all", dropLines(replace(ls, fatal1165, fatalENOSPC), eio1165)},
		{"the ENOSPC FATAL over the EIO host line", replace(ls, fatal1165, fatalENOSPC)},
		{"the ENOSPC FATAL over an EROFS host line", replace(replace(ls, eio1165, strings.Replace(eio1165, "disk: EIO ", "disk: EROFS ", 1)), fatal1165, fatalENOSPC)},
		{"the host's ENOSPC after the FATAL", after(dropLines(swap(), enospc1165), fatalENOSPC, enospc1165)},
		{"the host's ENOSPC on another node", replace(replace(swap(), enospc1165, strings.Replace(enospc1165, "n0.2 ", "n1.0 ", 1)), fatal1165, fatalENOSPC)},
		{"the host's ENOSPC on an earlier incarnation", replace(replace(swap(), enospc1165, strings.Replace(enospc1165, "n0.2 ", "n0.1 ", 1)), fatal1165, fatalENOSPC)},
		{"an ENOSPC between the EIO and an EIO FATAL", after(ls, eio1165, enospc1165)},
	}
	for _, c := range cases {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the restart failure kept; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
	// Positive controls: the ENOSPC form in both of its real shapes, and the
	// recorded EIO form, unchanged.
	controls := []struct {
		name  string
		lines []string
		why   string // the injected error the excuse names
	}{
		{"the write of the tmp file, as a full disk fails it", swap(), "injected disk: ENOSPC write ino=421 off=0 len=74 landed=0 at 12.590392819s"},
		// Seed 614001's shape: a restart inside a disk-full window fails the
		// create of the tmp file.
		{"the create of the tmp file (seed 614001's shape)",
			replace(replace(ls, eio1165, at1165+"disk: ENOSPC open /data/nsqd.dat.3067383607083629360.tmp"),
				fatal1165, at1165+"| FATAL failed to persist metadata - open /data/nsqd.dat.3067383607083629360.tmp: no space left on device"),
			"injected disk: ENOSPC open /data/nsqd.dat.3067383607083629360.tmp at 12.590392819s"},
		{"an EIO last, an ENOSPC before it (the binding is to the last error)", after(replace(ls, eio1165, enospc1165), enospc1165, eio1165), "injected disk: EIO write ino=421 off=0 len=74 landed=0 at 12.590392819s"},
		{"the EIO form, as recorded (regression)", ls, "injected disk: EIO write ino=421 off=0 len=74 landed=0 at 12.590392819s"},
	}
	for _, c := range controls {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 0 || excused != 1 {
			t.Errorf("control %s: want the restart failure excused; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
			continue
		}
		if !strings.Contains(r.Excused[0], c.why) {
			t.Errorf("control %s: the excuse names the wrong error: %s", c.name, r.Excused[0])
		}
	}
}

// The decision is the incarnation's FIRST FATAL (the walk ends there), and the
// FATAL line and the path are each matched whole (metaFatalRE and metaPathRE
// are built by wholeRE; TestStartupMetaEIOAnchorsProperty pins each of their
// four anchors on every excused form). Each negative edits the 1165 trace in one place and keeps the
// recorded metadata FATAL or its shape; each has a positive control that still
// excuses, so none passes vacuously (harness checklist 14, 16).
func TestStartupMetaEIOIsFirstFatalAndWholeMatch(t *testing.T) {
	ls := load(t, "meta-persist-eio")
	fatal := func(text string) []string { return replace(ls, fatal1165, at1165+text) }
	persist := func(path string) []string {
		return fatal("| FATAL failed to persist metadata - write " + path + ": input/output error")
	}
	// A FATAL that is not the metadata step comes first; the recorded metadata
	// FATAL follows it (and the EIO precedes both).
	firstOther := after(ls, eio1165, at1165+"| FATAL nsqd.Main: x")
	cases := []struct {
		name  string
		lines []string
	}{
		{"a non-metadata FATAL first, the metadata FATAL after it", firstOther},
		{"a path with a suffix after nsqd.dat", persist("/data/nsqd.dat.bak")},
		{"a path with a suffix after the tmp name", persist("/data/nsqd.dat.12.tmp.old")},
		{"a path with a suffix after a queue's meta.dat", persist("/data/t.diskqueue.meta.dat.old")},
		{"a path that continues the file name", persist("/data/nsqd.datX")},
		{"the FATAL text after a prefix inside the line", fatal("| FATAL x | FATAL failed to persist metadata - write /data/nsqd.dat.1.tmp: input/output error")},
	}
	for _, c := range cases {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the restart failure kept; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
	controls := []struct {
		name  string
		lines []string
	}{
		{"the metadata FATAL alone, as recorded", ls},
		{"the exact tmp path", persist("/data/nsqd.dat.12.tmp")},
		{"the exact nsqd.dat path (a read)", fatal("| FATAL failed to load metadata - failed to read metadata from /data/nsqd.dat - read /data/nsqd.dat: input/output error")},
		{"the exact queue meta.dat path", persist("/data/t.diskqueue.meta.dat")},
	}
	for _, c := range controls {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 0 || excused != 1 {
			t.Errorf("control %s: want the restart failure excused; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
}

// The guest's first startup step, creating the data dir, fails the same way:
// seed 5851's n0.0 logs the injected EIO on the mkdir, then `FATAL mkdir
// /data: input/output error`, then exit 1, all before Main. The same ordering
// rules as the metadata form apply (startupMetaEIO), and the EIO is bound to
// the mkdir of /data itself, not to any injected EIO.
const (
	eio5851   = "0.000000000 n0.0  disk: EIO mkdir data"
	fatal5851 = "0.000000000 n0.0  | FATAL mkdir /data: input/output error"
	exit5851  = "0.000000000 n0.0  exit 1"
)

// otherEIO5851 is an injected EIO of the same incarnation on another op.
const otherEIO5851 = "0.000000000 n0.0  disk: EIO write ino=7 off=0 len=1 landed=0"

func TestStartupMkdirEIOIsExcused(t *testing.T) {
	r := Check(join(load(t, "mkdir-eio")), Config{Servers: 1})
	kept, excused := restartFailures(r)
	if !r.OK() || kept != 0 || excused != 1 || len(r.Excused) != 1 {
		t.Fatalf("seed 5851: want ok with the mkdir exit 1 excused; got %s / %v / %v", r.Summary(), r.Violations, r.Excused)
	}
	if e := r.Excused[0]; !strings.Contains(e, "n0.0 could not create its data directory /data") ||
		!strings.Contains(e, "(injected disk: EIO mkdir data at 0.000000000s)") {
		t.Fatalf("the excuse names the wrong site: %s", e)
	}
	// Rule S's condition 1: a run with acks is never startup-failed.
	if len(r.Warnings) != 0 {
		t.Fatalf("seed 5851: want no warning on an acked run; got %v", r.Warnings)
	}
}

// Checklist item 10: this form is bound to the data dir's mkdir (site), the
// node and incarnation (place), the order (EIO, then the FATAL, before Main),
// and exit 1. Every edit keeps an exit 1 restart failure.
func TestStartupMkdirEIOIsBound(t *testing.T) {
	ls := load(t, "mkdir-eio")
	moved := func(from, to string) []string { return replace(ls, eio5851, strings.Replace(eio5851, from, to, 1)) }
	fatal := func(text string) []string { return replace(ls, fatal5851, "0.000000000 n0.0  "+text) }
	cases := []struct {
		name  string
		lines []string
	}{
		{"the EIO on another path", moved("mkdir data", "mkdir tmp")},
		// The mkdir's EIO text is matched whole (mkdirEIO).
		{"the EIO on a subdirectory of data", moved("mkdir data", "mkdir data/t")},
		{"the EIO on a sibling of data", moved("mkdir data", "mkdir data2")},
		{"the EIO text with a trailing space", moved("mkdir data", "mkdir data ")},
		{"the EIO text with trailing text", moved("mkdir data", "mkdir data x")},
		{"another EIO after the mkdir's, before the FATAL", after(ls, eio5851, otherEIO5851)},
		{"the EIO on another node", moved("n0.0 ", "n1.0 ")},
		{"the EIO on another incarnation", moved("n0.0 ", "n0.9 ")},
		{"no injected EIO", dropLines(ls, eio5851)},
		{"ENOSPC, not EIO", moved("disk: EIO ", "disk: ENOSPC ")},
		{"the FATAL before the EIO", after(dropLines(ls, eio5851), fatal5851, eio5851)},
		{"after Main listened", after(ls, eio5851, "0.000000000 n0.0  | nsqd INFO: TCP: listening on 0.0.0.0:4150")},
		{"a subdirectory of /data", fatal("| FATAL mkdir /data/x: input/output error")},
		{"the root, not /data", fatal("| FATAL mkdir /: input/output error")},
		{"not an IO error", fatal("| FATAL mkdir /data: no space left on device")},
		{"a FATAL that is not the mkdir", fatal("| FATAL listen tcp 0.0.0.0:4150: input/output error")},
		{"exit 2, not exit 1", replace(ls, exit5851, "0.000000000 n0.0  exit 2")},
	}
	for _, c := range cases {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the restart failure kept; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
	// Positive controls: the other accepted form of each leg is excused.
	controls := []struct {
		name  string
		lines []string
	}{
		{"as recorded", ls},
		{"Main listened on another node", after(ls, eio5851, "0.000000000 n1.0  | nsqd INFO: TCP: listening on 0.0.0.0:4150")},
		{"another node's EIO mkdir first", after(ls, "spawn", "0.000000000 n1.0  disk: EIO mkdir data")},
		{"another EIO of the incarnation before the mkdir's", replace(ls, eio5851, otherEIO5851, eio5851)},
	}
	for _, c := range controls {
		r := Check(join(c.lines), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 0 || excused != 1 {
			t.Errorf("control %s: want the restart failure excused; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
}

// The mkdir form has the full disk's shape too (a full disk fails the mkdir of
// the data dir: disk states' spaceErr passes Mkdir true), with its own host
// text, mkdirENOSPC: excused when the incarnation's last host error is that
// very mkdir's ENOSPC, kept without it. The two errno-mismatch arrangements
// are TestStartupMkdirEIOIsBound's "ENOSPC, not EIO" and "not an IO error"
// rows, which the new arm keeps as they were.
func TestStartupMkdirENOSPCIsExcused(t *testing.T) {
	ls := load(t, "mkdir-eio")
	enospc5851 := "0.000000000 n0.0  disk: ENOSPC mkdir data"
	fatal5851e := "0.000000000 n0.0  | FATAL mkdir /data: no space left on device"
	swap := replace(replace(ls, eio5851, enospc5851), fatal5851, fatal5851e)
	r := Check(join(swap), Config{Servers: 1})
	if kept, excused := restartFailures(r); kept != 0 || excused != 1 {
		t.Fatalf("want the full disk's mkdir exit 1 excused; got %d kept, %d excused: %v / %v", kept, excused, r.Violations, r.Excused)
	}
	if !strings.Contains(r.Excused[0], "(injected disk: ENOSPC mkdir data at 0.000000000s)") {
		t.Fatalf("the excuse names the wrong error: %s", r.Excused[0])
	}
	// The same FATAL with no host ENOSPC before it stays a restart failure.
	r = Check(join(dropLines(replace(ls, fatal5851, fatal5851e), eio5851)), Config{Servers: 1})
	if kept, excused := restartFailures(r); kept != 1 || excused != 0 {
		t.Fatalf("want the restart failure kept; got %d kept, %d excused: %v / %v", kept, excused, r.Violations, r.Excused)
	}
	// The mkdir's ENOSPC is matched whole (mkdirENOSPC): a last host line that
	// only extends the text is not the mkdir of /data's own error, and the exit
	// stays a restart failure (fail closed). Each row keeps the ENOSPC FATAL and
	// a mkdir ENOSPC last error, so only the whole-text match can refuse.
	for _, c := range []struct {
		name string
		last string // the incarnation's last host error, after "0.000000000 n0.0  "
	}{
		{"a subdirectory of data", "disk: ENOSPC mkdir data/t"},
		{"a sibling of data", "disk: ENOSPC mkdir data2"},
		{"the text with a trailing space", "disk: ENOSPC mkdir data "},
		{"the text with trailing text", "disk: ENOSPC mkdir data x"},
	} {
		ls := replace(swap, enospc5851, "0.000000000 n0.0  "+c.last)
		r := Check(join(ls), Config{Servers: 1})
		if kept, excused := restartFailures(r); kept != 1 || excused != 0 {
			t.Errorf("%s: want the restart failure kept; got %d kept, %d excused: %v / %v", c.name, kept, excused, r.Violations, r.Excused)
		}
	}
}

// The excuse moves the one exit 1 it names and nothing else: on seed 5851's
// trace an unrelated violation next to the excused mkdir fail-stop stays in
// Violations (n0.1's kill exit edited to 3, a later restart failure; and an
// unpublished body received, a phantom that no torn chain covers).
func TestStartupExcuseMovesOnlyItsExit(t *testing.T) {
	ls := load(t, "mkdir-eio")
	phantom := replace(after(ls, "12.000000000 n1.0  | CLIENT dump start ", "12.100000000 n1.0  | EV recv nid=1714a60bffc0ffff id=no-such-id"),
		"12.662507082 n1.0  | CLIENT DONE ", "12.662507082 n1.0  | CLIENT DONE puts 238 acked 238 recv 238 dups 1 other 1")
	for _, c := range []struct {
		name string
		ls   []string
		keep string
	}{
		{"a later restart failure", replace(ls, "6.828232315 n0.1  exit 137", "6.828232315 n0.1  exit 3"), "restart failure: n0.1 exited with status 3"},
		{"a phantom delivery", phantom, "phantom-delivery"},
	} {
		r := Check(join(c.ls), Config{Servers: 1})
		if kept, excused := restartFailures(r); excused != 1 || len(r.Excused) != 1 || !strings.Contains(r.Excused[0], "n0.0 could not create its data directory") {
			t.Errorf("%s: want only the mkdir exit excused; got %d kept, %d excused: %v", c.name, kept, excused, r.Excused)
		}
		if len(r.Violations) != 1 || !strings.HasPrefix(r.Violations[0].Text(), c.keep) {
			t.Errorf("%s: want the one violation %q kept; got %v", c.name, c.keep, r.Violations)
		}
	}
}

// Property over every excused form: each of the six edits below makes it no
// longer a metadata FATAL on a metadata path, so the restart failure is kept;
// the unedited form is excused. Each anchor has an edit that only it rejects:
// metaFatalRE's ^ by "a full FATAL after a prefix inside the line" (the text
// still starts with "| FATAL ", so startupMetaEIO's HasPrefix lets it through
// to the regexp), metaFatalRE's $ by "junk after the line", metaPathRE's ^ by
// "a nested directory at the path start", metaPathRE's $ by "a suffix at the
// path end". The other two pin no anchor: "junk before the line" is rejected
// by the HasPrefix, and "a directory component after /data/" by the pattern
// body ([^/\s]+ after /data/). So a single dropped anchor on metaFatalRE or
// metaPathRE, or wholeRE losing one, fails this test, each by its own edit.
func TestStartupMetaEIOAnchorsProperty(t *testing.T) {
	ls := load(t, "meta-persist-eio")
	forms := []struct{ name, format, path string }{
		{"persist tmp, as recorded", "| FATAL failed to persist metadata - write %s: input/output error", "/data/nsqd.dat.3067383607083629360.tmp"},
		{"persist tmp", "| FATAL failed to persist metadata - write %s: input/output error", "/data/nsqd.dat.12.tmp"},
		{"persist a queue meta tmp", "| FATAL failed to persist metadata - write %s: input/output error", "/data/t:ch.diskqueue.meta.dat.12.tmp"},
		{"load read of nsqd.dat", "| FATAL failed to load metadata - failed to read metadata from /data/nsqd.dat - read %s: input/output error", "/data/nsqd.dat"},
		{"sync of the tmp file", "| FATAL failed to persist metadata - sync %s: input/output error", "/data/nsqd.dat.1.tmp"},
		{"rename onto nsqd.dat", "| FATAL failed to persist metadata - rename /data/nsqd.dat.1.tmp %s: input/output error", "/data/nsqd.dat"},
	}
	edits := []struct {
		name string
		do   func(format, path string) string // the FATAL text after the edit
	}{
		{"junk before the line", func(f, p string) string { return "x" + fmt.Sprintf(f, p) }},
		{"junk after the line", func(f, p string) string { return fmt.Sprintf(f, p) + "; x" }},
		{"a full FATAL after a prefix inside the line", func(f, p string) string { return "| FATAL x " + fmt.Sprintf(f, p) }},
		{"a nested directory at the path start", func(f, p string) string { return fmt.Sprintf(f, "/data/x"+p) }},
		{"a suffix at the path end", func(f, p string) string { return fmt.Sprintf(f, p+".bak") }},
		{"a directory component after /data/", func(f, p string) string { return fmt.Sprintf(f, "/data/x/"+strings.TrimPrefix(p, "/data/")) }},
	}
	run := func(text string) (kept, excused int) {
		r := Check(join(replace(ls, fatal1165, at1165+text)), Config{Servers: 1})
		return restartFailures(r)
	}
	for _, f := range forms {
		if kept, excused := run(fmt.Sprintf(f.format, f.path)); kept != 0 || excused != 1 {
			t.Errorf("control %s: want excused; got %d kept, %d excused", f.name, kept, excused)
		}
		for _, e := range edits {
			if kept, excused := run(e.do(f.format, f.path)); kept != 1 || excused != 0 {
				t.Errorf("%s, %s: want kept; got %d kept, %d excused", f.name, e.name, kept, excused)
			}
		}
	}
}

// The lines of seed 17387's recorded run (startup-eio-vacuous, recorded by
// TestRecordFixtures from testdata/seed17387.plan.json) that rule S's rows
// edit, verbatim from the fixture.
const (
	end17387    = "12.000000000 n1.0  | CLIENT DONE puts 3 acked 0 recv 0 dups 0 other 0"
	exitC17387  = "12.000000000 n1.0  exit 0"
	exit17387   = "0.000000000 n0.0  exit 1"
	whyMkdir    = "n0.0 could not create its data directory /data (injected disk: EIO mkdir data at 0.000000000s)"
	noAckedLoss = `ack-without-effect: "no-acked-put" (scope "harness")`
)

// n09At119 is incarnation n0.9's mkdir fail-stop at 11.9 s, the shape of
// n0.0's (fixture lines 5 and 8-10), for rows that put a second startup exit
// before the client's end line.
var n09At119 = []string{"11.900000000 n0.9  spawn", "11.900000000 n0.9  disk: EIO mkdir data",
	"11.900000000 n0.9  | FATAL mkdir /data: input/output error", "11.900000000 n0.9  exit 1"}

// startupWarnings counts the warnings of rule S's class.
func startupWarnings(r *Report) (n int) {
	for _, w := range r.Warnings {
		if strings.HasPrefix(w, startupEIO) {
			n++
		}
	}
	return n
}

// Rule S (plan nsq-excuse-gaps-1115 item 4) on seed 17387 as recorded: n0.0
// fails the data dir's mkdir at 0 s, and its next incarnation spawns only
// after the client's end line, so no server could serve. The run is
// inconclusive under startupEIO with the mkdir exit still excused; the checker
// before rule S reported the vacuous run and the no-acked-put harness ack.
func TestStartupEIOVacuousIsInconclusive(t *testing.T) {
	r := Check(join(load(t, "startup-eio-vacuous")), Config{Servers: 1})
	if len(r.Violations) != 0 || len(r.Warnings) != 1 || startupWarnings(r) != 1 || len(r.Excused) != 1 {
		t.Fatalf("want inconclusive (startup failed) only; got %s / %v / %v / %v", r.Summary(), r.Violations, r.Warnings, r.Excused)
	}
	if !strings.Contains(r.Warnings[0], "("+whyMkdir) || !strings.Contains(r.Excused[0], whyMkdir) {
		t.Fatalf("the warning or the excuse names the wrong exit: %v / %v", r.Warnings, r.Excused)
	}
}

// Rule S's controls: one edit of the recorded run each. A server incarnation
// in the client's window that is not an excused startup EIO, a missing EIO, an
// ack anywhere, or no excused exit at all keeps the vacuity a violation; when
// S fires, every violation outside its two-line drop set stays.
func TestStartupEIOVacuousControls(t *testing.T) {
	ls := load(t, "startup-eio-vacuous")
	n09 := n09At119
	for _, c := range []struct {
		name     string
		lines    []string
		viols    int    // len(Violations)
		keep     string // the prefix of every kept violation other than the two vacuity lines ("": any)
		warnings int    // startupEIO warnings
		excused  int    // len(Excused)
	}{
		{"1 a server spawned before the end line, then hung", replace(ls, end17387, "11.900000000 n0.1  spawn", end17387), 2, "", 0, 1},
		{"2 a server listening before the end line", replace(ls, end17387, "11.900000000 n0.1  | nsqd INFO: TCP: listening on [::]:4150", end17387), 2, "", 0, 1},
		{"3 no injected EIO", dropLines(ls, "disk: EIO mkdir data"), 3, "restart failure: n0.0 exited with status 1 at 0.000000000s", 0, 0},
		{"4 a phantom survives", replace(ls, end17387, strings.Replace(end17387, "other 0", "other 1", 1)), 1, "phantom-delivery: the consumer received 1 message bodies", 1, 1},
		{"5 a client crash survives", replace(ls, exitC17387, "12.000000000 n1.0  exit 2"), 1, "client crash: n1.0 exited with status 2", 1, 1},
		{"6 harness-incomplete survives", dropLines(ls, "CLIENT dump drained"), 1, notDrained, 1, 1},
		// Walk siblings: an unexcused incarnation before an excused one
		// (n0.0 killed, n0.9 a mkdir fail-stop: a last-only walk fires), and
		// no server line before the end line with no excused exit
		// (condition 2).
		{"walk: an unexcused incarnation before an excused one", replace(replace(ls, exit17387, "0.000000000 n0.0  exit 137"), end17387, append(n09, end17387)...), 2, "", 0, 1},
		{"no server line before the end line, no excused exit", dropLines(ls, " n0.0 "), 2, "", 0, 0},
		// Condition 1's two legs: an ack in the trace, or one at the end line.
		{"an ack in the trace", after(ls, "EV pub.inv id=c0-0", "2.000000000 n1.0  | EV pub.ok id=c0-0"), -1, "", 0, 1},
		{"an ack at the end line", replace(ls, end17387, strings.Replace(end17387, "acked 0", "acked 1", 1)), -1, "", 0, 1},
	} {
		r := Check(join(c.lines), Config{Servers: 1})
		if c.viols >= 0 && len(r.Violations) != c.viols {
			t.Errorf("%s: want %d violations; got %v", c.name, c.viols, r.Violations)
		}
		if w := startupWarnings(r); w != c.warnings || len(r.Excused) != c.excused {
			t.Errorf("%s: want %d startup warnings and %d excused; got %v / %v", c.name, c.warnings, c.excused, r.Warnings, r.Excused)
		}
		for _, v := range checker.Texts(r.Violations) {
			vacuity := v == vacuousNoAck || strings.HasPrefix(v, noAckedLoss)
			if (c.warnings == 1 && vacuity) || (!vacuity && c.keep != "" && !strings.HasPrefix(v, c.keep)) {
				t.Errorf("%s: violation %q, want only %q kept", c.name, v, c.keep)
			}
		}
		if c.warnings == 0 && c.viols >= 2 && (violations(r, vacuousNoAck) != 1 || violations(r, noAckedLoss) != 1) {
			t.Errorf("%s: want both vacuity lines kept; got %v", c.name, r.Violations)
		}
	}
}

// Rule S's came-back control on seed 5851's run (mkdir-eio) made vacuous: the
// publishes, acks, effects and receipts dropped and the counters zeroed (the
// edit TestEndLineWithZeroAcks makes on faultfree, plus the dump counters).
// n0.0's mkdir exit is still excused, but n0.1 and n0.2 spawn before the end
// line and served, so the run stays a vacuous-run violation.
func TestVacuousRunWithServersUpStaysViolating(t *testing.T) {
	ls := edit(load(t, "mkdir-eio"), func(l string) []string {
		for _, s := range []string{" EV pub.ok", "EV ack scope=nsq", "EV effect scope=nsq", "EV recv"} {
			if strings.Contains(l, s) {
				return nil
			}
		}
		l = strings.Replace(l, "CLIENT dump start acked 238", "CLIENT dump start acked 0", 1)
		l = strings.Replace(l, "CLIENT dump drained recv=238 missing=0 acked=238", "CLIENT dump drained recv=0 missing=0 acked=0", 1)
		return keep(strings.Replace(l, "CLIENT DONE puts 238 acked 238 recv 238 dups 1 other 0", "CLIENT DONE puts 238 acked 0 recv 0 dups 0 other 0", 1))
	})
	r := Check(join(ls), Config{Servers: 1})
	if violations(r, "vacuous run") != 1 || violations(r, vacuousNoAck) != 1 || startupWarnings(r) != 0 || len(r.Excused) != 1 {
		t.Fatalf("want the vacuous run kept and no startup warning; got %s / %v / %v / %v", r.Summary(), r.Violations, r.Warnings, r.Excused)
	}
}

// serverIncarnationsBefore: server lines only, in first-appearance order, once
// each, none at or after end.
func TestServerIncarnationsBefore(t *testing.T) {
	tr := "0.000000000 n0.0  spawn\n0.000000000 n1.0  spawn\n1.000000000 n0.0  exit 1\n2.000000000 n0.2  spawn\n2.000000000 n0.1  spawn\n3.000000000 n0.3  spawn\n"
	end := strings.Index(tr, "3.000000000")
	for _, c := range []struct {
		servers int
		want    string
	}{{1, "[n0.0 n0.2 n0.1]"}, {2, "[n0.0 n1.0 n0.2 n0.1]"}} {
		if got := fmt.Sprint(serverIncarnationsBefore([]byte(tr), end, c.servers)); got != c.want {
			t.Errorf("servers %d: got %s, want %s", c.servers, got, c.want)
		}
	}
}

// Rule S's drop set is exactly its two lines: each violation class that can
// sit next to S in a startup-failed run stays, one edit of the recorded run at
// a time and all of them at once. S still fires in every row (one startupEIO
// warning, n0.0's exit still the one excuse), so a widened drop set (every
// ack-without-effect, or every harness ack) shows as a missing violation.
func TestStartupFailedKeepsEveryOtherViolation(t *testing.T) {
	ls := load(t, "startup-eio-vacuous")
	type row struct {
		name string
		do   func([]string) []string
		want []string // the prefixes of exactly the kept violations
	}
	rows := []row{
		// The review's probe P1: the client stopped before the dump decided.
		{"another harness ack-without-effect", func(ls []string) []string {
			return dropLines(ls, "EV effect scope=harness id=dump-undecided")
		}, []string{`ack-without-effect: "dump-undecided" (scope "harness")`}},
		{"an nsq-scope ack-without-effect", func(ls []string) []string {
			return replace(ls, end17387, "12.000000000 n1.0  | EV ack scope=nsq id=c0-0", end17387)
		}, []string{`ack-without-effect: "c0-0" (scope "nsq")`, "harness-incomplete: the consume drained but 1 of the 0 acked publishes were released as acks"}},
		{"a restart failure after the end line", func(ls []string) []string {
			return replace(ls, "47.000000000 n0.2  exit 137", "47.000000000 n0.2  exit 2")
		}, []string{"restart failure: n0.2 exited with status 2 at 47.000000000s"}},
		{"a phantom", func(ls []string) []string {
			return replace(ls, end17387, strings.Replace(end17387, "other 0", "other 1", 1))
		}, []string{"phantom-delivery: the consumer received 1 message bodies"}},
		{"a client crash", func(ls []string) []string {
			return replace(ls, exitC17387, "12.000000000 n1.0  exit 2")
		}, []string{"client crash: n1.0 exited with status 2"}},
		{"harness-incomplete", func(ls []string) []string { return dropLines(ls, "CLIENT dump drained") }, []string{notDrained}},
	}
	// "All at once" leaves out the last row: without the drained line the
	// nsq row's released-ack line cannot be printed.
	some := rows[:len(rows)-1]
	all := row{name: "all at once", do: func(ls []string) []string {
		for _, c := range some {
			ls = c.do(ls)
		}
		return ls
	}}
	for _, c := range some {
		all.want = append(all.want, c.want...)
	}
	for _, c := range append(rows, all) {
		r := Check(join(c.do(ls)), Config{Servers: 1})
		if startupWarnings(r) != 1 || len(r.Excused) != 1 || !strings.Contains(r.Excused[0], whyMkdir) {
			t.Errorf("%s: want rule S to fire with n0.0's excuse; got %v / %v", c.name, r.Warnings, r.Excused)
		}
		got := checker.Texts(r.Violations)
		for _, p := range c.want {
			i := slices.IndexFunc(got, func(v string) bool { return strings.HasPrefix(v, p) })
			if i < 0 {
				t.Errorf("%s: violation %q dropped; got %v", c.name, p, r.Violations)
				continue
			}
			got = slices.Delete(got, i, i+1)
		}
		if len(got) != 0 {
			t.Errorf("%s: unexpected violations %v (all: %v)", c.name, got, r.Violations)
		}
	}
}

// startupFailed on its own drops exactly vacuousNoAck and the no-acked-put
// harness ack, in every position among the others; a line that shares only
// one of their parts (the no-acked-put id in another scope or outside an
// ack-without-effect, the vacuity line's start) stays.
func TestStartupFailedDropSet(t *testing.T) {
	drop := []string{vacuousNoAck, noAckedLoss + " acknowledged by n1.0@12.000000000 but no effect was ever recorded"}
	stay := []string{
		`ack-without-effect: "dump-undecided" (scope "harness") acknowledged by n1.0@0.000000000 but no effect was ever recorded`,
		`ack-without-effect: "c0-0" (scope "nsq") acknowledged by n1.0@12.000000000 but no effect was ever recorded`,
		`ack-without-effect: "no-acked-put" (scope "nsq") acknowledged by n1.0@12.000000000 but no effect was ever recorded`,
		"vacuous run: the client never printed CLIENT DONE (workload did not run to its end)",
		`harness-incomplete: the guest's "no-acked-put" (scope "harness") ack was not checked`,
		"restart failure: n0.2 exited with status 2 at 47.000000000s",
		"phantom-delivery: the consumer received 1 message bodies that the client never published",
		"client crash: n1.0 exited with status 2 at 12.000000000s (harness)",
		notDrained + " (failed=false), so durability of the 0 acked publishes was not observed",
	}
	in := append(slices.Clone(stay), drop...)
	for k := range in {
		r := &Report{Violations: newViolations(append(slices.Clone(in[k:]), in[:k]...)...)}
		r.startupFailed([]string{"why a", "why b"})
		got, want := checker.Texts(r.Violations), slices.Clone(stay)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("rotation %d: kept %v, want %v", k, r.Violations, stay)
		}
		if len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], startupEIO) ||
			!strings.Contains(r.Warnings[0], "(why a; why b), so no publish") {
			t.Errorf("rotation %d: warnings %v", k, r.Warnings)
		}
	}
}

// Rule S with two excused startup fail-stops before the client's end line
// (the review's probe P2): n0.0 at 0 s and n0.9 at 11.9 s, both mkdir EIOs.
// Every server incarnation in the window is excused, so S fires, and its one
// warning names both excuses in exit order, as Excused lists them.
func TestStartupEIOVacuousTwoExcused(t *testing.T) {
	r := Check(join(replace(load(t, "startup-eio-vacuous"), end17387, append(slices.Clone(n09At119), end17387)...)), Config{Servers: 1})
	if len(r.Violations) != 0 || len(r.Warnings) != 1 || startupWarnings(r) != 1 || len(r.Excused) != 2 {
		t.Fatalf("want V=[] W=1 E=2; got %s / %v / %v / %v", r.Summary(), r.Violations, r.Warnings, r.Excused)
	}
	why09 := "n0.9 could not create its data directory /data (injected disk: EIO mkdir data at 11.900000000s)"
	w := r.Warnings[0]
	if i, j := strings.Index(w, "("+whyMkdir), strings.Index(w, "; "+why09); i < 0 || j < i {
		t.Fatalf("the warning must name n0.0's excuse, then n0.9's; got %s", w)
	}
	if !strings.Contains(r.Excused[0], whyMkdir) || !strings.Contains(r.Excused[1], why09) {
		t.Fatalf("Excused out of exit order: %v", r.Excused)
	}
}

// The excuse names the failing incarnation as n<node>.<inc>, so only a case
// where the node and the incarnation differ tells the two apart (the recorded
// n0.2 has node 0, and a swap of the two would still print a plausible name).
// The 1165 trace is renamed in the one incarnation's lines: n0.2 becomes n0.7
// (node 0), or n1.2 (node 1, with the client n1.0 moved to n2.0 so that node 1
// is a server and Servers is 2).
func TestStartupMetaEIONamesNodeAndIncarnation(t *testing.T) {
	for _, c := range []struct {
		name    string
		servers int
		to      string // the failing incarnation's new "n<node>.<inc>"
		client  bool   // move the client n1.0 to n2.0
	}{
		{"node 0, incarnation 7", 1, "n0.7", false},
		{"node 1, incarnation 2", 2, "n1.2", true},
	} {
		ls := load(t, "meta-persist-eio")
		rename := func(from, to string) {
			re := regexp.MustCompile(`^(\d+\.\d{9}) ` + regexp.QuoteMeta(from) + ` `)
			for i, l := range ls {
				ls[i] = re.ReplaceAllString(l, "${1} "+to+" ")
			}
		}
		if c.client {
			rename("n1.0", "n2.0")
		}
		rename("n0.2", c.to)
		trace := join(ls)
		why := c.to + " " + whyStart
		wantLine := "restart failure: " + c.to + " exited with status 1 at 12.590392819s [excused: " + why
		r := Check(trace, Config{Servers: c.servers})
		kept, excused := restartFailures(r)
		if !r.OK() || kept != 0 || excused != 1 || len(r.Excused) != 1 || !strings.HasPrefix(r.Excused[0], wantLine) {
			t.Fatalf("%s: want ok with the one excused line %q...; got %s / %v / %v", c.name, wantLine, r.Summary(), r.Violations, r.Excused)
		}
		got, whys := (&Report{}).exits(trace, c.servers)
		if len(got) != 1 || !got[c.to] || len(whys) != 1 || !strings.HasPrefix(whys[0], why) {
			t.Fatalf("%s: want the excused map {%s}; got %v / %v", c.name, c.to, got, whys)
		}
	}
}
