package raftcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// -dropfaults is the one-step faults-off control: the plan -faultsout would
// write, its fault list emptied, run as -plan runs one. Through the binary
// and the real raft guest:
//   - for three seeds, its trace body is byte-identical to the manual path
//     (-faultsout, edit the plan's faults to [], -plan), and the printed
//     trace_sha256 is the same;
//   - for one seed with -faults 9 (the default is 6), the same checks: the
//     plan -dropfaults runs is generated from the run's own options;
//   - its trace keeps the faulted run's lines up to the first fault firing
//     (the generator's draws are still made, so every message delay is the
//     faulted run's), and it has no fault lines at all.
//
// The trace *files* are not byte-identical: the header's args name the flag
// that made the run (-dropfaults against -plan <file>), as they must. The
// body and its sha256 are the run identity, and those are compared.
func TestDropFaultsControl(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	base := func(args ...string) (int, string) {
		b, err := exec.Command(bin, append([]string{"raftsim", "-wasm", wasm}, args...)...).CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(b)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(b)
	}
	mangosim := func(args ...string) (int, string) {
		b, err := exec.Command(bin, args...).CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(b)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(b)
	}
	traceHash := func(t *testing.T, out string) string {
		t.Helper()
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(l, "seed="); ok {
				for _, f := range strings.Fields(v) {
					if h, ok := strings.CutPrefix(f, "trace_sha256="); ok {
						return h
					}
				}
			}
		}
		t.Fatalf("no trace_sha256 line in output:\n%s", out)
		return ""
	}
	readTrace := func(t *testing.T, path string) (host.Header, []byte) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		h, body, err := host.ReadTraceFile(b, host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		return h, body
	}
	// manual is the manual control: edit the written plan's "faults" to [] in
	// its JSON, with no help from the code under test.
	manual := func(t *testing.T, plan string) string {
		t.Helper()
		b, err := os.ReadFile(plan)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m["faults"]; !ok {
			t.Fatalf("%s has no \"faults\" key", plan)
		}
		m["faults"] = json.RawMessage("[]")
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		dropped := filepath.Join(filepath.Dir(plan), "dropped-"+filepath.Base(plan))
		if err := os.WriteFile(dropped, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return dropped
	}
	// control runs the checks of one option set for one seed. flags are the
	// raftsim flags every run of the set gets on top of -seed, and so the
	// flags its plans are generated with (none: the defaults); name names
	// the set's files.
	control := func(t *testing.T, name, seed string, flags []string) {
		t.Helper()
		run := func(args ...string) (int, string) {
			return base(append(append([]string{}, flags...), args...)...)
		}
		// (a) the one-step control equals the manual path.
		plan := filepath.Join(dir, "faults"+name+".json")
		if rc, out := run("-seed", seed, "-faultsout", plan); rc != 0 && rc != 1 { // 1: a violation of the faulted run
			t.Fatalf("seed %s: -faultsout rc=%d\n%s", seed, rc, out)
		}
		dropped := manual(t, plan)
		tman := filepath.Join(dir, "manual"+name+".txt")
		rcMan, outMan := run("-plan", dropped, "-trace", tman)
		if rcMan != 0 && rcMan != 1 {
			t.Fatalf("seed %s: manual -plan rc=%d\n%s", seed, rcMan, outMan)
		}
		tonestep := filepath.Join(dir, "onestep"+name+".txt")
		oneOut := filepath.Join(dir, "onestep-faults"+name+".json")
		rc, onestep := run("-seed", seed, "-dropfaults", "-trace", tonestep, "-faultsout", oneOut)
		if rc != rcMan {
			t.Fatalf("seed %s: -dropfaults rc=%d, manual path rc=%d\n%s", seed, rc, rcMan, onestep)
		}
		hman, bman := readTrace(t, tman)
		hone, bone := readTrace(t, tonestep)
		if !bytes.Equal(bman, bone) {
			t.Fatalf("seed %s: -dropfaults trace body differs from the manual path (sha %s vs %s)", seed, hman.TraceSHA256, hone.TraceSHA256)
		}
		if hman.TraceSHA256 != traceHash(t, onestep) {
			t.Fatalf("seed %s: printed trace_sha256 differs from the manual path's header", seed)
		}
		// With -faultsout too, the written plan is the emptied one: the same
		// plan as the manual edit of the -faultsout plan.
		wrote, err := os.ReadFile(oneOut)
		if err != nil {
			t.Fatal(err)
		}
		edited, err := os.ReadFile(dropped)
		if err != nil {
			t.Fatal(err)
		}
		pw, _, err1 := host.ParsePlan(wrote) // a round trip: no note to print
		pe, _, err2 := host.ParsePlan(edited)
		if err1 != nil || err2 != nil {
			t.Fatalf("seed %s: parse: %v / %v", seed, err1, err2)
		}
		if !bytes.Equal(pw.Marshal(), pe.Marshal()) || len(pw.Faults) != 0 {
			t.Fatalf("seed %s: -dropfaults -faultsout wrote a plan that differs from the manual edit:\n wrote:  %s\n edited: %s", seed, wrote, edited)
		}

		// (b) the control keeps the faulted run's lines up to the first
		// fault firing, and has no fault lines.
		tfaulted := filepath.Join(dir, "faulted"+name+".txt")
		rc, faultedOut := run("-seed", seed, "-trace", tfaulted)
		if rc != 0 && rc != 1 {
			t.Fatalf("seed %s: faulted run rc=%d\n%s", seed, rc, faultedOut)
		}
		_, bfaulted := readTrace(t, tfaulted)
		firstFire, fires := firstFaultFire(t, plan)
		if !fires {
			t.Fatalf("seed %s: the plan has no faults; the test cannot tell a control from a copy", seed)
		}
		walkCommon(t, bfaulted, bone, firstFire, seed)
		if n := faultLinesOf(bone); n != 0 {
			t.Fatalf("seed %s: -dropfaults trace has %d fault lines, want 0", seed, n)
		}
		if n := faultLinesOf(bfaulted); n == 0 {
			t.Fatalf("seed %s: the faulted trace has no fault lines; the comparison above is vacuous", seed)
		}

		// a -dropfaults trace replays like any plan run, through raftsim
		// -replay and through mangosim replay (whose header-args parse must
		// accept the recorded -dropfaults flag).
		if rc, out := run("-replay", tonestep); rc != 0 || !strings.Contains(out, "replay: trace identical") {
			t.Fatalf("seed %s: raftsim -replay of the -dropfaults trace: rc=%d\n%s", seed, rc, out)
		}
		if rc, out := mangosim("replay", tonestep); rc != 0 || !strings.Contains(out, "trace identical to ") {
			t.Fatalf("seed %s: mangosim replay of the -dropfaults trace: rc=%d\n%s", seed, rc, out)
		}
	}
	// The defaults for three seeds, then -faults 9 for one seed (the default
	// is 6): another fault list and, because the generator still makes its
	// draws, other message delays, so the plan -dropfaults runs has to be the
	// run's own options' plan, not the default options'.
	for _, s := range []struct {
		name, seed string
		flags      []string
	}{
		{"1", "1", nil}, {"2", "2", nil}, {"3", "3", nil},
		{"1-faults9", "1", []string{"-faults", "9"}},
	} {
		t.Run(s.name, func(t *testing.T) { control(t, s.name, s.seed, s.flags) })
	}
}

// faultLinesOf counts the trace's fault lines: the lines the host writes
// when it applies a fault plan (source "sim", message starting "plan ").
func faultLinesOf(body []byte) int {
	n := 0
	for _, l := range strings.Split(string(body), "\n") {
		if isFaultLine(l) {
			n++
		}
	}
	return n
}

func isFaultLine(l string) bool {
	f := strings.Fields(l)
	return len(f) >= 3 && f[1] == "sim" && f[2] == "plan"
}

// firstFaultFire reads the plan's earliest fault time (a Dur, in seconds).
func firstFaultFire(t *testing.T, plan string) (float64, bool) {
	t.Helper()
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Faults) == 0 {
		return 0, false
	}
	first := p.Faults[0].At.D().Seconds()
	for _, e := range p.Faults[1:] {
		if v := e.At.D().Seconds(); v < first {
			first = v
		}
	}
	return first, true
}

// walkCommon asserts the two trace bodies agree on every line before the
// first fault fires, comparing the faulted body with its fault lines removed
// (the control legitimately has none).
func walkCommon(t *testing.T, faulted, dropped []byte, firstFire float64, seed string) {
	t.Helper()
	n, err := commonPrefix(faulted, dropped, firstFire)
	if err != nil {
		t.Fatalf("seed %s: %v", seed, err)
	}
	t.Logf("seed %s: %d lines compared before the first fault fires at %v s", seed, n, firstFire)
}

// commonPrefix is walkCommon's check: it walks the faulted body (its fault
// lines skipped) and the control body together and returns how many lines
// they share before firstFire. It reads both bodies' stamps: the walk stops
// at the first pair of lines that are each at or after the first firing,
// where lines may differ, which is what a fault does. While either line is
// still before the firing the two must be equal: a line the faulted run
// lost is before the firing in the control, and a line the control has
// extra is before it in the faulted body, whatever the other stamp is. One
// body ending while the other still has a line is an error, as is a line of
// either body with no timestamp, and comparing nothing. A body ends at the
// newline after its last line, the split's one empty element that is also
// its last; an empty line anywhere before that is a line with no timestamp,
// so a blank line cannot pass as the end of a body.
func commonPrefix(faulted, dropped []byte, firstFire float64) (int, error) {
	next := func(lines []string, i int) (string, int, bool) {
		for i < len(lines) {
			l := lines[i]
			i++
			if l == "" && i == len(lines) {
				break // the body's last newline: nothing follows it
			}
			if isFaultLine(l) {
				continue
			}
			return l, i, true
		}
		return "", i, false
	}
	tsOf := func(l string) (float64, error) {
		f := strings.Fields(l)
		if len(f) == 0 {
			return 0, fmt.Errorf("trace line with no timestamp: %q", l)
		}
		ts, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			return 0, fmt.Errorf("trace line with no timestamp: %q", l)
		}
		return ts, nil
	}
	fl, dl := strings.Split(string(faulted), "\n"), strings.Split(string(dropped), "\n")
	fi, di := 0, 0
	compared := 0
	for {
		fl2, i2, fok := next(fl, fi)
		dl2, j2, dok := next(dl, di)
		if !fok || !dok {
			if fok != dok {
				return compared, fmt.Errorf("one trace ends before the first fault fires at %v s", firstFire)
			}
			break
		}
		fts, err := tsOf(fl2)
		if err != nil {
			return compared, err
		}
		dts, err := tsOf(dl2)
		if err != nil {
			return compared, err
		}
		if fts >= firstFire && dts >= firstFire {
			break // both at or past the first firing: differences are the fault's
		}
		if fl2 != dl2 {
			return compared, fmt.Errorf("lines differ before the first fault fires at %v s:\n faulted: %s\n dropped: %s", firstFire, fl2, dl2)
		}
		fi, di = i2, j2
		compared++
	}
	if compared == 0 {
		return compared, fmt.Errorf("no lines before the first fault fires at %v s; the comparison is vacuous", firstFire)
	}
	return compared, nil
}

// commonPrefix's boundary is the first firing time itself: a line stamped
// at exactly that time is already the fault's and is not compared, one
// stamped 1 ns before it is still the run's and is. A body ends at its last
// newline only, so a blank line in both bodies cannot end the walk early.
// That boundary is each side's: both bodies' stamps are read, and the walk
// stops only when both next lines are at or after the firing.
// The lines have raft's shapes: the plan line is one the host writes at
// 0.000000000 when it loads the plan (host/testdata/tracekinds/plan.golden),
// and the kill is the line a raft trace's body carries at the plan's time.
func TestWalkCommonBoundary(t *testing.T) {
	const fire = 6.921364762
	const pre, at, post = "6.921364761", "6.921364762", "6.921364763"
	l := func(ts, what string) string { return ts + " " + what + "\n" }
	const head = "2.002789465 n0.0  accept conn=2 fd=6\n"
	const plan = "0.000000000 sim   plan kill n0 at 6.921364762s restart 8.059352638s\n"
	const kill, guest = "n0.0  KILL", "n0.0  | SERVER up sync everysecond"
	rows := []struct {
		name, faulted, control string
		compared               int    // lines compared when the walk passes
		want                   string // "": the walk passes; else a piece of its error
	}{
		{"the plan's own lines skipped", plan + plan + head + l(pre, guest), head + l(pre, guest), 2, ""},
		{"both end after the same lines", head, head, 1, ""},
		{"a body without its final newline", head + pre + " n0.0", head + pre + " n0.0", 2, ""},
		{"differ 1 ns below the firing", head + l(pre, kill), head + l(pre, guest), 0, "lines differ"},
		{"differ at the firing", head + l(at, kill), head + l(at, guest), 1, ""},
		{"differ 1 ns above the firing", head + l(post, kill), head + l(post, guest), 1, ""},
		// Both stamps are read: the product of each side's stamp at 1 ns
		// below, at and 1 ns above the firing (the three "differ" rows above
		// are its diagonal). Only when both are at or after it are the lines
		// left uncompared.
		{"faulted below the firing, control at it", head + l(pre, kill), head + l(at, guest), 1, "lines differ"},
		{"faulted below the firing, control above it", head + l(pre, kill), head + l(post, guest), 1, "lines differ"},
		{"faulted at the firing, control below it", head + l(at, kill), head + l(pre, guest), 1, "lines differ"},
		{"faulted at the firing, control above it", head + l(at, kill), head + l(post, guest), 1, ""},
		{"faulted above the firing, control below it", head + l(post, kill), head + l(pre, guest), 1, "lines differ"},
		{"faulted above the firing, control at it", head + l(post, kill), head + l(at, guest), 1, ""},
		// Round 1's two probes, in these shapes: a faulted body whose next
		// line is at or after the firing over a control whose next line is
		// still before it. The faulted stamp alone used to end the walk there.
		{"P1: the faulted run lost a line before the firing", head + l(at, kill), head + l(pre, guest) + l(at, kill), 1, "lines differ"},
		{"P3: the control has another line before the firing", head + l(post, kill), head + l(pre, guest), 1, "lines differ"},
		{"no line before the firing", l(at, kill), l(at, kill), 0, "vacuous"},
		{"only the plan's lines", plan, "", 0, "vacuous"},
		{"both empty", "", "", 0, "vacuous"},
		{"the control ends first", head + l(pre, kill), head, 0, "one trace ends"},
		{"the faulted body ends first", head, head + l(pre, kill), 0, "one trace ends"},
		{"a timestamp with a unit", head + l(at+"s", kill), head + l(at, kill), 0, "no timestamp"},
		{"a whitespace line in the middle of both", head + "   \n" + l(pre, guest), head + "   \n" + l(pre, guest), 0, "no timestamp"},
		{"an empty line in the middle of both", head + "\n" + l(pre, guest), head + "\n" + l(pre, guest), 0, "no timestamp"},
		{"an empty line just before both ends", head + l(pre, guest) + "\n", head + l(pre, guest) + "\n", 0, "no timestamp"},
		{"a whitespace line at the end, no newline", head + "   ", head + "   ", 0, "no timestamp"},
		{"a CR in one body", head + l(pre, kill+"\r"), head + l(pre, kill), 0, "lines differ"},
		{"a trailing space in one body", head + l(pre, kill+" "), head + l(pre, kill), 0, "lines differ"},
		{"a trailing comment in one body", head + l(pre, kill+" # x"), head + l(pre, kill), 0, "lines differ"},
		// The control's line is read like the faulted one, so the same
		// malformed shapes in the control only.
		{"a timestamp with a unit in the control", head + l(at, kill), head + l(at+"s", kill), 1, "no timestamp"},
		{"a node first in the control, where the stamp goes", head + l(pre, kill), head + "n0.0 " + pre + "  KILL\n", 1, "no timestamp"},
		{"a prefix of the control's stamp", head + l(pre, kill), head + l("6.92136476", kill), 1, "lines differ"},
		{"a whitespace line in the middle of the control", head + l(pre, kill), head + "   \n" + l(pre, kill), 1, "no timestamp"},
		{"an empty line in the middle of the control", head + l(pre, kill), head + "\n" + l(pre, kill), 1, "no timestamp"},
		{"a CR in the control", head + l(pre, kill), head + l(pre, kill+"\r"), 1, "lines differ"},
		{"a trailing space in the control", head + l(pre, kill), head + l(pre, kill+" "), 1, "lines differ"},
		{"a trailing comment in the control", head + l(pre, kill), head + l(pre, kill+" # x"), 1, "lines differ"},
	}
	for _, r := range rows {
		n, err := commonPrefix([]byte(r.faulted), []byte(r.control), fire)
		switch {
		case r.want == "" && err != nil:
			t.Errorf("%s: %v", r.name, err)
		case r.want == "" && n != r.compared:
			t.Errorf("%s: %d lines compared, want %d", r.name, n, r.compared)
		case r.want != "" && (err == nil || !strings.Contains(err.Error(), r.want)):
			t.Errorf("%s: err %v, want one containing %q", r.name, err, r.want)
		}
	}
}

// What -dropfaults removes is stated the same way where a user reads it (D2:
// the control empties Plan.Faults only; zeroing a per-op probability stops its
// draws and so changes the run). The help golden's usage line is the source;
// docs/cli.md carries it verbatim, and docs/concepts.md says the
// timed faults go and -eio stays. None may claim a fault-free run again.
func TestDropFaultsDocsWording(t *testing.T) {
	read := func(parts ...string) string {
		b, err := os.ReadFile(filepath.Join(parts...))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	golden := strings.Split(read("..", "..", "cmd/mangosim/testdata/golden/help/raftsim"), "\n")
	usage := ""
	for i, l := range golden {
		if strings.TrimSpace(l) == "-dropfaults" && i+1 < len(golden) {
			usage = strings.TrimSpace(golden[i+1])
		}
	}
	if !strings.Contains(usage, "timed faults") || !strings.Contains(usage, "-eio") {
		t.Fatalf("help golden's -dropfaults usage must say the timed faults go and -eio stays, got %q", usage)
	}
	if cli := read("..", "..", "docs", "cli.md"); !strings.Contains(cli, usage) {
		t.Errorf("docs/cli.md does not carry the help golden's -dropfaults usage verbatim:\n%s", usage)
	}
	var line string
	for _, l := range strings.Split(read("..", "..", "docs", "concepts.md"), "\n") {
		if strings.Contains(l, "-dropfaults") {
			line = l
			break
		}
	}
	if !strings.Contains(line, "timed fault") || !strings.Contains(line, "-eio") {
		t.Errorf("docs/concepts.md: the -dropfaults line must say the timed faults go and -eio stays, got %q", line)
	}
	for name, text := range map[string]string{"usage": usage, "docs/cli.md": read("..", "..", "docs", "cli.md")} {
		for _, bad := range []string{"every fault removed", "no faults"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s still claims %q", name, bad)
			}
		}
	}
}
