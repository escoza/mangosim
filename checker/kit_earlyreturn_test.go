package checker

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/anishathalye/porcupine"
)

// CheckKit computes the three whole-trace passes that only ack-has-effect
// reads (lastInc, backed, serversDown) after its early return, so a run with
// no EV lines and an empty KitConfig (every raft run) pays for none of them.
// The trace below gives each pass something to find (a node at incarnation 2
// and a backed startup failure), so a CheckKit that computes them before the
// return sets the fields and fails here; it failed on the code before the
// move. A later rule that reads them on the early-return path has to move
// them back up, and this test says why they are down there.
func TestCheckKitEarlyReturnSkipsRestartPasses(t *testing.T) {
	var x tr
	backing(&x, 5*ms, 0, 2)
	trace := []byte("0.000000000 n0.0  | SERVER up\n" + x.b.String())
	if evs, _ := ParseEvents(trace); len(evs) != 0 {
		t.Fatalf("fixture: want no EV lines, got %d", len(evs))
	}
	if len(lastIncarnations(trace)) == 0 || len(restartBacked(trace)) == 0 {
		t.Fatalf("fixture: the passes find nothing (lastInc %v, backed %v), the test would be vacuous", lastIncarnations(trace), restartBacked(trace))
	}
	r := CheckKit(trace, KitConfig{})
	wantViol(t, r)
	if r.lastInc != nil || r.backed != nil || r.serversDown {
		t.Errorf("early return: want the restart fields unset, got lastInc %v backed %v serversDown %v", r.lastInc, r.backed, r.serversDown)
	}
}

// eagerCheckKit is CheckKit as it was before the move: the three passes run
// on every trace, before the early return.
func eagerCheckKit(trace []byte, cfg KitConfig) *KitReport {
	evs, warns := ParseEvents(trace)
	r := &KitReport{Warnings: warns, Events: len(evs), Kinds: map[string]int{}, Linearizable: porcupine.Ok}
	for _, e := range evs {
		r.Kinds[e.Kind]++
	}
	r.ClientOps, r.FirstOp = kitClientOps(evs)
	r.lastInc = lastIncarnations(trace)
	r.backed = restartBacked(trace)
	r.serversDown = dumpExcuseBlocker(trace, evs) == ""
	if len(evs) == 0 && cfg.Converge.Replicas == 0 && len(cfg.Converge.Only) == 0 && !cfg.Progress.on() {
		return r
	}
	for _, rule := range kitRules {
		v, w := rule.Check(evs, cfg, r)
		r.Violations = append(r.Violations, v...)
		r.Warnings = append(r.Warnings, w...)
	}
	return r
}

// The move keeps every verdict of ack-has-effect, the one rule that reads the
// three fields (rules.go): on the backed and unbacked restart-failed shapes
// of TestRestartFailedAckNeedsTraceBacking and on the real nutsdb dump-failed
// fixture (excused, and not excused once a write is acked), CheckKit gives
// the same violations and warnings as eagerCheckKit. The want column pins
// that the rows reach the rule (an excuse warning, or an ack-without-effect).
func TestCheckKitMoveKeepsAckHasEffectVerdict(t *testing.T) {
	const ts = "0.001000000 n0.0 "
	backed := ts + " disk: EIO fsync ino=16\n" + ts + " | FATAL x: input/output error\n" + ts + " exit 1\n"
	rf := func(tail string) string {
		var x tr
		x.ev(1*ms, 0, "ack", "scope", HarnessScope, "id", "restart-failed-sync")
		x.ev(5*ms, 1, "ack", "scope", HarnessScope, "id", "dump-failed")
		return x.b.String() + tail
	}
	fx := func(extra ...string) string {
		s := readFixture(t)
		return strings.Replace(s, fxDump, strings.Join(extra, "")+fxDump, 1)
	}
	put := "17.000000000 n1.0  | EV kv.inv id=p9-0 op=put key=k0 val=v\n17.000000000 n1.0  | EV kv.ok id=p9-0\n"
	for _, c := range []struct {
		name, trace, want string
	}{
		{"restart-failed backed", rf(backed), "warn"},
		{"restart-failed unbacked", rf(""), "viol"},
		{"dump-failed, every server down", fx(), "warn"},
		{"dump-failed after an acked put", fx(put), "viol"},
	} {
		got, old := CheckKit([]byte(c.trace), KitConfig{}), eagerCheckKit([]byte(c.trace), KitConfig{})
		if !slices.Equal(Texts(got.Violations), Texts(old.Violations)) || !slices.Equal(got.Warnings, old.Warnings) {
			t.Errorf("%s: verdict moved:\n got viol=%q warn=%q\nwant viol=%q warn=%q", c.name, Texts(got.Violations), got.Warnings, Texts(old.Violations), old.Warnings)
		}
		var kind string
		switch {
		case len(got.Violations) > 0:
			kind = "viol"
		case len(got.Warnings) > 0:
			kind = "warn"
		}
		if kind != c.want {
			t.Errorf("%s: want a %s, got viol=%q warn=%q", c.name, c.want, Texts(got.Violations), got.Warnings)
		}
	}
}

// readFixture is the nutsdb-454042 dump-failed trace (dumpFixture) as text.
func readFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/dumpfailed/nutsdb-454042.txt")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), fxDump) != 1 {
		t.Fatalf("fixture: want one %q", fxDump)
	}
	return string(b)
}
