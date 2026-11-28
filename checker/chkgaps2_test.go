package checker

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
)

// TestUnknownKVEventKindWarning pins kvLinearizable's default arm: a "kv."-
// prefixed event whose kind is none of the reserved kinds (kv.inv, kv.ok,
// kv.fail, kv.info; SPEC.md "Invariant kit") is one warning,
// `line %d: unknown event kind %q`, with the event's line and kind. It is
// never a violation, it does not reach the porcupine check, and it leaves
// the valid history around it intact. Kinds without the "kv." prefix are
// ignored by another arm (the HasPrefix skip) and are not pinned here.
func TestUnknownKVEventKindWarning(t *testing.T) {
	for _, kind := range []string{"kv.put", "kv.write", "kv.lookup"} {
		t.Run(kind, func(t *testing.T) {
			var x tr
			x.ev(1*ms, 1, kind, "id", "z")
			r := x.kit(KitConfig{})
			wantViol(t, r)
			want := fmt.Sprintf("line 1: unknown event kind %q", kind)
			wantWarn(t, r, want)
			if r.Warnings[0] != want {
				t.Fatalf("warning = %q, want %q", r.Warnings[0], want)
			}
			if r.KVOps != 0 || r.Linearizable != porcupine.Ok {
				t.Fatalf("kv ops %d, verdict %v: the unknown kind joined the history", r.KVOps, r.Linearizable)
			}
		})
	}

	// and the warning names the event's own line, and the checked history
	// skips the unknown event without losing the ops around it
	var x tr
	x.ev(1*ms, 1, "kv.inv", "id", "p", "op", "put", "key", "k", "val", "v1")
	x.ev(2*ms, 1, "kv.note", "note", "a future fact")
	x.ev(3*ms, 1, "kv.ok", "id", "p")
	r := x.kit(KitConfig{})
	wantViol(t, r)
	if len(r.Warnings) != 1 || r.Warnings[0] != `line 2: unknown event kind "kv.note"` {
		t.Fatalf("warnings = %q", r.Warnings)
	}
	if r.KVOps != 1 || r.Linearizable != porcupine.Ok {
		t.Fatalf("kv ops %d, verdict %v: the unknown kind changed the history", r.KVOps, r.Linearizable)
	}
}

// TestInconclusivePorcupineTimeout pins Report.Inconclusive's second
// porcupine arm ("case r.Linearizable == porcupine.Unknown"): a report whose
// porcupine verdict is Unknown with no per-key timeout named is still
// inconclusive, with the reason "linearizability check timed out (porcupine,
// <LinTimeout> of wall time)"; a decided history is silent, and when
// Lin.Unknown names keys the per-key arm's reason (linTimedOut) wins.
//
// On a report Check builds the arm is belt and braces today:
// checkLinearizable sets Lin and Linearizable from the same checkLin result
// and linCombine records every Unknown key, so Result == Unknown always
// names keys (SPEC.md rule 2: a porcupine timeout is a warning, never a
// pass). Rebuilt reports (corpus_test.go) are the seam, so this pin builds
// the Report the same way instead of shrinking a budget and hoping porcupine
// runs out of wall time.
func TestInconclusivePorcupineTimeout(t *testing.T) {
	old := LinTimeout
	LinTimeout = 3 * time.Second
	defer func() { LinTimeout = old }()
	for _, c := range []struct {
		name string
		rep  *Report
		want []string
	}{
		{"whole-run timeout", &Report{Linearizable: porcupine.Unknown},
			[]string{"linearizability check timed out (porcupine, 3s of wall time)"}},
		{"per-key timeout wins", &Report{Linearizable: porcupine.Unknown,
			Lin: LinResult{Result: porcupine.Unknown, Keys: 1, Unknown: []string{"k"}}},
			[]string{"linearizability check timed out on 1/1 keys: k (porcupine, 3s of wall time)"}},
		{"decided is silent", &Report{Linearizable: porcupine.Ok}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.rep.Inconclusive(); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Inconclusive = %q, want %q", got, c.want)
			}
		})
	}
}
