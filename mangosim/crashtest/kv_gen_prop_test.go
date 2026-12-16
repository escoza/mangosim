package crashtest

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// refTriple is one operation's three draws from a client's stream, in
// kvGenerate's order: the kind draw, the key draw, the size draw.
type refTriple struct {
	w    int    // the kind draw, below the mix's total weight
	key  uint32 // the key draw
	size int    // the size draw
}

// genOpEqual compares two operations: the fields the reference builds, and
// the batch's writes, which the reference builds none of.
func genOpEqual(a, b kvGenOp) bool {
	batch := func(x, y kvGenOp) bool { return x.kind == y.kind && x.key == y.key && x.size == y.size }
	return a.kind == b.kind && a.key == b.key && a.size == b.size &&
		len(a.batch) == len(b.batch) && slices.EqualFunc(a.batch, b.batch, batch)
}

// refStats counts the shapes a reference run takes, one per mutant of the
// forced Put it guards: forced (K1), forcedDistinct (K2), laterPut (K3) and
// midPut (K4).
type refStats struct {
	forced         int // no triple is a Put
	forcedDistinct int // no triple is a Put and the last triple's key or size differs from the first's
	laterPut       int // operation 0 is not a Put and a later one is
	midPut         int // neither operation 0 nor the last is a Put and one between is
}

// refKVGenerate is kvGenerate rebuilt in separate phases, so a bug in the
// loop's first/wrote bookkeeping cannot appear in both: draw the triples,
// map each to an operation, force operation 0 when no triple is a Put, and
// append the final Sync.
func refKVGenerate(c kvConfig) (ops []kvGenOp, st refStats) {
	r := rand.New(rand.NewPCG(c.seed, kvClientStream))
	total := 0
	for _, m := range kvMix {
		if m.kind != opSync || c.sync {
			total += m.weight
		}
	}
	triples := make([]refTriple, c.ops)
	for i := range triples {
		triples[i] = refTriple{
			w:    r.IntN(total),
			key:  uint32(r.IntN(c.keys)),
			size: kvMinValue + r.IntN(c.maxValue-kvMinValue+1),
		}
	}
	ops = make([]kvGenOp, len(triples))
	for i, tr := range triples {
		g := kvGenOp{key: tr.key}
		w := tr.w
		for _, m := range kvMix {
			if w < m.weight {
				g.kind = m.kind
				break
			}
			w -= m.weight
		}
		switch g.kind {
		case opPut:
			g.size = tr.size
		case opSync:
			g.key = 0
		}
		ops[i] = g
	}
	last := len(ops) - 1
	if ops[0].kind != opPut && slices.ContainsFunc(ops[1:], func(g kvGenOp) bool { return g.kind == opPut }) {
		st.laterPut++
	}
	if last > 0 && ops[0].kind != opPut && ops[last].kind != opPut &&
		slices.ContainsFunc(ops[1:last], func(g kvGenOp) bool { return g.kind == opPut }) {
		st.midPut++
	}
	if !slices.ContainsFunc(ops, func(g kvGenOp) bool { return g.kind == opPut }) {
		st.forced++
		if triples[last].key != triples[0].key || triples[last].size != triples[0].size {
			st.forcedDistinct++
		}
		ops[0] = kvGenOp{kind: opPut, key: triples[0].key, size: triples[0].size}
	}
	if c.sync {
		ops = append(ops, kvGenOp{kind: opSync})
	}
	return ops, st
}

// TestKVGeneratorMatchesReference: kvGenerate equals a reference that draws
// the same numbers but builds the list in separate phases, over 2 to 6
// operations, with and without Sync, 1 and 4 keys, seeds 1 to 500. The four
// counters fail the test when the seeds stop exercising a shape, so it
// cannot pass while proving nothing. The reference kills four mutants of the
// forced Put: forcing the last operation instead of the first (forced), a
// first operation taken from the last draw (forcedDistinct), and wrote set
// only at the first (laterPut) or only at the last operation (midPut).
func TestKVGeneratorMatchesReference(t *testing.T) {
	sums := kvGenRefSums(t, 500)
	if sums.forced == 0 || sums.forcedDistinct == 0 || sums.laterPut == 0 || sums.midPut == 0 {
		sums = kvGenRefSums(t, 5000)
	}
	for _, c := range []struct {
		name string
		n    int
	}{{"forced", sums.forced}, {"forcedDistinct", sums.forcedDistinct}, {"laterPut", sums.laterPut}, {"midPut", sums.midPut}} {
		if c.n == 0 {
			t.Fatalf("seeds 1..5000 left %s at 0: no run exercises that shape (sums %+v)", c.name, sums)
		}
	}
}

// kvGenRefSums compares kvGenerate with refKVGenerate over seeds 1..seedMax
// and returns the summed counters.
func kvGenRefSums(t *testing.T, seedMax int) (sums refStats) {
	t.Helper()
	for _, sync := range []bool{false, true} {
		for ops := 2; ops <= 6; ops++ {
			for _, keys := range []int{1, 4} {
				for seed := uint64(1); seed <= uint64(seedMax); seed++ {
					c := kvConfig{seed: seed, ops: ops, keys: keys, maxValue: 64, sync: sync}
					got := kvGenerate(c, 0)
					want, st := refKVGenerate(c)
					sums.forced += st.forced
					sums.forcedDistinct += st.forcedDistinct
					sums.laterPut += st.laterPut
					sums.midPut += st.midPut
					if !slices.EqualFunc(got, want, genOpEqual) {
						t.Errorf("sync=%v ops=%d keys=%d seed=%d: kvGenerate %v, reference %v", sync, ops, keys, seed, got, want)
					}
				}
			}
		}
	}
	return sums
}
