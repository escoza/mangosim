package gap

import (
	"fmt"
	"strings"
	"testing"
)

// mk builds a log text: one S line per 10 ms bin, cum[i] at t=i*10ms, queue q.
func mk(cum []int64, q int64, extra string) string {
	var b strings.Builder
	for i, c := range cum {
		fmt.Fprintf(&b, "S %d %d %d\n", int64(i)*10_000_000, c, q)
	}
	b.WriteString(extra)
	return b.String()
}

func parse(t *testing.T, s string) *Log {
	t.Helper()
	l, err := Parse(strings.NewReader(s))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return l
}

// bins is a log with samples every 10 ms from first while under last (ns), then one exactly at
// last; the counter is i at the i-th sample, the queue 0.
func bins(t *testing.T, first, last int64) *Log {
	t.Helper()
	var b strings.Builder
	c := int64(0)
	for ts := first; ts < last; ts += 10_000_000 {
		fmt.Fprintf(&b, "S %d %d 0\n", ts, c)
		c++
	}
	fmt.Fprintf(&b, "S %d %d 0\n", last, c)
	return parse(t, b.String())
}

func TestParseKinds(t *testing.T) {
	l := parse(t, "I sndbuf=16384 rcvbuf=131072\n\nE wblock 5\nE wblock 9\nX 7 unacked=3 cwnd=10\nS 0 0 -1\nS 10 7 3\n")
	if l.Info["sndbuf"] != "16384" || l.Info["rcvbuf"] != "131072" {
		t.Errorf("info = %v", l.Info)
	}
	if got := l.Events["wblock"]; len(got) != 2 || got[0] != 5 || got[1] != 9 {
		t.Errorf("events = %v, want both in file order", got)
	}
	if t0, ok := l.First("wblock", 6, 20); !ok || t0 != 9 {
		t.Errorf("First in [6,20] = %d,%v, want 9", t0, ok)
	}
	if _, ok := l.First("wblock", 10, 20); ok {
		t.Error("First found an event outside the range")
	}
	if len(l.Ext) != 1 || l.Ext[0] != (Note{T: 7, KV: "unacked=3 cwnd=10"}) {
		t.Errorf("ext = %v", l.Ext)
	}
	if len(l.Samples) != 2 || l.Samples[1] != (Sample{T: 10, Cum: 7, Q: 3}) {
		t.Errorf("samples = %v", l.Samples)
	}
}

func TestParseRejects(t *testing.T) {
	for _, bad := range []string{
		"Z 1 2 3",            // unknown kind
		"S 1 2",              // short sample
		"S 1 2 3 4",          // long sample
		"S a 2 3",            // non-numeric time
		"S 1 -2 3",           // negative counter
		"S 5 10 0\nS 4 11 0", // time backwards
		"S 5 10 0\nS 6 9 0",  // counter backwards
		"E wblock",           // short event
		"E wblock x",         // non-numeric event time
		"E wblock 5 junk",    // extra field
		"I novalue",          // not key=value
		"I =v",               // empty key
		"X 5",                // X without text
		"X a b=c",            // X with a bad time
	} {
		if _, err := Parse(strings.NewReader(bad)); err == nil {
			t.Errorf("Parse(%q) accepted a bad log", bad)
		}
	}
}

func TestAt(t *testing.T) {
	l := parse(t, "S 10 5 0\nS 20 9 0\nS 30 9 0\n")
	for _, c := range []struct{ t, want int64 }{{0, 0}, {9, 0}, {10, 5}, {19, 5}, {20, 9}, {99, 9}} {
		if got := l.At(c.t); got != c.want {
			t.Errorf("At(%d) = %d, want %d", c.t, got, c.want)
		}
	}
}

func TestStall(t *testing.T) {
	// Bins grow through t=40ms, then stay flat from the 50 ms sample on.
	l := parse(t, mk([]int64{0, 10, 20, 30, 40, 40, 40}, 0, ""))
	after, bytes, ok := l.Stall(0, 60_000_000)
	if !ok || after != 40_000_000 || bytes != 40 {
		t.Errorf("Stall = %d,%d,%v; want 40ms,40,true", after, bytes, ok)
	}
	// A window opening inside the flat region starts the stall at the window start.
	after, bytes, ok = l.Stall(45_000_000, 60_000_000)
	if !ok || after != 0 || bytes != 0 {
		t.Errorf("Stall inside flat = %d,%d,%v; want 0,0,true", after, bytes, ok)
	}
	// A window that ends before the flat region sees no stall.
	if _, _, ok := l.Stall(0, 40_000_000); ok {
		t.Error("stall reported in a window that only holds growing bins")
	}
	// The stall is the first flat bin after from, not the last.
	l2 := parse(t, mk([]int64{0, 5, 5, 9, 9}, 0, ""))
	if after, _, _ := l2.Stall(0, 40_000_000); after != 10_000_000 {
		t.Errorf("first-stall after = %d, want 10ms", after)
	}
}

func TestMaxQ(t *testing.T) {
	l := parse(t, "S 10 1 4\nS 20 2 9\nS 30 3 2\nS 40 4 100\n")
	if got := l.MaxQ(10, 30); got != 9 {
		t.Errorf("MaxQ = %d, want 9", got)
	}
	if got := l.MaxQ(50, 60); got != -1 {
		t.Errorf("MaxQ of an empty range = %d, want -1", got)
	}
}

func TestSummarize(t *testing.T) {
	// A reads 10 B/bin until 100 ms, then nothing; B writes 10 B/bin until 150 ms then blocks.
	recv := parse(t, mk([]int64{0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 100, 100, 100, 100, 100, 100}, -1, ""))
	send := parse(t, mk([]int64{0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120, 130, 140, 150, 150}, 8, "E wblock 120000000\n"))
	r, err := Summarize(recv, send, 50_000_000, 160_000_000, true)
	if err != nil {
		t.Fatal(err)
	}
	want := Row{Cut: true, Read: 50, Wrote: 100, StallOK: true, StallAfter: 50_000_000, StallBytes: 50, BlockOK: true, BlockAfter: 70_000_000, MaxQ: 8}
	if r != want {
		t.Errorf("row = %+v\nwant  %+v", r, want)
	}
	// A block event before the window is not a block in the window.
	send.Events["wblock"] = []int64{10_000_000}
	r, err = Summarize(recv, send, 50_000_000, 160_000_000, true)
	if err != nil || r.BlockOK {
		t.Errorf("block before the window counted: %+v, %v", r, err)
	}
	// ... and a later one in the window still is, whatever came before it.
	send.Events["wblock"] = []int64{10_000_000, 120_000_000}
	r, err = Summarize(recv, send, 50_000_000, 160_000_000, true)
	if err != nil || !r.BlockOK || r.BlockAfter != 70_000_000 {
		t.Errorf("block after an earlier one: %+v, %v", r, err)
	}
}

func TestSummarizeFailsClosed(t *testing.T) {
	full := parse(t, mk([]int64{0, 1, 2, 3, 4, 5}, 0, ""))
	empty := &Log{}
	if _, err := Summarize(empty, full, 0, 40_000_000, true); err == nil {
		t.Error("empty recv log summarised")
	}
	if _, err := Summarize(full, empty, 0, 40_000_000, true); err == nil {
		t.Error("empty send log summarised")
	}
	if _, err := Summarize(full, full, 40_000_000, 40_000_000, true); err == nil {
		t.Error("empty window summarised")
	}
	// A log that ends before the window closes must not read as a stall or as zero bytes.
	if _, err := Summarize(full, full, 0, 90_000_000, true); err == nil {
		t.Error("run shorter than the window summarised")
	}
	short := parse(t, mk([]int64{0, 1, 2}, 0, ""))
	if _, err := Summarize(full, short, 0, 40_000_000, true); err == nil {
		t.Error("short send log summarised")
	}
	if _, err := Summarize(short, full, 0, 40_000_000, true); err == nil {
		t.Error("short recv log summarised")
	}
	if _, err := Summarize(short, short, 0, 40_000_000, true); err == nil {
		t.Error("two short logs summarised")
	}
}

// Each log must cover the window at both ends: a log that starts after from (a connection that
// came up after the cut began) must fail rather than read as zero bytes, and one that ends
// before to must fail, with the boundary sample (== from, == to) accepted.
func TestSummarizeCoverage(t *testing.T) {
	const from, to = 20_000_000, 40_000_000
	full := parse(t, mk([]int64{0, 1, 2, 3, 4, 5}, 0, ""))
	for _, c := range []struct {
		name       string
		recv, send *Log
		fail       bool
	}{
		{"both cover exactly", bins(t, from, to), bins(t, from, to), false},
		{"recv starts one bin after from", bins(t, from+10_000_000, to), full, true},
		{"send starts one bin after from", full, bins(t, from+10_000_000, to), true},
		{"both start after from", bins(t, from+10_000_000, to), bins(t, from+10_000_000, to), true},
		{"recv starts after to", bins(t, to+10_000_000, to+30_000_000), full, true},
		{"send starts after to", full, bins(t, to+10_000_000, to+30_000_000), true},
		{"recv ends one bin before to", bins(t, 0, to-10_000_000), full, true},
		{"send ends one bin before to", full, bins(t, 0, to-10_000_000), true},
	} {
		_, err := Summarize(c.recv, c.send, from, to, true)
		if (err != nil) != c.fail {
			t.Errorf("%s: err = %v, want failure %v", c.name, err, c.fail)
		}
	}
}

// Every window guard at {-1, 0, +1} around both of its edges, so a < for a <= (or the reverse)
// on either side changes a row.
func TestWindowBounds(t *testing.T) {
	const from, to = 100, 200
	for _, c := range []struct {
		at   int64
		want bool // inside the window
	}{
		{from - 1, false}, {from, true}, {from + 1, true},
		{to - 1, true}, {to, true}, {to + 1, false},
	} {
		l := parse(t, fmt.Sprintf("E ev %d\nS %d 1 7\n", c.at, c.at))
		if _, ok := l.First("ev", from, to); ok != c.want {
			t.Errorf("First: event at %d in [%d,%d] = %v, want %v", c.at, from, to, ok, c.want)
		}
		if got := l.MaxQ(from, to); (got == 7) != c.want || (got != 7 && got != -1) {
			t.Errorf("MaxQ: sample at %d in [%d,%d] = %d, want in=%v", c.at, from, to, got, c.want)
		}
	}
	// Stall looks at the bin (prev, s.T]: it counts when from < s.T <= to.
	for _, c := range []struct {
		end  int64
		want bool
	}{
		{from - 1, false}, {from, false}, {from + 1, true},
		{to - 1, true}, {to, true}, {to + 1, false},
	} {
		l := parse(t, fmt.Sprintf("S %d 5 0\nS %d 5 0\n", c.end-50, c.end))
		if _, _, ok := l.Stall(from, to); ok != c.want {
			t.Errorf("Stall: flat bin ending at %d in (%d,%d] = %v, want %v", c.end, from, to, ok, c.want)
		}
	}
}

func TestFraction(t *testing.T) {
	base := []Row{{Read: 100}, {Read: 300}}
	got, err := Fraction(Row{Read: 50}, base)
	if err != nil || got != 0.25 {
		t.Errorf("Fraction = %v, %v; want 0.25", got, err)
	}
	if _, err := Fraction(Row{Read: 5}, nil); err == nil {
		t.Error("no baseline accepted")
	}
	if _, err := Fraction(Row{Read: 5}, []Row{{Read: 0}}); err == nil {
		t.Error("zero baseline accepted")
	}
}

// The window edges: First and MaxQ include a sample at exactly from; Stall ignores the bin that
// ends at from (it belongs to the time before the window).
func TestWindowEdges(t *testing.T) {
	l := parse(t, "S 10 1 4\nS 20 2 9\nS 30 2 2\nE ev 10\nE ev 25\n")
	if v, ok := l.First("ev", 10, 30); !ok || v != 10 {
		t.Errorf("First at from = %d,%v; want 10,true", v, ok)
	}
	if v, ok := l.First("ev", 11, 30); !ok || v != 25 {
		t.Errorf("First after from = %d,%v; want 25,true", v, ok)
	}
	if got := l.MaxQ(20, 20); got != 9 {
		t.Errorf("MaxQ at from = %d, want 9", got)
	}
	// The flat bin (20, 30] is the first stall; with from=30 the bin ending at 30 is outside.
	if _, _, ok := l.Stall(30, 40); ok {
		t.Error("the bin ending at from counted as a stall inside the window")
	}
	if after, _, ok := l.Stall(20, 40); !ok || after != 0 {
		t.Errorf("Stall(20,40) = %d,%v; want 0,true", after, ok)
	}
}

// The two coverage guards at {-1, 0, +1} ns on each edge, as a product over both logs: the
// first sample may sit at from and the last at to, and one ns past either edge fails with that
// guard's error naming the log, whatever the other edge does.
func TestSummarizeCoverageBounds(t *testing.T) {
	const from, to = 20_000_000, 40_000_000
	for _, c := range []struct {
		side        string // the log under test
		first, last int64  // its first and last sample
		want        string // "" passes, else the guard that must fire: "starts" or "ends"
	}{
		{"recv", from - 1, to - 1, "ends"}, {"send", from - 1, to - 1, "ends"},
		{"recv", from - 1, to, ""}, {"send", from - 1, to, ""},
		{"recv", from - 1, to + 1, ""}, {"send", from - 1, to + 1, ""},
		{"recv", from, to - 1, "ends"}, {"send", from, to - 1, "ends"},
		{"recv", from, to, ""}, {"send", from, to, ""},
		{"recv", from, to + 1, ""}, {"send", from, to + 1, ""},
		{"recv", from + 1, to - 1, "starts"}, {"send", from + 1, to - 1, "starts"},
		{"recv", from + 1, to, "starts"}, {"send", from + 1, to, "starts"},
		{"recv", from + 1, to + 1, "starts"}, {"send", from + 1, to + 1, "starts"},
	} {
		recv, send := bins(t, from-1, to+10_000_000), bins(t, from-1, to+10_000_000)
		if c.side == "recv" {
			recv = bins(t, c.first, c.last)
		} else {
			send = bins(t, c.first, c.last)
		}
		_, err := Summarize(recv, send, from, to, true)
		name := fmt.Sprintf("%s log first at from%+d, last at to%+d", c.side, c.first-from, c.last-to)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: err = %v, want none", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.side+" log "+c.want+" at")):
			t.Errorf("%s: err = %v, want %q", name, err, c.side+" log "+c.want+" at")
		}
	}
}

// Stall at the window edges and on duplicate timestamps: a sample at exactly from or to, two
// samples at one T, and a bin of 1 ns. A bin of zero width is not a bin (the counter cannot grow
// in no time), so a flat pair at one T is a stall only when a real flat bin follows it.
func TestStallEdges(t *testing.T) {
	const from, to = 20, 40
	for _, c := range []struct {
		name         string
		lines        string
		after, bytes int64
		ok           bool
	}{
		{"flat bins from the sample at from", "S 10 5 0\nS 20 5 0\nS 30 5 0\nS 40 5 0\n", 0, 0, true},
		{"flat bin closes at to", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 40 7 0\n", 10, 2, true},
		{"flat bin closes at to, a duplicate at to", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 40 7 0\nS 40 7 0\n", 10, 2, true},
		{"duplicate at from, both flat", "S 10 5 0\nS 20 5 0\nS 20 5 0\nS 30 5 0\nS 40 5 0\n", 0, 0, true},
		{"duplicate at from, second reading higher", "S 10 3 0\nS 20 5 0\nS 20 7 0\nS 30 7 0\nS 40 9 0\n", 0, 0, true},
		{"duplicate at from, second reading higher, then grows", "S 10 3 0\nS 20 5 0\nS 20 7 0\nS 30 9 0\nS 40 11 0\n", 0, 0, false},
		{"duplicate in the window, second reading higher, then flat", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 30 9 0\nS 40 9 0\n", 10, 4, true},
		{"flat pair at one T after a growing bin, then grows", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 30 7 0\nS 40 9 0\n", 0, 0, false},
		{"flat pair at one T after a growing bin, then flat", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 30 7 0\nS 40 7 0\n", 10, 2, true},
		{"flat pair at to after a growing bin", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 40 9 0\nS 40 9 0\n", 0, 0, false},
		{"flat bin of 1 ns", "S 10 3 0\nS 20 5 0\nS 30 7 0\nS 31 7 0\nS 40 9 0\n", 10, 2, true},
	} {
		after, bytes, ok := parse(t, c.lines).Stall(from, to)
		if after != c.after || bytes != c.bytes || ok != c.ok {
			t.Errorf("%s: Stall = %d,%d,%v; want %d,%d,%v", c.name, after, bytes, ok, c.after, c.bytes, c.ok)
		}
	}
}
