package check

// The texts a seed's report prints: the EXCUSED lines, the summary's count
// and the stall filter's text match. Each case runs a real recorded trace
// through Check next to a control (the same trace with the rule's cause
// removed), so the expected text is the one the control keeps.

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/host"
)

// Every Excused line is the whole violation text, then " [excused: <why>]".
// The text is the one the control keeps as a violation, so an excused line
// that printed only the class, or a cut text, fails.
func TestExcusedLinesAreWhole(t *testing.T) {
	power := dropLines(load(t, "power-loss"), "failed to put msg")
	putDrop := load(t, "eio-putdrop")
	torn := load(t, "torn-phantom")
	startup := load(t, "startup-eio-vacuous")
	net := host.DefaultNet()
	whyTorn := tornExcuse(join(torn), 1, 1, net)
	if !strings.Contains(whyTorn, "n0's power loss at 7.438734774s") {
		t.Fatalf("fixture changed: seed 10808's torn excuse is %q", whyTorn)
	}
	for _, c := range []struct {
		name     string
		ls       []string
		cfg      Config
		control  []string // the same run with the excuse's cause removed
		ctrlCfg  Config
		prefix   string // the class of the excused violation
		text     string // the control's violation text, when it is fixed
		why      string
		excusedN int // len(Excused) of the excused run
	}{
		{"excuse: a why from the caveats (power loss)", power, Config{Servers: 1},
			replace(power, "KILL (power loss)", "10.128996263 n0.0  KILL"), Config{Servers: 1},
			"ack-without-effect", "",
			"power loss of n0 at 10.128996263s, the first server kill between the pub.ok and the consume decision", 1},
		{"excuse: a put drop in the consume window", putDrop, Config{Servers: 1},
			dropLines(putDrop, "failed to put msg"), Config{Servers: 1},
			"ack-without-effect", "",
			"nsqd logged an input/output error dropping an undelivered message in the consume window", 1},
		{"excusePhantom: a torn record under a power loss", torn, Config{Servers: 1, Net: net},
			torn, Config{Servers: 1},
			"phantom-delivery", "phantom-delivery: the consumer received 1 message bodies that the client never published",
			whyTorn, -1},
		{"exits: a startup fail-stop on an injected mkdir EIO", startup, Config{Servers: 1},
			dropLines(startup, "FATAL mkdir"), Config{Servers: 1},
			"restart failure", "restart failure: n0.0 exited with status 1 at 0.000000000s",
			whyMkdir + " before Main listened: nsqd's fail-stop on an IO subsystem failure", 1},
	} {
		ctrl := Check(join(c.control), c.ctrlCfg)
		var kept []string
		for _, v := range ctrl.Violations {
			if v.Class() == c.prefix {
				kept = append(kept, v.Text())
			}
		}
		if len(kept) != 1 || (c.text != "" && kept[0] != c.text) {
			t.Errorf("%s: control keeps %q, want one %s violation %q", c.name, kept, c.prefix, c.text)
			continue
		}
		r := Check(join(c.ls), c.cfg)
		var got []string
		for _, e := range r.Excused {
			if strings.HasPrefix(e, c.prefix) {
				got = append(got, e)
			}
		}
		want := []string{kept[0] + " [excused: " + c.why + "]"}
		if !slices.Equal(got, want) || (c.excusedN >= 0 && len(r.Excused) != c.excusedN) {
			t.Errorf("%s: Excused %q\nwant %q (of %d)", c.name, r.Excused, want, c.excusedN)
		}
	}
}

// Summary's verdict counts every violation and names every class in first-seen
// order: the seed line prints it after the counters.
func TestSummaryCountsEveryViolation(t *testing.T) {
	for _, c := range []struct {
		texts []string
		want  string
	}{
		{[]string{"restart failure: n0.1 exited with status 2 at 3.000000000s"}, ": 1 violation(s): restart failure"},
		{[]string{"restart failure: n0.1 exited with status 2 at 3.000000000s", `ack-without-effect: "a" (scope "nsq") x`},
			": 2 violation(s): restart failure, ack-without-effect"},
		{[]string{`ack-without-effect: "a" (scope "nsq") x`, "phantom-delivery: 1", `ack-without-effect: "b" (scope "nsq") x`},
			": 3 violation(s): ack-without-effect, phantom-delivery"},
	} {
		r := &Report{Violations: newViolations(c.texts...), Warnings: []string{"w: a warning never wins"}}
		if got := r.Summary(); !strings.HasSuffix(got, c.want) {
			t.Errorf("%d violations: Summary %q, want suffix %q", len(c.texts), got, c.want)
		}
	}
}

// stall drops exactly the harness classes a stuck nsqd explains, matched on the
// whole text: the open dump-undecided ack is a harness ack-without-effect, and
// every other ack-without-effect stays.
func TestStallDropsOnlyHarnessClasses(t *testing.T) {
	dropped := []string{
		"vacuous run: x",
		"harness-incomplete: the client reports 5 acked publishes but the trace records 4",
		`ack-without-effect: "dump-undecided" (scope "harness") acknowledged by n1.0@00:00:00 but no effect was ever recorded`,
	}
	kept := []string{
		`ack-without-effect: "op3" (scope "nsq") acked and never observed`,
		`ack-without-effect: "dump-failed" (scope "harness") x`,
		"restart failure: n0.1 exited with status 2 at 3.000000000s",
	}
	for _, vs := range [][]string{append(slices.Clone(kept), dropped...), append(slices.Clone(dropped), kept...)} {
		r := &Report{Violations: newViolations(vs...)}
		r.stall()
		if got := checker.Texts(r.Violations); !slices.Equal(got, kept) || len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], "nsqd stalled") {
			t.Errorf("in %q: kept %q warnings %q, want %q and the stall warning", vs, got, r.Warnings, kept)
		}
	}
}

// A guid stall in a run that drained but did not finish (cut before the
// dump-undecided effect, so undecided does not run) is inconclusive: the open
// dump-undecided ack is the stall's. Its control, the same cut without the
// guid line, keeps that ack as a violation (next to the vacuous run line).
func TestStallDrainedNotDone(t *testing.T) {
	var cut []string
	for _, l := range load(t, "faultfree") {
		if strings.Contains(l, "EV effect scope=harness id=dump-undecided") {
			break
		}
		cut = append(cut, l)
	}
	ctrl := Check(join(cut), Config{Servers: 1})
	open := 0
	for _, v := range ctrl.Violations {
		if v.Class() == "ack-without-effect" && strings.Contains(v.Text(), undecidedAck) {
			open++
		}
	}
	if !ctrl.Stats.Drained || ctrl.Stats.Done || open != 1 {
		t.Fatalf("control: want drained, not done, one open dump-undecided ack; got %s / %q", ctrl.Summary(), checker.Texts(ctrl.Violations))
	}
	r := Check(join(append(cut, guidLine)), Config{Servers: 1})
	if !r.OK() || len(r.Warnings) == 0 || !strings.HasPrefix(r.Warnings[len(r.Warnings)-1], "nsqd stalled") {
		t.Fatalf("stall: want inconclusive with the stall warning; got %s / %q / %q", r.Summary(), checker.Texts(r.Violations), r.Warnings)
	}
}
