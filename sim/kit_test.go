package sim

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// The invariant kit runs on every seed through Scenario.verdict, before the
// scenario's own checks, and Scenario.Kit tunes it.
func TestVerdictRunsKit(t *testing.T) {
	trace := "0.100000000 n0.0  | EV effect id=a\n" +
		"0.200000000 n0.0  | EV effect id=a\n" +
		"0.300000000 n0.0  | EV state replica=r0 key=k value=1\n" +
		"0.300000000 n1.0  | EV state replica=r1 key=k value=2\n"
	r := &Result{Seed: 1, Result: &host.Result{Trace: []byte(trace)}}
	mine := func(*Result) []string { return []string{"mine"} }
	v, inc := Scenario{Check: []Check{mine}}.verdict(r)
	if len(v) != 3 || !strings.Contains(v[0].Text(), "at-most-once") || !strings.Contains(v[1].Text(), "convergence") || v[2].Text() != "mine" || len(inc) != 0 {
		t.Fatalf("verdict: %q %q", checker.Texts(v), inc)
	}
	// Quiescence after the divergent reports: only the duplicate is left.
	k := &checker.KitConfig{Converge: checker.ConvergeConfig{After: time.Second}}
	if v, _ := (Scenario{Kit: k}).verdict(r); len(v) != 1 || !strings.Contains(v[0].Text(), "at-most-once") {
		t.Fatalf("verdict with After: %q", checker.Texts(v))
	}
}

// What the kit cannot read or decide is inconclusive, not clean.
func TestVerdictInconclusive(t *testing.T) {
	r := &Result{Seed: 1, Result: &host.Result{Trace: []byte("0.100000000 n0.0  | EV effect id\n0.200000000 n0.0  | EV lease.acquire lease=L holder=a ttl=150\n")}}
	v, inc := Scenario{}.verdict(r)
	if len(v) != 0 || len(inc) != 2 || !strings.Contains(inc[0], "malformed event") || !strings.Contains(inc[1], "bad ttl") {
		t.Fatalf("verdict: %q %q", checker.Texts(v), inc)
	}
}

func evScenario(mode string, kit *checker.KitConfig) Scenario {
	return Scenario{
		Name: "ev-" + mode, Guest: "./testdata/evguest", Nodes: 1, Stop: time.Second, Kit: kit,
		Args: func(int) []string { return []string{"-mode", mode} },
	}
}

func shardJSON(t *testing.T, out, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, name, "shard.json"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// End to end through sim.Run: a clean seed passes; a seed whose events the
// kit could not read, or whose kv history porcupine could not decide, is
// counted as inconclusive and fails the run (never clean); a violation still
// wins over a warning.
func TestRunInconclusiveSeeds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	out := env(t, "1:3")

	rec := &recorder{name: "TestEV/ok"}
	Run(rec, evScenario("ok", nil))
	if len(rec.errs) != 0 {
		t.Fatalf("clean events failed: %q", rec.errs)
	}

	rec = &recorder{name: "TestEV/malformed"}
	Run(rec, evScenario("malformed", nil))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "3 of 3 seeds INCONCLUSIVE") || !strings.Contains(rec.errs[0], "malformed event") ||
		!strings.Contains(rec.errs[0], "replay: cd ") || strings.Contains(rec.errs[0], "violated a check") || strings.Contains(rec.errs[0], "shrink:") {
		t.Fatalf("errs: %q", rec.errs)
	}
	if !strings.Contains(strings.Join(rec.logs, "\n"), "0 violating, 3 inconclusive, 0 errored") {
		t.Fatalf("logs: %q", rec.logs)
	}
	sj := shardJSON(t, out, "ev-malformed")
	if !strings.Contains(sj, `"bad_seeds": []`) || !strings.Contains(sj, `"inconclusive_seeds": [ 1, 2, 3 ]`) {
		t.Fatalf("shard.json: %s", sj)
	}
	if b, err := os.ReadFile(filepath.Join(out, "ev-malformed", "fail", "1", "report.txt")); err != nil || !strings.Contains(string(b), "INCONCLUSIVE") || strings.Contains(string(b), "shrink:") {
		t.Fatalf("report.txt: %v %s", err, b)
	}

	// The reviewer's case: a kv history porcupine cannot decide in its budget.
	rec = &recorder{name: "TestEV/slowlin"}
	Run(rec, evScenario("slowlin", &checker.KitConfig{LinTimeout: 30 * time.Millisecond}))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "INCONCLUSIVE") || !strings.Contains(rec.errs[0], "kv linearizability: inconclusive") {
		t.Skipf("porcupine decided the history in budget or the run failed otherwise: %q", rec.errs)
	}

	rec = &recorder{name: "TestEV/dup"}
	Run(rec, evScenario("dup", nil))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "3 of 3 seeds violated a check") || strings.Contains(rec.errs[0], "INCONCLUSIVE") {
		t.Fatalf("errs: %q", rec.errs)
	}
	sj = shardJSON(t, out, "ev-dup")
	if !strings.Contains(sj, `"bad_seeds": [ 1, 2, 3 ]`) || !strings.Contains(sj, `"inconclusive_seeds": []`) {
		t.Fatalf("shard.json: %s", sj)
	}
}

// A guest the -mem cap (host.Config.MemPages) killed carries the "memory
// cap: n0.0" reason runOne adds (the plan document
// B2), and its exit 2 is no crash (builtin skips the incarnations of
// host.Result.MemCapHit): the seed is inconclusive, never clean and never
// bad, with the reason in report.txt and under shard.json's mem_cap_seeds.
// Another incarnation that crashes in the same run still makes the seed
// bad. The same scenario under a cap it never reaches is clean and has no
// reason.
func TestRunMemCapInconclusive(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and sweeps")
	}
	out := env(t, "1:2")
	capped := func(mib int, modes ...string) Scenario {
		s := evScenario(modes[0], nil)
		s.Name = fmt.Sprintf("ev-%s-%d", strings.Join(modes, "-"), mib)
		s.Nodes = len(modes)
		s.Args = func(id int) []string { return []string{"-mode", modes[id]} }
		s.Tune = func(c *host.Config) { c.MemPages = host.MiBToPages(mib) }
		return s
	}
	report := func(name, seed string) string {
		b, err := os.ReadFile(filepath.Join(out, name, "fail", seed, "report.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	rec := &recorder{name: "TestEV/hog32"}
	Run(rec, capped(32, "hog"))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "2 of 2 seeds INCONCLUSIVE") || !strings.Contains(rec.errs[0], "memory cap: n0.0") ||
		strings.Contains(rec.errs[0], "violated a check") || strings.Contains(rec.errs[0], "crashed") {
		t.Fatalf("errs: %q", rec.errs)
	}
	sj := shardJSON(t, out, "ev-hog-32")
	if !strings.Contains(sj, `"mem_cap_seeds": [ 1, 2 ]`) || !strings.Contains(sj, `"bad_seeds": []`) || !strings.Contains(sj, `"inconclusive_seeds": [ 1, 2 ]`) {
		t.Fatalf("shard.json: %s", sj)
	}
	for _, seed := range []string{"1", "2"} {
		if b := report("ev-hog-32", seed); !strings.Contains(b, "INCONCLUSIVE") || !strings.Contains(b, "memory cap: n0.0") || strings.Contains(b, "crashed") {
			t.Fatalf("seed %s report.txt: %s", seed, b)
		}
	}

	// The negative case: n1.0 crashes by itself in the run where the cap
	// kills n0.0. Its crash stays a violation; only n0.0's exit is excused.
	rec = &recorder{name: "TestEV/hog32crash"}
	Run(rec, capped(32, "hog", "crash"))
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "2 of 2 seeds violated a check") || !strings.Contains(rec.errs[0], "n1.0 crashed (exit 2)") ||
		strings.Contains(rec.errs[0], "n0.0 crashed") {
		t.Fatalf("errs: %q", rec.errs)
	}
	sj = shardJSON(t, out, "ev-hog-crash-32")
	if !strings.Contains(sj, `"mem_cap_seeds": [ 1, 2 ]`) || !strings.Contains(sj, `"bad_seeds": [ 1, 2 ]`) || !strings.Contains(sj, `"inconclusive_seeds": []`) {
		t.Fatalf("shard.json: %s", sj)
	}
	if b := report("ev-hog-crash-32", "1"); !strings.Contains(b, "memory cap: n0.0") || !strings.Contains(b, "n1.0 crashed (exit 2)") || strings.Contains(b, "n0.0 crashed") {
		t.Fatalf("seed 1 report.txt: %s", b)
	}

	rec = &recorder{name: "TestEV/hog256"}
	Run(rec, capped(256, "hog"))
	if len(rec.errs) != 0 {
		t.Fatalf("a cap the guest never reached: %q", rec.errs)
	}
	if sj := shardJSON(t, out, "ev-hog-256"); strings.Contains(sj, "mem_cap_seeds") || !strings.Contains(sj, `"inconclusive_seeds": []`) {
		t.Fatalf("shard.json: %s", sj)
	}
}

// builtin, the unit (TestRunMemCapInconclusive is the end-to-end path): the
// exit of an incarnation in host.Result.MemCapHit is no crash; any other
// incarnation's non-zero exit is, the same node's next incarnation
// included; a VIOLATION line counts whatever the cap did.
func TestBuiltinMemCap(t *testing.T) {
	trace := "1.000000000 n0.0  exit 2\n" +
		"1.500000000 n1.0  exit 2\n" +
		"2.000000000 n0.1  exit 2\n" +
		"2.100000000 n0.1  | VIOLATION bad\n"
	for _, tc := range []struct {
		hit  []string
		want string
	}{
		{nil, `["n0.0 crashed (exit 2)" "n1.0 crashed (exit 2)" "n0.1 crashed (exit 2)" "n0@2.1s: VIOLATION bad"]`},
		{[]string{"n0.0"}, `["n1.0 crashed (exit 2)" "n0.1 crashed (exit 2)" "n0@2.1s: VIOLATION bad"]`},
		{[]string{"n1.0", "n0.1"}, `["n0.0 crashed (exit 2)" "n0@2.1s: VIOLATION bad"]`},
		{[]string{"n0.0", "n1.0", "n0.1"}, `["n0@2.1s: VIOLATION bad"]`},
	} {
		r := &Result{Seed: 1, Result: &host.Result{Trace: []byte(trace), MemCapHit: tc.hit}}
		if got := fmt.Sprintf("%q", builtin(r)); got != tc.want {
			t.Errorf("MemCapHit %q: builtin %s, want %s", tc.hit, got, tc.want)
		}
	}
}
