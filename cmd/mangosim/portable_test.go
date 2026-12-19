package main

// The portable-replay corpus (the portable-replay plan, PR X3): a manifest of rows and one
// expected trace body per row, recorded by the user's path and compared byte for byte. The
// manifest holds no guest hash and no host, so a standard-library-overlay PR does not touch it;
// the trace body is what a replay compares, and the header's guest, host and Go identity is
// deliberately not part of the corpus (it differs per platform and per build).
//
// scripts/portable.sh record writes the bodies; `bash scripts/ci.sh portable` records one run
// of every row into a directory and runs TestPortableCorpus with MANGOSIM_PORTABLE_OUT naming
// it. The test logs `portable: compared N rows` and job_portable requires N to be the
// manifest's row count, so a job that compared nothing cannot pass. Without that variable (a
// local package test) the test checks the committed corpus's internal consistency: every
// failing row has a non-empty body and a passing row has no body file at all (an empty file is
// still a body, and the trace walkers refuse it). Under CI an unset
// variable is a failure, not a consistency run: a CI run that compares nothing is a fail-open.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// portableCorpusDir is the corpus directory, relative to this package.
const portableCorpusDir = "testdata/portable"

// portableRow is one line of the manifest: a single (test, seed) run.
type portableRow struct {
	Name      string // the row's name, and its committed body's file name; "" is refused by the parser
	Kind      string // "exec" (go test -exec) or "raft" (mangosim raftsim); "" is no kind, refused by the parser
	Faults    string // the MANGOSIM_FAULTS profile the row records under; "" arms no profile
	Env       string // extra K=V assignments, comma-separated; "" for none
	Package   string // the package go test builds (exec), or raftguest (raft); "" is refused by the parser
	Test      string // the test the row records (exec), "-" for raft; "" is refused for an exec row
	Seed      uint64 // the single seed the row records
	WantExit  int    // mangosim's exit code for the row
	WantClass string // the (test, seed) class, "violation" for the raft row; "" is no class, refused by the parser
}

// portableRecorded is what one recorded row left in its directory.
type portableRecorded struct {
	rc     int         // the exit of the command portable.sh ran (go test, or raftsim)
	report *execReport // exec rows: the package's report.json; nil for a raft row
	body   []byte      // the recorded trace body; nil when the row wrote no trace
}

// portableClassOK reports whether s is a class the manifest may name: an exec class, or the
// raft row's "violation".
func portableClassOK(s string) bool {
	if s == "violation" {
		return true
	}
	for _, c := range execClasses {
		if c == s {
			return true
		}
	}
	return false
}

// parsePortableManifest parses and checks the manifest. It fails closed: a blank or comment
// line is skipped, and every other line must hold exactly the nine fields, a known kind, a
// decimal seed and exit, a known class, a name usable as a file name, and a package.
func parsePortableManifest(b []byte) ([]portableRow, error) {
	var rows []portableRow
	seen := map[string]bool{}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 9 {
			return nil, fmt.Errorf("manifest line %d: %d fields, want 9 (row kind faults env package test seed want_exit want_class)", i+1, len(f))
		}
		row := portableRow{Name: f[0], Kind: f[1], Faults: f[2], Env: f[3], Package: f[4], Test: f[5], WantClass: f[8]}
		if row.Name == "" || strings.ContainsAny(row.Name, `/\`) {
			return nil, fmt.Errorf("manifest line %d: row name %q is not a file name", i+1, row.Name)
		}
		if seen[row.Name] {
			return nil, fmt.Errorf("manifest line %d: row %q appears twice", i+1, row.Name)
		}
		seen[row.Name] = true
		if row.Kind != "exec" && row.Kind != "raft" {
			return nil, fmt.Errorf("manifest line %d: kind %q, want exec or raft", i+1, row.Kind)
		}
		if row.Package == "" {
			return nil, fmt.Errorf("manifest line %d: row %q names no package", i+1, row.Name)
		}
		if row.Kind == "exec" && (row.Test == "" || row.Test == "-") {
			return nil, fmt.Errorf("manifest line %d: exec row %q names no test", i+1, row.Name)
		}
		var err error
		if row.Seed, err = strconv.ParseUint(f[6], 10, 64); err != nil {
			return nil, fmt.Errorf("manifest line %d: seed %q is not decimal", i+1, f[6])
		}
		if row.WantExit, err = strconv.Atoi(f[7]); err != nil || row.WantExit < 0 || row.WantExit > 3 {
			return nil, fmt.Errorf("manifest line %d: want_exit %q is not 0, 1, 2 or 3", i+1, f[7])
		}
		if !portableClassOK(row.WantClass) {
			return nil, fmt.Errorf("manifest line %d: want_class %q is not a class", i+1, row.WantClass)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("manifest holds no row")
	}
	return rows, nil
}

// loadPortableManifest reads the committed manifest.
func loadPortableManifest(t *testing.T) []portableRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(testWd, portableCorpusDir, "manifest.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parsePortableManifest(b)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// portableRecordedAt reads one row's recorded directory: its rc, the exec report (found
// wherever the package's import path puts it) and the trace body, when the row wrote one.
func portableRecordedAt(dir string, row portableRow) (portableRecorded, error) {
	var rec portableRecorded
	b, err := os.ReadFile(filepath.Join(dir, "rc"))
	if err != nil {
		return rec, fmt.Errorf("row %s: no recorded rc: %w", row.Name, err)
	}
	if rec.rc, err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
		return rec, fmt.Errorf("row %s: recorded rc %q is not an integer", row.Name, strings.TrimSpace(string(b)))
	}
	switch row.Kind {
	case "exec":
		var reports []string
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && d.Name() == "report.json" {
				reports = append(reports, p)
			}
			return nil
		})
		if err != nil {
			return rec, fmt.Errorf("row %s: walking %s: %w", row.Name, dir, err)
		}
		if len(reports) != 1 {
			return rec, fmt.Errorf("row %s: %d report.json files under %s, want exactly 1 (the row did not run, or ran twice)", row.Name, len(reports), dir)
		}
		rb, err := os.ReadFile(reports[0])
		if err != nil {
			return rec, fmt.Errorf("row %s: %w", row.Name, err)
		}
		var rep execReport
		if err := json.Unmarshal(rb, &rep); err != nil {
			return rec, fmt.Errorf("row %s: report.json: %w", row.Name, err)
		}
		rec.report = &rep
		if tt := testByName(&rep, row.Test); tt != nil {
			for i := range tt.Seeds {
				if tt.Seeds[i].Seed != row.Seed || tt.Seeds[i].Trace == "" {
					continue
				}
				raw, err := os.ReadFile(tt.Seeds[i].Trace)
				if err != nil {
					return rec, fmt.Errorf("row %s: the recorded trace %s cannot be read: %w", row.Name, tt.Seeds[i].Trace, err)
				}
				_, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
				if err != nil {
					return rec, fmt.Errorf("row %s: the recorded trace %s: %w", row.Name, tt.Seeds[i].Trace, err)
				}
				rec.body = body
			}
		}
	case "raft":
		raw, err := os.ReadFile(filepath.Join(dir, "trace.txt"))
		if err != nil {
			return rec, fmt.Errorf("row %s: no trace.txt: %w", row.Name, err)
		}
		_, body, err := host.ReadTraceFile(raw, host.TraceForRerun)
		if err != nil {
			return rec, fmt.Errorf("row %s: trace.txt: %w", row.Name, err)
		}
		rec.body = body
	}
	return rec, nil
}

// comparePortableRow is the comparison: the exit, the class, and the trace body byte for
// byte. It is a function of its arguments so that the mutant table can plant a wrong version
// of each check and a test can kill it.
func comparePortableRow(row portableRow, committed []byte, rec portableRecorded) error {
	if len(committed) == 0 && row.WantClass != clsPass {
		return fmt.Errorf("row %s: the committed body is empty but the class is %s", row.Name, row.WantClass)
	}
	if row.Kind == "raft" {
		if rec.rc != row.WantExit {
			return fmt.Errorf("row %s: raftsim exit %d, want %d", row.Name, rec.rc, row.WantExit)
		}
		if !bytes.Equal(rec.body, committed) {
			return fmt.Errorf("row %s: trace body differs from the committed one (%d bytes recorded, %d committed)", row.Name, len(rec.body), len(committed))
		}
		return nil
	}
	if rec.report == nil {
		return fmt.Errorf("row %s: no report.json: the row did not run", row.Name)
	}
	if rec.report.Exit != row.WantExit {
		return fmt.Errorf("row %s: mangosim exit %d, want %d", row.Name, rec.report.Exit, row.WantExit)
	}
	if row.WantExit == 0 && rec.rc != 0 {
		return fmt.Errorf("row %s: go test exit %d, want 0", row.Name, rec.rc)
	}
	if row.WantExit != 0 && rec.rc == 0 {
		return fmt.Errorf("row %s: go test exit 0, want non-zero (mangosim exit %d)", row.Name, row.WantExit)
	}
	tt := testByName(rec.report, row.Test)
	if tt == nil {
		return fmt.Errorf("row %s: the report holds no test %q: the row did not run", row.Name, row.Test)
	}
	var found *execRecord
	for i := range tt.Seeds {
		if tt.Seeds[i].Seed != row.Seed {
			continue
		}
		if found != nil {
			return fmt.Errorf("row %s: %s has two records for seed %d", row.Name, row.Test, row.Seed)
		}
		found = &tt.Seeds[i]
	}
	if found == nil {
		return fmt.Errorf("row %s: no record for %s seed %d: the row did not run", row.Name, row.Test, row.Seed)
	}
	if found.Class != row.WantClass {
		return fmt.Errorf("row %s: %s seed %d class %q, want %q", row.Name, row.Test, row.Seed, found.Class, row.WantClass)
	}
	if row.WantClass == clsPass {
		if found.Trace != "" || rec.body != nil {
			return fmt.Errorf("row %s: a passing row recorded a trace (%q)", row.Name, found.Trace)
		}
		if len(committed) != 0 {
			return fmt.Errorf("row %s: the committed body for a passing row is not empty", row.Name)
		}
		return nil
	}
	if rec.body == nil {
		return fmt.Errorf("row %s: class %s but no trace body was recorded", row.Name, row.WantClass)
	}
	if !bytes.Equal(maskDiskCrashFiles(rec.body), maskDiskCrashFiles(committed)) {
		return fmt.Errorf("row %s: trace body differs from the committed one (%d bytes recorded, %d committed)", row.Name, len(rec.body), len(committed))
	}
	return nil
}

// diskCrashFilesRE matches the host's "disk crash:" line (disk.CrashReport.String after the
// timestamp and node columns) up to and including its "files <N>" field. Only a line of exactly
// that shape matches; a malformed one is left as it is and so compares unmasked.
var diskCrashFilesRE = regexp.MustCompile(`(?m)^(\S+ +\S+ +disk crash: sectors kept [0-9]+/[0-9]+, journal ops kept [0-9]+/[0-9]+, files )[0-9]+( |$)`)

// maskDiskCrashFiles replaces the files count of each "disk crash:" line with "N" and keeps
// every other byte. Since #189 exec mounts the module root on the guest disk, so the count
// includes every file of the tree the corpus was recorded in (an export, a dev checkout, a
// dispatch tree) and moves whenever a gosim2 file is added or removed. The rest of the line
// (sectors, journal ops, profile, fs) is still compared byte for byte. Follow-up: the host
// should count only the files the guest wrote, and then this mask goes.
func maskDiskCrashFiles(body []byte) []byte {
	return diskCrashFilesRE.ReplaceAll(body, []byte("${1}N${2}"))
}

// readPortableCommitted reads a row's committed trace body. A passing row commits no body:
// any present <row>.trace, even an empty one, is an error naming the row. A failing row must
// have one, so a missing file is an error naming the row, never an empty body.
func readPortableCommitted(corpusDir string, row portableRow) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(corpusDir, row.Name+".trace"))
	if row.WantClass == clsPass {
		if err == nil {
			return nil, fmt.Errorf("row %s: a passing row has a committed body (%d bytes); it must have no %s.trace", row.Name, len(b), row.Name)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("row %s: reading the committed body: %w", row.Name, err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("row %s: no committed body: %w", row.Name, err)
	}
	return b, nil
}

// checkPortableCorpus compares every row of corpusDir's manifest with the recorded run under
// outDir: the committed body, the recorded exit, the class, and the trace body byte for byte.
// It compares every row and joins the errors, so a wrong row neither hides another nor stops
// the walk. It returns how many rows matched, and a non-nil error if any row differed or was
// missing.
func checkPortableCorpus(corpusDir, outDir string) (int, error) {
	b, err := os.ReadFile(filepath.Join(corpusDir, "manifest.tsv"))
	if err != nil {
		return 0, fmt.Errorf("manifest: %w", err)
	}
	rows, err := parsePortableManifest(b)
	if err != nil {
		return 0, err
	}
	var errs []error
	compared := 0
	for _, row := range rows {
		committed, err := readPortableCommitted(corpusDir, row)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rec, err := portableRecordedAt(filepath.Join(outDir, row.Name), row)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := comparePortableRow(row, committed, rec); err != nil {
			errs = append(errs, err)
			continue
		}
		compared++
	}
	return compared, errors.Join(errs...)
}

// TestPortableCorpus compares a recorded corpus with the committed one. Without
// MANGOSIM_PORTABLE_OUT it checks the committed corpus's own consistency, but under CI an
// unset variable is a failure: the job that records and compares (scripts/ci.sh's
// job_portable) must set it, and a CI run that compared nothing must not pass.
func TestPortableCorpus(t *testing.T) {
	out := os.Getenv("MANGOSIM_PORTABLE_OUT")
	if out == "" {
		if ci := os.Getenv("CI"); ci != "" && ci != "false" {
			t.Fatalf("MANGOSIM_PORTABLE_OUT is unset under CI: no corpus was compared (scripts/ci.sh's job_portable sets it; unset CI for the local consistency check)")
		}
		for _, row := range loadPortableManifest(t) {
			t.Run(row.Name, func(t *testing.T) {
				committed, err := readPortableCommitted(filepath.Join(testWd, portableCorpusDir), row)
				if err != nil {
					t.Fatal(err)
				}
				if row.WantClass != clsPass && len(committed) == 0 {
					t.Errorf("row %s: class %s with a 0-byte committed body (a failing row's body is not empty)", row.Name, row.WantClass)
				}
			})
		}
		return
	}
	rows := loadPortableManifest(t)
	compared, err := checkPortableCorpus(filepath.Join(testWd, portableCorpusDir), out)
	if err != nil {
		t.Fatal(err)
	}
	if compared != len(rows) {
		t.Fatalf("portable: compared %d of %d manifest rows", compared, len(rows))
	}
	t.Logf("portable: compared %d rows", compared)
}

// TestPortableCheckCorpus is checkPortableCorpus's own test: a changed body and a missing row
// each make it fail, a row that is wrong neither hides another nor stops the walk, and the
// control compares every row.
func TestPortableCheckCorpus(t *testing.T) {
	dir := t.TempDir()
	corpus := filepath.Join(dir, "corpus")
	out := filepath.Join(dir, "out")
	for _, d := range []string{corpus, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "a\traft\tnone\t\traftguest\t-\t415\t1\tviolation\n" +
		"b\traft\tnone\t\traftguest\t-\t416\t1\tviolation\n"
	if err := os.WriteFile(filepath.Join(corpus, "manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	bodyA := []byte("0.0 n0.0 body a\n")
	bodyB := []byte("0.0 n0.0 body b\n")
	write := func(path string, b []byte) {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed := func(name string, body []byte) { write(filepath.Join(corpus, name+".trace"), body) }
	recorded := func(name string, body []byte) {
		d := filepath.Join(out, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(d, "rc"), []byte("1\n"))
		write(filepath.Join(d, "trace.txt"), host.NewHeader([]byte("w"), 415, nil, disk.Strict).Marshal(body))
	}
	committed("a", bodyA)
	committed("b", bodyB)
	recorded("a", bodyA)
	recorded("b", bodyB)

	if n, err := checkPortableCorpus(corpus, out); err != nil || n != 2 {
		t.Fatalf("control: compared %d, want 2 and no error; got %v", n, err)
	}
	// The last row's body differs: the comparison fails, and only the first row matched.
	recorded("b", []byte("another body\n"))
	n, err := checkPortableCorpus(corpus, out)
	if err == nil || !strings.Contains(err.Error(), "row b: trace body differs") || n != 1 {
		t.Fatalf("a changed body: compared %d, err %v; want 1 and row b's body error", n, err)
	}
	// The first row is missing: a first-only walk would miss it.
	recorded("b", bodyB)
	if err := os.RemoveAll(filepath.Join(out, "a")); err != nil {
		t.Fatal(err)
	}
	if n, err := checkPortableCorpus(corpus, out); err == nil || !strings.Contains(err.Error(), "row a: no recorded rc") || n != 1 {
		t.Fatalf("a missing first row: compared %d, err %v; want 1 and row a's error", n, err)
	}
	// Both rows wrong: the walk reaches the last one and reports both.
	recorded("b", []byte("another body\n"))
	if _, err := checkPortableCorpus(corpus, out); err == nil ||
		!strings.Contains(err.Error(), "row a: no recorded rc") || !strings.Contains(err.Error(), "row b: trace body differs") {
		t.Fatalf("both rows wrong: err %v; want both rows named", err)
	}
	// A missing committed body is refused too.
	recorded("a", bodyA)
	if err := os.Remove(filepath.Join(corpus, "b.trace")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkPortableCorpus(corpus, out); err == nil || !strings.Contains(err.Error(), "row b: no committed body") {
		t.Fatalf("a missing committed body: err %v; want row b's error", err)
	}
}

// TestPortableCommittedBody is the committed-body file rule's own test, through
// checkPortableCorpus: a passing row must have no <row>.trace (an empty file is as wrong as a
// non-empty one), and a failing row whose file is missing is refused rather than read as an
// empty body.
func TestPortableCommittedBody(t *testing.T) {
	dir := t.TempDir()
	corpus := filepath.Join(dir, "corpus")
	out := filepath.Join(dir, "out")
	for _, d := range []string{corpus, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "p\texec\tnone\t\t./examples/flaky\tTestFetch\t1\t0\tpass\n" +
		"f\texec\tnone\t\t./examples/flaky\tTestFetch\t2\t1\tfail\n"
	if err := os.WriteFile(filepath.Join(corpus, "manifest.tsv"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body := []byte("0.0 n0.0 | --- FAIL: TestFetch (0.05s)\n")
	// Recorded row dirs: rc and report.json, plus the trace a failing row wrote.
	recorded := func(name string, rc int, rep *execReport) {
		t.Helper()
		d := filepath.Join(out, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(d, "rc"), []byte(strconv.Itoa(rc)+"\n"))
		rb, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(d, "report.json"), rb)
	}
	passRep := &execReport{Exit: 0, Tests: []execTest{{Name: "TestFetch", Seeds: []execRecord{{Seed: 1, Class: clsPass}}}}}
	tracePath := filepath.Join(out, "f", "trace.txt")
	failRep := &execReport{Exit: 1, Tests: []execTest{{Name: "TestFetch", Seeds: []execRecord{{Seed: 2, Class: clsFail, Trace: tracePath}}}}}
	recorded("p", 0, passRep)
	recorded("f", 1, failRep)
	write(tracePath, host.NewHeader([]byte("w"), 2, nil, disk.Strict).Marshal(body))
	committed := func(name string, b []byte) { write(filepath.Join(corpus, name+".trace"), b) }
	committed("f", body)

	// Control: the pass row has no body, the failing row has one.
	if n, err := checkPortableCorpus(corpus, out); err != nil || n != 2 {
		t.Fatalf("control: compared %d, want 2 and no error; got %v", n, err)
	}
	// A passing row's committed body is refused, empty or not.
	for _, c := range []struct {
		name string
		body []byte
	}{{"empty", nil}, {"non-empty", body}} {
		t.Run("pass row with a "+c.name+" body", func(t *testing.T) {
			committed("p", c.body)
			n, err := checkPortableCorpus(corpus, out)
			if err == nil || !strings.Contains(err.Error(), "row p: a passing row has a committed body") || n != 1 {
				t.Fatalf("compared %d, err %v; want 1 and row p's committed-body error", n, err)
			}
		})
	}
	if err := os.Remove(filepath.Join(corpus, "p.trace")); err != nil {
		t.Fatal(err)
	}
	// A failing row with no committed body is refused, not read as an empty body.
	if err := os.Remove(filepath.Join(corpus, "f.trace")); err != nil {
		t.Fatal(err)
	}
	if n, err := checkPortableCorpus(corpus, out); err == nil ||
		!strings.Contains(err.Error(), "row f: no committed body") || n != 1 {
		t.Fatalf("compared %d, err %v; want 1 and row f's missing-body error", n, err)
	}
}

// TestPortableCompare plants one wrong recorded row at a time against comparePortableRow: each
// must be refused, and the unplanted row must pass. The body/header case is the one a
// comparison of the whole trace file (header included) would miss: the header holds the host,
// the guest and the paths, which differ per platform and per build, so the committed file
// holds the body only.
func TestPortableCompare(t *testing.T) {
	row := portableRow{Name: "r", Kind: "exec", Faults: "none", Package: "./examples/flaky", Test: "TestFetch", Seed: 91, WantExit: 1, WantClass: clsFail}
	body := []byte("0.0 n0.0 | --- FAIL: TestFetch (0.05s)\n")
	committed := append([]byte(nil), body...)
	report := func(exit int, class string, trace string) *execReport {
		return &execReport{Exit: exit, Tests: []execTest{{Name: "TestFetch", Seeds: []execRecord{{Seed: 91, Class: class, Trace: trace}}}}}
	}
	ok := portableRecorded{rc: 1, report: report(1, clsFail, "trace.txt"), body: body}
	if err := comparePortableRow(row, committed, ok); err != nil {
		t.Fatalf("positive control: %v", err)
	}
	// A passing row: no trace, an empty committed body.
	passRow := row
	passRow.WantExit, passRow.WantClass = 0, clsPass
	if err := comparePortableRow(passRow, nil, portableRecorded{rc: 0, report: report(0, clsPass, "")}); err != nil {
		t.Fatalf("pass positive control: %v", err)
	}
	// The raft row: its rc is the exit, and its body must match.
	raft := portableRow{Name: "p", Kind: "raft", Faults: "none", Package: "raftguest", Test: "-", Seed: 415, WantExit: 1, WantClass: "violation"}
	if err := comparePortableRow(raft, committed, portableRecorded{rc: 1, body: body}); err != nil {
		t.Fatalf("raft positive control: %v", err)
	}
	cases := []struct {
		name string
		row  portableRow
		body []byte
		rec  portableRecorded
	}{
		{"body differs", row, committed, portableRecorded{rc: 1, report: report(1, clsFail, "trace.txt"), body: []byte("another body\n")}},
		{"body missing", row, committed, portableRecorded{rc: 1, report: report(1, clsFail, "trace.txt")}},
		{"class differs", row, committed, portableRecorded{rc: 1, report: report(1, clsPass, "trace.txt"), body: body}},
		{"exit differs", row, committed, portableRecorded{rc: 1, report: report(2, clsFail, "trace.txt"), body: body}},
		{"exit 2 treated as the want", row, committed, portableRecorded{rc: 1, report: report(2, clsFail, "trace.txt"), body: body}},
		{"no report", row, committed, portableRecorded{rc: 1, body: body}},
		{"the test did not run", row, committed, portableRecorded{rc: 1, report: &execReport{Exit: 1}}},
		{"the seed did not run", row, committed, portableRecorded{rc: 1, report: &execReport{Exit: 1, Tests: []execTest{{Name: "TestFetch", Seeds: []execRecord{{Seed: 92, Class: clsFail, Trace: "trace.txt"}}}}}, body: body}},
		{"go test exit 0 for a failing row", row, committed, portableRecorded{rc: 0, report: report(1, clsFail, "trace.txt"), body: body}},
		{"committed body empty", row, nil, ok},
		{"a pass recorded a trace", passRow, nil, portableRecorded{rc: 0, report: report(0, clsPass, "trace.txt"), body: body}},
		{"a pass's committed body is not empty", passRow, committed, portableRecorded{rc: 0, report: report(0, clsPass, "")}},
		{"raft exit differs", raft, committed, portableRecorded{rc: 0, body: body}},
		{"raft body differs", raft, committed, portableRecorded{rc: 1, body: []byte("x")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := comparePortableRow(c.row, c.body, c.rec); err == nil {
				t.Errorf("%s planted and the comparison passed", c.name)
			}
		})
	}
}

// TestPortableDiskCrashFiles checks that the exec body comparison ignores only the files count
// of a "disk crash:" line (maskDiskCrashFiles): bodies that differ only there pass, and bodies
// that differ in any other field of that line, or in a "files" field of another line, fail.
func TestPortableDiskCrashFiles(t *testing.T) {
	row := portableRow{Name: "c", Kind: "exec", Faults: "none", Package: "./examples/crashstore", Test: "TestStore", Seed: 1, WantExit: 1, WantClass: clsFail}
	rec := func(body string) portableRecorded {
		return portableRecorded{rc: 1, body: []byte(body), report: &execReport{Exit: 1, Tests: []execTest{{Name: "TestStore", Seeds: []execRecord{{Seed: 1, Class: clsFail, Trace: "trace.txt"}}}}}}
	}
	const pre = "0.000000000 n0.0  spawn\n"
	const post = "0.000162494 n0.0  crash scope: 1 files, 0 bytes survive in /tmp/x\n"
	line := func(sec, ops, files, tail string) string {
		return "0.000162494 n0.0  disk crash: sectors kept " + sec + ", journal ops kept " + ops + ", files " + files + tail + "\n"
	}
	committed := pre + line("0/1", "1/1", "2731", " profile=ordered fs=ext4") + post
	pass := []struct{ name, body string }{
		{"same body", committed},
		{"files differs", pre + line("0/1", "1/1", "3182", " profile=ordered fs=ext4") + post},
	}
	for _, c := range pass {
		if err := comparePortableRow(row, []byte(committed), rec(c.body)); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// The posix default ends the line at the files field.
	posix := pre + line("0/1", "1/1", "5", "") + post
	if err := comparePortableRow(row, []byte(posix), rec(pre+line("0/1", "1/1", "3182", "")+post)); err != nil {
		t.Errorf("files differs at the end of the line: %v", err)
	}
	fail := []struct{ name, committed, body string }{
		{"sectors differ", committed, pre + line("1/1", "1/1", "3182", " profile=ordered fs=ext4") + post},
		{"journal ops differ", committed, pre + line("0/1", "0/1", "2731", " profile=ordered fs=ext4") + post},
		{"profile differs", committed, pre + line("0/1", "1/1", "3182", " profile=writeback fs=ext4") + post},
		{"fs differs", committed, pre + line("0/1", "1/1", "2731", " profile=ordered fs=xfs") + post},
		{"timestamp differs", committed, pre + strings.Replace(line("0/1", "1/1", "3182", " profile=ordered fs=ext4"), "0.000162494", "0.000162495", 1) + post},
		{"files in another line", pre + "0.1 n0.0  | crash scope: kept, files 9\n", pre + "0.1 n0.0  | crash scope: kept, files 8\n"},
		{"files in another line's text", pre + "0.1 n0.0  | disk crash: sectors kept 0/1, journal ops kept 1/1, files 9\n", pre + "0.1 n0.0  | disk crash: sectors kept 0/1, journal ops kept 1/1, files 8\n"},
		{"malformed disk crash line", pre + "0.1 n0.0  disk crash: files 9\n", pre + "0.1 n0.0  disk crash: files 8\n"},
		{"files followed by more digits text", committed, pre + line("0/1", "1/1", "2731x", " profile=ordered fs=ext4") + post},
		{"next line differs", committed, pre + line("0/1", "1/1", "3182", " profile=ordered fs=ext4") + strings.Replace(post, "1 files", "2 files", 1)},
	}
	for _, c := range fail {
		if err := comparePortableRow(row, []byte(c.committed), rec(c.body)); err == nil {
			t.Errorf("%s: the comparison passed", c.name)
		}
	}
}

// TestPortableManifest checks the parser fails closed on each malformed shape and accepts the
// committed manifest.
func TestPortableManifest(t *testing.T) {
	good := "# row\tkind\tfaults\tenv\tpackage\ttest\tseed\twant_exit\twant_class\n" +
		"a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\n" +
		"# a comment\n\n" +
		"b\traft\tnone\t\traftguest\t-\t415\t1\tviolation\n"
	rows, err := parsePortableManifest([]byte(good))
	if err != nil {
		t.Fatalf("the good manifest: %v", err)
	}
	if len(rows) != 2 || rows[0].Name != "a" || rows[1].Seed != 415 || rows[1].WantClass != "violation" {
		t.Fatalf("parsed rows: %+v", rows)
	}
	bad := map[string]string{
		"eight fields":      "a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\n",
		"unknown kind":      "a\tjob\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\n",
		"no package":        "a\texec\tnone\t\t\tTestFetch\t91\t1\tfail\n",
		"no test":           "a\texec\tnone\t\t./examples/flaky\t\t91\t1\tfail\n",
		"seed not decimal":  "a\texec\tnone\t\t./examples/flaky\tTestFetch\tx\t1\tfail\n",
		"exit not decimal":  "a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\tx\tfail\n",
		"exit out of range": "a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t4\tfail\n",
		"unknown class":     "a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tflaky\n",
		"name is a path":    "a/b\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\n",
		"duplicate row":     "a\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\na\texec\tnone\t\t./examples/flaky\tTestFetch\t91\t1\tfail\n",
		"no rows":           "# only a comment\n",
	}
	for name, m := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := parsePortableManifest([]byte(m)); err == nil {
				t.Errorf("%s planted and the parser accepted it", name)
			}
		})
	}
}
