package matrix

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

var update = flag.Bool("update", false, "rewrite testdata/matrix.md and the matrix section of ../README.md")

// builds is shared by every PathCLI row, so the CLI and each guest are built once.
var builds cliEnv

func TestMain(m *testing.M) {
	code := m.Run()
	builds.Close()
	os.Exit(code)
}

// matrixEnabled reports whether the full three-arm run is asked for (R8: the
// environment comes in as a function). Anything but "1" is off, so a typo
// skips rather than runs a 40-minute job.
func matrixEnabled(getenv func(string) string) bool { return getenv("MANGOSIM_MATRIX") == "1" }

func TestMatrixEnabled(t *testing.T) {
	for _, c := range []struct {
		name, val string
		want      bool
	}{
		{"unset", "", false},
		{"one", "1", true},
		{"zero", "0", false},
		{"true is not one", "true", false},
		{"padded", " 1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := matrixEnabled(func(k string) string {
				if k != "MANGOSIM_MATRIX" {
					t.Errorf("read %q, want only MANGOSIM_MATRIX", k)
				}
				return c.val
			})
			if got != c.want {
				t.Errorf("matrixEnabled(%q) = %v, want %v", c.val, got, c.want)
			}
		})
	}
}

// TestMatrixComplete is the forgotten-feature gate: every host.Config field is
// a feature or wiring (Features fails otherwise), and every disk.Mode,
// host.NetConfig and host.FaultMix field, every F* plan kind and every
// MANGOSIM_FAULTS profile is claimed by exactly one row or exemption.
func TestMatrixComplete(t *testing.T) {
	features, err := Features()
	if err != nil {
		t.Fatal(err)
	}
	unaccounted, doubled, unknown := account(features, rows, exempt)
	if len(unaccounted) > 0 {
		t.Errorf("features with no row and no exemption (add a row, even a gap row, to rows.go): %s", joined(unaccounted))
	}
	if len(doubled) > 0 {
		t.Errorf("features claimed twice: %s", joined(doubled))
	}
	if len(unknown) > 0 {
		t.Errorf("claims of keys that are not features (renamed or removed?): %s", joined(unknown))
	}
	for k, why := range exempt {
		if strings.TrimSpace(why) == "" {
			t.Errorf("exemption %s has no reason", k)
		}
	}
}

// TestClassifyConfig is the negative test of the Config reflection: an
// unclassified field, a field in both lists and a stale name in either list
// each fail, and a correct classification passes.
func TestClassifyConfig(t *testing.T) {
	type cfg struct {
		A int
		B int
	}
	ty := reflect.TypeOf(cfg{})
	for _, c := range []struct {
		name     string
		features []string
		wiring   map[string]string
		want     string // substring of the error; "" = no error
	}{
		{"classified", []string{"A"}, map[string]string{"B": "w"}, ""},
		{"unclassified field", []string{"A"}, nil, "B is unclassified"},
		{"both", []string{"A", "B"}, map[string]string{"B": "w"}, "B is both"},
		{"stale feature", []string{"A", "B", "Gone"}, nil, "Gone, which is no field"},
		{"stale wiring", []string{"A"}, map[string]string{"B": "w", "Gone": "w"}, "cfgWiring names Gone"},
		{"wiring without reason", []string{"A"}, map[string]string{"B": " "}, "B has no reason"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := classifyConfig(ty, c.features, c.wiring)
			if c.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
	// Embedded structs are descended into, as in host.Config.
	type half struct{ C int }
	type emb struct {
		half
		A int
	}
	for _, c := range []struct {
		name     string
		features []string
		want     string
	}{
		{"embedded field classified", []string{"A", "C"}, ""},
		{"embedded field unclassified", []string{"A"}, "C is unclassified"},
		{"embedded half is no field", []string{"A", "C", "half"}, "half, which is no field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := classifyConfig(reflect.TypeOf(emb{}), c.features, nil)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	// The real tables pass on the real type.
	if err := classifyConfig(reflect.TypeOf(host.Config{}), cfgFeatures, cfgWiring); err != nil {
		t.Fatal(err)
	}
}

// TestAccount is the negative test of the gate: each way a feature can go
// missing or wrong is reported.
func TestAccount(t *testing.T) {
	features := []string{"disk.A", "disk.B", "net.C"}
	rs := []Row{{ID: "R1", Features: []string{"disk.A"}}}
	for _, c := range []struct {
		name                         string
		rows                         []Row
		exempt                       map[string]string
		unaccounted, doubled, unknwn string
	}{
		{"all accounted", rs, map[string]string{"disk.B": "x", "net.C": "y"}, "", "", ""},
		{"forgotten feature", rs, map[string]string{"disk.B": "x"}, "net.C", "", ""},
		{"nothing accounted", nil, nil, "disk.A, disk.B, net.C", "", ""},
		{"claimed by row and exemption", rs, map[string]string{"disk.A": "x", "disk.B": "x", "net.C": "y"}, "", "disk.A: row R1 and exempt", ""},
		{"claimed by two rows", append([]Row{{ID: "R0", Features: []string{"disk.A"}}}, rs...), map[string]string{"disk.B": "x", "net.C": "y"}, "", "disk.A: row R0 and row R1", ""},
		{"stale claim", rs, map[string]string{"disk.B": "x", "net.C": "y", "net.Gone": "z"}, "", "", "exempt claims net.Gone"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u, d, k := account(features, c.rows, c.exempt)
			if got := joined(u); got != c.unaccounted {
				t.Errorf("unaccounted = %q, want %q", got, c.unaccounted)
			}
			if got := joined(d); got != c.doubled {
				t.Errorf("doubled = %q, want %q", got, c.doubled)
			}
			if got := joined(k); got != c.unknwn {
				t.Errorf("unknown = %q, want %q", got, c.unknwn)
			}
		})
	}
}

// TestParsersFailClosed: a plan.go or exec_faults.go the parsers cannot read,
// or one that yields too little, is an error and never an empty feature set.
func TestParsersFailClosed(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, c := range []struct {
		name string
		path string
		fn   func(string) ([]string, error)
	}{
		{"plan: missing file", filepath.Join(dir, "absent.go"), planKinds},
		{"plan: not Go", write("bad1.go", "this is not go"), planKinds},
		{"plan: no kinds", write("empty1.go", "package host\n"), planKinds},
		{"plan: two kinds", write("two.go", "package host\nconst (\n\tFKill = \"kill\"\n\tFPause = \"pause\"\n)\n"), planKinds},
		{"exec: missing file", filepath.Join(dir, "absent2.go"), execProfileKeys},
		{"exec: no map", write("empty2.go", "package main\n"), execProfileKeys},
		{"exec: renamed map", write("renamed.go", "package main\nvar profiles = map[string]int{\"a\": 1, \"b\": 2, \"c\": 3, \"d\": 4, \"e\": 5}\n"), execProfileKeys},
	} {
		t.Run(c.name, func(t *testing.T) {
			if ks, err := c.fn(c.path); err == nil {
				t.Errorf("parsed %v, want an error", ks)
			}
		})
	}
}

// TestRowsWellFormed: a real row has everything its Path needs; a gap row has
// a reason, claims keys and carries no arms.
func TestRowsWellFormed(t *testing.T) {
	ids := map[string]bool{}
	for _, r := range rows {
		t.Run(r.ID, func(t *testing.T) {
			if r.ID == "" || ids[r.ID] {
				t.Errorf("row id %q is empty or repeated", r.ID)
			}
			ids[r.ID] = true
			if r.Feature == "" || len(r.Features) == 0 {
				t.Errorf("Feature %q and Features %v must both be set", r.Feature, r.Features)
			}
			if r.Gap != "" {
				if r.Path != 0 || r.Scenario != nil || r.Off != nil || r.CLI != nil || r.MinOn != 0 || r.Example != "" {
					t.Errorf("a gap row has no arms, but has run fields set")
				}
				return
			}
			if r.Example == "" {
				t.Errorf("real row has no Example")
			}
			if r.MinOn < 1 || r.Seeds[0] < 1 || r.Seeds[0] > r.Seeds[1] || r.Seed < r.Seeds[0] || r.Seed > r.Seeds[1] {
				t.Errorf("bad numbers: MinOn %d Seeds %v Seed %d", r.MinOn, r.Seeds, r.Seed)
			}
			switch r.Path {
			case PathSweep:
				if r.Scenario == nil || r.Off == nil || r.CLI != nil {
					t.Errorf("PathSweep needs Scenario and Off, and no CLI")
				}
			case PathCLI:
				c := r.CLI
				if c == nil || r.Scenario != nil || r.Off != nil {
					t.Fatalf("PathCLI needs CLI, and no Scenario or Off")
				}
				if r.Seeds[0] != 1 {
					t.Errorf("the mangosim CLI sweeps from seed 1, but Seeds[0] = %d", r.Seeds[0])
				}
				if c.Guest == "" || c.Std == "" || c.OffStd == "" || c.Nodes < 1 || c.Stop == "" || c.FixedArg == "" {
					t.Errorf("incomplete CLISpec %+v", *c)
				}
				if reflect.DeepEqual(c.Std, c.OffStd) && reflect.DeepEqual(c.Flags, c.OffFlags) {
					t.Errorf("on and off arms are identical: the off arm switches nothing off")
				}
			default:
				t.Errorf("unknown Path %d", r.Path)
			}
		})
	}
}

// realRows returns the rows that have arms.
func realRows() []Row {
	var rs []Row
	for _, r := range rows {
		if r.Gap == "" {
			rs = append(rs, r)
		}
	}
	return rs
}

// counts runs one arm of a row over [a, b], whichever path the row takes.
func counts(t *testing.T, r Row, arm Arm, a, b uint64) Counts {
	t.Helper()
	if r.Path == PathCLI {
		if a != 1 {
			t.Fatalf("CLI sweeps start at seed 1, got %d", a)
		}
		rr := r
		rr.Seeds[1] = b
		c, err := builds.cliCounts(rr, arm)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c, err := r.sweepCounts(arm, a, b, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (c Counts) String() string {
	return fmt.Sprintf("%d/%d violating, %d inconclusive, %d errors", len(c.Violating), c.Runs, c.Inconclusive, c.Errors)
}

// verdict is the matrix's pass rule for a row: the problems found in the three
// arms' counts, empty when the row holds. It fails closed: an inconclusive or
// errored seed in any arm is a problem, not a pass.
func verdict(r Row, on, off, fixed Counts) []string {
	var p []string
	for _, a := range []struct {
		arm Arm
		c   Counts
	}{{On, on}, {Off, off}, {Fixed, fixed}} {
		if a.c.Runs == 0 || a.c.Inconclusive != 0 || a.c.Errors != 0 {
			p = append(p, fmt.Sprintf("%s: %s; want a run with none inconclusive and no errors", a.arm, a.c))
		}
	}
	if len(on.Violating) < r.MinOn {
		p = append(p, fmt.Sprintf("on: %d violating seeds, want at least %d", len(on.Violating), r.MinOn))
	}
	if !slices.Contains(on.Violating, r.Seed) {
		p = append(p, fmt.Sprintf("on: seed %d did not violate; violating %v", r.Seed, on.Violating))
	}
	if len(off.Violating) != 0 {
		p = append(p, fmt.Sprintf("off: seeds %v violate; the feature is not what finds the bug", off.Violating))
	}
	if len(fixed.Violating) != 0 {
		p = append(p, fmt.Sprintf("fixed: seeds %v violate; the fixed twin is not clean", fixed.Violating))
	}
	return p
}

func TestVerdict(t *testing.T) {
	r := Row{MinOn: 2, Seed: 3}
	ok := func(v ...uint64) Counts { return Counts{Runs: 10, Violating: v} }
	for _, c := range []struct {
		name           string
		on, off, fixed Counts
		wantProblems   int
		wantSubstring  string
	}{
		{"holds", ok(1, 3, 5), ok(), ok(), 0, ""},
		{"on finds too few", ok(3), ok(), ok(), 1, "want at least 2"},
		{"named seed missing", ok(1, 2), ok(), ok(), 1, "seed 3 did not violate"},
		{"off still finds", ok(1, 3), ok(4), ok(), 1, "off: seeds [4]"},
		{"fixed finds", ok(1, 3), ok(), ok(9), 1, "fixed: seeds [9]"},
		{"inconclusive on", Counts{Runs: 10, Violating: []uint64{1, 3}, Inconclusive: 1}, ok(), ok(), 1, "none inconclusive"},
		{"errors off", ok(1, 3), Counts{Runs: 10, Errors: 2}, ok(), 1, "off:"},
		{"zero runs is not clean", ok(1, 3), Counts{}, ok(), 1, "off:"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := verdict(r, c.on, c.off, c.fixed)
			if len(p) != c.wantProblems || (c.wantSubstring != "" && !strings.Contains(strings.Join(p, "\n"), c.wantSubstring)) {
				t.Errorf("verdict = %q, want %d problem(s) containing %q", p, c.wantProblems, c.wantSubstring)
			}
		})
	}
}

// TestMatrix runs the three arms of every real row over its full seed range.
// It takes minutes, so the nightly job sets MANGOSIM_MATRIX=1.
func TestMatrix(t *testing.T) {
	if !matrixEnabled(os.Getenv) {
		t.Skip("set MANGOSIM_MATRIX=1 to run the full matrix (the nightly job does)")
	}
	for _, r := range realRows() {
		t.Run(r.ID, func(t *testing.T) {
			a, b := r.Seeds[0], r.Seeds[1]
			on := counts(t, r, On, a, b)
			off := counts(t, r, Off, a, b)
			fixed := counts(t, r, Fixed, a, b)
			t.Logf("%s on: %s; off: %s; fixed: %s", r.ID, on, off, fixed)
			for _, p := range verdict(r, on, off, fixed) {
				t.Error(p)
			}
		})
	}
}

// TestMatrixSmoke runs the three arms on the row's named seed alone, in the
// ordinary go test: the harness, the scenarios and the Off hooks are exercised
// every time, and the full ranges only nightly.
func TestMatrixSmoke(t *testing.T) {
	for _, r := range realRows() {
		t.Run(r.ID, func(t *testing.T) {
			if r.Path == PathCLI {
				if testing.Short() {
					t.Skip("builds the mangosim CLI and a guest")
				}
				// The CLI sweeps from seed 1; Seed is 1 for CLI rows (TestRowsWellFormed
				// pins Seeds[0] == 1), so the one-seed run is the first sweep seed.
				on, err := builds.cliOne(r, r.Seed)
				if err != nil {
					t.Fatal(err)
				}
				if !on {
					t.Errorf("on: seed %d did not violate", r.Seed)
				}
				return
			}
			on := counts(t, r, On, r.Seed, r.Seed)
			off := counts(t, r, Off, r.Seed, r.Seed)
			fixed := counts(t, r, Fixed, r.Seed, r.Seed)
			smoke := r
			smoke.MinOn = 1 // one seed run, and it must be the named one
			for _, p := range verdict(smoke, on, off, fixed) {
				t.Error(p)
			}
		})
	}
}

// TestReadme pins the rendered table (testdata/matrix.md) and the section of
// ../README.md that carries it. -update rewrites both.
func TestReadme(t *testing.T) {
	golden := filepath.Join("testdata", "matrix.md")
	readme := filepath.Join("..", "README.md")
	want := Render(rows)
	doc, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		next, err := replaceSection(string(doc), section(rows))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(readme, []byte(next), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run go test ./examples/matrix -update)", err)
	}
	if string(got) != want {
		t.Errorf("testdata/matrix.md is stale; run go test ./examples/matrix -update\n--- golden\n%s--- rendered\n%s", got, want)
	}
	next, err := replaceSection(string(doc), section(rows))
	if err != nil {
		t.Fatal(err)
	}
	if next != string(doc) {
		t.Errorf("the matrix section of examples/README.md is stale; run go test ./examples/matrix -update")
	}
}

// TestReplaceSection: a README without the markers is an error, not a no-op.
func TestReplaceSection(t *testing.T) {
	sec := readmeBegin + "\nnew\n" + readmeEnd + "\n"
	for _, c := range []struct {
		name, doc, want string
		fail            bool
	}{
		{"replaces", "a\n" + readmeBegin + "\nold\n" + readmeEnd + "\nb\n", "a\n" + sec + "b\n", false},
		{"no markers", "a\n", "", true},
		{"only begin", readmeBegin + "\n", "", true},
		{"end before begin", readmeEnd + "\n" + readmeBegin + "\n", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := replaceSection(c.doc, sec)
			if (err != nil) != c.fail || got != c.want {
				t.Errorf("got %q, %v; want %q, fail=%v", got, err, c.want, c.fail)
			}
		})
	}
}
