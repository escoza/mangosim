package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestRun checks both arms natively: with no power loss each acknowledges
// NumMsgs messages and loses none.
func TestRun(t *testing.T) {
	for _, arm := range []string{"after", "bug"} {
		var out bytes.Buffer
		bug := arm == "bug"
		if rc := run(bug, &out); rc != 0 {
			t.Errorf("run(bug=%v) = %d, want 0; output:\n%s", bug, rc, out.String())
		}
		if want := "ok " + arm + " arm: 6 acknowledged messages recovered\n"; out.String() != want {
			t.Errorf("run(bug=%v) printed %q, want %q", bug, out.String(), want)
		}
		if strings.Contains(out.String(), "LOST") {
			t.Errorf("run(bug=%v) lost a message with no power loss:\n%s", bug, out.String())
		}
	}
}
