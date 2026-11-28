package checker

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// rfAck writes a harness restart-failed ack of node.inc at a time, with the
// trace legs that back it (backing) or none.
func rfAck(x *tr, at time.Duration, node, inc int, id string, backed bool) {
	fmt.Fprintf(&x.b, "%d.%09d n%d.%d  | EV ack scope=harness id=%s\n", int64(at/time.Second), int64(at%time.Second), node, inc, id)
	if backed {
		backing(x, at, node, inc)
	}
}

// Two restart-failed acks of one id: each is judged on its own backing, in
// either file order (review 831 on #440, NB2). An unbacked one is one
// ack-without-effect violation even when a backed one of the same id came
// first; a backed one is one inconclusive warning even when an unbacked one of
// the same id came first. No dump-failed ack, so the violation is the only
// thing that makes the run bad.
func TestRestartFailedSameIDEachAckOnItsBacking(t *testing.T) {
	const id = "restart-failed-sync"
	type ackAt struct{ node, inc int }
	places := []struct {
		name          string
		first, second ackAt
	}{
		{"same node, later incarnation", ackAt{0, 0}, ackAt{0, 1}},
		{"other node", ackAt{0, 0}, ackAt{2, 0}},
	}
	for _, p := range places {
		for _, b1 := range []bool{true, false} {
			for _, b2 := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/first backed=%v/second backed=%v", p.name, b1, b2), func(t *testing.T) {
					var x tr
					rfAck(&x, 1*ms, p.first.node, p.first.inc, id, b1)
					rfAck(&x, 2*ms, p.second.node, p.second.inc, id, b2)
					r := x.kit(KitConfig{})
					var viol, warn []string
					if !b1 {
						viol = append(viol, fmt.Sprintf(`ack-without-effect: "%s" (scope "harness") acknowledged by n%d.%d@1ms`, id, p.first.node, p.first.inc))
					} else if !b2 {
						viol = append(viol, fmt.Sprintf(`ack-without-effect: "%s" (scope "harness") acknowledged by n%d.%d@2ms`, id, p.second.node, p.second.inc))
					}
					if b1 {
						warn = append(warn, fmt.Sprintf(`inconclusive: "%s" (scope "harness") by n%d.%d@1ms`, id, p.first.node, p.first.inc))
					} else if b2 {
						warn = append(warn, fmt.Sprintf(`inconclusive: "%s" (scope "harness") by n%d.%d@2ms`, id, p.second.node, p.second.inc))
					}
					wantViol(t, r, viol...)
					wantWarn(t, r, warn...)
				})
			}
		}
	}

	// dedupe stays per (scope, id) and per verdict: a backed ack and two
	// unbacked ones of one id are one warning and one violation (the first
	// unbacked ack's)
	var three tr
	rfAck(&three, 1*ms, 0, 0, id, true)
	rfAck(&three, 2*ms, 0, 1, id, false)
	rfAck(&three, 3*ms, 0, 2, id, false)
	r := three.kit(KitConfig{})
	wantViol(t, r, `ack-without-effect: "restart-failed-sync" (scope "harness") acknowledged by n0.1@2ms`)
	wantWarn(t, r, `inconclusive: "restart-failed-sync" (scope "harness") by n0.0@1ms`)

	// two backed acks of one id: one warning, no violation
	var two tr
	rfAck(&two, 1*ms, 0, 0, id, true)
	rfAck(&two, 2*ms, 2, 0, id, true)
	r = two.kit(KitConfig{})
	wantViol(t, r)
	wantWarn(t, r, `inconclusive: "restart-failed-sync" (scope "harness") by n0.0@1ms`)
}

// The same two orders on a real run (harness-checklist item 10).
// bbolt-startupeio-s288 has n0.1 ack restart-failed-sync and n0.2 ack
// restart-failed-write, each backed (disk EIO, FATAL and exit 1 at its spawn
// instant), and the client ack dump-failed. Each cell renames n0.2's ack to
// restart-failed-sync and turns one incarnation's disk line into a LOST fsync
// (which reported success, so it backs nothing), in place.
func TestRestartFailedSameIDRealTrace(t *testing.T) {
	const (
		n1disk = "4.956836723 n0.1  disk: EIO fsync ino=3\n"
		n2disk = "11.995096332 n0.2  disk: EIO write ino=3 off=196608 len=65536 landed=0\n"
		n2ack  = "11.995096332 n0.2  | EV ack scope=harness id=restart-failed-write\n"
		n1ack  = "4.956836723 n0.1  | EV ack scope=harness id=restart-failed-sync\n"
	)
	real := realTrace(t, "bbolt-startupeio-s288")
	for _, l := range []string{n1disk, n2disk, n2ack, n1ack} {
		if strings.Count(string(real), l) != 1 {
			t.Fatalf("precondition: the recorded trace has not exactly one %q: re-record or re-derive the edit", l)
		}
	}
	renamed := strings.Replace(string(real), n2ack, strings.Replace(n2ack, "restart-failed-write", "restart-failed-sync", 1), 1)
	cases := []struct {
		name     string
		lost     string   // the disk line made a LOST fsync
		viol     []string // the violations, in order
		warnedBy string   // who the one restart-failed-sync warning names
	}{
		// n0.1 backed first, n0.2 unbacked: n0.2's ack is a violation, and the
		// client's dump-failed is not covered (n0.2, the last, is unbacked)
		{"backed first", n2disk, []string{
			`"restart-failed-sync" (scope "harness") acknowledged by n0.2@`,
			`"dump-failed" (scope "harness") acknowledged`,
		}, "n0.1@"},
		// n0.1 unbacked first, n0.2 backed: n0.1's ack is a violation, n0.2's
		// still warns and covers the dump-failed
		{"unbacked first", n1disk, []string{
			`"restart-failed-sync" (scope "harness") acknowledged by n0.1@`,
		}, "n0.2@"},
	}
	for _, tc := range cases {
		tr := strings.Replace(renamed, tc.lost, strings.SplitN(tc.lost, "disk: ", 2)[0]+"disk: fsync ino=3 LOST\n", 1)
		r := Check([]byte(tr), 1)
		ok := len(r.Violations) == len(tc.viol)
		for i := 0; ok && i < len(tc.viol); i++ {
			ok = strings.Contains(r.Violations[i].Text(), tc.viol[i])
		}
		if !ok {
			t.Errorf("%s: want violations %q, got %q", tc.name, tc.viol, Texts(r.Violations))
		}
		var warns []string
		for _, w := range r.Warnings {
			if strings.Contains(w, `"restart-failed-sync"`) {
				warns = append(warns, w)
			}
		}
		if len(warns) != 1 || !strings.Contains(warns[0], "by "+tc.warnedBy) {
			t.Errorf("%s: want one restart-failed-sync warning by %s, got %q", tc.name, tc.warnedBy, warns)
		}
	}
}
