package raftcmd

import (
	"bytes"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

const change = "host changed from exe:aaaaaaaaaaaa to exe:bbbbbbbbbbbb"

// An identical replay after a host change with violations says the checks were
// not compared with the recording, as mangosim replay does.
func TestReportReplayChecksNote(t *testing.T) {
	var b bytes.Buffer
	if code := reportReplay(&b, "t.txt", false, change, 2, "h1", "h1"); code != 0 {
		t.Fatalf("code %d, want 0 (the caller exits 1 on the violations)", code)
	}
	out := b.String()
	if !strings.Contains(out, "replay: trace identical to t.txt despite the change ("+change+")") || !strings.Contains(out, host.ReplayChecksNote) {
		t.Fatalf("missing the checks note:\n%s", out)
	}
	if strings.Contains(out, "reproduced") || strings.Contains(out, "as recorded") {
		t.Fatalf("must not claim the violations are the recorded ones:\n%s", out)
	}
}

func TestReportReplayNoNoteWithoutViolationsOrChange(t *testing.T) {
	for _, c := range []struct {
		hostChange string
		nViol      int
	}{{change, 0}, {"", 3}, {"", 0}} {
		var b bytes.Buffer
		if code := reportReplay(&b, "t.txt", false, c.hostChange, c.nViol, "h1", "h1"); code != 0 {
			t.Fatalf("%+v: code %d", c, code)
		}
		if strings.Contains(b.String(), host.ReplayChecksNote) {
			t.Fatalf("%+v: unexpected checks note:\n%s", c, b.String())
		}
	}
}

func TestReportReplayDiffers(t *testing.T) {
	var b bytes.Buffer
	if code := reportReplay(&b, "t.txt", true, change, 1, "h1", "h2"); code != 3 || !strings.Contains(b.String(), "NOT REPRODUCED") || !strings.Contains(b.String(), "(hash h1 vs h2)") {
		t.Fatalf("host change: code %d\n%s", code, b.String())
	}
	b.Reset()
	if code := reportReplay(&b, "t.txt", true, "", 1, "h1", "h2"); code != 1 || !strings.Contains(b.String(), "replay: trace DIFFERS from t.txt (hash h1 vs h2)") {
		t.Fatalf("no host change: code %d\n%s", code, b.String())
	}
}
