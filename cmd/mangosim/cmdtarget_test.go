package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

// shrinkStart writes the plan shrink starts from: seed 2's swarm draw under
// the planted nosync bug (the same start TestShrinkPlanCommandLineBeatsPlanArgs
// shrinks), with target as the plan's Target field ("" leaves it as
// scenario.PlanFor wrote it). The plan needs the guest to draw; shrinking it
// runs it.
func shrinkStart(t *testing.T, dir, wasmPath string, wasm []byte, target string) string {
	t.Helper()
	base := sim.Defaults()
	base.Swarm, base.Bugs, base.GOGC = true, "nosync", "400"
	p, err := scenario.PlanFor(2, base, scenario.GuestOf(wasm))
	if err != nil {
		t.Fatal(err)
	}
	p = p.Clone()
	p.Target = target
	file := filepath.Join(dir, "start-"+target+".json")
	if err := os.WriteFile(file, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// shrinkWall masks the wall time of a shrink's stdout line: the one reading
// that differs between two correct runs of the same shrink.
var shrinkWall = regexp.MustCompile(`wall [0-9][^,\n]*`)

// mangosim shrink -target raft is no -target: the same shrink of the same plan
// (its Target empty, as scenario.PlanFor writes it) gives the same rc, the
// same stdout (wall time aside) and a byte-identical written plan. A plan
// whose Target is the default ("raft") runs as before, and the written
// plan's Target is the resolved target's name.
func TestShrinkTargetRaftMatchesNoFlag(t *testing.T) {
	dir := t.TempDir()
	wasmPath, wasm := buildRaft(t)
	start := shrinkStart(t, dir, wasmPath, wasm, "")
	out := filepath.Join(dir, "out.json")
	run := func(extra ...string) (int, string, string, []byte) {
		t.Helper()
		args := append([]string{"-wasm", wasmPath, "-plan", start, "-budget", "4", "-q", "-unrandomise=false",
			"-o", out, "-cache", nightlyCache()}, extra...)
		var so, se bytes.Buffer
		rc := shrinkRun1(args, &so, &se, shrinkLimits{}, new(int))
		if rc != 0 {
			t.Fatalf("shrink %v: rc=%d\n%s\n%s", extra, rc, so.String(), se.String())
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return rc, shrinkWall.ReplaceAllString(so.String(), "wall WALL"), se.String(), b
	}
	rc1, so1, se1, b1 := run()
	rc2, so2, se2, b2 := run("-target", "raft")
	if rc1 != 0 || rc2 != 0 || so1 != so2 || se1 != se2 || !bytes.Equal(b1, b2) {
		t.Fatalf("-target raft is not no -target:\nrc %d vs %d\nstdout %q vs %q\nstderr %q vs %q\nplan equal %v",
			rc1, rc2, so1, so2, se1, se2, bytes.Equal(b1, b2))
	}
	start2 := shrinkStart(t, dir, wasmPath, wasm, defaultTargetName)
	out3 := out
	var so3, se3 bytes.Buffer
	if rc := shrinkRun1([]string{"-wasm", wasmPath, "-plan", start2, "-target", "raft", "-budget", "4", "-q", "-unrandomise=false",
		"-o", out3, "-cache", nightlyCache()}, &so3, &se3, shrinkLimits{}, new(int)); rc != 0 {
		t.Fatalf("plan target raft: rc=%d\n%s\n%s", rc, so3.String(), se3.String())
	}
	b3, err := os.ReadFile(out3)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b3) {
		t.Fatalf("a plan with Target %q shrank differently from the same plan with an empty Target:\n%s\n%s", defaultTargetName, b1, b3)
	}
	p, _, err := host.ParsePlan(b3)
	if err != nil {
		t.Fatal(err)
	}
	if p.Target != defaultTargetName {
		t.Fatalf("the written plan's target is %q, want %q", p.Target, defaultTargetName)
	}
}

// mangosim shrink -target: an unknown name is the registry's unknown-target
// error; every known non-raft target is refused with exit 2 naming the
// target and the command (the shrinker, the checks and the plan replay run
// the default target's scenario). No guest is built: the refusals come
// before any run.
func TestShrinkTargetRefused(t *testing.T) {
	var so, se bytes.Buffer
	if rc := shrinkRun1([]string{"-target", "nosuch", "-budget", "2"}, &so, &se, shrinkLimits{}, new(int)); rc != 2 || !strings.Contains(se.String(), "unknown target") {
		t.Fatalf("-target nosuch: rc=%d stderr=%q, want rc=2 and the registry's unknown-target error", rc, se.String())
	}
	for _, tg := range targets.All {
		if tg.Name == defaultTargetName {
			continue
		}
		var so, se bytes.Buffer
		if rc := shrinkRun1([]string{"-target", tg.Name}, &so, &se, shrinkLimits{}, new(int)); rc != 2 {
			t.Errorf("-target %s: rc=%d stderr=%q, want the exit-2 refusal", tg.Name, rc, se.String())
		} else if msg := se.String(); !strings.Contains(msg, tg.Name) || !strings.Contains(msg, "no mangosim shrink") {
			t.Errorf("-target %s: stderr %q does not name the target and the command", tg.Name, msg)
		}
	}
}

// mangosim shrink -plan: a plan whose Target names another target — an unknown
// one, or a known one shrink has no path for (the mismatch with -target
// raft) — is refused with exit 2 naming the plan's target. No guest is
// built: the refusals come before any run.
func TestShrinkPlanTargetRefused(t *testing.T) {
	p, err := scenario.PlanFor(3, sim.Defaults(), scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tc := range []struct{ target, want string }{
		{"bogus", "unknown target"},
	} {
		file := filepath.Join(dir, "plan-"+tc.target+".json")
		p2 := p.Clone()
		p2.Target = tc.target
		if err := os.WriteFile(file, p2.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		var so, se bytes.Buffer
		if rc := shrinkRun1([]string{"-plan", file}, &so, &se, shrinkLimits{}, new(int)); rc != 2 || !strings.Contains(se.String(), tc.want) {
			t.Errorf("plan target %q: rc=%d stderr=%q, want rc=2 and %q", tc.target, rc, se.String(), tc.want)
		}
	}
	for _, tg := range targets.All {
		if tg.Name == defaultTargetName {
			continue
		}
		file := filepath.Join(dir, "plan-"+tg.Name+".json")
		p2 := p.Clone()
		p2.Target = tg.Name
		if err := os.WriteFile(file, p2.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		var so, se bytes.Buffer
		if rc := shrinkRun1([]string{"-plan", file, "-target", "raft"}, &so, &se, shrinkLimits{}, new(int)); rc != 2 {
			t.Errorf("plan target %s with -target raft: rc=%d stderr=%q, want the exit-2 refusal", tg.Name, rc, se.String())
		} else if msg := se.String(); !strings.Contains(msg, tg.Name) || !strings.Contains(msg, "no mangosim shrink") {
			t.Errorf("plan target %s with -target raft: stderr %q does not name the plan's target and the command", tg.Name, msg)
		}
	}
}

// mangosim guide -target: an unknown name is the registry's unknown-target
// error; every known non-raft target is refused with exit 2 naming the
// target and the command (raftGuide's runs and their coverage read the
// default target's scenario). No guest is built: the refusals come before
// any run.
func TestGuideTargetRefused(t *testing.T) {
	var out, errb bytes.Buffer
	if code := guideCmd([]string{"-target", "nosuch"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "unknown target") {
		t.Fatalf("-target nosuch: code=%d stderr=%q, want code=2 and the registry's unknown-target error", code, errb.String())
	}
	for _, tg := range targets.All {
		if tg.Name == defaultTargetName {
			continue
		}
		var out, errb bytes.Buffer
		if code := guideCmd([]string{"-target", tg.Name}, &out, &errb); code != 2 {
			t.Errorf("-target %s: code=%d stderr=%q, want the exit-2 refusal", tg.Name, code, errb.String())
		} else if msg := errb.String(); !strings.Contains(msg, tg.Name) || !strings.Contains(msg, "no mangosim guide") {
			t.Errorf("-target %s: stderr %q does not name the target and the command", tg.Name, msg)
		}
	}
}

// mangosim guide -target raft is no -target: the same random-mode search (the
// recorded choices and their trace hashes) gives the same log.jsonl and
// guide.json, the CPU readings aside.
func TestGuideTargetRaftMatchesNoFlag(t *testing.T) {
	wasmPath, _ := guideRaft(t)
	dir := t.TempDir()
	g1, g2 := filepath.Join(dir, "g1"), filepath.Join(dir, "g2")
	args := []string{"-wasm", wasmPath, "-mode", "random", "-first", "3", "-runs", "3", "-batch", "3", "-j", "3"}
	runGuide(t, append(append([]string{}, args...), "-out", g1)...)
	runGuide(t, append(append(append([]string{}, args...), "-out", g2), "-target", "raft")...)
	for _, f := range []string{"log.jsonl", "guide.json"} {
		a, err1 := os.ReadFile(filepath.Join(g1, f))
		b, err2 := os.ReadFile(filepath.Join(g2, f))
		if err1 != nil || err2 != nil {
			t.Fatalf("%s: %v / %v", f, err1, err2)
		}
		if x, y := cpuField.ReplaceAll(a, nil), cpuField.ReplaceAll(b, nil); !bytes.Equal(x, y) {
			t.Fatalf("%s differs with -target raft:\n%s\n%s", f, x, y)
		}
	}
}

// nightlyTarget: the config's target field when it names a registry target
// (here the default, the only one the night can run), the default when it
// does not — the field names the system under test and the output directory,
// which need not be registry names.
func TestNightlyTargetFromConfig(t *testing.T) {
	for _, name := range []string{defaultTargetName, "demo"} {
		rt, err := nightlyTarget(name)
		if err != nil || rt.Name != defaultTargetName {
			t.Errorf("nightlyTarget(%q) = %+v, %v; want the default target, no error", name, rt, err)
		}
	}
}

// nightlyTargetConfig writes a config whose target field is target (the
// body is nightlyConfig's: a valid night for the raft harness with the
// planted nosync bug), so the only thing a refusal can turn on is the
// target name.
func nightlyTargetConfig(t *testing.T, dir, target string) string {
	t.Helper()
	cfg := `
target: ` + target + `
harness_version: 1
upstream: {repo: https://example.invalid/raft, ref: main, module: github.com/hashicorp/raft}
build: {base_modfile: go.mod}
scenario: {args: ["-bug", "nosync", "-mix", "power=1,powerall=2,kill=1", "-faults", "4", "-stop", "8s"]}
seeds: {from: 1, budget: 6, shard_size: 3}
max_new_classes: 50
shrink_budget: 0
` + goodCases
	p := filepath.Join(dir, target+".yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// A night whose config's target field names a known non-raft target is
// refused with exit 2 naming the target and the command, before any output
// directory is written: the night's case and seed runners bound and read
// runs through the default target's scenario, so a config of another
// registry target is never judged with another target's checker.
func TestNightlyTargetRefused(t *testing.T) {
	for _, tg := range targets.All {
		if tg.Name == defaultTargetName {
			continue
		}
		dir := t.TempDir()
		cfg := nightlyTargetConfig(t, dir, tg.Name)
		out := filepath.Join(dir, "out")
		rc, so, se := runNightly("-config", cfg, "-out", out, "-wasm", filepath.Join(dir, "no.wasm"))
		if rc != 2 {
			t.Errorf("target %s: rc=%d\nstdout %s\nstderr %s", tg.Name, rc, so, se)
		} else if !strings.Contains(se, tg.Name) || !strings.Contains(se, "no mangosim nightly") {
			t.Errorf("target %s: stderr %q does not name the config's target and the command", tg.Name, se)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("target %s: the refusal wrote %s (stat err %v)", tg.Name, out, err)
		}
	}
}

// noLeftoverRows: the three command-line shapes whose -target sits behind a
// non-flag word (a bool flag's bare word, the -- terminator, a positional),
// so Go's flag parser never read it. Both shrink and guide refuse the
// leftover words with exit 2, naming them (noLeftoverArgs); without the
// refusal each row runs the default raft scenario on a guest meant for the
// named registry target. No guest is built: the refusals come before any
// run. The targets are known registry entries, the case the refusal exists
// for — a valid invocation is the existing rc-0 pair
// TestShrinkTargetRaftMatchesNoFlag and TestGuideTargetRaftMatchesNoFlag.
func TestShrinkGuideLeftoverArgsRefused(t *testing.T) {
	for _, cmd := range []struct {
		name string
		run  func(args []string, se *bytes.Buffer) int
	}{
		{"shrink", func(args []string, se *bytes.Buffer) int {
			return shrinkRun1(args, bytes.NewBuffer(nil), se, shrinkLimits{}, new(int))
		}},
		{"guide", func(args []string, se *bytes.Buffer) int {
			return guideCmd(args, bytes.NewBuffer(nil), se)
		}},
	} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"-torn", "true", "-target", "pebble"}, "true -target pebble"},
			{[]string{"--", "-target", "memberlist"}, "-target memberlist"},
			{[]string{"x", "-target", "nsq"}, "x -target nsq"},
		} {
			var se bytes.Buffer
			rc := cmd.run(tc.args, &se)
			if rc != 2 {
				t.Errorf("%s %v: rc=%d stderr=%q, want the exit-2 refusal of the leftover words", cmd.name, tc.args, rc, se.String())
				continue
			}
			if msg := se.String(); !strings.Contains(msg, "unexpected argument") || !strings.Contains(msg, tc.want) {
				t.Errorf("%s %v: stderr %q does not name the leftover words %q", cmd.name, tc.args, msg, tc.want)
			}
		}
	}
}

// mangosim shrink -plan: a plan whose recorded args name another target
// (`-target pebble`, the args of a hand-built plan whose Target field is
// empty) is refused by the parsed-target check: the plan's args are parsed
// into shrink's FlagSet before the command line, so the lookup resolves the
// plan's -target pebble while the flags were registered for raft. No guest
// is built: the refusal comes before any run.
func TestShrinkPlanArgsTargetRefused(t *testing.T) {
	p, err := scenario.PlanFor(3, sim.Defaults(), scenario.GuestWithSched(false))
	if err != nil {
		t.Fatal(err)
	}
	p = p.Clone()
	p.Target = ""
	p.Args = append(p.Args, "-target", "pebble")
	dir := t.TempDir()
	file := filepath.Join(dir, "plan-args-target.json")
	if err := os.WriteFile(file, p.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	if rc := shrinkRun1([]string{"-plan", file}, &so, &se, shrinkLimits{}, new(int)); rc != 2 {
		t.Errorf("plan args -target pebble: rc=%d stderr=%q, want the exit-2 refusal", rc, se.String())
	} else if msg := se.String(); !strings.Contains(msg, "-target pebble parsed") || !strings.Contains(msg, "registered for "+defaultTargetName) {
		t.Errorf("plan args -target pebble: stderr %q does not name the plan's -target and the registered target", msg)
	}
}
