package checker

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// lostModel is one generated trace for the committed-entry-lost property:
// the APPLY per index and each node's dump blocks in trace order.
type lostModel struct {
	applies map[uint64]logEnt // index -> the one APPLY there (typ unused)
	blocks  [][]lostBlock     // node -> its blocks, oldest first
}

// lostBlock is one generated dump block: its commit and its log from
// index 1 to len(log).
type lostBlock struct {
	commit uint64   // the block's commit
	log    []logEnt // the entry at index i+1
}

var lostHashes = []string{"aaaa", "bbbb", "cccc"}

// genLost draws a model: up to 6 indices, each applied with probability
// 4/5, and 0 to 4 blocks per node for 3 nodes, each with its own commit
// (0 to its last index) and entries of terms 1-3, mostly command entries.
func genLost(r *rand.Rand) lostModel {
	ent := func() logEnt {
		typ := "0"
		if r.IntN(6) == 0 {
			typ = "1"
		}
		return logEnt{term: 1 + r.Uint64N(3), typ: typ, hash: lostHashes[r.IntN(len(lostHashes))]}
	}
	m := lostModel{applies: map[uint64]logEnt{}, blocks: make([][]lostBlock, 3)}
	for i := uint64(1); i <= 6; i++ {
		if r.IntN(5) != 0 {
			m.applies[i] = ent()
		}
	}
	for n := range m.blocks {
		for k := r.IntN(5); k > 0; k-- {
			last := 1 + r.IntN(6)
			b := lostBlock{commit: r.Uint64N(uint64(last) + 1)}
			for i := 0; i < last; i++ {
				b.log = append(b.log, ent())
			}
			m.blocks[n] = append(m.blocks[n], b)
		}
	}
	return m
}

// trace prints m as guest lines: the APPLYs, then each node's blocks
// (block k at 10+10k s, so trace order is block order).
func (m lostModel) trace() []string {
	var ls []string
	idxs := make([]uint64, 0, len(m.applies))
	for i := range m.applies {
		idxs = append(idxs, i)
	}
	slices.Sort(idxs)
	for _, i := range idxs {
		a := m.applies[i]
		ls = append(ls, line(1+float64(i)/100, "n0.0", fmt.Sprintf("APPLY %d %d %s", i, a.term, a.hash)))
	}
	for n, bs := range m.blocks {
		who := fmt.Sprintf("n%d.0", n)
		for k, b := range bs {
			var logs []string
			for i, e := range b.log {
				logs = append(logs, fmt.Sprintf("LOG %d %d %s %s", i+1, e.term, e.typ, e.hash))
			}
			d := fmt.Sprintf("DUMP first=1 last=%d commit=%d applied=%d snap=0 term=3 state=Follower", len(b.log), b.commit, b.commit)
			ls = append(ls, dumpBlock(float64(10+10*k), who, d, true, logs...)...)
		}
	}
	return ls
}

// want is the reference: node by node, latest block first, index by index,
// each block judged by its own commit alone, each (index, entry) once per
// node.
func (m lostModel) want() []string {
	var out []string
	for n, bs := range m.blocks {
		seen := map[string]bool{}
		for k := len(bs) - 1; k >= 0; k-- {
			b := bs[k]
			for i, e := range b.log {
				idx := uint64(i + 1)
				a, ok := m.applies[idx]
				if !ok || idx > b.commit || (e.typ == "0" && e.term == a.term && e.hash == a.hash) {
					continue
				}
				key := fmt.Sprint(idx, e)
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, fmt.Sprintf("committed entry lost: n%d log has (t%d,%s) at committed index %d, applied was (t%d,%s)", n, e.term, e.hash, idx, a.term, a.hash))
			}
		}
	}
	return out
}

// TestCommittedLostMatchesPerBlockReference (SPEC.md invariant 23; #513
// review round 6 B3): on random traces with several blocks per node,
// permuted commits and entries, the checker's "committed entry lost"
// list is exactly the reference's, in order. A judgment that takes the
// commit of another block (the latest, the largest or the oldest) or
// dedupes on the index alone differs on some draw. The draws are fixed,
// so the run does not depend on -shuffle or -count.
func TestCommittedLostMatchesPerBlockReference(t *testing.T) {
	r := rand.New(rand.NewPCG(513, 6))
	const cases = 3000
	nonEmpty, multi := 0, 0
	for c := 0; c < cases; c++ {
		m := genLost(r)
		ls := m.trace()
		rep := check(t, ls...)
		if len(rep.Unreadable) != 0 {
			t.Fatalf("case %d: the generated trace refuses lines: %q\n%s", c, rep.Unreadable, strings.Join(ls, "\n"))
		}
		var got []string
		for _, v := range rep.Violations {
			if s := amTagRe.ReplaceAllString(v.Text(), ""); strings.HasPrefix(s, "committed entry lost") {
				got = append(got, s)
			}
		}
		want := m.want()
		if !slices.Equal(got, want) {
			t.Fatalf("case %d: committed entry lost %q, want %q\n%s", c, got, want, strings.Join(ls, "\n"))
		}
		if len(want) > 0 {
			nonEmpty++
		}
		for _, bs := range m.blocks {
			cs := map[uint64]bool{}
			for _, b := range bs {
				cs[b.commit] = true
			}
			if len(cs) > 1 {
				multi++
				break
			}
		}
	}
	// The property is not vacuous: losses are reported, and nodes with
	// blocks of different commits are drawn.
	if nonEmpty < cases/4 || multi < cases/4 {
		t.Fatalf("%d of %d cases with a loss, %d with a node whose blocks differ in commit: want each at least %d", nonEmpty, cases, multi, cases/4)
	}
}
