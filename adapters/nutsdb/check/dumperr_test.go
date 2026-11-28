package check

import (
	"reflect"
	"regexp"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// The guest's "DUMPERR <err>" line (a failed dump reopen) is a log line only:
// this package's verdict and the sweep's (checker.Check) are the same with and
// without it, even when the error text names FATAL, an errno or an exit.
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
