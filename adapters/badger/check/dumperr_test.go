package check

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// The guest's "DUMPERR <err>" line of a step other than the reopen ("close:",
// "read journal:"), and an open DUMPERR followed by one of those, is a log line
// only: this package's verdict and the sweep's (checker.Check) are the same
// with and without it, even when the error text names FATAL, an errno or an
// exit. The last DUMPERR before the dump-failed ack decides (checker SPEC.md
// invariant 25).
func TestDumpErrLineIgnored(t *testing.T) {
	tr := started()
	for _, e := range []string{"open /data: crc error", "close: db is closed FATAL input/output error", "read journal: exit 1"} {
		tr.say(0, "DUMPERR "+e)
	}
	with := failed(tr, 3).exit(1, 0).bytes()
	without := regexp.MustCompile(`(?m)^.*\| DUMPERR .*\n`).ReplaceAll(with, nil)
	if len(without) == len(with) {
		t.Fatal("fixture has no DUMPERR line")
	}
	if a, b := Check(with, Config{Servers: 1}), Check(without, Config{Servers: 1}); !reflect.DeepEqual(a, b) {
		t.Fatalf("check verdict moved by DUMPERR:\nwith    %v\nwithout %v", a.Violations, b.Violations)
	}
	a, b := checker.Check(with, 1), checker.Check(without, 1)
	a.CheckTime, b.CheckTime = 0, 0 // wall time
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("checker verdict moved by DUMPERR:\nwith    %v\nwithout %v", a.Violations, b.Violations)
	}
}

// A "DUMPERR open ..." line (the dump's reopen failed with the store's own
// error) adds the kit's "store unreadable" line right after the dump-failed
// violation, and nothing else moves.
func TestDumpErrOpenAddsStoreUnreadable(t *testing.T) {
	tr := started()
	tr.say(0, "DUMPERR open /data: store table 4 is missing")
	with := failed(tr, 3).exit(1, 0).bytes()
	without := regexp.MustCompile(`(?m)^.*\| DUMPERR .*\n`).ReplaceAll(with, nil)
	a, b := Check(with, Config{Servers: 1}), Check(without, Config{Servers: 1})
	var su, rest []string
	for _, v := range checker.Texts(a.Violations) {
		if strings.HasPrefix(v, "store unreadable: ") {
			su = append(su, v)
		} else {
			rest = append(rest, v)
		}
	}
	if len(su) != 1 || !strings.Contains(su[0], "(dump reopen): open /data: store table 4 is missing (no disk error injected on n0 before it)") {
		t.Fatalf("store unreadable lines %q", su)
	}
	if !reflect.DeepEqual(rest, checker.Texts(b.Violations)) || !reflect.DeepEqual(a.Warnings, b.Warnings) {
		t.Fatalf("more than the class moved:\nwith    %q\nwithout %q", checker.Texts(a.Violations), checker.Texts(b.Violations))
	}
}
