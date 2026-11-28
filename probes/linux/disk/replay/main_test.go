package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

const testSS = 4096 // log sectorsize used by the synthetic logs

// encodeLog builds a dm-log-writes log (layout in the package doc) holding es.
func encodeLog(t *testing.T, es []entry) []byte {
	t.Helper()
	var b bytes.Buffer
	blk := func(p []byte) {
		if len(p) > testSS {
			t.Fatalf("block overflow")
		}
		b.Write(p)
		b.Write(make([]byte, testSS-len(p)))
	}
	sb := make([]byte, 32)
	binary.LittleEndian.PutUint64(sb[0:], logMagic)
	binary.LittleEndian.PutUint64(sb[8:], 1)
	binary.LittleEndian.PutUint64(sb[16:], uint64(len(es)))
	binary.LittleEndian.PutUint32(sb[24:], testSS)
	blk(sb)
	for _, e := range es {
		h := make([]byte, 32)
		binary.LittleEndian.PutUint64(h[0:], e.sector)
		binary.LittleEndian.PutUint64(h[16:], e.flags)
		if e.flags&fMark != 0 {
			binary.LittleEndian.PutUint64(h[24:], uint64(len(e.mark)))
			blk(append(h, e.mark...))
			continue
		}
		if len(e.data)%512 != 0 {
			t.Fatalf("payload not a sector multiple")
		}
		binary.LittleEndian.PutUint64(h[8:], uint64(len(e.data)/512))
		blk(h)
		for off := 0; off < len(e.data); off += testSS {
			end := min(off+testSS, len(e.data))
			blk(e.data[off:end])
		}
	}
	return b.Bytes()
}

func mark(s string) entry { return entry{flags: fMark, mark: s} }

// wr is a write of one sector of byte c at sector s with flags f.
func wr(s uint64, c byte, f uint64) entry {
	return entry{sector: s, flags: f, data: bytes.Repeat([]byte{c}, 512)}
}

func TestParseLogRoundTrip(t *testing.T) {
	es := []entry{wr(8, 'a', 0), {flags: fFlush}, mark("setup"), wr(16, 'b', fFlush|fFUA),
		{sector: 24, flags: fDiscard}, {sector: 32, data: bytes.Repeat([]byte{'c'}, 5000/512*512)}, mark("n0")}
	got, err := parseLog(encodeLog(t, es))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(es) {
		t.Fatalf("parsed %d entries, want %d", len(got), len(es))
	}
	for i := range es {
		g, w := got[i], es[i]
		if g.sector != w.sector || g.flags != w.flags || g.mark != w.mark || !bytes.Equal(g.data, w.data) {
			t.Errorf("entry %d: got %+v, want %+v", i, g, w)
		}
	}
}

func TestParseLogFailsClosed(t *testing.T) {
	good := encodeLog(t, []entry{wr(8, 'a', 0), mark("setup")})
	for name, mut := range map[string]func([]byte) []byte{
		"short":     func(b []byte) []byte { return b[:16] },
		"magic":     func(b []byte) []byte { b[0] ^= 1; return b },
		"count":     func(b []byte) []byte { binary.LittleEndian.PutUint64(b[16:], 3); return b },
		"sectsize":  func(b []byte) []byte { binary.LittleEndian.PutUint32(b[24:], 100); return b },
		"truncated": func(b []byte) []byte { return b[:testSS+testSS+100] },
	} {
		b := mut(append([]byte{}, good...))
		if _, err := parseLog(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestDurable pins which entries survive a power loss at the end of each log.
func TestDurable(t *testing.T) {
	F, U := uint64(fFlush), uint64(fFUA)
	cases := []struct {
		name string
		es   []entry
		want []bool
	}{
		{"no flush: nothing", []entry{wr(1, 'a', 0), wr(2, 'b', 0)}, []bool{false, false}},
		{"plain write after the last flush is lost", []entry{wr(1, 'a', 0), {flags: F}, wr(2, 'b', 0)}, []bool{true, false, false}},
		{"PREFLUSH covers earlier writes, not its own payload", []entry{wr(1, 'a', 0), wr(2, 'b', F)}, []bool{true, false}},
		{"PREFLUSH+FUA payload is durable", []entry{wr(1, 'a', 0), wr(2, 'b', F|U)}, []bool{true, true}},
		{"FUA after the flush is durable, plain is not", []entry{{flags: F}, wr(1, 'a', U), wr(2, 'b', 0)}, []bool{false, true, false}},
		{"only the last flush counts", []entry{wr(1, 'a', 0), {flags: F}, wr(2, 'b', 0), {flags: F}, wr(3, 'c', 0)}, []bool{true, true, true, false, false}},
	}
	for _, c := range cases {
		got := durable(c.es, len(c.es))
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: durable = %v, want %v", c.name, got, c.want)
		}
	}
}

// memImage is an in-memory disk for apply.
type memImage []byte // the image bytes; nil = empty disk

func (m memImage) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || int(off)+len(p) > len(m) {
		return 0, fmt.Errorf("write past end")
	}
	return copy(m[off:], p), nil
}

// fakeMat stands in for materialise: it applies the kept writes to a zero
// image and reports sector 800 as the probe file ("present"/"absent") and
// sector 1600 as its content ("full"/"-").
func fakeMat(es []entry, keep []bool) (map[string]string, error) {
	img := make(memImage, 2048*512)
	if err := apply(img, es, keep); err != nil {
		return nil, err
	}
	r := map[string]string{"mount": "ok", "base_dir": "yes", "nd_dir": "no", "file": "absent", "size": "-", "content": "-"}
	if img[800*512] != 0 {
		r["file"], r["size"] = "present", "512"
	}
	if img[1600*512] != 0 {
		r["content"] = "full"
	}
	return r, nil
}

// TestReplayFlushOrdering replays the ordering dm-log-writes really produces
// (review 571): a completed O_DIRECT write is logged only at the next flush,
// after marks taken while it was already complete. The tool must not claim a
// state it cannot build: it emits one "flushed" state per mark, and the
// write is absent at the marks before the flush that logged it.
func TestReplayFlushOrdering(t *testing.T) {
	es := []entry{
		wr(64, 's', 0), {flags: fFlush}, mark("setup"),
		mark("after_direct_write"), mark("two_s_later"),
		wr(800, 'f', 0), wr(1600, 'A', 0), {flags: fFlush}, mark("after_flush"),
		wr(800, 'g', 0), mark("dm-log-writes-end"),
	}
	parsed, err := parseLog(encodeLog(t, es))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := replay(&out, parsed, "v", replayOpts{}, fakeMat); err != nil {
		t.Fatal(err)
	}
	obs, err := probe.Parse(strings.NewReader(out.String()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"after_direct_write": "absent/-", "two_s_later": "absent/-", "after_flush": "present/full"}
	got := map[string]string{}
	var marks []string
	for _, o := range obs {
		if o.KV["mark"] == "" {
			continue
		}
		if o.KV["state"] != stateName {
			t.Errorf("mark %s: state %q; replay builds only %q", o.KV["mark"], o.KV["state"], stateName)
		}
		marks = append(marks, o.KV["mark"])
		got[o.KV["mark"]] = o.KV["file"] + "/" + o.KV["content"]
	}
	if fmt.Sprint(marks) != "[after_direct_write two_s_later after_flush]" {
		t.Errorf("replayed marks %v; want the three probe marks after setup, in order, once each", marks)
	}
	for m, w := range want {
		if got[m] != w {
			t.Errorf("mark %s: %s, want %s", m, got[m], w)
		}
	}
	if last := obs[len(obs)-1]; last.Status != "OK" {
		t.Errorf("last line %+v, want OK", last)
	}
}

func TestReplayFailsClosed(t *testing.T) {
	var out bytes.Buffer
	if err := replay(&out, []entry{wr(1, 'a', 0), mark("n0")}, "v", replayOpts{}, fakeMat); err == nil {
		t.Error("log without setup mark accepted")
	}
	short := func([]entry, []bool) (map[string]string, error) { return map[string]string{"mount": "ok"}, nil }
	if err := replay(&out, []entry{mark("setup"), mark("n0")}, "v", replayOpts{}, short); err == nil {
		t.Error("inspection missing keys accepted")
	}
}

// classify names each content class of the d2 variants, and a non-prefix
// append (a zero hole, or a wrong byte) is never "prefix".
func TestClassify(t *testing.T) {
	app := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = probe.AppendByte(i / 4096)
		}
		return b
	}
	holed := app(3 * 4096)
	copy(holed[4096:8192], make([]byte, 4096))
	wrong := app(2 * 4096)
	wrong[5000] = 'Z'
	A, O := bytes.Repeat([]byte{'A'}, 4096), bytes.Repeat([]byte{'O'}, 4096)
	for _, c := range []struct {
		variant string
		b       []byte
		want    string
	}{
		{"newfile_fsync", A, "full"},
		{"newfile_fsync", nil, "empty"},
		{"newfile_fsync", make([]byte, 4096), "zeros"},
		{"newfile_fsync", O, "other"},
		{"newfile_fsync", A[:100], "other"},
		{"renameover_nofsync", A, "full"},
		{"renameover_nofsync", O, "old"},
		{"renameover_nofsync", make([]byte, 4096), "zeros"},
		{"append_nofsync", nil, "empty"},
		{"append_nofsync", app(1), "prefix"},
		{"append_nofsync", app(7 * 4096), "prefix"},
		{"append_nofsync", app(probe.AppendChunks * 4096), "prefix"},
		{"append_nofsync", app(probe.AppendChunks*4096 + 1), "other"},
		{"append_nofsync", holed, "hole"},
		{"append_nofsync", make([]byte, 8192), "zeros"},
		{"append_nofsync", wrong, "other"},
		{"append_nofsync", A, "other"},
	} {
		if got := classify(c.variant, c.b); got != c.want {
			t.Errorf("classify(%s, %d bytes) = %s, want %s", c.variant, len(c.b), got, c.want)
		}
	}
}

// With flushes, crashStates adds the state just after each flush after
// setup, which keeps the writes before that flush and not the flush's own
// plain payload; without, only the marks.
func TestCrashStatesFlushes(t *testing.T) {
	F := uint64(fFlush)
	es := []entry{wr(1, 'a', 0), {flags: F}, mark("setup"), wr(2, 'b', 0), {flags: F}, wr(3, 'c', 0), mark("n0"), wr(4, 'd', F)}
	for _, c := range []struct {
		flushes bool
		want    string
	}{
		{false, "n0@6[true true true true false false]"},
		{true, "f4@5[true true true true false] n0@6[true true true true false false] f7@8[true true true true true true true false]"},
	} {
		sts, err := crashStates(es, replayOpts{flushes: c.flushes})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range sts {
			got = append(got, fmt.Sprintf("%s@%d%v", s.mark, s.at, s.keep))
		}
		if g := strings.Join(got, " "); g != c.want {
			t.Errorf("flushes=%v: %s, want %s", c.flushes, g, c.want)
		}
	}
}

func TestZeroChunks(t *testing.T) {
	c := func(n int, zero ...int) []byte {
		b := bytes.Repeat([]byte{'x'}, n)
		for _, z := range zero {
			copy(b[z*4096:min((z+1)*4096, n)], make([]byte, 4096))
		}
		return b
	}
	for _, tc := range []struct {
		b    []byte
		want string
	}{
		{nil, "-"},
		{c(3 * 4096), "-"},
		{c(3*4096, 1), "1"},
		{c(6*4096, 0, 2, 3, 5), "0,2-3,5"},
		{c(2*4096+10, 2), "2"},
	} {
		if got := zeroChunks(tc.b); got != tc.want {
			t.Errorf("zeroChunks(%d bytes) = %q, want %q", len(tc.b), got, tc.want)
		}
	}
}

// TestClassifyB5 pins the bucket.Meta classes of the B5 pilot. The "zeros" row at the full
// length is the sim's size-ahead state; a true violation (zeros) must not be called full or
// prefix, and a partly written file must not be called zeros.
func TestClassifyB5(t *testing.T) {
	want := probe.B5Meta()
	half := append(append([]byte{}, want[:10]...), make([]byte, len(want)-10)...)
	tests := []struct {
		name string
		b    []byte
		want string
	}{
		{"empty", nil, "empty"},
		{"full", want, "full"},
		{"zeros full length", make([]byte, len(want)), "zeros"},
		{"zeros short", make([]byte, 5), "zeros"},
		{"prefix", want[:10], "prefix"},
		{"hole", half, "hole"},
		{"wrong byte", append(append([]byte{}, want[:10]...), 'X'), "other"},
		{"too long", append(append([]byte{}, want...), 'B'), "other"},
	}
	for _, tc := range tests {
		if got := classify(probe.B5Variant, tc.b); got != tc.want {
			t.Errorf("%s: classify = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestClassifyL1 pins the classes of litmus L1. The question L1 asks is whether "zerotail" (the
// full size, the right prefix, a zero appended tail) is ever seen, so that class must be told
// from "full" and from every near miss: a zero tail at a shorter size, a zero byte in the prefix,
// stale non-zero bytes in the tail. Every L1 variant classifies alike.
func TestClassifyL1(t *testing.T) {
	want := probe.L1Data()
	full, old := len(want), probe.L1Prefix
	cut := func(b []byte, from int) []byte { // b with bytes from.. zeroed (a copy)
		c := append([]byte{}, b...)
		clear(c[from:])
		return c
	}
	tests := []struct {
		name string
		b    []byte
		want string
	}{
		{"empty", nil, "empty"},
		{"zeros full size", make([]byte, full), "zeros"},
		{"zeros prefix size", make([]byte, old), "zeros"},
		{"old", want[:old], "old"},
		{"prefix", want[:old-512], "prefix"},
		{"full", want, "full"},
		{"zerotail", cut(want, old), "zerotail"},
		{"zerotail one byte short", cut(want, old)[:full-1], "zeropart"},
		{"tail partly written, right data", want[:old+10], "tailpart"},
		{"tail one zero byte at the end", cut(want, full-1), "other"},
		{"tail first byte written, rest zero", cut(want, old+1), "other"},
		{"hole in the prefix, old size", cut(want[:old], old-100), "hole"},
		{"hole in the prefix, tail written", append(cut(want[:old], old-100), want[old:]...), "hole"},
		{"wrong prefix byte", append(append([]byte{}, want[:old-1]...), 'X'), "other"},
		{"stale tail", append(append([]byte{}, want[:old]...), bytes.Repeat([]byte{'S'}, probe.L1Tail)...), "other"},
		{"too long", append(append([]byte{}, want...), 'T'), "other"},
	}
	add := func(name string, b []byte, class string) {
		tests = append(tests, struct {
			name string
			b    []byte
			want string
		}{name, b, class})
	}
	// A sector-torn state: the 512-byte sector holding the end of the tail (52736..52756) is kept
	// and the one holding its start (52664..52735) is lost, so the first tail byte is zero and the
	// rest is not. Its mirror keeps the first sector and loses the second.
	sec := (probe.L1Prefix/512 + 1) * 512 // 52736, the sector boundary inside the tail
	lostFirst := append([]byte{}, want...)
	clear(lostFirst[probe.L1Prefix:sec])
	add("sector split, second sector kept only", lostFirst, "other")
	add("sector split, first sector kept only", cut(want, sec), "other")
	// Every tail position j alone: j the only written byte, and j the only zero byte. Neither is
	// the zero tail, so neither may be "zerotail" (a predicate that looks at one byte fails).
	for j := range probe.L1Tail {
		one := cut(want, probe.L1Prefix)
		one[probe.L1Prefix+j] = 'T'
		add(fmt.Sprintf("tail byte %d the only one written", j), one, "other")
		hole := append([]byte{}, want...)
		hole[probe.L1Prefix+j] = 0
		add(fmt.Sprintf("tail byte %d the only zero", j), hole, "other")
	}
	// Every tail split: the first k tail bytes zero and the rest written, and the first k written
	// and the rest zero (k=0 is the full state and k=L1Tail the zero tail, both classed above).
	for k := 1; k < probe.L1Tail; k++ {
		lead := append([]byte{}, want...)
		clear(lead[probe.L1Prefix : probe.L1Prefix+k])
		add(fmt.Sprintf("first %d tail bytes zero, rest written", k), lead, "other")
		add(fmt.Sprintf("first %d tail bytes written, rest zero", k), cut(want, probe.L1Prefix+k), "other")
	}
	for _, v := range []string{probe.L1Commit, probe.L1Wait, probe.L1Ctl} {
		for _, tc := range tests {
			if got := classify(v, tc.b); got != tc.want {
				t.Errorf("%s: %s: classify = %q, want %q", v, tc.name, got, tc.want)
			}
		}
	}
	if probe.IsL1(probe.B5Variant) || probe.IsL1("") || probe.IsL1("l1") {
		t.Error("IsL1 accepts a non-L1 variant")
	}
}

// TestClassifyTrunc names every D9 class (probe.ClassifyTrunc) for each shrink variant and the
// grow, and tells each from its near misses: a wrong or zero byte below the smaller size, a size
// past both, a stale byte in a grown part, a one-byte hole in a kept tail.
func TestClassifyTrunc(t *testing.T) {
	type tc struct {
		name string // the case, for messages
		b    []byte // the crash file's bytes; nil is an empty file
		want string // the class probe.ClassifyTrunc must return
	}
	zeroFrom := func(b []byte, from int) []byte { c := append([]byte{}, b...); clear(c[from:]); return c }
	for _, v := range []string{probe.TruncDownPart, probe.TruncDownBlock, probe.TruncDownFsync} {
		from, to := probe.TruncSizes(v)
		old := probe.TruncData()[:from]
		holed := append([]byte{}, old...)
		holed[to+1] = 0
		wrong := append([]byte{}, old...)
		wrong[to-1] = 'X'
		zeroLow := append([]byte{}, old...)
		zeroLow[0] = 0
		stale := append([]byte{}, old...)
		stale[to+5] = 'X'
		for _, c := range []tc{
			{"empty", nil, "empty"},
			{"old", old, "old"},
			{"new", old[:to], "new"},
			{"between", old[:to+4096], "between"},
			{"short", old[:to-1], "short"},
			{"zerotail at the old size", zeroFrom(old, to), "zerotail"},
			{"zerotail at a size between", zeroFrom(old, to)[:to+10], "zerotail"},
			{"holetail", holed, "holetail"},
			{"stale byte in the tail", stale, "other"},
			{"wrong byte below the new size", wrong, "other"},
			{"zero byte below the new size", zeroLow, "other"},
			{"all zeros at the new size", make([]byte, to), "other"},
			{"past the old size", append(append([]byte{}, old...), 'p'), "other"},
		} {
			if got := classify(v, c.b); got != c.want {
				t.Errorf("%s: %s: classify = %q, want %q", v, c.name, got, c.want)
			}
		}
	}
	from, to := probe.TruncSizes(probe.TruncUpFull)
	start := probe.TruncData()[:from]
	grown := append(append([]byte{}, start...), make([]byte, to-from)...)
	staleGrow := append([]byte{}, grown...)
	staleGrow[to-1] = 'S'
	for _, c := range []tc{
		{"empty", nil, "empty"},
		{"old", start, "old"},
		{"new", grown, "new"},
		{"between", grown[:from+4096], "between"},
		{"short", start[:from-1], "short"},
		{"stale byte in the grown part", staleGrow, "other"},
		{"wrong old byte", append([]byte{'X'}, grown[1:]...), "other"},
		{"past the new size", append(append([]byte{}, grown...), 0), "other"},
	} {
		if got := classify(probe.TruncUpFull, c.b); got != c.want {
			t.Errorf("%s: %s: classify = %q, want %q", probe.TruncUpFull, c.name, got, c.want)
		}
	}
	if probe.IsTrunc(probe.B5Variant) || probe.IsTrunc("") || probe.IsTrunc("trunc_down") {
		t.Error("IsTrunc accepts a non-truncate variant")
	}
	if got := probe.ClassifyTrunc("newfile_fsync", start); got != "other" {
		t.Errorf("ClassifyTrunc of a non-truncate variant = %q, want other", got)
	}
}
