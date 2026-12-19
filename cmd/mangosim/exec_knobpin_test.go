package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/mangosim"
)

// knobLine is one parsed "EV knob" line: the value and where it came from.
type knobLine struct {
	value string
	from  string
}

// knobLinesByName parses the EV knob lines of a trace by knob name (the
// independent oracle: K1's knobLineRE, not knobsOf).
func knobLinesByName(lines []string) map[string]knobLine {
	m := map[string]knobLine{}
	for _, l := range lines {
		if x := knobLineRE.FindStringSubmatch(l); x != nil {
			m[x[1]] = knobLine{value: x[2], from: x[3]}
		}
	}
	return m
}

// knobValues is knobLinesByName's values alone.
func knobValues(lines []string) map[string]string {
	m := map[string]string{}
	for n, kl := range knobLinesByName(lines) {
		m[n] = kl.value
	}
	return m
}

// knobEvents parses a trace's EV knob lines with checker.ParseEvents (the
// reader the host uses), by name, keeping the first value of each name. It
// is the only reader here that takes a name with a space, a quote, a
// backslash or nothing in it: K1's knobLineRE cannot.
func knobEvents(t *testing.T, trace string) map[string]knobLine {
	t.Helper()
	evs, warns := checker.ParseEvents([]byte(trace))
	if len(warns) != 0 {
		t.Fatalf("the trace has malformed EV lines: %v", warns)
	}
	m := map[string]knobLine{}
	for _, e := range evs {
		if e.Kind != "knob" {
			continue
		}
		if _, ok := m[e.Fields["name"]]; !ok {
			m[e.Fields["name"]] = knobLine{value: e.Fields["value"], from: e.Fields["from"]}
		}
	}
	return m
}

// loggedKnob is the value the fixture's failNamed logged for knob name,
// read from the test's own log line ("knob %q = %d"), independent of any EV
// parser: it is what the guest actually resolved.
func loggedKnob(t *testing.T, trace, name string) int {
	t.Helper()
	re := regexp.MustCompile(`knob ` + regexp.QuoteMeta(strconv.Quote(name)) + ` = (-?\d+)`)
	m := re.FindStringSubmatch(trace)
	if m == nil {
		t.Fatalf("the trace has no \"knob %s = <n>\" log line:\n%s", strconv.Quote(name), trace)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("the logged value %q: %v", m[1], err)
	}
	return n
}

// evLine is one guest event line as the host writes it around mangosim's
// text: "<seconds>.<nanos> n<node>.<incarnation>  | EV ...". knobsOf reads
// the trace through checker.ParseEvents, whose regexp wants this prefix, so
// the rows build every line with Format, the writer the guest uses.
func evLine(kind string, kv ...any) string {
	return "0.000000000 n0.0  | " + mangosim.Format(kind, kv...) + "\n"
}

// TestKnobsOfRows: knobsOf parses the guest's EV knob lines and nothing else,
// keeps the first value of a name, unquotes a name Format quoted, and
// returns nil when there is none.
func TestKnobsOfRows(t *testing.T) {
	for _, c := range []struct {
		name  string
		trace string
		want  map[string]int
	}{
		{"empty trace", "", nil},
		{"no EV line", "0.000000000 n0.0  | hello\n0.000000001 n0.0  | world\n", nil},
		{"one line", evLine("knob", "name", "a", "value", 7, "from", "draw"), map[string]int{"a": 7}},
		{"two names", evLine("knob", "name", "a", "value", 7, "from", "draw") + evLine("knob", "name", "b", "value", 20, "from", "pin"), map[string]int{"a": 7, "b": 20}},
		{"same name twice: the first wins", evLine("knob", "name", "a", "value", 7, "from", "draw") + evLine("knob", "name", "a", "value", 9, "from", "pin"), map[string]int{"a": 7}},
		{"value not an int", evLine("knob", "name", "a", "value", "x", "from", "draw"), nil},
		{"EV knobs is not EV knob", evLine("knobs", "name", "a", "value", 1, "from", "draw"), nil},
		{"no \" | \" separator", "EV knob name=a value=1 from=draw\n", nil},
		{"no name", evLine("knob", "value", 1, "from", "draw"), nil},
		{"negative value", evLine("knob", "name", "a", "value", -3, "from", "pin"), map[string]int{"a": -3}},
		{"name with a space", evLine("knob", "name", "a b", "value", 7, "from", "draw"), map[string]int{"a b": 7}},
		{"name with a quote", evLine("knob", "name", `a"b`, "value", 7, "from", "draw"), map[string]int{`a"b`: 7}},
		{"name with a backslash", evLine("knob", "name", `a\b`, "value", 7, "from", "draw"), map[string]int{`a\b`: 7}},
		{"empty name", evLine("knob", "name", "", "value", 7, "from", "draw"), map[string]int{"": 7}},
		{"name with a comma", evLine("knob", "name", "a,b", "value", 7, "from", "draw"), map[string]int{"a,b": 7}},
		{"name with an equals", evLine("knob", "name", "a=b", "value", 7, "from", "draw"), map[string]int{"a=b": 7}},
		{"name with a tab", evLine("knob", "name", "a\tb", "value", 7, "from", "draw"), map[string]int{"a\tb": 7}},
	} {
		if got := knobsOf([]byte(c.trace)); !maps.Equal(got, c.want) {
			t.Errorf("%s: knobsOf(%q) = %v, want %v", c.name, c.trace, got, c.want)
		}
	}
	// The parser is checker.ParseEvents: its warnings for a malformed EV
	// line do not stop a later knob line from being read.
	malformed := "0.000000000 n0.0  | EV knob name\n" + evLine("knob", "name", "a", "value", 7, "from", "draw")
	if got, want := knobsOf([]byte(malformed)), map[string]int{"a": 7}; !maps.Equal(got, want) {
		t.Errorf("a malformed line before a knob line: knobsOf(%q) = %v, want %v", malformed, got, want)
	}
	// checker.ParseEvents is the independent reader here too: it sees the
	// same knob names the rows above assert.
	if evs, warns := checker.ParseEvents([]byte(evLine("knob", "name", "a b", "value", 7, "from", "draw"))); len(warns) != 0 || len(evs) != 1 || evs[0].Fields["name"] != "a b" {
		t.Errorf("checker.ParseEvents on a quoted name: events %v, warnings %v", evs, warns)
	}
}

// TestKnobListRows: knobList sorts names and joins name=value pairs by sep.
func TestKnobListRows(t *testing.T) {
	for _, c := range []struct {
		k    map[string]int
		sep  string
		want string
	}{
		{nil, ",", ""},
		{map[string]int{"a": 7}, ",", "a=7"},
		{map[string]int{"b": 20, "a": 7, "c": 3}, ",", "a=7,b=20,c=3"},
		{map[string]int{"b": 20, "a": 7, "c": 3}, ", ", "a=7, b=20, c=3"},
		{map[string]int{"a": -3}, ",", "a=-3"},
	} {
		if got := knobList(c.k, c.sep); got != c.want {
			t.Errorf("knobList(%v, %q) = %q, want %q", c.k, c.sep, got, c.want)
		}
	}
}

// manyPinnable returns 16 pinnable names, k00..k15, plus one unpinnable
// name: 17 keys in all. A check that reads only the first name it iterates
// (P5) or only the last (P5b) sees the unpinnable one in 1 of 17 orders, so
// one row of this shape kills such a check in 16 of 17 runs. Seven of them,
// one per arm of the predicate, leave a surviving run in 1 of 17^7, and
// pinnable's own loop sees every name whatever the order.
func manyPinnable(bad string) map[string]int {
	k := map[string]int{bad: 1}
	for i := range 16 {
		k[fmt.Sprintf("k%02d", i)] = 1
	}
	return k
}

// TestPinnableRows: pinnable accepts a name the plan's comma-separated
// MANGOSIM_KNOBS argument carries back unchanged and refuses every name it
// cannot. There is a row per arm of the predicate: the empty name, the
// comma (the pins' separator) and the equals sign (the name=value cut), and
// each whitespace class the guest's parseMode refuses (space, tab, newline,
// carriage return, and a tab-leading name). The controls are plain names,
// one with a dot and one with a dash. Every unpinnable arm also gets a row
// among 16 pinnable names, so a check that reads one name of the map and
// not all of them (P5, P5b) misses the bad name in most orders.
func TestPinnableRows(t *testing.T) {
	for _, c := range []struct {
		name string
		k    map[string]int
		want bool
	}{
		{"nil", nil, true},
		{"plain", map[string]int{"a": 1}, true},
		{"with a dot", map[string]int{"a.b": 1}, true},
		{"with a dash", map[string]int{"a-b": 1}, true},
		{"empty name", map[string]int{"": 1}, false},
		{"comma", map[string]int{"a,b": 1}, false},
		{"equals", map[string]int{"a=b": 1}, false},
		{"space", map[string]int{"a b": 1}, false},
		{"tab", map[string]int{"a\tb": 1}, false},
		{"tab-leading", map[string]int{"\ta": 1}, false},
		{"newline", map[string]int{"a\nb": 1}, false},
		{"carriage return", map[string]int{"a\rb": 1}, false},
		{"one unpinnable among pinnable", map[string]int{"a": 1, "a=b": 2}, false},
		{"many pinnable, empty name", manyPinnable(""), false},
		{"many pinnable, comma", manyPinnable("a,b"), false},
		{"many pinnable, equals", manyPinnable("a=b"), false},
		{"many pinnable, space", manyPinnable("a b"), false},
		{"many pinnable, tab", manyPinnable("a\tb"), false},
		{"many pinnable, newline", manyPinnable("a\nb"), false},
		{"many pinnable, carriage return", manyPinnable("a\rb"), false},
	} {
		if got := pinnable(c.k); got != c.want {
			t.Errorf("%s: pinnable(%v) = %v, want %v", c.name, c.k, got, c.want)
		}
	}
}

// TestSetKnobsRows: setKnobs adopts the environment's value when there is no
// plan or the plan carries no pins, adopts the plan's pins when the
// environment is empty, accepts an environment that repeats them byte for
// byte, refuses any other environment value with the plan-versus-environment
// message, and validates the resolved value with knob.Validate. A plan with
// two MANGOSIM_KNOBS arguments reads the last, and so does one whose only
// such argument is not its last argument.
func TestSetKnobsRows(t *testing.T) {
	const planFile = "p.json"
	for _, c := range []struct {
		plan bool
		args []string
		env  string
		want string // o.knobs, or the whole error
	}{
		{false, nil, "", ""},
		{false, nil, "draw", "draw"},
		{true, nil, "", ""},
		{true, nil, "draw", "draw"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}, "", "a=7,b=20"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}, "a=7,b=20", "a=7,b=20"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}, "draw", "MANGOSIM_KNOBS=draw differs from the plan p.json (a=7,b=20); drop it"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}, "b=20,a=7", "MANGOSIM_KNOBS=b=20,a=7 differs from the plan p.json (a=7,b=20); drop it"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}, "off", "MANGOSIM_KNOBS=off differs from the plan p.json (a=7,b=20); drop it"},
		{true, []string{"MANGOSIM_KNOBS=a=1", "MANGOSIM_KNOBS=b=2"}, "", "b=2"},
		{true, []string{"MANGOSIM_KNOBS=a=1", "MANGOSIM_KNOBS=b=2"}, "a=1", "MANGOSIM_KNOBS=a=1 differs from the plan p.json (b=2); drop it"},
		{true, []string{"MANGOSIM_KNOBS=a=1", "MANGOSIM_FAULTS=disk"}, "", "a=1"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=off"}, "off", "off"},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=off"}, "draw", "MANGOSIM_KNOBS=draw differs from the plan p.json (off); drop it"},
		{false, nil, "a=x", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"`},
		{true, nil, "a=x", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"`},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=x"}, "", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"`},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=x"}, "a=x", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"`},
		{true, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=x"}, "draw", "MANGOSIM_KNOBS=draw differs from the plan p.json (a=x); drop it"},
	} {
		o := &execOpts{}
		if c.plan {
			o.fullPlan, o.planFile = &host.Plan{Args: c.args}, planFile
		}
		err := o.setKnobs(c.env)
		got := o.knobs
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("plan %v, MANGOSIM_KNOBS=%q: got %q, want %q", c.plan, c.env, got, c.want)
		}
	}
}

// TestReplayEnvPrefixKnobs: a plan replay line repeats the recorded
// MANGOSIM_KNOBS only when the plan it names carries no pins of its own.
func TestReplayEnvPrefixKnobs(t *testing.T) {
	h := host.Header{Env: []string{"PWD=/p", "TMPDIR=/tmp", "MANGOSIM_DEMO_BUG=1", "MANGOSIM_KNOBS=draw"}}
	for _, c := range []struct {
		name string
		p    *host.Plan
		want string
	}{
		// The header records no disk model and none of the knobs whose
		// default is on (the clock step and the two disk-call latencies; the
		// recorded off, named 0s because the default is on), so the line sets
		// those (TestExecReplayLineFS) before the guest's variables.
		{"no plan", nil, " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s MANGOSIM_FS=posix MANGOSIM_DEMO_BUG=1 MANGOSIM_KNOBS=draw"},
		{"plan without the argument", &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk"}}, " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s MANGOSIM_FS=posix MANGOSIM_DEMO_BUG=1 MANGOSIM_KNOBS=draw"},
		{"plan with the argument", &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}}, " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s MANGOSIM_FS=posix MANGOSIM_DEMO_BUG=1"},
	} {
		if got := replayEnvPrefix(h, c.p); got != c.want {
			t.Errorf("%s: prefix %q, want %q", c.name, got, c.want)
		}
	}
}

// TestWithPlanKnobsRows: withPlanKnobs sets the plan's pins in place, appends
// them when the environment has none, and changes nothing without a plan or
// without pins.
func TestWithPlanKnobsRows(t *testing.T) {
	pins := &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_KNOBS=a=7,b=20"}}
	noPins := &host.Plan{Args: []string{"MANGOSIM_FAULTS=disk"}}
	for _, c := range []struct {
		name string
		env  []string
		p    *host.Plan
		want []string
	}{
		{"without the variable", []string{"PWD=/p"}, pins, []string{"PWD=/p", "MANGOSIM_KNOBS=a=7,b=20"}},
		{"replaced in place", []string{"MANGOSIM_KNOBS=draw", "PWD=/p"}, pins, []string{"MANGOSIM_KNOBS=a=7,b=20", "PWD=/p"}},
		{"plan without the argument", []string{"MANGOSIM_KNOBS=draw"}, noPins, []string{"MANGOSIM_KNOBS=draw"}},
		{"nil plan", []string{"MANGOSIM_KNOBS=draw"}, nil, []string{"MANGOSIM_KNOBS=draw"}},
		{"nil environment", nil, pins, []string{"MANGOSIM_KNOBS=a=7,b=20"}},
	} {
		if got := withPlanKnobs(c.env, c.p); !slices.Equal(got, c.want) {
			t.Errorf("%s: withPlanKnobs(%q, %v) = %q, want %q", c.name, c.env, c.p, got, c.want)
		}
	}
}

// TestExecKnobsPlanNames is the user's path for a knob whose name the plan's
// argument has to carry exactly: an exec run under MANGOSIM_KNOBS=draw, the
// plan file it writes, and a MANGOSIM_PLAN re-run. A name Format quotes (a
// space, a quote, a backslash, or an empty one) must come back whole from
// knobsOf: a pinnable name is pinned to the value the guest logged, and an
// unpinnable one (empty, comma, equals, whitespace) leaves the plan without
// a pin, so the re-run draws under the header's environment and resolves the
// same value. The plan is read for its args and the re-run's trace for its
// value and from=.
func TestExecKnobsPlanNames(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	for _, c := range []struct {
		test     string
		name     string
		pinnable bool
	}{
		{"TestKnobsSpace", "a b", false},
		{"TestKnobsQuote", `a"b`, true},
		{"TestKnobsBackslash", `a\b`, true},
		{"TestKnobsEmpty", "", false},
		{"TestKnobsComma", "a,b", false},
		{"TestKnobsEquals", "a=b", false},
		{"TestKnobsTab", "\ta", false},
	} {
		t.Run(c.test, func(t *testing.T) {
			tt, out := runKnobs(t, wasm, c.test, "1:3", map[string]string{
				"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "1"})
			var rec *execRecord
			for i := range tt.Seeds {
				if tt.Seeds[i].FaultPlan != "" {
					rec = &tt.Seeds[i]
					break
				}
			}
			if rec == nil {
				t.Fatalf("no failing seed with a plan:\n%s", out)
			}
			h, trace := knobsTrace(t, rec.Trace)
			value := loggedKnob(t, trace, c.name) // the guest's own log: independent of knobsOf
			ke := knobEvents(t, trace)[c.name]
			if ke.value != strconv.Itoa(value) || ke.from != "draw" {
				t.Errorf("the recorded trace's knob %q is %+v, want the logged value %d from=draw", c.name, ke, value)
			}

			// The plan: one pin of the logged value for a pinnable name, no
			// MANGOSIM_KNOBS argument at all for one the argument cannot carry.
			pb, err := os.ReadFile(rec.FaultPlan)
			if err != nil {
				t.Fatal(err)
			}
			p, _, err := host.ParsePlan(pb)
			if err != nil {
				t.Fatalf("%s: %v", rec.FaultPlan, err)
			}
			var pins []string
			for _, a := range p.Args {
				if strings.HasPrefix(a, knobsEnv+"=") {
					pins = append(pins, a)
				}
			}
			if c.pinnable {
				want := knobsEnv + "=" + c.name + "=" + strconv.Itoa(value)
				if len(pins) != 1 || pins[0] != want {
					t.Errorf("the plan args %q hold %q, want exactly %q", p.Args, pins, want)
				}
			} else if len(pins) != 0 {
				t.Errorf("the plan args %q hold %q, want no %s argument for the unpinnable name %q", p.Args, pins, knobsEnv, c.name)
			}

			// The re-run: the plan's pins when it has them, the recorded
			// environment's value (draw) when it has none.
			pt, pout := runKnobs(t, wasm, c.test, "", planReplayEnv(t, h, rec.FaultPlan))
			if len(pt.Seeds) != 1 {
				t.Fatalf("the plan re-run recorded %d seeds, want 1\n%s", len(pt.Seeds), pout)
			}
			_, rtrace := knobsTrace(t, pt.Seeds[0].Trace)
			if got := loggedKnob(t, rtrace, c.name); got != value {
				t.Errorf("the plan re-run resolved %q = %d, the recorded run %d", c.name, got, value)
			}
			wantFrom := "draw"
			if c.pinnable {
				wantFrom = "pin"
			}
			if re := knobEvents(t, rtrace)[c.name]; re.from != wantFrom || re.value != strconv.Itoa(value) {
				t.Errorf("the plan re-run's knob %q is %+v, want value %d from=%s", c.name, re, value, wantFrom)
			}
		})
	}
}

// TestExecKnobsReport: each seed's report.json knobs are the values the
// trace's EV knob lines name (K1's regex is the oracle), a passing seed
// records them too, the summary prints the replayed seed's values, and with
// MANGOSIM_KNOBS unset neither the report nor the summary mentions knobs.
func TestExecKnobsReport(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsFail", "1:3", map[string]string{"MANGOSIM_KNOBS": "draw"})
	if len(tt.Seeds) != 3 {
		t.Fatalf("%d seeds, want 3", len(tt.Seeds))
	}
	for _, s := range tt.Seeds {
		want := map[string]int{}
		for _, l := range knobLines(mustRead(t, s.Trace)) {
			m := knobLineRE.FindStringSubmatch(l)
			if m == nil {
				t.Fatalf("seed %d: knob line %q does not parse", s.Seed, l)
			}
			n, err := strconv.Atoi(m[2])
			if err != nil {
				t.Fatalf("seed %d: knob line %q: %v", s.Seed, l, err)
			}
			want[m[1]] = n
		}
		if len(want) != 2 {
			t.Fatalf("seed %d: the trace names %d knobs (%v), want a and b", s.Seed, len(want), want)
		}
		if !maps.Equal(s.Knobs, want) {
			t.Errorf("seed %d: report.json knobs %v, the trace says %v", s.Seed, s.Knobs, want)
		}
		if _, ok := s.Knobs["a"]; !ok {
			t.Errorf("seed %d: report.json knobs %v has no a", s.Seed, s.Knobs)
		}
		if _, ok := s.Knobs["b"]; !ok {
			t.Errorf("seed %d: report.json knobs %v has no b", s.Seed, s.Knobs)
		}
	}
	// The summary row prints the first failing seed's knobs, which is the
	// seed whose replay line it prints.
	if want := "mangosim exec:     knobs: " + knobList(tt.Seeds[0].Knobs, ", ") + "\n"; !strings.Contains(out, want) {
		t.Errorf("the summary has no %q line:\n%s", strings.TrimSuffix(want, "\n"), out)
	}

	// A passing test records knobs too (it writes no trace, so only
	// report.json can show them).
	rc, _, rep := runExec(t, knobsDir, wasm, map[string]string{"MANGOSIM_KNOBS": "draw", "MANGOSIM_SEEDS": "1:3"}, "-test.run=^TestKnobsShow$")
	show := testByName(rep, "TestKnobsShow")
	if rc != 0 || show == nil || len(show.Seeds) != 3 {
		t.Fatalf("TestKnobsShow: exit %d, %+v; want 0 and 3 seeds", rc, show)
	}
	for _, s := range show.Seeds {
		if len(s.Knobs) != 2 {
			t.Errorf("passing seed %d: report.json knobs %v, want a and b", s.Seed, s.Knobs)
		}
		if _, ok := s.Knobs["a"]; !ok {
			t.Errorf("passing seed %d: report.json knobs %v has no a", s.Seed, s.Knobs)
		}
	}

	// With MANGOSIM_KNOBS unset: no knob line in the trace, no knobs key in
	// report.json, no knobs line in the summary.
	plain := map[string]string{}
	pt, pout := runKnobs(t, wasm, "TestKnobsFail", "1:3", plain)
	for _, s := range pt.Seeds {
		if len(s.Knobs) != 0 {
			t.Errorf("seed %d: report.json knobs %v with MANGOSIM_KNOBS unset", s.Seed, s.Knobs)
		}
	}
	if strings.Contains(pout, "mangosim exec:     knobs:") {
		t.Errorf("the summary has a knobs line with MANGOSIM_KNOBS unset:\n%s", pout)
	}
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, plain["MANGOSIM_OUT"], knobsDir), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`"knobs":`)) {
		t.Errorf("report.json has a knobs key with MANGOSIM_KNOBS unset:\n%s", b)
	}
}

// TestExecKnobsPlanPins: a faulted run under MANGOSIM_KNOBS=draw writes a
// plan that pins the values it resolved, its plan replay line names no
// MANGOSIM_KNOBS, a re-run of the plan resolves the same values from=pin, an
// environment that contradicts the pins is refused before any run, shrink
// keeps the pins, a run without the variable writes no pins, and a plan from
// before the pins keeps K1's behaviour.
func TestExecKnobsPlanPins(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	tt, out := runKnobs(t, wasm, "TestKnobsFail", "1:4", map[string]string{
		"MANGOSIM_KNOBS": "draw", "MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "2"})
	rec := firstSeed(tt, clsFail)
	if rec == nil || rec.FaultPlan == "" || rec.FaultsInjected == 0 || len(rec.TraceSHA256) < 12 {
		t.Fatalf("no failing seed with an injected fault and a plan:\n%s", out)
	}
	orig := knobLines(mustRead(t, rec.Trace))
	vals := map[string]int{}
	for n, kl := range knobLinesByName(orig) {
		v, err := strconv.Atoi(kl.value)
		if err != nil {
			t.Fatalf("knob %s value %q: %v", n, kl.value, err)
		}
		vals[n] = v
	}
	wantPins := knobsEnv + "=" + knobList(vals, ",")
	if len(vals) != 2 {
		t.Fatalf("seed %d: knob lines %q, want a and b", rec.Seed, orig)
	}

	// (a) the faults.json pins exactly the resolved values, once.
	pb, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(pb)
	if err != nil {
		t.Fatalf("%s: %v", rec.FaultPlan, err)
	}
	var pins []string
	for _, a := range p.Args {
		if strings.HasPrefix(a, knobsEnv+"=") {
			pins = append(pins, a)
		}
	}
	if len(pins) != 1 || pins[0] != wantPins {
		t.Errorf("(a) the plan args %q hold %q, want exactly %q", p.Args, pins, wantPins)
	}

	// (b) the plan replay line names the plan, not the recorded value.
	if strings.Contains(rec.PlanReplay, knobsEnv+"=") {
		t.Errorf("(b) the plan replay line repeats MANGOSIM_KNOBS:\n%s", rec.PlanReplay)
	}

	// (c) a re-run of the plan with no MANGOSIM_KNOBS resolves the recorded
	// values from=pin.
	pt, pout := runKnobs(t, wasm, "TestKnobsFail", "", map[string]string{"MANGOSIM_PLAN": rec.FaultPlan})
	if len(pt.Seeds) != 1 {
		t.Fatalf("(c) the plan re-run recorded %d seeds, want 1\n%s", len(pt.Seeds), pout)
	}
	plines := knobLines(mustRead(t, pt.Seeds[0].Trace))
	if !maps.Equal(knobValues(plines), knobValues(orig)) {
		t.Errorf("(c) the plan re-run's knob values %v, want the recorded %v", knobValues(plines), knobValues(orig))
	}
	for name, kl := range knobLinesByName(plines) {
		if kl.from != "pin" {
			t.Errorf("(c) the plan re-run's knob %s is from=%s, want pin", name, kl.from)
		}
	}

	// (d) an environment that contradicts the pins is refused with the whole
	// message, before any run.
	env := map[string]string{"MANGOSIM_PLAN": rec.FaultPlan, "MANGOSIM_KNOBS": "draw"}
	rc, _, se := runExecStderr(t, knobsDir, wasm, env, "-test.run=^TestKnobsFail$")
	wantErr := fmt.Sprintf("mangosim exec: %s=draw differs from the plan %s (%s); drop it\n", knobsEnv, rec.FaultPlan, knobList(vals, ","))
	if rc != 2 || !strings.Contains(se, wantErr) {
		t.Errorf("(d) MANGOSIM_KNOBS=draw against the plan: exit %d, stderr %q; want 2 and the line %q", rc, se, strings.TrimSuffix(wantErr, "\n"))
	}
	if _, err := os.Stat(execPkgOut(t, env["MANGOSIM_OUT"], knobsDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("(d) the refused run wrote its report directory (%v), want none", err)
	}

	// (e) shrink -exec keeps the plan's pins. -unrandomise=false tests K2's
	// carry, not K3's reset: TestKnobsFail fails whatever the knobs, so the
	// default un-randomise would reset both (TestShrinkExecKnobAllReset).
	shrunk := filepath.Join(t.TempDir(), "shrunk.json")
	var so, sse bytes.Buffer
	if rc := shrinkCmd([]string{"-exec", rec.Trace, "-o", shrunk, "-budget", "40", "-q", "-unrandomise=false"}, &so, &sse); rc != 0 {
		t.Fatalf("(e) mangosim shrink -exec: rc %d\n%s%s", rc, so.String(), sse.String())
	}
	sb, err := os.ReadFile(shrunk)
	if err != nil {
		t.Fatal(err)
	}
	sp, _, err := host.ParsePlan(sb)
	if err != nil {
		t.Fatalf("%s: %v", shrunk, err)
	}
	var spins []string
	for _, a := range sp.Args {
		if strings.HasPrefix(a, knobsEnv+"=") {
			spins = append(spins, a)
		}
	}
	if len(spins) != 1 || spins[0] != wantPins {
		t.Errorf("(e) the shrunk plan args %q hold %q, want exactly %q", sp.Args, spins, wantPins)
	}

	// (f) a run without MANGOSIM_KNOBS writes no pin argument at all.
	ftt, fout := runKnobs(t, wasm, "TestKnobsFail", "1:4", map[string]string{
		"MANGOSIM_FAULTS": knobsFaults, "MANGOSIM_FAULTS_MIN": "1", "MANGOSIM_J": "2"})
	frec := firstSeed(ftt, clsFail)
	if frec == nil || frec.FaultPlan == "" {
		t.Fatalf("(f) no failing seed with a plan without MANGOSIM_KNOBS:\n%s", fout)
	}
	fb, err := os.ReadFile(frec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(fb, []byte(knobsEnv)) {
		t.Errorf("(f) faults.json holds %s with MANGOSIM_KNOBS unset:\n%s", knobsEnv, fb)
	}

	// (g) an old plan (no pin argument) gets the recorded environment's
	// value, and the run is the recorded one: K1's behaviour kept.
	old := stripKnobArg(t, rec.FaultPlan)
	gt, gout := runKnobs(t, wasm, "TestKnobsFail", "", map[string]string{"MANGOSIM_PLAN": old, "MANGOSIM_KNOBS": "draw"})
	if len(gt.Seeds) != 1 {
		t.Fatalf("(g) the old plan's re-run recorded %d seeds, want 1\n%s", len(gt.Seeds), gout)
	}
	if gt.Seeds[0].TraceSHA256 != rec.TraceSHA256 {
		t.Errorf("(g) the old plan's re-run made trace %s, want the recorded %s", gt.Seeds[0].TraceSHA256, rec.TraceSHA256)
	}
}

// TestExecKnobsRefusesBadValue: a malformed MANGOSIM_KNOBS from the
// environment or from a MANGOSIM_PLAN is refused with exit 2 and the exact
// knob.Validate message before the guest runs or writes its report
// directory; a valid pin list still runs and resolves from=pin.
func TestExecKnobsRefusesBadValue(t *testing.T) {
	wasm := buildTestWasm(t, knobsDir)
	const wantErr = `mangosim exec: knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"` + "\n"

	plan := &host.Plan{
		Format:  host.PlanFormat,
		Version: host.PlanVersion,
		Target:  "exec:TestKnobsFail",
		Seed:    1,
		Args:    []string{"MANGOSIM_FAULTS=disk", knobsEnv + "=a=x"},
		Faults:  []host.FaultEvent{},
	}
	planFile := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(planFile, plan.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string            // subtest name
		env  map[string]string // environment passed to mangosim exec (without MANGOSIM_OUT)
	}{
		{"env", map[string]string{knobsEnv: "a=x", "MANGOSIM_CACHE": "off"}},
		{"plan", map[string]string{"MANGOSIM_PLAN": planFile, "MANGOSIM_CACHE": "off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			env := maps.Clone(tc.env)
			env["MANGOSIM_OUT"] = out
			rc, _, se := runExecStderr(t, knobsDir, wasm, env, "-test.run=^TestKnobsFail$")
			if rc != 2 || se != wantErr {
				t.Fatalf("exit %d, stderr %q; want exit 2 and %q", rc, se, wantErr)
			}
			entries, err := os.ReadDir(out)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("the refused run wrote into MANGOSIM_OUT: %v", entries)
			}
		})
	}

	t.Run("valid-control", func(t *testing.T) {
		tt, out := runKnobs(t, wasm, "TestKnobsFail", "1:1", map[string]string{knobsEnv: "a=3"})
		if len(tt.Seeds) != 1 {
			t.Fatalf("recorded %d seeds, want 1\n%s", len(tt.Seeds), out)
		}
		got := knobLinesByName(knobLines(mustRead(t, tt.Seeds[0].Trace)))
		want := map[string]knobLine{"a": {value: "3", from: "pin"}}
		if !maps.Equal(got, want) {
			t.Errorf("knob lines %v, want %v", got, want)
		}
	})
}

// stripKnobArg writes a copy of the plan at planFile without its
// MANGOSIM_KNOBS argument, as a plan written before the pins has none, and
// returns the copy's path.
func stripKnobArg(t *testing.T, planFile string) string {
	t.Helper()
	b, err := os.ReadFile(planFile)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(b)
	if err != nil {
		t.Fatalf("%s: %v", planFile, err)
	}
	var args []string
	for _, a := range p.Args {
		if !strings.HasPrefix(a, knobsEnv+"=") {
			args = append(args, a)
		}
	}
	p.Args = args
	out := filepath.Join(t.TempDir(), "old.json")
	if err := os.WriteFile(out, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}
