package checker

import (
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
)

// The kv checks run in every test through CheckKit (TestKVLinearizable,
// TestKVLinearizableNamesKeys), but the exported wrapper KVLinearizable —
// the adapters' entry point (targets/pebble/check/linexcuse.go), whose
// signature #736 changed to return Violations — runs in no checker test
// (go tool cover: KVLinearizable 0.0%). TestKVLinearizableDirect pins what
// its comment says: "KVLinearizable is kvLinearizable with porcupine's
// default budget (20 s)", so on a history porcupine decides it returns the
// kit rule's one violation, with its class and the failing keys #750 added.
func TestKVLinearizableDirect(t *testing.T) {
	put := func(x *tr, at time.Duration, node int, id, key, val string) {
		x.ev(at, node, "kv.inv", "id", id, "op", "put", "key", key, "val", val)
	}
	get := func(x *tr, at time.Duration, node int, id, key string) {
		x.ev(at, node, "kv.inv", "id", id, "op", "get", "key", key)
	}
	ok := func(x *tr, at time.Duration, node int, id string, val ...any) {
		x.ev(at, node, "kv.ok", append([]any{"id", id}, val...)...)
	}
	// stale builds one Illegal key: two acked puts then a read of the old
	// value, the shape TestKVLinearizableNamesKeys builds. It builds no
	// clean key; the subtest's clean key is built inline below.
	stale := func(x *tr, at time.Duration, key string) time.Duration {
		put(x, at, 1, "p"+key+"1", key, "v1")
		ok(x, at+1*ms, 1, "p"+key+"1")
		put(x, at+2*ms, 1, "p"+key+"2", key, "v2")
		ok(x, at+3*ms, 1, "p"+key+"2")
		get(x, at+4*ms, 2, "g"+key, key)
		ok(x, at+5*ms, 2, "g"+key, "val", "v1")
		return at + 6*ms
	}
	t.Run("the kit rule's violation, keys and class, from the wrapper", func(t *testing.T) {
		var x tr
		at := stale(&x, 1*ms, "b") // written first: the keys must come out sorted
		at = stale(&x, at, "a")
		put(&x, at, 1, "pc", "c", "v1") // a clean key beside the two stale ones
		ok(&x, at+1*ms, 1, "pc")
		get(&x, at+2*ms, 2, "gc", "c")
		ok(&x, at+3*ms, 2, "gc", "val", "v1")

		evs, warns := ParseEvents([]byte(x.b.String()))
		if len(warns) != 0 {
			t.Fatalf("ParseEvents warnings %q, want none", warns)
		}
		vs, ws, res, nops := KVLinearizable(evs)
		if len(ws) != 0 {
			t.Fatalf("warnings %q, want none", ws)
		}
		if len(vs) != 1 {
			t.Fatalf("violations %q, want exactly the kv linearizability one", Texts(vs))
		}
		if vs[0].Class() != "kv linearizability" {
			t.Fatalf("class %q, want %q", vs[0].Class(), "kv linearizability")
		}
		want := "kv linearizability: history of 8 ops is not linearizable on 2/3 keys (a b)"
		if vs[0].Text() != want {
			t.Fatalf("violation %q, want %q", vs[0].Text(), want)
		}
		// the keys are in the text: res is the whole-history verdict only
		// (the per-key Illegal list stays inside the check).
		if nops != 8 || res != porcupine.Illegal {
			t.Fatalf("nops=%d res=%v, want 8, Illegal", nops, res)
		}
	})
	t.Run("a linearizable history stays clean through the wrapper", func(t *testing.T) {
		var x tr
		put(&x, 1*ms, 1, "p1", "k", "v1")
		ok(&x, 2*ms, 1, "p1")
		get(&x, 3*ms, 2, "g1", "k")
		ok(&x, 4*ms, 2, "g1", "val", "v1")

		evs, _ := ParseEvents([]byte(x.b.String()))
		vs, ws, _, nops := KVLinearizable(evs)
		if len(vs) != 0 || len(ws) != 0 || nops != 2 {
			t.Fatalf("violations %q warnings %q nops %d, want clean, clean, 2", Texts(vs), ws, nops)
		}
	})
}
