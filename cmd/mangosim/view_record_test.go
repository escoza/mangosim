package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// pageModel cuts the model out of a page written by `mangosim view`: the
// template holds it as `const M = {...};` before the script's main function.
func pageModel(t *testing.T, page string) *viewer.Model {
	t.Helper()
	_, rest, ok := strings.Cut(page, "const M = ")
	if !ok {
		t.Fatal("no model in the page")
	}
	js, _, ok := strings.Cut(rest, ";\n(function () {")
	if !ok {
		t.Fatal("no end of the model in the page")
	}
	var m viewer.Model
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatalf("model: %v", err)
	}
	return &m
}

const recAMO = `at-most-once: effect "c1-pay-2" applied 4 times (n0.0@1.412216504s)`

// recordTrace is a run with a KILL and four effects of one id, with or without
// the EV lines and a seed-7 header.
func recordTrace(ev, header bool) string {
	var ls []string
	if header {
		ls = append(ls, `# mangosim-trace-header {"seed":7,"version":2}`)
	}
	ls = append(ls, "0.000000000 n0.0  spawn", "0.000000000 n1.0  spawn", "1.000000000 n1.0  KILL")
	if ev {
		for _, t := range []string{"1.412216504", "1.412882266", "1.414110612", "1.417784050"} {
			ls = append(ls, t+" n0.0  | EV effect id=c1-pay-2")
		}
	} else {
		ls = append(ls, "1.412216504 n0.0  | plain output")
	}
	ls = append(ls, "3.000000000 sim   stop")
	return strings.Join(ls, "\n") + "\n"
}

// Every cell of the state matrix: faults.json {absent, violations, only
// inconclusive, neither, fault plan, no-plan note, error beside each record
// key and beside all three, malformed, unknown format, no shape, wrong type,
// other seed, unreadable (a directory under that name)} x trace {EV lines,
// none} x header {present, absent}. A file the viewer cannot trust is rc 1 and
// no page; a fault plan and a no-plan note are never read as a verdict.
// TestViewRecordErrorStandsAlone walks every combination of the error-beside
// rows.
func TestViewRecordStateMatrix(t *testing.T) {
	plan := fmt.Sprintf(`{"format":%q,"version":1,"seed":7}`, host.PlanFormat)
	cases := []struct {
		name  string
		file  string // faults.json; "" = absent
		dir   bool   // faults.json is a directory, so it cannot be read
		state string // want, when rc 0
		run   int    // want run hits
		noHdr string // the state when the trace has no header, "" = same as with one
		bad   bool   // want rc 1 and no page, when the trace has a header
	}{
		{name: "absent", state: "none"},
		{name: "violations", file: `{"seed":7,"violations":[` + jsonStr(recAMO) + `]}`, state: "failed", run: 1},
		{name: "inconclusive only", file: `{"seed":7,"violations":null,"inconclusive":["kit: no events"]}`, state: "inconclusive"},
		{name: "neither", file: `{"seed":7,"violations":[]}`, state: "clean"},
		{name: "plan", file: plan, state: "plan"},
		{name: "no plan", file: `{"error":"fault plans do not support -branch"}`, state: "noplan"},
		{name: "error beside a verdict", file: `{"error":"x","inconclusive":["y"]}`, bad: true},
		{name: "error beside a seed", file: `{"error":"x","seed":7}`, bad: true},
		{name: "error beside violations", file: `{"error":"x","violations":["v"]}`, bad: true},
		{name: "error beside null violations", file: `{"error":"x","violations":null}`, bad: true},
		{name: "error beside seed, violations and a verdict", file: `{"error":"x","seed":7,"violations":["v"],"inconclusive":["y"]}`, bad: true},
		{name: "empty error", file: `{"error":""}`, bad: true},
		{name: "malformed", file: `{"seed":7,`, bad: true},
		{name: "unknown format", file: `{"format":"other","seed":7}`, bad: true},
		{name: "no shape", file: `{}`, bad: true},
		{name: "wrong type", file: `{"seed":7,"violations":"x"}`, bad: true},
		{name: "other seed", file: `{"seed":8,"violations":[]}`, bad: true, noHdr: "clean"},
		{name: "unreadable", dir: true, bad: true},
	}
	for _, c := range cases {
		for _, ev := range []bool{true, false} {
			for _, header := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/ev=%v/header=%v", c.name, ev, header), func(t *testing.T) {
					dir := t.TempDir()
					in, out := filepath.Join(dir, "trace.txt"), filepath.Join(dir, "trace.html")
					if err := os.WriteFile(in, []byte(recordTrace(ev, header)), 0o644); err != nil {
						t.Fatal(err)
					}
					if c.dir {
						if err := os.Mkdir(filepath.Join(dir, "faults.json"), 0o755); err != nil {
							t.Fatal(err)
						}
					}
					if c.file != "" {
						if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(c.file), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					var so, se bytes.Buffer
					rc := viewCmd([]string{"-o", out, in}, &so, &se)
					bad, state := c.bad, c.state
					if !header && c.noHdr != "" {
						bad, state = false, c.noHdr
					}
					if !header && c.name == "other seed" {
						state = "clean"
					}
					if bad {
						if rc != 1 || !strings.Contains(se.String(), "mangosim view:") {
							t.Fatalf("rc=%d stderr=%q, want 1 and a refusal", rc, se.String())
						}
						if _, err := os.Stat(out); err == nil {
							t.Fatal("a page was written for a record the viewer cannot trust")
						}
						return
					}
					if rc != 0 {
						t.Fatalf("rc=%d stderr=%q", rc, se.String())
					}
					b, err := os.ReadFile(out)
					if err != nil {
						t.Fatal(err)
					}
					m := pageModel(t, string(b))
					if m.Run.State != state {
						t.Errorf("state %q, want %q", m.Run.State, state)
					}
					n := 0
					for _, h := range m.Hits {
						if h.Src == "run" {
							n++
							if ev && len(h.Lines) != 4 {
								t.Errorf("effect lines %v, want 4", h.Lines)
							}
							if !ev && len(h.Lines) > 1 {
								t.Errorf("a trace with no EV lines placed the hit at %d %v", h.Line, h.Lines)
							}
						}
					}
					if n != c.run {
						t.Errorf("%d run hits, want %d", n, c.run)
					}
					if c.name == "other seed" && header {
						t.Error("unreachable: a seed mismatch with a header must be refused")
					}
					if state == "plan" && (n != 0 || m.Run.Violations != 0) {
						t.Errorf("a fault plan produced a verdict: %+v", m.Run)
					}
					if state == "noplan" && (n != 0 || m.Run.Violations != 0 || m.Run.NoPlan == "") {
						t.Errorf("a no-plan note produced a verdict or lost its reason: %+v", m.Run)
					}
				})
			}
		}
	}
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// No writer puts "error" beside a record key (sim.faultsJSON has no "error"
// field; the no-plan note is {"error": why} and nothing else), so "error"
// beside any of "seed", "violations" or "inconclusive" is refused, and the
// note alone is noplan. The table is every combination of the three keys
// beside "error": "violations" in each of its two written forms (a list, and
// null, which the reader's *[]string cannot tell from no key) for each subset
// of {seed, inconclusive}. A refused file is rc 1, no page, and the message
// names exactly the record keys the file has.
func TestViewRecordErrorStandsAlone(t *testing.T) {
	violations := []struct{ name, kv string }{
		{"absent", ""},
		{"list", `"violations":["v"]`},
		{"null", `"violations":null`},
	}
	var refused, notes int
	for _, v := range violations {
		for mask := 0; mask < 4; mask++ { // the subsets of {seed, inconclusive}
			var kvs, present []string // the members after "error", and the record keys among them in the message's order
			name := "error"
			if mask&1 != 0 {
				kvs = append(kvs, `"seed":7`)
				present = append(present, `"seed"`)
				name += "+seed"
			}
			if v.kv != "" {
				kvs = append(kvs, v.kv)
				present = append(present, `"violations"`)
				name += "+violations(" + v.name + ")"
			}
			if mask&2 != 0 {
				kvs = append(kvs, `"inconclusive":["y"]`)
				present = append(present, `"inconclusive"`)
				name += "+inconclusive"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				in, out := filepath.Join(dir, "trace.txt"), filepath.Join(dir, "trace.html")
				if err := os.WriteFile(in, []byte(recordTrace(true, true)), 0o644); err != nil {
					t.Fatal(err)
				}
				file := `{"error":"why"`
				for _, kv := range kvs {
					file += "," + kv
				}
				file += "}"
				if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(file), 0o644); err != nil {
					t.Fatal(err)
				}
				var so, se bytes.Buffer
				rc := viewCmd([]string{"-o", out, in}, &so, &se)
				if len(present) == 0 {
					notes++
					if rc != 0 {
						t.Fatalf("%s: rc=%d stderr=%q, want 0: the note alone", file, rc, se.String())
					}
					b, err := os.ReadFile(out)
					if err != nil {
						t.Fatal(err)
					}
					m := pageModel(t, string(b))
					n := 0
					for _, h := range m.Hits {
						if h.Src == "run" {
							n++
						}
					}
					if m.Run.State != "noplan" || m.Run.NoPlan != "why" || m.Run.Violations != 0 || n != 0 {
						t.Errorf("%s: run %+v, %d run hits, want noplan with the reason and no verdict", file, m.Run, n)
					}
					return
				}
				refused++
				want := `"error" beside ` + strings.Join(present, ", ") + ` is no writer's file`
				if rc != 1 || !strings.Contains(se.String(), want) {
					t.Errorf("%s: rc=%d stderr=%q, want 1 and a refusal saying %q", file, rc, se.String(), want)
				}
				if _, err := os.Stat(out); err == nil {
					t.Errorf("%s: a page was written for a file the viewer must refuse", file)
				}
			})
		}
	}
	// three forms of "violations" by four subsets of {seed, inconclusive}: the
	// note alone, and eleven refused
	if refused != 11 || notes != 1 {
		t.Errorf("%d refused and %d notes, want 11 and 1: the table no longer walks every combination", refused, notes)
	}
}

// A faults.json whose seed matches the header says so; with no header the seed
// is shown but not checked.
func TestViewRecordSeedNote(t *testing.T) {
	for _, header := range []bool{true, false} {
		dir := t.TempDir()
		in, out := filepath.Join(dir, "trace.txt"), filepath.Join(dir, "o.html")
		os.WriteFile(in, []byte(recordTrace(true, header)), 0o644)
		os.WriteFile(filepath.Join(dir, "faults.json"), []byte(`{"seed":7,"violations":[]}`), 0o644)
		var so, se bytes.Buffer
		if rc := viewCmd([]string{"-o", out, in}, &so, &se); rc != 0 {
			t.Fatalf("rc=%d %s", rc, se.String())
		}
		b, _ := os.ReadFile(out)
		m := pageModel(t, string(b))
		if m.Run.SeedChecked != header || !m.Run.HasSeed || m.Run.Seed != 7 || m.Run.Source != "faults.json" {
			t.Errorf("header=%v: run record %+v", header, m.Run)
		}
	}
}

// The record is read from beside the trace, not from the working directory or
// the output directory.
func TestViewRecordSources(t *testing.T) {
	trDir, outDir, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	in := filepath.Join(trDir, "trace.txt")
	os.WriteFile(in, []byte(recordTrace(true, true)), 0o644)
	for _, d := range []string{outDir, cwd} {
		os.WriteFile(filepath.Join(d, "faults.json"), []byte(`{"seed":7,"violations":[`+jsonStr(recAMO)+`]}`), 0o644)
	}
	t.Chdir(cwd)
	out := filepath.Join(outDir, "o.html")
	var so, se bytes.Buffer
	if rc := viewCmd([]string{"-o", out, in}, &so, &se); rc != 0 {
		t.Fatalf("rc=%d %s", rc, se.String())
	}
	b, _ := os.ReadFile(out)
	if m := pageModel(t, string(b)); m.Run.State != "none" {
		t.Errorf("state %q, want none: only the directory of the trace is read", m.Run.State)
	}
}

// The user's path end to end: run the buggy httpretry sweep, then view the
// failing seed's trace. Every violation the run recorded is a run hit with the
// run's own text, the at-most-once one points at all of its effect lines, and
// the faults before it are listed.
func TestViewUserSeedE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test, builds a wasm guest and sweeps")
	}
	t.Setenv("GOTMPDIR", filepath.Clean(t.TempDir())) // see TestMangosimTestEndToEnd
	t.Chdir("../..")
	t.Cleanup(func() { os.RemoveAll(filepath.Join("mangosim-out", "httpretry-buggy")) })
	t.Setenv("MANGOSIM_DEMO_BUG", "1")
	var so, se bytes.Buffer
	if rc := testCmd([]string{"./examples/httpretry", "-run", "^TestIdempotencyDemoBug$", "-seeds", "1:40", "-j", "2"}, &so, &se); rc != 1 {
		t.Fatalf("buggy build: rc=%d, want 1\n%s\n%s", rc, so.String(), se.String())
	}
	traces, _ := filepath.Glob(filepath.Join("mangosim-out", "httpretry-buggy", "fail", "*", "trace.txt"))
	if len(traces) == 0 {
		t.Fatal("no failing trace written")
	}
	in := traces[0]
	var rec struct {
		Seed       uint64   `json:"seed"`
		Violations []string `json:"violations"`
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(in), "faults.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rec); err != nil || len(rec.Violations) == 0 {
		t.Fatalf("faults.json: %v, %d violations", err, len(rec.Violations))
	}
	out := filepath.Join(t.TempDir(), "seed.html")
	so.Reset()
	se.Reset()
	if rc := viewCmd([]string{"-o", out, in}, &so, &se); rc != 0 {
		t.Fatalf("view: rc=%d %s", rc, se.String())
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	m := pageModel(t, string(page))
	var run []viewer.Hit
	for _, h := range m.Hits {
		if h.Src == "run" {
			run = append(run, h)
		}
	}
	if len(run) != len(rec.Violations) || m.Run.State != "failed" || m.Run.Violations != len(rec.Violations) {
		t.Fatalf("%d run hits (state %q), want %d: %+v", len(run), m.Run.State, len(rec.Violations), m.Hits)
	}
	for i, h := range run {
		if h.Msg != rec.Violations[i] {
			t.Errorf("run hit %d = %q, want the recorded %q", i, h.Msg, rec.Violations[i])
		}
	}
	if m.Header == nil || m.Header.Seed != rec.Seed || !m.Run.SeedChecked {
		t.Errorf("header %+v, run %+v: the seed %d was not checked", m.Header, m.Run, rec.Seed)
	}
	h := run[0]
	nEff := 0
	for _, k := range m.Marks {
		if k.Kind == "event" && strings.Contains(m.Lines[k.Line], "EV effect") {
			nEff++
		}
	}
	if !strings.HasPrefix(h.Msg, "at-most-once:") || len(h.Lines) < 2 || len(h.Lines) > nEff {
		t.Fatalf("first hit %q lines %v of %d effect marks", h.Msg, h.Lines, nEff)
	}
	for _, l := range h.Lines {
		if !strings.Contains(m.Lines[l], "EV effect") || !strings.Contains(m.Lines[l], "id=") {
			t.Errorf("hit line %d is %q, not an effect line", l, m.Lines[l])
		}
	}
	for _, l := range h.Before {
		if m.Lines[l] == "" || h.T < 0 {
			t.Errorf("before line %d", l)
		}
	}
}

// TestViewRecordKeyCase: a faults.json key that matches one of recordKeys only
// under case folding is refused, alone and beside a valid record key, so the
// exact key checks and the case-folding decode can never disagree (review 4066:
// `{"error":"x","Violations":["v"]}` read as a no-plan note and dropped the
// violation). Each variant is first shown to fill the field in encoding/json,
// so no row tests a key the decode would ignore anyway.
func TestViewRecordKeyCase(t *testing.T) {
	value := map[string]string{
		"format":       jsonStr(host.PlanFormat),
		"error":        `"why"`,
		"seed":         `7`,
		"violations":   `["v"]`,
		"inconclusive": `["y"]`,
	}
	var rows int
	for _, n := range recordKeys {
		variants := []string{strings.ToUpper(n), strings.ToUpper(n[:1]) + n[1:]}
		if strings.Contains(n, "s") {
			variants = append(variants, strings.Replace(n, "s", "ſ", 1)) // ſ, LATIN SMALL LETTER LONG S
		}
		for _, k := range variants {
			var p struct {
				Format       json.RawMessage `json:"format"`
				Error        json.RawMessage `json:"error"`
				Seed         json.RawMessage `json:"seed"`
				Violations   json.RawMessage `json:"violations"`
				Inconclusive json.RawMessage `json:"inconclusive"`
			}
			field := map[string]*json.RawMessage{"format": &p.Format, "error": &p.Error, "seed": &p.Seed, "violations": &p.Violations, "inconclusive": &p.Inconclusive}[n]
			if err := json.Unmarshal([]byte("{"+jsonStr(k)+":"+value[n]+"}"), &p); err != nil || *field == nil {
				t.Fatalf("key %q: encoding/json does not fill %q (err %v): not a case variant the decode takes", k, n, err)
			}
			beside := `"seed":7`
			if n == "seed" {
				beside = `"violations":["v"]`
			}
			for _, file := range []string{
				"{" + jsonStr(k) + ":" + value[n] + "}",
				"{" + beside + "," + jsonStr(k) + ":" + value[n] + "}",
				`{"error":"x",` + jsonStr(k) + ":" + value[n] + "}",
			} {
				rows++
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(file), 0o644); err != nil {
					t.Fatal(err)
				}
				rec, err := readRecorded(dir, nil)
				want := fmt.Sprintf("key %q differs only in case from %q", k, n)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: got %+v, err %v; want a refusal saying %s", file, rec, err, want)
				}
			}
		}
	}
	// five names, two ASCII variants each, and ſ for the three with an s (seed,
	// violations, inconclusive); three files per variant
	if rows != 3*(5*2+3) {
		t.Errorf("%d rows, want %d: the table no longer walks every variant", rows, 3*(5*2+3))
	}
}
