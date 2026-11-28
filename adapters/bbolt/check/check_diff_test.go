package check

// The step-10 differential guard: Check reads every exit line through
// trace.Parse (the strict reader of the shapes host/sim.go tracef prints), as
// shard.Analyze did in step 10a and host.FaultLines in step 10d. The old
// reader — the whole-trace multiline exitRE over the trace bytes — is kept
// below as legExitRE, and legCheck is the old Check body byte for byte with
// two exceptions, both outside the ported reader: the parameter is tr (the
// name trace now belongs to the package), and the kit report is passed in
// instead of run — the kit reader is not part of this port, and running it a
// second time per trace would double the cost and could differ on porcupine's
// wall-clock budget alone. The two must agree on every recorded trace (they
// do: the host prints every exit line in the exact shape trace.Parse accepts,
// whose time and who words Parse keeps as printed, so the verdict texts are
// byte-for-byte the old ones), and they differ by design on malformed lines,
// which the rows of trace's TestExitLineShapes and this package's
// TestRefusedExitLineWarns pin: an exit-looking line that is not exactly as
// tracef prints it is no exit under the new reader, where the old regex
// guessed a time and a who out of it. Check does not drop it: it reports a
// warning that quotes the line, so the run reads INCONCLUSIVE, never ok (a
// malformed line is no evidence of a restart failure, so it is no violation).

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/trace"
)

// legExitRE is exitRE as the old Check read it: a whole-trace multiline match.
var legExitRE = regexp.MustCompile(`(?m)^(\d+\.\d{9}) n(\d+)\.(\d+)\s+exit (\d+)$`)

// legCheck is Check as it was before the port, with the old exitRE reader.
// Kept only for the differential tests below.
func legCheck(tr []byte, kit *checker.KitReport, cfg Config) *Report {
	if cfg.Servers == 0 {
		cfg.Servers = 1
	}
	r := &Report{}
	r.Kit = kit
	r.Violations = append(r.Violations, kit.Violations...)
	r.Warnings = append(r.Warnings, kit.Warnings...)
	r.Stats.Effects = bytes.Count(tr, bboltEffect)
	bad := func(f string, a ...any) { r.Violations = append(r.Violations, checker.Violationsf(f, a...)) }

	if m := doneRE.FindSubmatch(tr); m != nil {
		r.Stats.Done = true
		r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
		r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		r.Stats.Gets, _ = strconv.Atoi(string(m[3]))
	}
	r.Stats.AckedSeen = ackedSeen(tr)
	r.Stats.Dumped = dumpRE.Match(tr)
	if m := failRE.FindSubmatch(tr); m != nil {
		r.Stats.DumpFailed = true
		if !r.Stats.Done {
			r.Stats.Puts, _ = strconv.Atoi(string(m[1]))
			r.Stats.Acked, _ = strconv.Atoi(string(m[2]))
		}
	}

	rfAcked, rfFinal := checker.RestartFailedIncarnations(tr)
	startupEIO := anyServer(rfFinal, cfg.Servers) && !r.Stats.Dumped
	switch {
	case !r.Stats.Done && !r.Stats.DumpFailed:
		bad("vacuous run: the client never printed CLIENT DONE (workload did not run to its end)")
	case r.Stats.Acked == 0 && r.Stats.AckedSeen == 0:
		bad("vacuous run: no put was acknowledged")
	}
	acked := max(r.Stats.Acked, r.Stats.AckedSeen)
	if !r.Stats.Dumped && (r.Stats.Done || r.Stats.DumpFailed || r.Stats.AckedSeen > 0) && !startupEIO {
		bad("harness-incomplete: the dump never ran (dump failed=%v), so durability of the %d acked puts was not observed; look for the server's FATAL/exit lines or a -stop before the dump",
			r.Stats.DumpFailed, acked)
	}
	if r.Stats.Done && r.Stats.Acked != r.Stats.AckedSeen {
		bad("harness-incomplete: the client reports %d acked puts but the trace records %d", r.Stats.Acked, r.Stats.AckedSeen)
	}
	if got := bytes.Count(tr, bboltAck); r.Stats.Dumped && got != acked {
		bad("harness-incomplete: the dump ran but %d of the %d acked puts were released as acks", got, acked)
	}
	if i := bytes.Index(tr, checkFail); i >= 0 {
		line := tr[i+len(checkFail):]
		if j := bytes.IndexByte(line, '\n'); j >= 0 {
			line = line[:j]
		}
		bad("consistency-check: bbolt Tx.Check reported a problem after reopen (%d line(s)), first: %s",
			bytes.Count(tr, checkFail), line)
	}
	for _, m := range legExitRE.FindAllSubmatch(tr, -1) {
		node, _ := strconv.Atoi(string(m[2]))
		code := string(m[4])
		if code == "0" || code == "137" {
			continue
		}
		if node < cfg.Servers && code == "1" && rfAcked[fmt.Sprintf("n%s.%s", m[2], m[3])] {
			r.Warnings = append(r.Warnings, fmt.Sprintf("inconclusive: restart failed under injected EIO: n%s.%s exited with status 1 at %ss; that incarnation never served", m[2], m[3], m[1]))
		} else if node < cfg.Servers {
			bad("restart failure: n%s.%s exited with status %s at %ss", m[2], m[3], code, m[1])
		} else {
			bad("client crash: n%s.%s exited with status %s at %ss (harness)", m[2], m[3], code, m[1])
		}
	}
	return r
}

// exitTuple is one exit line the reader took, with the words as printed.
type exitTuple struct {
	at, who, code string
}

// legExitTuples is the old reader's matches over a trace, in line order.
func legExitTuples(tr []byte) []exitTuple {
	var out []exitTuple
	for _, m := range legExitRE.FindAllSubmatch(tr, -1) {
		out = append(out, exitTuple{string(m[1]), "n" + string(m[2]) + "." + string(m[3]), string(m[4])})
	}
	return out
}

// parseExitTuples is the new reader's matches, as the same tuples.
// The refused lines come back too: a recorded trace holds none.
func parseExitTuples(tr []byte) ([]exitTuple, []string) {
	var out []exitTuple
	exits, refused := trace.Exits(tr)
	for _, e := range exits {
		out = append(out, exitTuple{e.At, e.Who, e.Code})
	}
	return out, refused
}

// traceFiles is every recorded trace under the repo's testdata: the corpus
// traces and every *.trace, *.trace.gz and *.txt.gz under a testdata
// directory (the adapters' and targets' recorded runs). Copied from
// host/faultlines_diff_test.go (step 10d, itself copied from
// shard/faults_diff_test.go, step 10a): a _test.go helper is not importable
// across packages or modules, so the walk lives once per ported reader.
func traceFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir("../../..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		dir, base := filepath.Split(p)
		if !strings.Contains(filepath.ToSlash(dir), "/testdata/") {
			return nil
		}
		for _, suf := range []string{".trace", ".trace.gz", ".txt.gz"} {
			if strings.HasSuffix(base, suf) {
				out = append(out, p)
				return nil
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The public export ships about 50 of the tree's traces.
	if floor := treeFloor(t, 80, 30); len(out) < floor {
		t.Fatalf("only %d trace files under testdata, want >= %d (the walk is broken)", len(out), floor)
	}
	return out
}

// readTraceFile decompresses .gz trace files and reads the rest as-is.
// Copied from host/faultlines_diff_test.go with traceFiles.
func readTraceFile(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p, ".gz") {
		return raw
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// parsesAnyLine reports whether any line of tr parses as a Guest or Host
// line: the vacuous-run guard of TestCheckMatchesLegacyReaderOnTestdata
// (a trace that decodes to nothing — a .gz read raw — agrees with itself).
// Copied from host/faultlines_diff_test.go with traceFiles.
func parsesAnyLine(tr []byte) bool {
	for _, l := range strings.Split(string(tr), "\n") {
		switch trace.Parse(l).Kind {
		case trace.Guest, trace.Host:
			return true
		}
	}
	return false
}

// reportText renders the parts of a Report the two readers must agree on: the
// stats, the warnings and the violation texts, in order. The kit report is
// shared by construction (see the file comment), so it is not compared.
func reportText(r *Report) string {
	return fmt.Sprintf("stats %+v\nwarn\n%s\nviol\n%s",
		r.Stats, strings.Join(r.Warnings, "\n"), strings.Join(checker.Texts(r.Violations), "\n"))
}

// The new exit reader (trace.Parse per line) and the old exitRE reader agree
// on every recorded trace in the repo's testdata, line for line and verdict
// for verdict. A difference here means a real trace shape the strict reader
// refuses: report the file and the line, do not adjust either reader to hide
// it. Every file must also decode to a real trace — at least one Guest or
// Host line — so a trace read as raw bytes (a .gz that was not decompressed)
// cannot pass vacuously, and the two readers must together have matched a
// real number of exit lines, so a reader that returns nothing cannot agree
// with itself into a pass.
func TestCheckMatchesLegacyReaderOnTestdata(t *testing.T) {
	files := traceFiles(t)
	tuples := 0
	for _, p := range files {
		tr := readTraceFile(t, p)
		if !parsesAnyLine(tr) {
			t.Errorf("%s: no Guest or Host line in %d bytes of trace; the file did not decode", p, len(tr))
			return
		}
		newc := Check(tr, Config{})
		old := legCheck(tr, newc.Kit, Config{})
		if got, want := reportText(newc), reportText(old); got != want {
			t.Errorf("%s: trace.Parse %q, exitRE %q", p, got, want)
			return
		}
		o := legExitTuples(tr)
		n, refused := parseExitTuples(tr)
		if len(refused) > 0 {
			t.Errorf("%s: trace.Exits refused exit lines of a recorded trace: %q", p, refused)
			return
		}
		tuples += len(o)
		if !slices.Equal(o, n) {
			t.Errorf("%s: exitRE %v, trace.Parse %v", p, o, n)
			return
		}
	}
	// The public export reads about 250.
	if floor := treeFloor(t, 300, 200); tuples < floor {
		t.Fatalf("the two readers together matched only %d exit lines over %d traces, want >= %d; the corpus walk or the readers are broken", tuples, len(files), floor)
	}
	t.Logf("%d trace files, all equal; %d exit lines matched", len(files), tuples)
}

// The restart-failed warning is a warning, not a violation, and it keeps the
// time and who words as printed: "at 02.000000000s" is the line's own time
// word, not Pre.T re-formatted (which would print "at 2.000000000s").
func TestExitWarningKeepsPrintedWords(t *testing.T) {
	tr := "1.000000000 n0.0  | EV ack scope=harness id=restart-failed-sync\n02.000000000 n0.0  exit 1\n"
	r := Check([]byte(tr), Config{})
	want := "inconclusive: restart failed under injected EIO: n0.0 exited with status 1 at 02.000000000s; that incarnation never served"
	if !slices.Contains(r.Warnings, want) {
		t.Errorf("warnings %q, want %q among them", r.Warnings, want)
	}
	old := legCheck([]byte(tr), r.Kit, Config{})
	if !slices.Equal(old.Warnings, r.Warnings) {
		t.Errorf("legCheck warnings %q, trace.Parse %q", old.Warnings, r.Warnings)
	}
}

// TestRefusedExitLineWarns pins what Check does with an exit-looking line
// that trace.Exits refuses (SPEC.md invariant 22: an exit line is evidence
// for a verdict, so it is never dropped in silence). Appended to a clean
// run, each refused shape adds no violation (a malformed line is no
// evidence of a restart failure) and exactly one warning that quotes the
// line, so the run reads INCONCLUSIVE, never ok. The control row is the
// well-formed twin: the same exit, printed as the host prints it, is a
// restart failure and no warning.
func TestRefusedExitLineWarns(t *testing.T) {
	base := clean().exit(0, 137).bytes()
	if r := Check(base, Config{}); !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("the base run is not clean: %s", r.Summary())
	}
	for _, c := range []struct {
		name string // the row's name
		add  string // the lines appended to the clean run
		line string // the refused line the warning must quote
	}{
		{"missing pad", "1.000000000 n0.0 exit 2\n", "1.000000000 n0.0 exit 2"},
		{"extra pad", "1.000000000 n0.0   exit 2\n", "1.000000000 n0.0   exit 2"},
		{"tab gap", "1.000000000 n0.0\t exit 2\n", "1.000000000 n0.0\t exit 2"},
		{"time out of range", "99999999999.000000000 n0.0  exit 2\n", "99999999999.000000000 n0.0  exit 2"},
		{"client node (Servers 1), missing pad", "1.000000000 n1.0 exit 3\n", "1.000000000 n1.0 exit 3"},
		{"newline split between who and exit", "1.000000000 n0.0\nexit 1\n", "exit 1"},
		// The malformed-shape table (#977 r2): the gap and padding shapes the
		// refused-exit warning must cover, each refused and quoted once.
		{"tab-only gap (no space at all)", "1.000000000 n0.0\t\texit 2\n", "1.000000000 n0.0\t\texit 2"},
		{"form-feed gap", "1.000000000 n0.0 \fexit 2\n", "1.000000000 n0.0 \fexit 2"},
		{"vertical-tab gap", "1.000000000 n0.0 \vexit 2\n", "1.000000000 n0.0 \vexit 2"},
		{"carriage-return gap inside the line (not at its end)", "1.000000000 n0.0 \rexit 2\n", "1.000000000 n0.0 \rexit 2"},
		{"child who (n0.0/p4), well-formed pad", "1.000000000 n0.0/p4 exit 2\n", "1.000000000 n0.0/p4 exit 2"},
		{"trailing space", "1.000000000 n0.0  exit 2 \n", "1.000000000 n0.0  exit 2 "},
		{"CRLF (a carriage return at the line's end)", "1.000000000 n0.0  exit 2\r\n", "1.000000000 n0.0  exit 2\r"},
	} {
		r := Check(append(slices.Clone(base), c.add...), Config{})
		want := fmt.Sprintf("inconclusive: exit line not read (not as the host prints it): %q", c.line)
		if !r.OK() {
			t.Errorf("%s: a refused exit line is a warning, not a violation: %v", c.name, checker.Texts(r.Violations))
		}
		if !slices.Equal(r.Warnings, []string{want}) {
			t.Errorf("%s: warnings %q, want exactly %q", c.name, r.Warnings, want)
		}
		if s := r.Summary(); !strings.HasSuffix(s, ": INCONCLUSIVE: "+want) {
			t.Errorf("%s: the run must read INCONCLUSIVE, got %q", c.name, s)
		}
	}
	r := Check(append(slices.Clone(base), "1.000000000 n0.0  exit 2\n"...), Config{})
	if got := checker.Texts(r.Violations); len(r.Warnings) != 0 || !slices.Contains(got, "restart failure: n0.0 exited with status 2 at 1.000000000s") {
		t.Errorf("control: the well-formed exit must be a restart failure and no warning, got %q / %q", got, r.Warnings)
	}
	// Two refused lines are two warnings, in trace order: not only the first
	// or the last.
	two := Check(append(slices.Clone(base), "1.000000000 n0.0 exit 2\n1.000000000 n1.0 exit 3\n"...), Config{})
	want := []string{
		fmt.Sprintf("inconclusive: exit line not read (not as the host prints it): %q", "1.000000000 n0.0 exit 2"),
		fmt.Sprintf("inconclusive: exit line not read (not as the host prints it): %q", "1.000000000 n1.0 exit 3"),
	}
	if !two.OK() || !slices.Equal(two.Warnings, want) {
		t.Errorf("two refused lines: warnings %q, want %q", two.Warnings, want)
	}
}
