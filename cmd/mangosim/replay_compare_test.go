package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// bodyRefused is ReadTraceFile's refusal of a body that is not the one its
// header's trace_sha256 names.
const bodyRefused = "trace body does not match its header (edited or truncated)"

// writeDamaged writes edit(raw of src) next to the test and returns its path.
func writeDamaged(t *testing.T, src, name string, edit func([]byte) []byte) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, edit(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// headLines is `head -n n`: the first n lines of b, header line included.
func headLines(b []byte, n int) []byte {
	var out []byte
	for i := 0; i < n && len(b) > 0; i++ {
		l, rest, _ := bytes.Cut(b, []byte("\n"))
		out = append(append(out, l...), '\n')
		b = rest
	}
	return out
}

// A damaged trace body (CRLF, `head -n 200`, an extra line, a header without
// trace_sha256) is refused, exit 2, by mangosim replay's file form and its
// -from form, and by shrink -exec; it is never a DIFFERS (exit 3) with two
// equal hashes. The intact file still replays identically (control A).
func TestReplayRefusesDamagedBody(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 1, 0, 3*time.Second)
	if rc, so, se := replayArgs(t, wasmPath, trace); rc != 0 || !strings.Contains(so, "trace identical to "+trace) {
		t.Fatalf("A, the intact trace: rc=%d\n%s\n%s", rc, so, se)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(raw, []byte("\n")); n <= 200 {
		t.Fatalf("the trace has %d lines; head -n 200 would not truncate it", n)
	}
	damaged := map[string]string{
		"B CRLF":            writeDamaged(t, trace, "crlf.txt", func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n")) }),
		"C head -n 200":     writeDamaged(t, trace, "trunc.txt", func(b []byte) []byte { return headLines(b, 200) }),
		"extra line":        writeDamaged(t, trace, "extra.txt", func(b []byte) []byte { return append(b, "9.000000000 sim x\n"...) }),
		"no trace_sha256":   writeDamaged(t, trace, "nosha.txt", func(b []byte) []byte { return bytes.Replace(b, []byte(`"trace_sha256":"`+h.TraceSHA256+`",`), nil, 1) }),
		"one byte flipped":  writeDamaged(t, trace, "flip.txt", func(b []byte) []byte { b[len(b)-2] ^= 1; return b }),
		"last line dropped": writeDamaged(t, trace, "short.txt", func(b []byte) []byte { return headLines(b, bytes.Count(b, []byte("\n"))-1) }),
	}
	for name, p := range damaged {
		want := bodyRefused
		if name == "no trace_sha256" {
			want = "trace header has no trace_sha256"
		}
		for _, args := range [][]string{{p}, {"-from", p, "-at", "1s", "-stop", "2s"}} {
			rc, so, se := replayArgs(t, wasmPath, args...)
			if rc != 2 || !strings.Contains(se, want) || strings.Contains(so, "DIFFERS") || strings.Contains(so, "matches") {
				t.Errorf("%s, replay %v: rc=%d, want 2 and %q\n%s\n%s", name, args, rc, want, so, se)
			}
		}
	}
}

// shrink -exec reads its trace through the same parser: a damaged exec trace
// is refused (exit 2) before anything is run.
func TestShrinkExecRefusesDamagedBody(t *testing.T) {
	h := host.NewHeader([]byte("w"), 1, nil, disk.Strict)
	h.Target = "exec:TestX"
	good := h.Marshal([]byte("0.000000000 n0.0 spawn\n1.000000000 sim stop\n"))
	p := filepath.Join(t.TempDir(), "exec.txt")
	if err := os.WriteFile(p, append(good, "2.000000000 sim x\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", p}, &so, &se); rc != 2 || !strings.Contains(se.String(), bodyRefused) {
		t.Fatalf("shrink -exec of a damaged exec trace: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
	so.Reset()
	se.Reset()
	if rc := replayCmd([]string{p}, &so, &se); rc != 2 || !strings.Contains(se.String(), bodyRefused) {
		t.Fatalf("replay of a damaged exec trace: rc=%d\n%s\n%s", rc, so.String(), se.String())
	}
}

// resumedAt is the snapshot time a -from replay printed ("resumed at X (asked").
var resumedAt = regexp.MustCompile(`resumed at (\S+) \(asked`)

// `replay -from T -at D -stop S` compares only the trace before S, so it
// refuses (exit 2) every S that leaves no event after the resume point to
// compare: S before or at -at (the flag check, before any run), S between -at
// and the snapshot time, and S at or before the first event after the
// snapshot. S just past that event compares (control), and so does a window
// well inside the run (D3). -at 1s, because seed 1 resumes at 1.005s there
// (at 2s, where the clients start, the snapshot is at 2s itself). A short
// window ends before the clients start, so its comparison can be
// INCONCLUSIVE (exit 1): a control passes with exit 0 or 1 and "matches".
func TestReplayFromStopBeforeResume(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	trace, _ := seedTrace(t, wasm, 1, 0, 4*time.Second)
	const at = time.Second
	flagRefused := "is not after -at"
	nothing := "nothing was compared"
	refuse := func(row string, stop time.Duration, want string) {
		t.Helper()
		rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String(), "-stop", stop.String())
		if rc != 2 || !strings.Contains(se, want) || strings.Contains(so, "matches") {
			t.Errorf("%s: -stop %v: rc=%d, want 2 and %q\n%s\n%s", row, stop, rc, want, so, se)
		}
		if want == flagRefused && strings.Contains(so, "resumed at") {
			t.Errorf("%s: -stop %v: refused after the resume, want before the snapshot\n%s", row, stop, so)
		}
	}
	refuse("D, -stop before -at", at/2, flagRefused)
	refuse("-stop 1ns before -at", at-1, flagRefused)
	refuse("-stop == -at", at, flagRefused)

	rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", at.String())
	m := resumedAt.FindStringSubmatch(so)
	if rc != 0 || m == nil {
		t.Fatalf("-at %v: rc=%d\n%s\n%s", at, rc, so, se)
	}
	snapAt, err := time.ParseDuration(m[1])
	if err != nil || snapAt <= at {
		t.Fatalf("resumed at %q (%v): want a snapshot after -at %v, so the (at, snapshot] rows have a window", m[1], err, at)
	}
	refuse("-stop 1ns after -at", at+1, nothing)
	refuse("-stop between -at and the snapshot", at+(snapAt-at)/2, nothing)
	refuse("-stop == snapshot time", snapAt, nothing)

	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	hdr, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Duration(-1) // the first event of the recorded trace after the snapshot
	for l := range bytes.Lines(body) {
		ts, ok := parseTraceTime(l[:max(bytes.IndexByte(l, ' '), 0)])
		if ok && ts > snapAt {
			first = ts
			break
		}
	}
	if first < 0 || first >= 4*time.Second {
		t.Fatalf("no event after the snapshot %v in the recorded trace", snapAt)
	}
	refuse("-stop == the first event after the snapshot", first, nothing)
	if first-1 > snapAt {
		refuse("-stop 1ns before the first event after the snapshot", first-1, nothing)
	}
	for _, c := range [][2]time.Duration{{at, first + 1}, {at, 3 * time.Second}} {
		rc, so, se := replayArgs(t, wasmPath, "-from", trace, "-at", c[0].String(), "-stop", c[1].String())
		if (rc != 0 && rc != 1) || !strings.Contains(so, "trace matches "+trace) || !strings.Contains(so, "compared only up to virtual time "+c[1].String()) {
			t.Errorf("-at %v -stop %v: rc=%d, want 0 or 1 and a comparison\n%s\n%s", c[0], c[1], rc, so, se)
		}
	}

	// One side only has an event after the resume point: a divergence, so
	// DIFFERS (exit 3), never "nothing was compared". The recorded body is
	// edited and re-hashed through Header.Marshal, so ReadTraceFile takes it.
	// Cell (resumed some, recorded none): the recorded events after the
	// snapshot are removed. Cell (resumed none, recorded some): the recorded
	// trace gains an event 1ns after the snapshot, and -stop is the resumed
	// run's first event after it.
	if first-1 <= snapAt {
		t.Fatalf("the first event after the snapshot %v is at %v: no room for an event between them", snapAt, first)
	}
	var cut, extra []byte
	added := false
	for l := range bytes.Lines(body) {
		ts, ok := parseTraceTime(l[:max(bytes.IndexByte(l, ' '), 0)])
		if ok && ts > snapAt {
			if !added {
				extra, added = append(extra, stampLine(snapAt+1, "sim x")...), true
			}
		} else {
			cut = append(cut, l...)
		}
		extra = append(extra, l...)
	}
	for _, c := range []struct {
		row  string
		body []byte
		stop time.Duration
	}{
		{"resumed some, recorded none", cut, 3 * time.Second},
		{"resumed none, recorded some", extra, first},
	} {
		p := filepath.Join(t.TempDir(), "edited.txt")
		if err := os.WriteFile(p, hdr.Marshal(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		rc, so, se := replayArgs(t, wasmPath, "-from", p, "-at", at.String(), "-stop", c.stop.String())
		if rc != 3 || !strings.Contains(so, "trace DIFFERS from "+p) || strings.Contains(se, nothing) {
			t.Errorf("%s: -at %v -stop %v: rc=%d, want 3 and DIFFERS\n%s\n%s", c.row, at, c.stop, rc, so, se)
		}
	}
}

// stampLine is a trace line stamped at virtual time ts, as host/sim.go writes it.
func stampLine(ts time.Duration, rest string) string {
	return fmt.Sprintf("%d.%09d %s\n", ts/time.Second, ts%time.Second, rest)
}

// nothingCompared refuses only when neither trace has an event after the
// resume point: all four cells of {resumed run has one, has none} x
// {recorded trace has one, has none}, with each side's last event at, 1ns
// before and 1ns after the resume point, and lines with no valid stamp.
func TestNothingComparedCells(t *testing.T) {
	const at = 1005 * time.Millisecond
	prefix := stampLine(0, "n0.0 spawn") + stampLine(at/2, "n0.1 send")
	sides := []struct {
		name  string
		body  string
		after bool
	}{
		{"empty", "", false},
		{"prefix only", prefix, false},
		{"last event 1ns before", prefix + stampLine(at-1, "n0.0 recv"), false},
		{"last event at the resume point", prefix + stampLine(at, "n0.0 recv"), false},
		{"unstamped lines after", prefix + "garbage line\n9.5 n0.0 short stamp\n", false},
		{"event 1ns after", prefix + stampLine(at+1, "n0.0 recv"), true},
		{"event well after, no newline", prefix + strings.TrimSuffix(stampLine(3*time.Second, "sim stop"), "\n"), true},
	}
	for _, g := range sides {
		for _, w := range sides {
			want := !g.after && !w.after
			if got := nothingCompared([]byte(g.body), []byte(w.body), at); got != want {
				t.Errorf("resumed %q, recorded %q: nothingCompared=%v, want %v", g.name, w.name, got, want)
			}
		}
	}
}
