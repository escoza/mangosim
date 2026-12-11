package checker

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The errno text leg of the restart backing window (restartDiskWindow,
// legs.errnoAt, SPEC.md "restartBacked"): an injected disk error strictly
// before an `exit 1` backs it only when the exit's FATAL names an injected
// errno (carriesInjectedErrno) or is a FAILSTOP; one at the exit's instant
// backs any FATAL. Both readers of the rule, restartBacked and unbackedExit,
// go through legs.diskErrnosAt, so every row also checks they agree.

const (
	elDumpFailed = `ack-without-effect: "dump-failed" (scope "harness")`
	elRFOpen     = `ack-without-effect: "restart-failed-open"`
	elSU         = "store unreadable: n0.1 "
	elInconcl    = `inconclusive: "dump-failed"`
)

// elTrace is n0's second incarnation failing its startup with an exit 1 at
// 3.000 s: n0.0 is killed at 2 s, n0.1 spawns at 2.5 s, takes the disk line
// disk at instant diskAt (none when disk is ""), optionally prints
// SERVER up at 2.550 s, then prints fatal and exits 1 at 3.000 s. n1.0, the
// client, acks dump-failed at 19.9 s. acked adds an acked put on n1.0 and a
// restart-failed-open ack on n0.1 at its exit. extra lines are appended
// before the client's final lines.
func elTrace(disk, diskAt, fatal string, served, acked bool, extra ...string) []byte {
	ls := []string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"0.001000000 n1.0  | EV ack scope=harness id=dump-undecided",
	}
	if acked {
		ls = append(ls, "1.000000000 n1.0  | EV ack scope=kv id=c0-1")
	}
	ls = append(ls, "2.000000000 n0.0  KILL", "2.000000000 n0.0  exit 137", "2.500000000 n0.1  spawn")
	type tl struct{ at, line string }
	var mid []tl
	if served {
		mid = append(mid, tl{"2.550000000", "2.550000000 n0.1  | SERVER up 127.0.0.1:7000"})
	}
	if disk != "" {
		mid = append(mid, tl{diskAt, diskAt + " n0.1  " + disk})
	}
	for _, e := range extra {
		mid = append(mid, tl{strings.Fields(e)[0], e})
	}
	slices.SortStableFunc(mid, func(a, b tl) int { return strings.Compare(a.at, b.at) })
	for _, m := range mid {
		ls = append(ls, m.line)
	}
	ls = append(ls, "3.000000000 n0.1  | FATAL "+fatal)
	if acked {
		ls = append(ls, "3.000000000 n0.1  | EV ack scope=harness id=restart-failed-open")
	}
	ls = append(ls, "3.000000000 n0.1  exit 1",
		"19.900000000 n1.0  | EV ack scope=harness id=dump-failed",
		"19.900000000 n1.0  | EV effect scope=harness id=dump-undecided",
		"19.900000000 n1.0  exit 0")
	return []byte(strings.Join(ls, "\n") + "\n")
}

// elOutcome is the dump-failed verdict CheckKit gives a trace with no acked
// write: "I" the inconclusive warning and no violation, "V" the dump-failed
// ack-without-effect violation, "V+SU" that plus a store unreadable line for
// n0.1; anything else is described in full.
func elOutcome(tr []byte) string {
	r := CheckKit(tr, KitConfig{})
	got := Texts(r.Violations)
	hasPre := func(p string) bool {
		return slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, p) })
	}
	switch {
	case len(got) == 0 && hasWarn(r.Warnings, elInconcl):
		return "I"
	case len(got) == 1 && hasPre(elDumpFailed):
		return "V"
	case len(got) == 2 && hasPre(elDumpFailed) && hasPre(elSU):
		return "V+SU"
	}
	return fmt.Sprintf("viol=%q warn=%q", got, r.Warnings)
}

// elAgree checks that restartBacked and unbackedExit read the same backing
// for n0.1 on a not-served row: restartBacked has n0.1 exactly when
// unbackedExit returns "".
func elAgree(t *testing.T, name string, tr []byte) {
	t.Helper()
	_, rb := restartBacked(tr)["n0.1"]
	if ue := unbackedExit(tr); rb != (ue == "") {
		t.Errorf("%s: readers disagree: restartBacked has n0.1=%v, unbackedExit=%q", name, rb, ue)
	}
}

// TestBackingWindowNeedsErrnoText: the reproduction, the 12-row state matrix
// (errno text, served, disk error distance) for the badger and nutsdb texts,
// the ENOSPC pair, the #2044 path= field, the restartBacked rows and the
// mutant-killing rows (FAILSTOP, an errno FATAL at another instant, the
// strictly-before boundary at 1 ns, a non-FATAL errno line at the exit's
// instant).
func TestBackingWindowNeedsErrnoText(t *testing.T) {
	t.Run("reproduction", func(t *testing.T) {
		tr := []byte(strings.Join([]string{
			"0.000000000 n0.0  spawn",
			"0.000000000 n1.0  spawn",
			"0.001000000 n1.0  | EV ack scope=harness id=dump-undecided",
			"2.000000000 n0.0  KILL",
			"2.000000000 n0.0  exit 137",
			"2.500000000 n0.1  spawn",
			"2.500000000 n0.1  disk: EIO stat data",
			"2.515000000 n0.1  | FATAL open /data: planted failreopen: synthetic non-EIO open error",
			"2.515000000 n0.1  exit 1",
			"19.900000000 n1.0  | EV ack scope=harness id=dump-failed",
			"19.900000000 n1.0  | EV effect scope=harness id=dump-undecided",
		}, "\n") + "\n")
		want := []string{
			`ack-without-effect: "dump-failed" (scope "harness") acknowledged by n1.0@19.9s but no effect was ever recorded`,
			`store unreadable: n0.1 could not open its store at 2.515000000 (restart): open /data: planted failreopen: synthetic non-EIO open error (the last injected disk error on n0 before it was EIO at 2.500000000)`,
		}
		r := CheckKit(tr, KitConfig{})
		if got := Texts(r.Violations); !slices.Equal(got, want) {
			t.Errorf("violations\n%q\nwant\n%q\nwarnings %q", got, want, r.Warnings)
		}
		elAgree(t, "reproduction", tr)
	})

	adapters := []struct{ name, errText, otherText string }{
		{"badger", "open /data: input/output error", "open /data: store table 1 is missing"},
		{"nutsdb", "open /data: I/O error", "open /data: planted failreopen: synthetic non-EIO open error"},
	}
	// W: disk error at the exit (0), 15 ms before (w), 415 ms before (>)
	diskAt := map[string]string{"0": "3.000000000", "w": "2.985000000", ">": "2.585000000"}
	rows := []struct {
		n             int
		errno, served bool
		w, want       string
	}{
		{1, true, false, "0", "I"}, {2, true, false, "w", "I"}, {3, true, false, ">", "V"},
		{4, false, false, "0", "I"}, {5, false, false, "w", "V+SU"}, {6, false, false, ">", "V+SU"},
		{7, true, true, "0", "I"}, {8, true, true, "w", "I"}, {9, true, true, ">", "V"},
		{10, false, true, "0", "I"}, {11, false, true, "w", "V"}, {12, false, true, ">", "V"},
	}
	// disk line forms: today's, and #2044's with a trailing path= field
	disks := []struct{ name, eio, enospc string }{
		{"plain", "disk: EIO stat data", "disk: ENOSPC write ino=5 off=0 len=8 landed=0"},
		{"path", "disk: EIO write ino=5 off=0 len=8 landed=0 path=data/MANIFEST", "disk: ENOSPC write ino=5 off=0 len=8 landed=0 path=data/MANIFEST"},
		{"pending-fsync-path", "disk: fsync ino=5 EIO (pending errseq) path=data/MANIFEST", "disk: ENOSPC write ino=5 off=0 len=8 landed=0 path=data/MANIFEST"},
	}
	for _, dk := range disks {
		for _, a := range adapters {
			for _, row := range rows {
				fatal := a.otherText
				if row.errno {
					fatal = a.errText
				}
				name := fmt.Sprintf("%s/%s/row%d", dk.name, a.name, row.n)
				tr := elTrace(dk.eio, diskAt[row.w], fatal, row.served, false)
				if got := elOutcome(tr); got != row.want {
					t.Errorf("%s (errno=%v served=%v W=%s): got %s, want %s", name, row.errno, row.served, row.w, got, row.want)
				}
				if !row.served {
					elAgree(t, name, tr)
				}
			}
		}
		// ENOSPC pair, rows 2 and 5
		for _, c := range []struct {
			fatal, want string
		}{{"open /data: no space left on device", "I"}, {"open /data: store table 1 is missing", "V+SU"}} {
			tr := elTrace(dk.enospc, diskAt["w"], c.fatal, false, false)
			if got := elOutcome(tr); got != c.want {
				t.Errorf("%s/ENOSPC %q 15 ms after: got %s, want %s", dk.name, c.fatal, got, c.want)
			}
			elAgree(t, dk.name+"/ENOSPC", tr)
		}
	}

	// A FATAL whose errno text is followed by a path= field still names it.
	if got := elOutcome(elTrace(disks[1].eio, diskAt["w"], "write /data/000001.vlog: input/output error path=data/000001.vlog", false, false)); got != "I" {
		t.Errorf("errno FATAL with a trailing path= field, 15 ms after: got %s, want I", got)
	}

	// The restartBacked path: an acked put and a restart-failed-open ack on
	// n0.1. Trusted is a warning naming the ack; untrusted is its
	// ack-without-effect violation.
	for _, c := range []struct {
		errno, served bool
		w             string
		trusted       bool
	}{
		{true, false, "0", true}, {true, false, "w", true}, {true, false, ">", false},
		{false, false, "0", true}, {false, false, "w", false}, {false, false, ">", false},
		{true, true, "0", false}, {true, true, "w", false}, {false, true, "w", false},
	} {
		for _, a := range adapters {
			fatal := a.otherText
			if c.errno {
				fatal = a.errText
			}
			name := fmt.Sprintf("restartBacked/%s errno=%v served=%v W=%s", a.name, c.errno, c.served, c.w)
			tr := elTrace(disks[0].eio, diskAt[c.w], fatal, c.served, true)
			r := CheckKit(tr, KitConfig{})
			untrusted := slices.ContainsFunc(Texts(r.Violations), func(s string) bool { return strings.HasPrefix(s, elRFOpen) })
			trusted := !untrusted && hasWarn(r.Warnings, "restart-failed-open")
			if trusted != c.trusted || trusted == untrusted {
				t.Errorf("%s: trusted=%v untrusted=%v, want trusted=%v (viol=%q warn=%q)", name, trusted, untrusted, c.trusted, Texts(r.Violations), r.Warnings)
			}
			if _, rb := restartBacked(tr)["n0.1"]; rb != c.trusted {
				t.Errorf("%s: restartBacked has n0.1=%v, want %v", name, rb, c.trusted)
			}
			if !c.served {
				elAgree(t, name, tr)
			}
		}
	}

	// A FAILSTOP names its errno by kind (pebble prints it only on EIO or
	// ENOSPC), so an earlier disk error backs it, served or not.
	for _, served := range []bool{false, true} {
		tr := []byte(strings.Replace(string(elTrace(disks[0].eio, diskAt["w"], "x", served, false)),
			"| FATAL x", "| FAILSTOP io=eio op=sync err=pebble: sync failed", 1))
		if got := elOutcome(tr); got != "I" {
			t.Errorf("FAILSTOP 15 ms after EIO, served=%v: got %s, want I", served, got)
		}
		if _, rb := restartBacked(tr)["n0.1"]; !rb {
			t.Errorf("FAILSTOP 15 ms after EIO, served=%v: restartBacked does not have n0.1", served)
		}
	}

	// An errno FATAL at another instant of the incarnation does not lend its
	// text to the exit's non-errno FATAL.
	for _, a := range adapters {
		tr := elTrace(disks[0].eio, "2.980000000", a.otherText, false, false, "2.985000000 n0.1  | FATAL "+a.errText)
		if got := elOutcome(tr); got != "V+SU" {
			t.Errorf("%s: errno FATAL 15 ms before the exit's non-errno FATAL: got %s, want V+SU", a.name, got)
		}
		elAgree(t, a.name+" errno FATAL elsewhere", tr)
	}

	// The strictly-before boundary (restartfail.go "d.t < exitT"): a disk
	// error at the exit's instant backs any FATAL, one strictly before it
	// backs only an errno FATAL or a FAILSTOP, and 1 ns is already strictly
	// before. dists is the disk error's distance from the exit 1 at 3.000 s.
	dists := []struct{ name, at string }{
		{"0", "3.000000000"},
		{"1ns", "2.999999999"},
		{"500us", "2.999500000"},
		{"1ms", "2.999000000"},
		{"15ms", "2.985000000"},
	}
	for _, a := range adapters {
		for _, d := range dists {
			cases := []struct {
				errno  bool
				want   string
				backed bool
			}{
				{true, "I", true},
				{false, "V+SU", false},
			}
			if d.name == "0" {
				cases[1].want, cases[1].backed = "I", true
			}
			for _, c := range cases {
				fatal := a.otherText
				if c.errno {
					fatal = a.errText
				}
				name := fmt.Sprintf("%s/dist-%s/errno=%v", a.name, d.name, c.errno)
				tr := elTrace(disks[0].eio, d.at, fatal, false, false)
				if got := elOutcome(tr); got != c.want {
					t.Errorf("%s: got %s, want %s", name, got, c.want)
				}
				if _, rb := restartBacked(tr)["n0.1"]; rb != c.backed {
					t.Errorf("%s: restartBacked has n0.1=%v, want %v", name, rb, c.backed)
				}
				elAgree(t, name, tr)
			}
		}
	}

	// Only the exit's own FATAL (or a FAILSTOP) lends errno text to the exit's
	// instant (restartfail.go errnoAt): a non-FATAL guest line at that instant
	// that names the injected errno — a DUMPERR open naming the EIO the guest
	// got past — does not, so the exit stays unbacked.
	for _, a := range adapters {
		tr := elTrace(disks[0].eio, diskAt["w"], a.otherText, false, false,
			"3.000000000 n0.1  | DUMPERR "+a.errText)
		if got := elOutcome(tr); got != "V+SU" {
			t.Errorf("%s: a DUMPERR naming the errno at the exit's instant: got %s, want V+SU", a.name, got)
		}
		if _, rb := restartBacked(tr)["n0.1"]; rb {
			t.Errorf("%s: a DUMPERR naming the errno at the exit's instant: restartBacked has n0.1", a.name)
		}
		elAgree(t, a.name+" DUMPERR at the exit's instant", tr)
	}
}
