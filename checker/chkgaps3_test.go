package checker

import (
	"reflect"
	"testing"

	"github.com/anishathalye/porcupine"
)

// TestDefaultPorcupineBudget pins the 20 s default porcupine budget
// (SPEC.md invariants 12 and 13: a porcupine timeout is an inconclusive
// result, never a pass) at both sites that set one: checker.LinTimeout for
// the raft history and kvLinearizable's zero-timeout default for the kit
// history. Neither pin runs porcupine against a real 20 s budget: the raft
// pin reads LinTimeout through Report.Inconclusive, which formats it into
// the whole-run reason, and the kit pin reads the resolved budget out of
// kvLinearizable's inconclusive warning with linCheckKey stubbed
// (forceUnknown), so porcupine answers Unknown at once. chkgaps2_test.go
// already pins that the reason names LinTimeout; this pins the value while
// it is still the default no test has shrunk.
func TestDefaultPorcupineBudget(t *testing.T) {
	t.Run("raft report", func(t *testing.T) {
		rep := &Report{Linearizable: porcupine.Unknown}
		want := "linearizability check timed out (porcupine, 20s of wall time)"
		if got := rep.Inconclusive(); !reflect.DeepEqual(got, []string{want}) {
			t.Fatalf("Inconclusive = %q, want %q", got, []string{want})
		}
	})
	t.Run("kit history", func(t *testing.T) {
		defer forceUnknown("k")()
		var x tr
		x.ev(1*ms, 1, "kv.inv", "id", "p", "op", "put", "key", "k", "val", "v1")
		x.ev(2*ms, 1, "kv.ok", "id", "p")
		x.ev(3*ms, 2, "kv.inv", "id", "g", "op", "get", "key", "k")
		x.ev(4*ms, 2, "kv.ok", "id", "g", "val", "v1")
		evs, warns := ParseEvents([]byte(x.b.String()))
		if len(warns) != 0 {
			t.Fatalf("ParseEvents warnings %q, want none", warns)
		}
		vs, ws, res, nops := KVLinearizable(evs)
		if len(vs) != 0 {
			t.Fatalf("violations %q, want none: an Unknown key is inconclusive, never a violation", Texts(vs))
		}
		if res != porcupine.Unknown || nops != 2 {
			t.Fatalf("res %v nops %d, want Unknown, 2", res, nops)
		}
		want := "kv linearizability: inconclusive, porcupine did not decide 1/1 keys (k) of a history of 2 ops within 20s"
		if len(ws) != 1 || ws[0] != want {
			t.Fatalf("warnings %q, want %q", ws, []string{want})
		}
	})
}
