package checker

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
)

const linPending = int64(1) << 50 // Return of an indeterminate write

// bruteLin decides linearizability of a KV history by exhaustive search over
// the whole history (no partition, no pruning): some order of all ops that
// respects real time (op o may go next unless another remaining op returned
// strictly before o's call; equal timestamps are concurrent, as in
// porcupine) and in which every get returns the last put's value ("" at
// first).
func bruteLin(h []porcupine.Operation) bool {
	keyIdx := map[string]int{}
	for _, o := range h {
		if _, ok := keyIdx[o.Input.(kvIn).key]; !ok {
			keyIdx[o.Input.(kvIn).key] = len(keyIdx)
		}
	}
	seen := map[string]bool{} // mask+state already shown to fail
	var rec func(mask uint64, st []string) bool
	rec = func(mask uint64, st []string) bool {
		if mask == 1<<len(h)-1 {
			return true
		}
		memo := fmt.Sprint(mask, st)
		if seen[memo] {
			return false
		}
		for i, o := range h {
			if mask&(1<<i) != 0 {
				continue
			}
			minimal := true
			for j, p := range h {
				if j != i && mask&(1<<j) == 0 && p.Return < o.Call {
					minimal = false
					break
				}
			}
			if !minimal {
				continue
			}
			in := o.Input.(kvIn)
			k := keyIdx[in.key]
			if in.put {
				next := append([]string(nil), st...)
				next[k] = in.val
				if rec(mask|1<<i, next) {
					return true
				}
			} else if o.Output.(string) == st[k] && rec(mask|1<<i, st) {
				return true
			}
		}
		seen[memo] = true
		return false
	}
	return rec(0, make([]string, len(keyIdx)))
}

// genRandom is a random small history: sequential clients, shared
// timestamps, unique, repeated and "" write values, pending writes, reads of
// written, initial or never-written values.
func genRandom(r *rand.Rand) []porcupine.Operation {
	var h []porcupine.Operation
	vals := map[string][]string{}
	for c := 0; c < 1+r.IntN(4) && len(h) < 9; c++ {
		at := int64(r.IntN(3))
		for k := 0; k < 1+r.IntN(3) && len(h) < 9; k++ {
			call := at + int64(r.IntN(3))
			ret := call + int64(r.IntN(4))
			key := fmt.Sprint("k", r.IntN(3))
			if r.IntN(2) == 0 {
				v := fmt.Sprintf("%d.%d", c, k)
				switch r.IntN(6) {
				case 0:
					v = ""
				case 1:
					v = fmt.Sprint("r", r.IntN(2))
				}
				vals[key] = append(vals[key], v)
				o := porcupine.Operation{ClientId: c, Input: kvIn{true, key, v}, Call: call, Return: ret}
				if r.IntN(3) == 0 {
					o.Return = linPending
					h = append(h, o)
					break
				}
				h = append(h, o)
			} else {
				h = append(h, porcupine.Operation{ClientId: c, Input: kvIn{false, key, ""}, Call: call, Return: ret})
			}
			at = ret
		}
	}
	for i := range h {
		in := h[i].Input.(kvIn)
		if in.put {
			continue
		}
		cand := append([]string{"", "zz"}, vals[in.key]...)
		h[i].Output = cand[r.IntN(len(cand))]
	}
	return h
}

// genLinearizable is a history built around a sequential run (op i takes
// effect at time 10i), so it is linearizable, with overlapping intervals;
// with bad set, one read then returns another value of its key, which mostly
// makes it a known-bad history (stale or future read).
func genLinearizable(r *rand.Rand, bad bool) []porcupine.Operation {
	n := 2 + r.IntN(8)
	st := map[string]string{}
	vals := map[string][]string{}
	var h []porcupine.Operation
	for i := 0; i < n; i++ {
		at := int64(10 * (i + 1))
		key := fmt.Sprint("k", r.IntN(2))
		o := porcupine.Operation{ClientId: i, Call: at - int64(r.IntN(15)), Return: at + int64(r.IntN(15))}
		if r.IntN(2) == 0 {
			v := fmt.Sprint("v", i)
			st[key] = v
			vals[key] = append(vals[key], v)
			o.Input = kvIn{true, key, v}
			if r.IntN(4) == 0 {
				o.Return = linPending
			}
		} else {
			o.Input, o.Output = kvIn{false, key, ""}, st[key]
		}
		h = append(h, o)
	}
	if bad {
		var reads []int
		for i, o := range h {
			if !o.Input.(kvIn).put {
				reads = append(reads, i)
			}
		}
		if len(reads) > 0 {
			i := reads[r.IntN(len(reads))]
			key := h[i].Input.(kvIn).key
			var other []string
			for _, v := range append([]string{""}, vals[key]...) {
				if v != h[i].Output {
					other = append(other, v)
				}
			}
			if len(other) > 0 {
				h[i].Output = other[r.IntN(len(other))]
			}
		}
	}
	return h
}

// wholeModel is the KV store as one porcupine state (a map of all keys,
// encoded as a string), so porcupine searches the whole history at once,
// without partitioning.
var wholeModel = porcupine.Model{
	Init: func() any { return "" },
	Step: func(state, input, output any) (bool, any) {
		m := map[string]string{}
		for _, kv := range strings.Split(state.(string), "\x00") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				m[k] = v
			}
		}
		in := input.(kvIn)
		if !in.put {
			return output.(string) == m[in.key], state
		}
		m[in.key] = in.val
		var parts []string
		for k, v := range m {
			parts = append(parts, k+"="+v)
		}
		sort.Strings(parts)
		return true, strings.Join(parts, "\x00")
	},
	Equal: func(a, b any) bool { return a == b },
}

// byKey is the sub-history of each key.
func byKey(h []porcupine.Operation) map[string][]porcupine.Operation {
	m := map[string][]porcupine.Operation{}
	for _, o := range h {
		k := o.Input.(kvIn).key
		m[k] = append(m[k], o)
	}
	return m
}

// TestLinDifferential: on thousands of small generated histories (random
// ones, linearizable-by-construction ones and their one-read corruptions)
// the checker's path (Prune, then checkLin per key) agrees with a
// brute-force search of the whole unpartitioned, unpruned history, with
// porcupine's own check of the whole history (no partition) and with
// porcupine's partitioned check. Its Illegal keys are exactly the keys whose
// sub-history the brute force rejects (Prune drops whole keys only when no
// read observes them, so that is the same set). Both verdicts occur often.
func TestLinDifferential(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	counts := map[porcupine.CheckResult]int{}
	for iter := 0; iter < 6000; iter++ {
		var h []porcupine.Operation
		switch iter % 3 {
		case 0:
			h = genRandom(r)
		case 1:
			h = genLinearizable(r, false)
		default:
			h = genLinearizable(r, true)
		}
		want := porcupine.Illegal
		if bruteLin(h) {
			want = porcupine.Ok
		}
		if iter%3 == 1 && want != porcupine.Ok {
			t.Fatalf("iter %d: a linearizable-by-construction history is rejected by the brute force: %v", iter, h)
		}
		whole := porcupine.Illegal
		if porcupine.CheckOperations(wholeModel, h) {
			whole = porcupine.Ok
		}
		part := porcupine.CheckOperationsTimeout(kvModel, h, 0)
		pruned := Prune(h, linPending)
		got := checkLin(pruned, 0)
		if got.Result != want || whole != want || part != want {
			t.Fatalf("iter %d: brute=%v porcupine(whole)=%v porcupine(partitioned)=%v checkLin=%v (%+v)\nhistory %v", iter, want, whole, part, got.Result, got, h)
		}
		var wantIllegal []string
		for k, sub := range byKey(h) {
			if !bruteLin(sub) {
				wantIllegal = append(wantIllegal, k)
			}
		}
		sort.Strings(wantIllegal)
		if !reflect.DeepEqual(got.Illegal, wantIllegal) || len(got.Unknown) != 0 || got.Keys != len(byKey(pruned)) {
			t.Fatalf("iter %d: checkLin %+v, want Illegal keys %v and no Unknown\nhistory %v", iter, got, wantIllegal, h)
		}
		counts[want]++
	}
	t.Logf("verdicts %v", counts)
	if counts[porcupine.Ok] < 1500 || counts[porcupine.Illegal] < 1500 {
		t.Fatalf("generator too one-sided: %v", counts)
	}
}

// noise is a linearizable history on keys other than x: sequential writes
// and reads on n0..n4, many concurrent with each other and with x's ops.
func noise() []porcupine.Operation {
	var h []porcupine.Operation
	for i := 0; i < 5; i++ {
		k, v := fmt.Sprint("n", i), fmt.Sprint("w", i)
		h = append(h,
			porcupine.Operation{ClientId: 10 + i, Input: kvIn{true, k, v}, Call: 0, Return: 100},
			porcupine.Operation{ClientId: 20 + i, Input: kvIn{false, k, ""}, Output: v, Call: 101, Return: 200},
			porcupine.Operation{ClientId: 30 + i, Input: kvIn{true, k, v + "'"}, Call: 50, Return: linPending})
	}
	return h
}

// TestLinPartitionCatchesWithinKey: a violation that only shows across
// several ops of one key (by different clients, interleaved with ops on
// other keys) is still caught when the history is checked per key, and only
// that key is Illegal.
func TestLinPartitionCatchesWithinKey(t *testing.T) {
	put := func(c int, v string, call, ret int64) porcupine.Operation {
		return porcupine.Operation{ClientId: c, Input: kvIn{true, "x", v}, Call: call, Return: ret}
	}
	get := func(c int, v string, call, ret int64) porcupine.Operation {
		return porcupine.Operation{ClientId: c, Input: kvIn{false, "x", ""}, Output: v, Call: call, Return: ret}
	}
	cases := map[string][]porcupine.Operation{
		// three clients: x=1 then x=2 complete, a later read sees 1
		"stale read": {put(1, "1", 10, 20), put(2, "2", 30, 40), get(3, "1", 50, 60)},
		// one slow write; a read sees it, a later read sees the old value
		"new then old": {put(1, "1", 10, 190), get(2, "1", 20, 30), get(3, "", 40, 50)},
		// two concurrent writes seen in opposite orders by two sequential readers
		"order flip": {put(1, "a", 10, 100), put(2, "b", 10, 100), get(3, "a", 110, 120), get(3, "b", 130, 140), get(4, "b", 110, 115), get(4, "a", 150, 160)},
		// an indeterminate write is seen, then lost after a newer acked write... and seen again
		"pending resurrected": {put(1, "p", 10, linPending), get(2, "p", 20, 30), put(3, "q", 40, 50), get(2, "p", 60, 70)},
	}
	for name, x := range cases {
		h := append(noise(), x...)
		r := rand.New(rand.NewPCG(3, uint64(len(name))))
		r.Shuffle(len(h), func(i, j int) { h[i], h[j] = h[j], h[i] })
		if bruteLin(x) {
			t.Fatalf("%s: the brute force accepts the x history", name)
		}
		for _, pruned := range []bool{false, true} {
			hh := h
			if pruned {
				hh = Prune(h, linPending)
			}
			got := checkLin(hh, 0)
			if got.Result != porcupine.Illegal || !reflect.DeepEqual(got.Illegal, []string{"x"}) || len(got.Unknown) != 0 || got.Keys != 6 {
				t.Errorf("%s (pruned=%v): %+v, want only x Illegal of 6 keys", name, pruned, got)
			}
		}
	}
}

// TestLinCombine: Illegal wins over Unknown, Unknown over Ok, and any
// verdict that is neither Ok nor Illegal counts as Unknown, never as a pass.
func TestLinCombine(t *testing.T) {
	U, I, O := porcupine.Unknown, porcupine.Illegal, porcupine.Ok
	for _, c := range []struct {
		res     []porcupine.CheckResult
		want    porcupine.CheckResult
		illegal []string
		unknown []string
	}{
		{nil, O, nil, nil},
		{[]porcupine.CheckResult{O, O, O}, O, nil, nil},
		{[]porcupine.CheckResult{O, U, O}, U, nil, []string{"b"}},
		{[]porcupine.CheckResult{U, I, O}, I, []string{"b"}, []string{"a"}},
		{[]porcupine.CheckResult{I, O, I}, I, []string{"a", "c"}, nil},
		{[]porcupine.CheckResult{O, "Weird", O}, U, nil, []string{"b"}},
	} {
		keys := []string{"a", "b", "c"}[:len(c.res)]
		l := linCombine(keys, c.res)
		if l.Result != c.want || !reflect.DeepEqual(l.Illegal, c.illegal) || !reflect.DeepEqual(l.Unknown, c.unknown) || l.Keys != len(keys) {
			t.Errorf("%v: got %+v, want %v illegal %v unknown %v", c.res, l, c.want, c.illegal, c.unknown)
		}
	}
}

// forceUnknown makes linCheckKey answer Unknown for the keys named (and run
// porcupine for the rest) until the returned func restores it.
func forceUnknown(keys ...string) func() {
	old := linCheckKey
	linCheckKey = func(h []porcupine.Operation, timeout time.Duration) porcupine.CheckResult {
		for _, k := range keys {
			if len(h) > 0 && h[0].Input.(kvIn).key == k {
				return porcupine.Unknown
			}
		}
		return old(h, timeout)
	}
	return func() { linCheckKey = old }
}

// TestLinUnknownIsNeutral: a key porcupine cannot decide makes the raft
// report inconclusive: no violation, but lin=Unknown, a warning and an
// Inconclusive reason naming the key, and lin_unknown in the summary. It
// never hides an Illegal key: then the run violates and the Unknown key is
// still listed.
func TestLinUnknownIsNeutral(t *testing.T) {
	defer forceUnknown("k0")()
	r := check(t, base()...)
	if !r.OK() || r.Linearizable != porcupine.Unknown || !reflect.DeepEqual(r.Lin.Unknown, []string{"k0"}) {
		t.Fatalf("forced Unknown: %s %+v", r.Summary(), r.Lin)
	}
	if inc := r.Inconclusive(); len(inc) != 1 || !strings.HasPrefix(inc[0], "linearizability check timed out on 1/1 keys: k0") {
		t.Fatalf("Unknown is not inconclusive: %q", inc)
	}
	if !strings.Contains(r.Summary(), "lin=Unknown lin_unknown=1/1") {
		t.Fatalf("summary hides the Unknown key: %s", r.Summary())
	}
	if !hasPrefix(r.Warnings, "linearizability check timed out on 1/1 keys: k0") {
		t.Fatalf("warnings %q", r.Warnings)
	}

	// k1 has a stale read; k0 stays Unknown
	h1 := CmdHash("k1", "0.5")
	r = check(t, append(base(),
		line(1.3, "n3.0", "H inv 3 1 put k1 0.5 n0"),
		line(1.31, "n0.0", "APPEND 6 2 0 "+h1),
		line(1.31, "n1.0", "APPEND 6 2 0 "+h1),
		line(1.32, "n0.0", "APPLY 6 2 "+h1),
		line(1.32, "n1.0", "APPLY 6 2 "+h1),
		line(1.33, "n3.0", "H ok 3 6"),
		line(1.4, "n3.0", "H inv 4 2 get k1 barrier n1"),
		line(1.5, "n3.0", "H ok 4 6 -"),
	)...)
	if r.OK() || r.Linearizable != porcupine.Illegal || !reflect.DeepEqual(r.Lin.Illegal, []string{"k1"}) || !reflect.DeepEqual(r.Lin.Unknown, []string{"k0"}) {
		t.Fatalf("Illegal k1 with Unknown k0: %s %+v", r.Summary(), r.Lin)
	}
	if !strings.Contains(r.Summary(), "lin=Illegal lin_unknown=1/2") || len(r.Inconclusive()) != 1 {
		t.Fatalf("summary %s inconclusive %q", r.Summary(), r.Inconclusive())
	}
	if !hasPrefix(Texts(r.Violations), "linearizability: history of") {
		t.Fatalf("violations %q", Texts(r.Violations))
	}
}

// TestLinUnknownKitIsNeutral: the same for the kit's kv.* history.
func TestLinUnknownKitIsNeutral(t *testing.T) {
	defer forceUnknown("a")()
	var x tr
	x.ev(1*ms, 1, "kv.inv", "id", "p", "op", "put", "key", "a", "val", "1").ev(2*ms, 1, "kv.ok", "id", "p")
	x.ev(3*ms, 1, "kv.inv", "id", "q", "op", "put", "key", "b", "val", "1").ev(4*ms, 1, "kv.ok", "id", "q")
	x.ev(5*ms, 2, "kv.inv", "id", "g", "op", "get", "key", "b").ev(6*ms, 2, "kv.ok", "id", "g", "val", "1")
	r := x.kit(KitConfig{})
	if r.Linearizable != porcupine.Unknown {
		t.Fatalf("forced Unknown key a: kit says %v", r.Linearizable)
	}
	wantViol(t, r)
	wantWarn(t, r, "kv linearizability: inconclusive, porcupine did not decide 1/2 keys (a)")
}

// TestLinUnknownKitKeepsIllegal: on the kit kv.* path, a forced-Unknown key
// next to an Illegal one (a read of a value nobody wrote) still reports the
// linearizability violation, and the Unknown key still warns (review 367).
func TestLinUnknownKitKeepsIllegal(t *testing.T) {
	defer forceUnknown("a")()
	var x tr
	x.ev(1*ms, 1, "kv.inv", "id", "p", "op", "put", "key", "a", "val", "1").ev(2*ms, 1, "kv.ok", "id", "p")
	x.ev(3*ms, 1, "kv.inv", "id", "q", "op", "put", "key", "c", "val", "1").ev(4*ms, 1, "kv.ok", "id", "q")
	x.ev(5*ms, 2, "kv.inv", "id", "g", "op", "get", "key", "c").ev(6*ms, 2, "kv.ok", "id", "g", "val", "2")
	r := x.kit(KitConfig{})
	if r.Linearizable != porcupine.Illegal {
		t.Fatalf("Illegal key c next to forced Unknown key a: kit says %v", r.Linearizable)
	}
	if !hasPrefix(Texts(r.Violations), "kv linearizability:") {
		t.Fatalf("Illegal key c hidden by Unknown key a: violations %q", Texts(r.Violations))
	}
	wantWarn(t, r, "kv linearizability: inconclusive, porcupine did not decide 1/2 keys (a)")
}

// TestLinRealTimeoutKeepsIllegal: with real porcupine and a short budget, a
// key too hard to decide (40 concurrent puts and a read of a value nobody
// wrote) is Unknown, and a cheap Illegal key next to it is still Illegal.
func TestLinRealTimeoutKeepsIllegal(t *testing.T) {
	var h []porcupine.Operation
	for i := 0; i < 40; i++ {
		h = append(h, porcupine.Operation{ClientId: i, Input: kvIn{true, "hard", fmt.Sprint("v", i)}, Call: 1, Return: 6})
	}
	h = append(h,
		porcupine.Operation{ClientId: 50, Input: kvIn{false, "hard", ""}, Output: "v3", Call: 2, Return: 3},
		porcupine.Operation{ClientId: 50, Input: kvIn{false, "hard", ""}, Output: "v7", Call: 4, Return: 5},
		porcupine.Operation{ClientId: 50, Input: kvIn{false, "hard", ""}, Output: "nope", Call: 7, Return: 8},
		porcupine.Operation{ClientId: 60, Input: kvIn{true, "x", "1"}, Call: 1, Return: 2},
		porcupine.Operation{ClientId: 61, Input: kvIn{false, "x", ""}, Output: "", Call: 3, Return: 4})
	got := checkLin(h, 50*time.Millisecond)
	if !reflect.DeepEqual(got.Illegal, []string{"x"}) || got.Result != porcupine.Illegal {
		t.Fatalf("Illegal x lost next to a hard key: %+v", got)
	}
	if len(got.Unknown) == 0 {
		t.Skipf("porcupine decided the hard key within the budget: %+v", got)
	}
	if !reflect.DeepEqual(got.Unknown, []string{"hard"}) {
		t.Fatalf("unknown keys %v, want [hard]", got.Unknown)
	}
}

func hasPrefix(list []string, p string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
