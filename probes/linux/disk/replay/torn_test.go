package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

func TestTornWindow(t *testing.T) {
	F := uint64(fFlush)
	es := []entry{
		wr(1, 'a', 0), {flags: F}, mark("setup"), // 0 1 2
		mark("n0"), wr(2, 'b', 0), wr(3, 'c', 0), // 3 4 5
		{flags: F}, wr(4, 'd', 0), mark("n1"), // 6 7 8
		wr(5, 'e', 0), mark("dm-log-writes-end"), // 9 10
	}
	for _, c := range []struct {
		name         string
		mark, lo, hi int
	}{
		{"window ends at the next flush", 3, 4, 6},
		{"mark right before a flush has an empty window", 5, 6, 6},
		{"no flush after the mark: window runs to the log end", 8, 9, 11},
		{"setup mark", 2, 3, 6},
	} {
		lo, hi := tornWindow(es, c.mark)
		if lo != c.lo || hi != c.hi {
			t.Errorf("%s: tornWindow(%d) = [%d,%d), want [%d,%d)", c.name, c.mark, lo, hi, c.lo, c.hi)
		}
	}
	for _, bad := range []int{-1, len(es)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("tornWindow(%d) accepted a mark outside the log", bad)
				}
			}()
			tornWindow(es, bad)
		}()
	}
}

func TestTornMembers(t *testing.T) {
	F, U, D := uint64(fFlush), uint64(fFUA), uint64(fDiscard)
	es := []entry{wr(1, 'a', 0), wr(2, 'b', U), {flags: F}, {sector: 9, flags: D}, mark("x"), wr(3, 'c', 0)}
	if got := tornMembers(es, 0, len(es)); fmt.Sprint(got) != "[0 5]" {
		t.Errorf("tornMembers = %v, want only the plain writes [0 5]", got)
	}
	// each excluded flag excludes on its own, whatever the entry carries as payload
	for _, fl := range []uint64{F, U, D, uint64(fMark)} {
		if g := tornMembers([]entry{wr(1, 'a', fl)}, 0, 1); len(g) != 0 {
			t.Errorf("flags %#x with data: members %v, want none", fl, g)
		}
	}
	// walk bounds: the first and the last plain write of a window are members
	if g := tornMembers(es, 0, 1); fmt.Sprint(g) != "[0]" {
		t.Errorf("window [0,1): %v, want [0]", g)
	}
	if g := tornMembers(es, 5, 6); fmt.Sprint(g) != "[5]" {
		t.Errorf("window [5,6): %v, want [5]", g)
	}
	if g := tornMembers(es, 1, 5); len(g) != 0 {
		t.Errorf("window [1,5): %v, want none (FUA, flush, discard, mark)", g)
	}
}

func subsetKeys(ss [][]bool) []string {
	var o []string
	for _, s := range ss {
		o = append(o, maskString(s))
	}
	return o
}

func TestSubsets(t *testing.T) {
	if g := fmt.Sprint(subsetKeys(subsets(0, 1))); g != "[0]" {
		t.Errorf("subsets(0) = %s, want just the empty set", g)
	}
	if g := fmt.Sprint(subsetKeys(subsets(2, 1))); g != "[00 01 10 11]" {
		t.Errorf("subsets(2) = %s, want all four, empty first", g)
	}
	for n := 0; n <= subsetsAll; n++ {
		ss := subsets(n, 7)
		if len(ss) != 1<<n {
			t.Errorf("subsets(%d): %d sets, want %d", n, len(ss), 1<<n)
		}
		seen := map[string]bool{}
		for _, s := range ss {
			if len(s) != n || seen[maskString(s)] {
				t.Errorf("subsets(%d): bad or duplicate set %v", n, s)
			}
			seen[maskString(s)] = true
		}
	}
	// beyond the exhaustive bound the structured sets are always there
	for _, n := range []int{subsetsAll + 1, 20, 100} {
		ss := subsets(n, 3)
		have := map[string]bool{}
		for _, s := range ss {
			if len(s) != n || have[maskString(s)] {
				t.Fatalf("subsets(%d): bad or duplicate set", n)
			}
			have[maskString(s)] = true
		}
		empty, full := strings.Repeat("0", n), strings.Repeat("1", n)
		if !have[empty] || !have[full] {
			t.Errorf("subsets(%d) lacks the empty or the full set", n)
		}
		if subsetKeys(ss)[0] != empty {
			t.Errorf("subsets(%d): first set %s, want the empty set", n, subsetKeys(ss)[0])
		}
		for i := 0; i < n; i++ { // every singleton and leave-one-out, first to last
			one := []byte(empty)
			one[i] = '1'
			loo := []byte(full)
			loo[i] = '0'
			if !have[string(one)] || !have[string(loo)] {
				t.Errorf("subsets(%d) lacks singleton or leave-one-out %d", n, i)
			}
		}
		if len(ss) < 2+2*n || len(ss) > 2+2*n+randomSubsets {
			t.Errorf("subsets(%d): %d sets, want within [%d,%d]", n, len(ss), 2+2*n, 2+2*n+randomSubsets)
		}
		if n >= 20 && len(ss) <= 2+2*n+randomSubsets/2 {
			t.Errorf("subsets(%d): %d sets; the random draws are missing", n, len(ss))
		}
	}
	// R10: the sampler is a pure function of the seed
	a, b, c := subsetKeys(subsets(20, 5)), subsetKeys(subsets(20, 5)), subsetKeys(subsets(20, 6))
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Error("same seed, different subsets")
	}
	if fmt.Sprint(a) == fmt.Sprint(c) {
		t.Error("different seeds drew the same random subsets")
	}
}

// tornLog is a log whose window at n0 holds one write (sector 1600, the
// content) ahead of a flush; the write of sector 800 (the file) comes after
// that flush, so no torn state at n0 may hold it.
func tornLog() []entry {
	return []entry{
		wr(64, 's', 0), {flags: fFlush}, mark("setup"),
		mark("n0"), wr(1600, 'A', 0), {flags: fFlush},
		wr(800, 'f', 0), {flags: fFlush}, mark("n1"),
		mark("dm-log-writes-end"),
	}
}

func tornRows(t *testing.T, o replayOpts) (rows string, obs []probe.Obs) {
	t.Helper()
	var out bytes.Buffer
	if err := replay(&out, tornLog(), "v", o, fakeMat); err != nil {
		t.Fatal(err)
	}
	obs, err := probe.Parse(strings.NewReader(out.String()))
	if err != nil {
		t.Fatal(err)
	}
	var r []string
	for _, o := range obs {
		if o.KV["mark"] != "" {
			r = append(r, o.KV["mark"]+" "+o.KV["state"]+" "+o.KV["file"]+"/"+o.KV["content"])
		}
	}
	return strings.Join(r, "; "), obs
}

func TestParseTorn(t *testing.T) {
	const flushedOnly = "n0 flushed absent/-; n1 flushed present/full"
	if g, _ := tornRows(t, replayOpts{}); g != flushedOnly {
		t.Errorf("without -torn: %s, want %s", g, flushedOnly)
	}
	// n0: flushed, then the empty and the one-write subset; the file write
	// after the flush is outside the window. n1: empty window, one empty subset.
	const want = "n0 flushed absent/-; n0 torn:0b0 absent/-; n0 torn:0b1 absent/full; n1 flushed present/full; n1 torn:0b0 present/full"
	g, obs := tornRows(t, replayOpts{torn: true, seed: 1})
	if g != want {
		t.Errorf("with -torn: %s, want %s", g, want)
	}
	if last := obs[len(obs)-1]; last.Status != "OK" {
		t.Errorf("last line %+v, want OK", last)
	}
}

// TestTornStatesApplyInLogOrder checks that a torn state keeps what is durable
// at the mark plus exactly its subset, and applies the kept writes in log
// order: two members writing one sector leave the later one when both are kept.
func TestTornStatesApplyInLogOrder(t *testing.T) {
	es := []entry{
		wr(64, 's', 0), {flags: fFlush}, mark("setup"), // 0 1 2
		wr(70, 'p', 0),                                              // 3: plain write logged before the mark, not durable
		mark("n0"), wr(70, 'x', 0), wr(70, 'y', 0), {flags: fFlush}, // 4 5 6 7
	}
	sts := tornStates(es, 4, 1)
	if len(sts) != 4 {
		t.Fatalf("%d torn states, want 4 (two members)", len(sts))
	}
	got := map[string]byte{}
	for _, cs := range sts {
		img := make(memImage, 128*512)
		if err := apply(img, es[:cs.at], cs.keep); err != nil {
			t.Fatal(err)
		}
		got[cs.state] = img[70*512]
		if cs.at != 7 || len(cs.keep) != 7 {
			t.Errorf("%s: at=%d len(keep)=%d, want 7 (the flush at 7 is outside the window)", cs.state, cs.at, len(cs.keep))
		}
		if !cs.keep[0] || cs.keep[1] || cs.keep[3] {
			t.Errorf("%s: durable prefix not kept exactly: %v", cs.state, cs.keep)
		}
	}
	want := map[string]byte{"torn:0b00": 0, "torn:0b01": 'y', "torn:0b10": 'x', "torn:0b11": 'y'}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("torn images %v, want %v", got, want)
	}
}

// sampledLog has two windows: at n0, nSampled plain writes before a flush;
// at n1, two. Every write is its own sector.
func sampledLog(nSampled int) []entry {
	es := []entry{wr(64, 's', 0), {flags: fFlush}, mark("setup"), mark("n0")}
	for i := 0; i < nSampled; i++ {
		es = append(es, wr(100+uint64(i), 'a', 0))
	}
	es = append(es, entry{flags: fFlush}, mark("n1"), wr(300, 'b', 0), wr(301, 'b', 0), entry{flags: fFlush}, mark("dm-log-writes-end"))
	return es
}

// TestSampledMarker: a window over subsetsAll members is marked sampled on
// every one of its torn lines, with the number built of 2^n; a window of up to
// subsetsAll members, a flushed state and a window next to a sampled one are
// not.
func TestSampledMarker(t *testing.T) {
	for n := 0; n <= subsetsAll+2; n++ { // first n = 0, last n past the bound
		want := ""
		if n > subsetsAll {
			want = fmt.Sprintf("%d/2^%d", len(subsets(n, 1)), n)
		}
		if got := sampledMark(n, len(subsets(n, 1))); got != want {
			t.Errorf("sampledMark(%d) = %q, want %q", n, got, want)
		}
	}
	for _, c := range []struct {
		members int
		sampled bool
	}{{subsetsAll, false}, {subsetsAll + 1, true}, {subsetsAll + 3, true}} {
		var out bytes.Buffer
		if err := replay(&out, sampledLog(c.members), "v", replayOpts{torn: true, seed: 1}, fakeMat); err != nil {
			t.Fatal(err)
		}
		obs, err := probe.Parse(strings.NewReader(out.String()))
		if err != nil {
			t.Fatal(err)
		}
		torn, marked, wantBuilt := 0, 0, len(subsets(c.members, 1))
		for _, o := range obs {
			if o.KV["mark"] == "" {
				continue
			}
			sm, has := o.KV["sampled"]
			isTorn := strings.HasPrefix(o.KV["state"], "torn:")
			switch {
			case o.KV["mark"] == "n0" && isTorn:
				torn++
				if has {
					marked++
					if want := fmt.Sprintf("%d/2^%d", wantBuilt, c.members); sm != want {
						t.Errorf("%d members: sampled=%q, want %q", c.members, sm, want)
					}
				}
			case has:
				t.Errorf("%d members: sampled=%q on %s %s, which is not a torn state of the big window", c.members, sm, o.KV["mark"], o.KV["state"])
			}
		}
		if torn != wantBuilt {
			t.Errorf("%d members: %d torn lines at n0, want %d", c.members, torn, wantBuilt)
		}
		if c.sampled && marked != torn || !c.sampled && marked != 0 {
			t.Errorf("%d members: %d of %d torn lines marked sampled, sampled=%v", c.members, marked, torn, c.sampled)
		}
	}
}
