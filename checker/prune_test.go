package checker

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/anishathalye/porcupine"
)

// TestPruneSameVerdict is a differential test: on thousands of small random
// KV histories (sequential clients, shared timestamps, write values that are
// unique, repeated or "" (the initial value), pending writes with
// Return=+inf, reads that return written, unwritten or initial values) the
// pruned history has exactly the verdict of the original.
func TestPruneSameVerdict(t *testing.T) {
	const pending = int64(1) << 50
	r := rand.New(rand.NewPCG(1, 2))
	counts := map[porcupine.CheckResult]int{}
	pruned := 0
	for iter := 0; iter < 20000; iter++ { // the old rule 2 bug on "" first shows at iter 4541
		var h []porcupine.Operation
		var vals []string
		clients := 1 + r.IntN(4)
		for c := 0; c < clients; c++ {
			at := int64(r.IntN(3))
			for k := 0; k < 1+r.IntN(4); k++ {
				call := at + int64(r.IntN(3))
				ret := call + int64(r.IntN(4))
				key := fmt.Sprint("k", r.IntN(2))
				if r.IntN(2) == 0 {
					v := fmt.Sprintf("%d.%d", c, k)
					switch r.IntN(6) {
					case 0:
						v = "" // equals the model's initial value
					case 1:
						v = fmt.Sprint("r", r.IntN(2)) // repeated across writes
					}
					vals = append(vals, key+"="+v)
					o := porcupine.Operation{ClientId: c, Input: kvIn{true, key, v}, Call: call, Return: ret}
					if r.IntN(3) == 0 {
						o.Return = pending
						h = append(h, o)
						break // an indeterminate op ends this client process
					}
					h = append(h, o)
				} else {
					h = append(h, porcupine.Operation{ClientId: c, Input: kvIn{false, key, ""}, Call: call, Return: ret})
				}
				at = ret
			}
		}
		// fill read outputs: a random written value of the key, or "" or garbage
		for i := range h {
			in := h[i].Input.(kvIn)
			if in.put {
				continue
			}
			var cand []string
			for _, kv := range vals {
				if len(kv) > len(in.key) && kv[:len(in.key)+1] == in.key+"=" {
					cand = append(cand, kv[len(in.key)+1:])
				}
			}
			switch x := r.IntN(10); {
			case x == 0:
				h[i].Output = ""
			case x == 1:
				h[i].Output = "never"
			case len(cand) > 0:
				h[i].Output = cand[r.IntN(len(cand))]
			default:
				h[i].Output = ""
			}
		}
		want := porcupine.CheckOperationsTimeout(kvModel, h, 0)
		p := Prune(h, pending)
		if len(p) != len(h) {
			pruned++
		}
		got := porcupine.CheckOperationsTimeout(kvModel, p, 0)
		if got != want {
			t.Fatalf("iter %d: verdict %v after prune, %v before\nbefore: %+v\nafter:  %+v", iter, got, want, h, p)
		}
		counts[want]++
	}
	t.Logf("verdicts %v; histories with a dropped op: %d", counts, pruned)
	if counts[porcupine.Ok] < 200 || counts[porcupine.Illegal] < 200 {
		t.Fatalf("generator is too one-sided: %v", counts)
	}
}

// TestPruneInitialValue: a pending write of "" must not be tightened by a read
// of "", which the initial state explains. Unpruned this history is Ok (the
// pending put(k,"") linearizes after put(k,"x")); tightening its Return to 2
// would make the last read Illegal.
func TestPruneInitialValue(t *testing.T) {
	const pending = int64(1) << 50
	h := []porcupine.Operation{
		{ClientId: 0, Input: kvIn{true, "k", ""}, Call: 0, Return: pending},
		{ClientId: 1, Input: kvIn{false, "k", ""}, Output: "", Call: 1, Return: 2},
		{ClientId: 1, Input: kvIn{true, "k", "x"}, Call: 3, Return: 4},
		{ClientId: 1, Input: kvIn{false, "k", ""}, Output: "", Call: 5, Return: 6},
	}
	if got := porcupine.CheckOperationsTimeout(kvModel, h, 0); got != porcupine.Ok {
		t.Fatalf("unpruned verdict %v, want Ok", got)
	}
	p := Prune(h, pending)
	if got := porcupine.CheckOperationsTimeout(kvModel, p, 0); got != porcupine.Ok {
		t.Fatalf("pruned verdict %v, want Ok\npruned: %+v", got, p)
	}
}
