package checker

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"

	"go.escoza.com/mangosim/mangosim"
)

// tr builds a trace: each entry is "<ms> <node> <kind> k v k v ..." encoded as
// a call tr.ev(ms, node, kind, kv...).
type tr struct{ b strings.Builder }

func (t *tr) ev(at time.Duration, node int, kind string, kv ...any) *tr {
	fmt.Fprintf(&t.b, "%d.%09d n%d.0  | %s\n", int64(at/time.Second), int64(at%time.Second), node, mangosim.Format(kind, kv...))
	return t
}

func (t *tr) kit(cfg KitConfig) *KitReport { return CheckKit([]byte(t.b.String()), cfg) }

const ms = time.Millisecond

func wantViol(t *testing.T, r *KitReport, subs ...string) {
	t.Helper()
	if len(subs) == 0 {
		if len(r.Violations) != 0 {
			t.Fatalf("want clean, got %q", Texts(r.Violations))
		}
		return
	}
	if len(r.Violations) != len(subs) {
		t.Fatalf("want %d violations, got %d: %q", len(subs), len(r.Violations), Texts(r.Violations))
	}
	for i, s := range subs {
		if !strings.Contains(r.Violations[i].Text(), s) {
			t.Fatalf("violation %d = %q, want it to contain %q", i, r.Violations[i].Text(), s)
		}
	}
}

func TestFormatParseRoundTrip(t *testing.T) {
	var x tr
	x.ev(5*ms, 3, "weird", "plain", "v", "sp", "a b", "q", `say "hi"`, "empty", "", "eq", "a=b", "nl", "x\ny", "bs", `c:\d`, "odd")
	evs, w := ParseEvents([]byte(x.b.String()))
	if len(w) != 0 || len(evs) != 1 {
		t.Fatalf("evs=%v warnings=%v", evs, w)
	}
	e := evs[0]
	want := map[string]string{"plain": "v", "sp": "a b", "q": `say "hi"`, "empty": "", "eq": "a=b", "nl": "x\ny", "bs": `c:\d`, "odd": ""}
	for k, v := range want {
		if got, ok := e.Fields[k]; !ok || got != v {
			t.Errorf("field %s = %q (present %v), want %q", k, got, ok, v)
		}
	}
	if e.Kind != "weird" || e.Node != 3 || e.At != 5*ms || e.Line != 1 {
		t.Errorf("event = %+v", e)
	}
}

func TestParseMalformedAndNonEvents(t *testing.T) {
	trace := "0.000000001 n0.0  | EV effect id\n" + // no '='
		"0.000000002 n0.0  | EV effect id=\"unterminated\n" +
		"0.000000003 n0.0  | not an event\n" +
		"0.000000004 sim plan EV x=1\n" + // host line
		"0.000000005 n0.0  | EV effect id=ok\n"
	evs, w := ParseEvents([]byte(trace))
	if len(evs) != 1 || evs[0].Get("id") != "ok" {
		t.Fatalf("evs = %+v", evs)
	}
	if len(w) != 2 || !strings.Contains(w[0], "line 1") || !strings.Contains(w[1], "line 2") {
		t.Fatalf("warnings = %q", w)
	}
}

func TestNoEventsIsNoOp(t *testing.T) {
	r := CheckKit([]byte("0.000000001 n0.0  | LEADER 1\n"), KitConfig{})
	if r.Events != 0 || len(r.Violations) != 0 || r.Linearizable != porcupine.Ok {
		t.Fatalf("%+v", r)
	}
}

func TestAtMostOnce(t *testing.T) {
	// clean: distinct ids, and the same id under different scopes
	var x tr
	x.ev(1*ms, 0, "effect", "id", "a").ev(2*ms, 0, "effect", "id", "b").
		ev(3*ms, 0, "effect", "id", "a", "scope", "email").ev(3*ms, 0, "effect", "id", "a", "scope", "charge").
		ev(4*ms, 0, "effect", "note", "no id is ignored")
	wantViol(t, x.kit(KitConfig{}))

	// violating: the same id twice, the second from a restarted incarnation
	var y tr
	y.ev(1*ms, 0, "effect", "id", "a")
	fmt.Fprintf(&y.b, "0.002000000 n0.1  | %s\n", mangosim.Format("effect", "id", "a"))
	y.ev(3*ms, 0, "effect", "id", "a")
	wantViol(t, y.kit(KitConfig{}), `at-most-once: effect "a" applied 3 times (n0.0@1ms, n0.1@2ms, n0.0@3ms)`)

	// equal timestamps are still two effects
	var z tr
	z.ev(1*ms, 0, "effect", "id", "a").ev(1*ms, 1, "effect", "id", "a")
	wantViol(t, z.kit(KitConfig{}), "applied 2 times")

	// the scope is part of the key in the message
	var s tr
	s.ev(1*ms, 0, "effect", "id", "a", "scope", "pay").ev(2*ms, 0, "effect", "id", "a", "scope", "pay")
	wantViol(t, s.kit(KitConfig{}), `effect "a" (scope "pay") applied 2 times`)
}

func TestAckHasEffect(t *testing.T) {
	var ok tr
	ok.ev(1*ms, 0, "effect", "id", "a").ev(2*ms, 1, "ack", "id", "a")
	ok.ev(3*ms, 1, "ack", "id", "a") // a repeated ack is fine
	wantViol(t, ok.kit(KitConfig{}))

	// the effect may be traced after the ack in file order at equal time: set-based, not order-based
	var eq tr
	eq.ev(1*ms, 1, "ack", "id", "a").ev(1*ms, 0, "effect", "id", "a")
	wantViol(t, eq.kit(KitConfig{}))

	var bad tr
	bad.ev(1*ms, 1, "ack", "id", "a").ev(2*ms, 1, "ack", "id", "a").ev(3*ms, 0, "effect", "id", "b")
	wantViol(t, bad.kit(KitConfig{}), `ack-without-effect: "a" acknowledged by n1.0@1ms`)

	var sc tr
	sc.ev(1*ms, 0, "effect", "id", "a", "scope", "x").ev(2*ms, 1, "ack", "id", "a", "scope", "y")
	wantViol(t, sc.kit(KitConfig{}), `"a" (scope "y") acknowledged`)
}

func acq(x *tr, at time.Duration, node int, lease, holder string, kv ...any) {
	x.ev(at, node, "lease.acquire", append([]any{"lease", lease, "holder", holder}, kv...)...)
}
func rel(x *tr, at time.Duration, node int, lease, holder string) {
	x.ev(at, node, "lease.release", "lease", lease, "holder", holder)
}

func TestLeaseExclusivity(t *testing.T) {
	t.Run("clean handover through release", func(t *testing.T) {
		var x tr
		acq(&x, 1*ms, 1, "L", "a")
		rel(&x, 5*ms, 1, "L", "a")
		acq(&x, 6*ms, 2, "L", "b")
		rel(&x, 9*ms, 2, "L", "b")
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("overlap with ttl", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 100*ms) // [10,110)
		acq(&x, 50*ms, 2, "L", "b", "ttl", 100*ms) // [50,150)
		wantViol(t, x.kit(KitConfig{}), `lease exclusivity: lease "L" held by a (n1.0, from 10ms until 110ms) and by b (n2.0, from 50ms until 150ms): overlap [50ms, 110ms)`)
	})
	t.Run("lease expiring exactly at acquire does not overlap", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 90*ms) // [10,100)
		acq(&x, 100*ms, 2, "L", "b", "ttl", 90*ms)
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("one nanosecond before expiry does overlap", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 90*ms)
		acq(&x, 100*ms-1, 2, "L", "b", "ttl", 90*ms)
		wantViol(t, x.kit(KitConfig{}), "overlap [99.999999ms, 100ms)")
	})
	t.Run("release and acquire at the same instant in either file order", func(t *testing.T) {
		var x, y tr
		rel(&x, 20*ms, 1, "L", "a") // release first
		acq(&x, 20*ms, 2, "L", "b")
		var pre tr
		acq(&pre, 10*ms, 1, "L", "a")
		wantViol(t, (&tr{}).join(&pre, &x).kit(KitConfig{}))
		acq(&y, 20*ms, 2, "L", "b") // acquire first
		rel(&y, 20*ms, 1, "L", "a")
		wantViol(t, (&tr{}).join(&pre, &y).kit(KitConfig{}))
	})
	t.Run("same instant acquire by two holders is an overlap", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 50*ms)
		acq(&x, 10*ms, 2, "L", "b", "ttl", 50*ms)
		wantViol(t, x.kit(KitConfig{}), "overlap [10ms, 60ms)")
	})
	t.Run("renewal by the same holder is not an overlap", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 100*ms)
		acq(&x, 60*ms, 1, "L", "a", "ttl", 100*ms) // renewed: [60,160)
		acq(&x, 160*ms, 2, "L", "b", "ttl", 100*ms)
		wantViol(t, x.kit(KitConfig{}))
		acq(&x, 150*ms, 3, "L", "c", "ttl", 5*ms) // inside the renewed hold
		wantViol(t, x.kit(KitConfig{}), `held by a`)
	})
	t.Run("early release truncates the ttl", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 1000*ms)
		rel(&x, 20*ms, 1, "L", "a")
		acq(&x, 30*ms, 2, "L", "b", "ttl", 10*ms)
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("never released, no ttl: held to the end", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a")
		acq(&x, 5000*ms, 2, "L", "b")
		wantViol(t, x.kit(KitConfig{}), "from 10ms until the end")
	})
	t.Run("release of an unheld lease, other leases, default holder", func(t *testing.T) {
		var x tr
		rel(&x, 1*ms, 1, "L", "nobody")
		acq(&x, 10*ms, 1, "L1", "a")
		acq(&x, 10*ms, 2, "L2", "b")
		x.ev(20*ms, 3, "lease.release", "lease", "L1") // no holder: node 3, not the holder
		wantViol(t, x.kit(KitConfig{}))
		x.ev(30*ms, 4, "lease.acquire", "lease", "L1")
		wantViol(t, x.kit(KitConfig{}), `lease "L1" held by a (n1.0`)
	})
	t.Run("a zero ttl is a hold of no length", func(t *testing.T) {
		var x tr
		acq(&x, 10*ms, 1, "L", "a", "ttl", 5*ms)
		acq(&x, 15*ms, 2, "L", "b", "ttl", 0)
		wantViol(t, x.kit(KitConfig{}))
		wantWarn(t, x.kit(KitConfig{}))
	})
	t.Run("a bad ttl is a warning, never held forever", func(t *testing.T) {
		for _, ttl := range []any{150, "-5ms", "soon", "1.5", ""} {
			var x tr
			acq(&x, 10*ms, 1, "L", "a", "ttl", ttl)
			acq(&x, 500*ms, 2, "L", "b", "ttl", 10*ms)
			r := x.kit(KitConfig{})
			wantWarn(t, r, "bad ttl") // "" too: a present but empty ttl is malformed
			wantViol(t, r)            // the unreadable acquire was skipped, so nothing overlaps
		}
	})
}

// join concatenates the lines of several traces.
func (t *tr) join(parts ...*tr) *tr {
	for _, p := range parts {
		t.b.WriteString(p.b.String())
	}
	return t
}

func TestFencing(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		var x tr
		acq(&x, 1*ms, 1, "L", "a", "token", 1, "ttl", 2*ms)
		x.ev(2*ms, 0, "fence.accept", "res", "disk", "token", 1)
		acq(&x, 3*ms, 1, "L", "a", "token", 1, "ttl", 1*ms) // renewal keeps its token
		acq(&x, 4*ms, 2, "L", "b", "token", 2, "ttl", 10*ms)
		x.ev(5*ms, 0, "fence.accept", "res", "disk", "token", 2)
		x.ev(6*ms, 0, "fence.accept", "res", "disk", "token", 2) // equal is fine
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("stale holder's write lands after the new holder's", func(t *testing.T) {
		var x tr
		// the old lease ran out at 3ms, but its holder is paused and writes late
		acq(&x, 1*ms, 1, "L", "a", "token", 1, "ttl", 2*ms)
		acq(&x, 4*ms, 2, "L", "b", "token", 2, "ttl", 10*ms)
		x.ev(5*ms, 0, "fence.accept", "res", "disk", "token", 2)
		x.ev(6*ms, 0, "fence.accept", "res", "disk", "token", 1)
		wantViol(t, x.kit(KitConfig{}), `fencing: resource "disk" accepted stale token 1 (n0.0@6ms) after token 2`)
	})
	t.Run("different resources are independent; res falls back to lease", func(t *testing.T) {
		var x tr
		x.ev(1*ms, 0, "fence.accept", "res", "r1", "token", 5)
		x.ev(2*ms, 0, "fence.accept", "res", "r2", "token", 1)
		x.ev(3*ms, 0, "fence.accept", "lease", "L", "token", 3)
		x.ev(4*ms, 0, "fence.accept", "lease", "L", "token", 2)
		wantViol(t, x.kit(KitConfig{}), `resource "L" accepted stale token 2`)
	})
	t.Run("tokens must increase across holders", func(t *testing.T) {
		var x tr
		acq(&x, 1*ms, 1, "L", "a", "token", 3, "ttl", 1*ms)
		acq(&x, 2*ms, 2, "L", "b", "token", 3, "ttl", 1*ms) // same token, new holder
		acq(&x, 3*ms, 3, "L", "c", "token", 2, "ttl", 1*ms) // lower
		wantViol(t, x.kit(KitConfig{}), "granted token 3 to b", "granted token 2 to c")
	})
	t.Run("a lease without a token is not fenced; bad tokens are warnings", func(t *testing.T) {
		var x tr
		acq(&x, 2*ms, 2, "L", "b", "ttl", 1*ms)
		wantViol(t, x.kit(KitConfig{}))
		wantWarn(t, x.kit(KitConfig{}))
		acq(&x, 5*ms, 1, "L", "a", "token", "x", "ttl", 1*ms)
		x.ev(6*ms, 0, "fence.accept", "res", "r")
		x.ev(7*ms, 0, "fence.accept", "token", 3)
		r := x.kit(KitConfig{})
		wantViol(t, r)
		wantWarn(t, r, `token "x" is not an unsigned integer`, `token "" is not an unsigned integer`, `lacks "res"`)
	})
}

func state(x *tr, at time.Duration, node int, replica, key, value string) {
	kv := []any{"replica", replica, "value", value}
	if key != "" {
		kv = append(kv, "key", key)
	}
	x.ev(at, node, "state", kv...)
}

func TestConvergence(t *testing.T) {
	t.Run("no events at all is clean", func(t *testing.T) {
		wantViol(t, (&tr{}).kit(KitConfig{Converge: ConvergeConfig{After: time.Second}}))
	})
	t.Run("no writes: replicas agree on empty", func(t *testing.T) {
		var x tr
		for i := 0; i < 3; i++ {
			state(&x, 10*ms, i, fmt.Sprint("r", i), "", "")
		}
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{After: 5 * ms, Replicas: 3}}))
	})
	t.Run("required replicas that never report are a violation", func(t *testing.T) {
		var x tr
		x.ev(1*ms, 0, "something.else", "a", 1)
		cfg := KitConfig{Converge: ConvergeConfig{After: 5 * ms, Replicas: 3}}
		wantViol(t, x.kit(cfg), "only 0 of 3 replicas")
		wantViol(t, (&tr{}).kit(cfg), "only 0 of 3 replicas") // even with no events at all
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{After: 5 * ms}}))
	})
	t.Run("agree on digest", func(t *testing.T) {
		var x tr
		state(&x, 10*ms, 0, "r0", "", "d1")
		state(&x, 10*ms, 1, "r1", "", "d1")
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("digests differ", func(t *testing.T) {
		var x tr
		state(&x, 10*ms, 0, "r0", "", "d1")
		state(&x, 10*ms, 1, "r1", "", "d2")
		wantViol(t, x.kit(KitConfig{}), `convergence: replicas disagree on state after 0s: r0="d1" r1="d2"`)
	})
	t.Run("last report per replica wins", func(t *testing.T) {
		var x tr
		state(&x, 10*ms, 0, "r0", "k", "old")
		state(&x, 10*ms, 1, "r1", "k", "new")
		state(&x, 20*ms, 0, "r0", "k", "new")
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("reports before After are ignored", func(t *testing.T) {
		var x tr
		state(&x, 10*ms, 0, "r0", "k", "stale") // during the fault
		state(&x, 10*ms, 1, "r1", "k", "new")
		state(&x, 100*ms, 0, "r0", "k", "new")
		state(&x, 100*ms, 1, "r1", "k", "new")
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{After: 50 * ms, Replicas: 2}}))
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{After: 100 * ms, Replicas: 2}})) // a report exactly at After counts
		var y tr
		state(&y, 10*ms, 0, "r0", "k", "stale")
		state(&y, 100*ms, 1, "r1", "k", "new")
		wantViol(t, y.kit(KitConfig{Converge: ConvergeConfig{After: 50 * ms}}))                             // r0 never reported after: not compared
		wantViol(t, y.kit(KitConfig{Converge: ConvergeConfig{After: 50 * ms, Replicas: 2}}), "only 1 of 2") // unless required
	})
	t.Run("a replica missing a key the others hold diverges", func(t *testing.T) {
		var x tr
		state(&x, 10*ms, 0, "r0", "a", "1")
		state(&x, 10*ms, 0, "r0", "b", "2")
		state(&x, 10*ms, 1, "r1", "a", "1")
		wantViol(t, x.kit(KitConfig{}), `key "b" after 0s: r0="2" r1=""`)
	})
	t.Run("replica defaults to the node", func(t *testing.T) {
		var x tr
		x.ev(1*ms, 0, "state", "value", "x").ev(1*ms, 1, "state", "value", "y")
		wantViol(t, x.kit(KitConfig{}), `n0="x" n1="y"`)
	})
}

func TestKVLinearizable(t *testing.T) {
	put := func(x *tr, at time.Duration, node int, id, key, val string) {
		x.ev(at, node, "kv.inv", "id", id, "op", "put", "key", key, "val", val)
	}
	get := func(x *tr, at time.Duration, node int, id, key string) {
		x.ev(at, node, "kv.inv", "id", id, "op", "get", "key", key)
	}
	ok := func(x *tr, at time.Duration, node int, id string, val ...any) {
		x.ev(at, node, "kv.ok", append([]any{"id", id}, val...)...)
	}
	t.Run("clean sequential and a read of a missing key", func(t *testing.T) {
		var x tr
		get(&x, 1*ms, 1, "g0", "k")
		ok(&x, 2*ms, 1, "g0") // no val: key missing
		put(&x, 3*ms, 1, "p1", "k", "v1")
		ok(&x, 4*ms, 1, "p1")
		get(&x, 5*ms, 2, "g1", "k")
		ok(&x, 6*ms, 2, "g1", "val", "v1")
		r := x.kit(KitConfig{})
		wantViol(t, r)
		if r.Linearizable != porcupine.Ok || r.KVOps != 3 {
			t.Fatalf("%v %d", r.Linearizable, r.KVOps)
		}
	})
	t.Run("stale read is not linearizable", func(t *testing.T) {
		var x tr
		put(&x, 1*ms, 1, "p1", "k", "v1")
		ok(&x, 2*ms, 1, "p1")
		put(&x, 3*ms, 1, "p2", "k", "v2")
		ok(&x, 4*ms, 1, "p2")
		get(&x, 5*ms, 2, "g1", "k")
		ok(&x, 6*ms, 2, "g1", "val", "v1")
		wantViol(t, x.kit(KitConfig{}), "kv linearizability: history of 3 ops is not linearizable on 1/1 keys (k)")
	})
	t.Run("equal timestamps are concurrent", func(t *testing.T) {
		// the read returns at the instant the second put is invoked, and
		// the put returns at the instant the read is invoked: all overlap.
		var x tr
		put(&x, 1*ms, 1, "p1", "k", "v1")
		ok(&x, 2*ms, 1, "p1")
		put(&x, 3*ms, 1, "p2", "k", "v2")
		get(&x, 3*ms, 2, "g1", "k")
		ok(&x, 3*ms, 1, "p2")
		ok(&x, 3*ms, 2, "g1", "val", "v1")
		wantViol(t, x.kit(KitConfig{}))
		// but a read that starts strictly after the put returned must see it
		var y tr
		put(&y, 1*ms, 1, "p1", "k", "v1")
		ok(&y, 2*ms, 1, "p1")
		get(&y, 2*ms+1, 2, "g1", "k")
		ok(&y, 3*ms, 2, "g1")
		wantViol(t, y.kit(KitConfig{}), "not linearizable")
	})
	t.Run("indeterminate writes: pending may explain a read", func(t *testing.T) {
		var x tr
		put(&x, 1*ms, 1, "p1", "k", "v1") // never completes
		get(&x, 5*ms, 2, "g1", "k")
		ok(&x, 6*ms, 2, "g1", "val", "v1")
		x.ev(7*ms, 1, "kv.info", "id", "p1")
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("a failed put did not happen", func(t *testing.T) {
		var x tr
		put(&x, 1*ms, 1, "p1", "k", "v1")
		x.ev(2*ms, 1, "kv.fail", "id", "p1")
		get(&x, 5*ms, 2, "g1", "k")
		ok(&x, 6*ms, 2, "g1", "val", "v1")
		wantViol(t, x.kit(KitConfig{}), "not linearizable")
	})
	t.Run("keys are independent", func(t *testing.T) {
		var x tr
		put(&x, 1*ms, 1, "p1", "a", "1")
		ok(&x, 2*ms, 1, "p1")
		get(&x, 3*ms, 2, "g1", "b")
		ok(&x, 4*ms, 2, "g1")
		wantViol(t, x.kit(KitConfig{}))
	})
	t.Run("bad events are warnings", func(t *testing.T) {
		var x tr
		x.ev(1*ms, 1, "kv.ok", "id", "ghost")
		x.ev(2*ms, 1, "kv.inv", "id", "p1", "op", "cas", "key", "k")
		r := x.kit(KitConfig{})
		wantViol(t, r)
		if len(r.Warnings) != 2 {
			t.Fatalf("warnings = %q", r.Warnings)
		}
	})
	t.Run("pruning does not change the verdict", func(t *testing.T) {
		build := func(readVal string) *tr {
			var x tr
			put(&x, 1*ms, 1, "p1", "k", "v1")
			ok(&x, 2*ms, 1, "p1")
			put(&x, 3*ms, 1, "p2", "k", "v2") // indeterminate
			put(&x, 3*ms, 1, "p3", "k", "v3") // indeterminate, never read
			get(&x, 10*ms, 2, "g1", "k")
			ok(&x, 11*ms, 2, "g1", "val", readVal)
			return &x
		}
		for _, c := range []struct {
			val string
			bad bool
		}{{"v1", false}, {"v2", false}, {"v3", false}, {"v9", true}} {
			for _, np := range []bool{false, true} {
				NoPrune = np
				r := build(c.val).kit(KitConfig{})
				NoPrune = false
				if (len(r.Violations) > 0) != c.bad {
					t.Errorf("read %s noprune=%v: violations %q", c.val, np, Texts(r.Violations))
				}
			}
		}
	})
}

// TestKVLinearizableNamesKeys: the violation names the Illegal keys, sorted,
// capped at 5, so triage need not scan the history by hand.
func TestKVLinearizableNamesKeys(t *testing.T) {
	put := func(x *tr, at time.Duration, node int, id, key, val string) {
		x.ev(at, node, "kv.inv", "id", id, "op", "put", "key", key, "val", val)
	}
	get := func(x *tr, at time.Duration, node int, id, key string) {
		x.ev(at, node, "kv.inv", "id", id, "op", "get", "key", key)
	}
	ok := func(x *tr, at time.Duration, node int, id string, val ...any) {
		x.ev(at, node, "kv.ok", append([]any{"id", id}, val...)...)
	}
	// stale makes one key Illegal: two acked puts then a read of the old
	// value; clean makes one key Ok: a put then a read of that value.
	stale := func(x *tr, at time.Duration, key string) time.Duration {
		put(x, at, 1, "p"+key+"1", key, "v1")
		ok(x, at+1*ms, 1, "p"+key+"1")
		put(x, at+2*ms, 1, "p"+key+"2", key, "v2")
		ok(x, at+3*ms, 1, "p"+key+"2")
		get(x, at+4*ms, 2, "g"+key, key)
		ok(x, at+5*ms, 2, "g"+key, "val", "v1")
		return at + 6*ms
	}
	clean := func(x *tr, at time.Duration, key string) time.Duration {
		put(x, at, 1, "p"+key, key, "v1")
		ok(x, at+1*ms, 1, "p"+key)
		get(x, at+2*ms, 2, "g"+key, key)
		ok(x, at+3*ms, 2, "g"+key, "val", "v1")
		return at + 4*ms
	}
	text := func(r *KitReport) string {
		vs := Texts(r.Violations)
		if len(vs) != 1 {
			t.Fatalf("violations %q, want exactly the kv linearizability one", vs)
		}
		return vs[0]
	}
	t.Run("two Illegal keys, sorted, beside a clean one", func(t *testing.T) {
		var x tr
		at := stale(&x, 1*ms, "b") // written first: the names must come out sorted
		at = stale(&x, at, "a")
		clean(&x, at, "c")
		want := "kv linearizability: history of 8 ops is not linearizable on 2/3 keys (a b)"
		if got := text(x.kit(KitConfig{})); got != want {
			t.Fatalf("violation %q, want %q", got, want)
		}
	})
	t.Run("more than 5 Illegal keys name the first 5", func(t *testing.T) {
		var x tr
		at := 1 * ms
		for _, k := range []string{"k0", "k1", "k2", "k3", "k4", "k5"} {
			at = stale(&x, at, k)
		}
		clean(&x, at, "k6")
		want := "kv linearizability: history of 20 ops is not linearizable on 6/7 keys (k0 k1 k2 k3 k4)"
		if got := text(x.kit(KitConfig{})); got != want {
			t.Fatalf("violation %q, want %q", got, want)
		}
	})
}

// The kit is part of checker.Check, so the viewer and every caller see it,
// and a trace without events is reported exactly as before.
func TestCheckRunsKit(t *testing.T) {
	var x tr
	x.ev(1*ms, 0, "effect", "id", "a").ev(2*ms, 0, "effect", "id", "a")
	rep := Check([]byte(x.b.String()), 3)
	if rep.OK() || rep.Kit == nil || rep.Kit.Events != 2 {
		t.Fatalf("%+v", rep)
	}
	if !strings.Contains(rep.Summary(), "kit_events=2") || !strings.Contains(rep.Summary(), "at-most-once") {
		t.Fatal(rep.Summary())
	}
	plain := Check([]byte("0.000000001 n0.0  | LEADER 1\n"), 3)
	if plain.Kit != nil || strings.Contains(plain.Summary(), "kit_events") {
		t.Fatalf("kit leaked into a plain raft trace: %s", plain.Summary())
	}

	// CheckWith passes the config down
	var y tr
	state(&y, 1*ms, 0, "r0", "k", "a")
	state(&y, 1*ms, 1, "r1", "k", "b")
	if Check([]byte(y.b.String()), 3).OK() {
		t.Fatal("divergence not found")
	}
	if !CheckWith([]byte(y.b.String()), 3, KitConfig{Converge: ConvergeConfig{After: time.Second}}).OK() {
		t.Fatal("reports before After should be ignored")
	}
}

func wantWarn(t *testing.T, r *KitReport, subs ...string) {
	t.Helper()
	if len(r.Warnings) != len(subs) {
		t.Fatalf("want %d warnings, got %d: %q", len(subs), len(r.Warnings), r.Warnings)
	}
	for i, w := range subs {
		if !strings.Contains(r.Warnings[i], w) {
			t.Fatalf("warning %d = %q, want it to contain %q", i, r.Warnings[i], w)
		}
	}
}

// A warning is the kit saying "I could not check this": nothing is lost
// silently. sim.Run turns a warning with no violation into an inconclusive
// seed.
func TestMalformedEventsAreWarnings(t *testing.T) {
	trace := "0.000000001 n0.0  | EV effect id\n" + // no '='
		"0.000000002 n0.0  | EV effect id=\"unterminated\n" +
		"0.000000003 n0.0  | EV\n" + // no kind
		"0.000000004 n0.0  | EV effect\n" + // no id
		"0.000000005 n0.0  | EV  effect id=double-space-is-fine\n" +
		"0.000000006 n0.0  | EVIL not an event\n" +
		"0.000000007 n0.0  | hello | EV effect id=inside-a-line\n" +
		"0.000000008 n0.0  | EV lease.acquire holder=x\n" + // no lease
		"0.000000009 n0.0  | EV ack\n" // no id
	r := CheckKit([]byte(trace), KitConfig{})
	wantViol(t, r)
	wantWarn(t, r, "line 1", "line 2", "line 3", `line 4: effect event from n0.0 lacks "id"`, `line 9: ack event from n0.0 lacks "id"`, `line 8: lease.acquire event from n0.0 lacks "lease"`)
	if r.Events != 4 { // effect (no id), effect (double space), lease.acquire, ack
		t.Fatalf("events = %d", r.Events)
	}
}

// Requests with a scope and an id that look alike are different requests.
func TestRequestKeysDoNotCollide(t *testing.T) {
	var x tr
	x.ev(1*ms, 0, "effect", "scope", "a", "id", "b/c").ev(2*ms, 0, "effect", "id", "a/b/c")
	x.ev(3*ms, 0, "effect", "scope", "x", "id", "y").ev(4*ms, 0, "effect", "scope", "x/y", "id", "")
	wantViol(t, x.kit(KitConfig{}))
	var y tr
	y.ev(1*ms, 0, "effect", "id", "email/k").ev(2*ms, 1, "ack", "scope", "email", "id", "k")
	wantViol(t, y.kit(KitConfig{}), `ack-without-effect: "k" (scope "email")`)
	// and the same scoped request twice is still a duplicate
	var z tr
	z.ev(1*ms, 0, "effect", "scope", "a", "id", "b/c").ev(2*ms, 1, "effect", "scope", "a", "id", "b/c")
	wantViol(t, z.kit(KitConfig{}), `"b/c" (scope "a") applied 2 times`)
}

// A missing key is the empty value; digest and keyed reports do not mix.
func TestConvergenceMissingAndMixed(t *testing.T) {
	// deleted key reported as "" agrees with a replica that omits it
	var x tr
	state(&x, 10*ms, 0, "r0", "a", "1")
	state(&x, 10*ms, 0, "r0", "b", "")
	state(&x, 10*ms, 1, "r1", "a", "1")
	wantViol(t, x.kit(KitConfig{}))
	// ... and a replica that never heard of a key the others hold diverges
	state(&x, 20*ms, 0, "r0", "b", "2")
	wantViol(t, x.kit(KitConfig{}), `key "b"`)

	// digests from some replicas, keys from others: each kind compared alone
	var y tr
	state(&y, 10*ms, 0, "d0", "", "dd")
	state(&y, 10*ms, 1, "d1", "", "dd")
	state(&y, 10*ms, 2, "k0", "a", "1")
	state(&y, 10*ms, 3, "k1", "a", "1")
	wantViol(t, y.kit(KitConfig{Converge: ConvergeConfig{Replicas: 4}}))
	state(&y, 20*ms, 1, "d1", "", "other")
	wantViol(t, y.kit(KitConfig{}), `replicas disagree on state after 0s: d0="dd" d1="other"`)
	// a replica that reports both is in both comparisons
	var z tr
	state(&z, 10*ms, 0, "r0", "", "dd")
	state(&z, 10*ms, 0, "r0", "a", "1")
	state(&z, 10*ms, 1, "r1", "", "dd")
	state(&z, 10*ms, 1, "r1", "a", "2")
	wantViol(t, z.kit(KitConfig{}), `key "a"`)
}

// FAIL-OPEN? A Convergence window that holds zero state events passes when
// the config demands no reporters (Replicas 0, Only empty), even when the
// replicas disagreed before the window: both reports below fall before
// After, so the comparison runs over empty sets and the run is clean ("with
// no state events and no cfg.Replicas, there is nothing to compare and the
// check passes", kit.go). A caller that needs the empty window to fail must
// demand reporters (Replicas or Only), as the memberlist adapter's fix did;
// the kit rule itself is vacuous by design. This pins today's pass so a
// change to it is seen.
func TestConvergenceEmptyWindowHidesDisagreement(t *testing.T) {
	var x tr
	state(&x, 10*ms, 0, "r0", "k", "old") // during the fault: the replicas diverged
	state(&x, 10*ms, 1, "r1", "k", "new")
	// The window [50ms, end) holds zero state events and nothing is
	// demanded: the check passes having observed nothing after the settle
	// time.
	wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{After: 50 * ms}}))
	// The same empty window fails closed once the reporters are demanded.
	wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{After: 50 * ms, Replicas: 2}}),
		"only 0 of 2 replicas reported state at or after 50ms")
}

// The reviewer's repro: many concurrent puts and two reads that disagree make
// porcupine run out of time. That must never read as clean.
func TestKVTimeoutIsInconclusive(t *testing.T) {
	var x tr
	for i := 0; i < 40; i++ {
		x.ev(1*ms, 1, "kv.inv", "id", fmt.Sprint("p", i), "op", "put", "key", "k", "val", fmt.Sprint("v", i))
	}
	x.ev(2*ms, 2, "kv.inv", "id", "r1", "op", "get", "key", "k").ev(3*ms, 2, "kv.ok", "id", "r1", "val", "v3")
	x.ev(4*ms, 2, "kv.inv", "id", "r2", "op", "get", "key", "k").ev(5*ms, 2, "kv.ok", "id", "r2", "val", "v7")
	for i := 0; i < 40; i++ {
		x.ev(6*ms, 1, "kv.ok", "id", fmt.Sprint("p", i))
	}
	// a read of a value no put wrote makes it unsat, which porcupine needs
	// the whole search space to prove
	x.ev(7*ms, 2, "kv.inv", "id", "r3", "op", "get", "key", "k").ev(8*ms, 2, "kv.ok", "id", "r3", "val", "nope")
	r := x.kit(KitConfig{LinTimeout: 30 * ms})
	if r.Linearizable != porcupine.Unknown {
		t.Skipf("porcupine decided this history (%v) before the budget", r.Linearizable)
	}
	wantViol(t, r)
	wantWarn(t, r, "kv linearizability: inconclusive")
}

// The generic kv path and Check's raft path build their histories separately.
// Fed the same random histories, they must reach the same verdict.
func TestKVPathsAgree(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	type row struct {
		at   int
		ord  int // inv before ok at the same instant
		line string
		kit  string
	}
	var agreeIllegal, agreeOK int
	for iter := 0; iter < 600; iter++ {
		n := 2 + rng.Intn(7)
		var rows []row
		for id := 1; id <= n; id++ {
			key := fmt.Sprint("k", rng.Intn(2))
			call := rng.Intn(10)
			put := rng.Intn(2) == 0
			val := string(rune('a' + rng.Intn(3)))
			status := []string{"ok", "ok", "ok", "fail", "info", "pending"}[rng.Intn(6)]
			proc := 1 + rng.Intn(3)
			node := 3 // the raft client is node "servers"
			ts := func(at int) string { return fmt.Sprintf("%d.%09d", at/1000, (at%1000)*1000000) }
			add := func(at, ord int, raftBody string, kitLine string) {
				rows = append(rows, row{at, ord, fmt.Sprintf("%s n%d.0  | %s", ts(at), node, raftBody), fmt.Sprintf("%s n%d.0  | %s", ts(at), proc, kitLine)})
			}
			if put {
				add(call, 0, fmt.Sprintf("H inv %d %d put %s %s n0", id, proc, key, val), mangosim.Format("kv.inv", "id", id, "op", "put", "key", key, "val", val))
			} else {
				add(call, 0, fmt.Sprintf("H inv %d %d get %s log n0", id, proc, key), mangosim.Format("kv.inv", "id", id, "op", "get", "key", key))
			}
			ret := call + rng.Intn(6)
			switch status {
			case "ok":
				if put {
					add(ret, 1, fmt.Sprintf("H ok %d 0", id), mangosim.Format("kv.ok", "id", id))
				} else if v := []string{"", "a", "b", "c"}[rng.Intn(4)]; v == "" {
					add(ret, 1, fmt.Sprintf("H ok %d 0 -", id), mangosim.Format("kv.ok", "id", id))
				} else {
					add(ret, 1, fmt.Sprintf("H ok %d 0 %s", id, v), mangosim.Format("kv.ok", "id", id, "val", v))
				}
			case "fail", "info":
				add(ret, 1, fmt.Sprintf("H %s %d", status, id), mangosim.Format("kv."+status, "id", id))
			}
		}
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].at != rows[j].at {
				return rows[i].at < rows[j].at
			}
			return rows[i].ord < rows[j].ord
		})
		var raftTrace, kitTrace strings.Builder
		for _, r := range rows {
			raftTrace.WriteString(r.line + "\n")
			kitTrace.WriteString(r.kit + "\n")
		}
		for _, np := range []bool{false, true} {
			NoPrune = np
			a := Check([]byte(raftTrace.String()), 3)
			b := CheckKit([]byte(kitTrace.String()), KitConfig{})
			NoPrune = false
			if len(b.Warnings) != 0 {
				t.Fatalf("iter %d: warnings %q\n%s", iter, b.Warnings, kitTrace.String())
			}
			if a.Linearizable != b.Linearizable && !(b.KVOps == 0 && a.Linearizable == porcupine.Ok) {
				t.Fatalf("iter %d noprune=%v: raft path says %v, kit path says %v\nraft trace:\n%s\nkit trace:\n%s", iter, np, a.Linearizable, b.Linearizable, raftTrace.String(), kitTrace.String())
			}
			if np {
				continue
			}
			if b.Linearizable == porcupine.Illegal {
				agreeIllegal++
			} else {
				agreeOK++
			}
		}
	}
	if agreeIllegal < 20 || agreeOK < 20 {
		t.Fatalf("the random histories are too one-sided to compare anything: %d illegal, %d ok", agreeIllegal, agreeOK)
	}
}
