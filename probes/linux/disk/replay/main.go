// Command replay turns a dm-log-writes block log into crash states and
// reports what a filesystem makes of each. It is the second half of the
// real-Linux disk probes (the first is ../d2; the driver is ../run.sh).
//
// Usage:
//
//	replay run -log L -base B -work W -fs ext4|xfs -variant V [-flushes] [-torn [-seed N]]
//	    For every mark in the log after "setup", build a copy of the base image
//	    with the flushed writes applied (below), loop-mount it (which runs journal
//	    recovery), and emit one PROBE d2r line. -flushes also builds the state
//	    just after every flush after "setup" (mark "f<entry index>"): every point
//	    at which a cache-losing drive's durable state changes (row D3). -torn
//	    also builds, per mark, the flushed state plus a subset of the plain writes
//	    between the mark and the next flush (torn states, below; row D16).
//	replay assemble -row R -fs F -kernel K -mkfs M -mount O -env DIR raw...
//	    Combine the raw PROBE output of several runs into one fixture JSON on
//	    stdout; DIR holds one file per recorded setting (probe.RequiredEnv).
//
// The one state per mark is "flushed": only the writes a power loss at the
// mark cannot take away, that is those covered by a flush acknowledged before
// the mark, plus FUA writes. It is what a drive with a volatile write cache
// that loses all of it leaves (the strictest legal case).
//
// What -torn builds instead of the state of a drive that loses nothing it
// acknowledged (write-through cache). dm-log-writes keeps a completed plain
// write on its unflushed list and logs it only when the next flush completes,
// while a mark is logged at once, so the log does not record which plain
// writes had completed when a mark was taken. A plain write in flight at a
// mark therefore lands after the mark in the log. The torn states at a mark M
// are the flushed state at M plus any subset of S, the plain writes between M
// and the next flush (tornWindow). A state no built subset reaches is
// "not seen" and is never called unreachable: S does not always cover the
// writes in flight at M, and a window over subsetsAll members is sampled:
//
//   - A plain write in flight at M can complete after the next flush and then
//     lies in a later window, so S can miss it.
//   - A write with FUA set (and a PREFLUSH bio issued before M, whose data may
//     still be in flight) is never a member of S; FUA writes in the window
//     are never applied.
//   - Over subsetsAll members subsets samples (the empty set, the full set,
//     the singletons, the leave-one-out sets and random sets). Every torn
//     line of such a window carries sampled=<built>/2^<members>; a state a
//     sampled window did not build is "not seen (sampled)".
//
// So FUA and discard writes in a window are not enumerated, and the label
// "not seen (all subsets)" (every window's subsets were all built) is not an
// unreachability claim.
//
// A torn state is named "torn:0b<mask>", one digit per member of S in log
// order (1 = the write is kept). That state is grounding row D16 in
// docs/grounding.md.
//
// Log format (drivers/md/dm-log-writes.c): sector 0 is a super block (magic,
// version, nr_entries, sectorsize); then, per entry, one sectorsize block with
// {sector, nr_sectors, flags, data_len} (le64 each, sector in 512 B units);
// a mark's string follows the header in the same block; a write's data follows
// as nr_sectors*512 bytes padded to sectorsize (data_len is only the mark length).
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

const (
	logMagic = 0x6a736677736872
	fFlush   = 1
	fFUA     = 2
	fDiscard = 4
	fMark    = 8
)

type entry struct {
	sector uint64 // 512 B units on the data device
	flags  uint64 // log-writes flag bits (fFlush, fFUA, fDiscard, fMark); zero is a plain write
	data   []byte // write payload
	mark   string // mark name, when flags&fMark
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: replay run|assemble ...")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(os.Args[2:])
	case "assemble":
		err = cmdAssemble(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		os.Exit(1)
	}
}

// parseLog decodes a dm-log-writes log. It reads to the end of the file and
// cross-checks the entry count against the super block.
func parseLog(b []byte) ([]entry, error) {
	if len(b) < 24 {
		return nil, fmt.Errorf("log too short (%d bytes)", len(b))
	}
	if m := binary.LittleEndian.Uint64(b[0:]); m != logMagic {
		return nil, fmt.Errorf("bad log magic %#x", m)
	}
	nr := binary.LittleEndian.Uint64(b[16:])
	ss := int(binary.LittleEndian.Uint32(b[24:]))
	if ss < 512 || ss&(ss-1) != 0 {
		return nil, fmt.Errorf("bad sectorsize %d", ss)
	}
	var out []entry
	pos := ss
	for pos+32 <= len(b) {
		h := b[pos : pos+32]
		e := entry{
			sector: binary.LittleEndian.Uint64(h[0:]),
			flags:  binary.LittleEndian.Uint64(h[16:]),
		}
		nsect := binary.LittleEndian.Uint64(h[8:])
		mlen := binary.LittleEndian.Uint64(h[24:]) // mark string length; 0 for writes
		if e.sector == 0 && e.flags == 0 && nsect == 0 && mlen == 0 {
			break // zeroed tail
		}
		if nsect > uint64(len(b)) || mlen > uint64(len(b)) {
			return nil, fmt.Errorf("entry %d: absurd size nr_sectors=%d data_len=%d", len(out), nsect, mlen)
		}
		dlen := int(mlen)
		if e.flags&fMark != 0 {
			if 32+dlen > ss || pos+32+dlen > len(b) {
				return nil, fmt.Errorf("entry %d: mark overruns block", len(out))
			}
			e.mark = string(b[pos+32 : pos+32+dlen])
			pos += ss
		} else {
			pos += ss
			dlen = int(nsect) * 512
			if e.flags&fDiscard != 0 {
				dlen = 0 // a discard carries no payload
			}
			if pos+dlen > len(b) {
				return nil, fmt.Errorf("entry %d: data overruns log (pos %d len %d of %d)", len(out), pos, dlen, len(b))
			}
			e.data = b[pos : pos+dlen]
			pos += (dlen + ss - 1) / ss * ss
		}
		out = append(out, e)
	}
	if uint64(len(out)) != nr {
		return nil, fmt.Errorf("parsed %d entries, super says %d", len(out), nr)
	}
	return out, nil
}

// durable reports which entries before index end are guaranteed durable: the
// entries before the last flush (a PREFLUSH covers what completed before it),
// the payload of that flush entry only when it is also FUA (PREFLUSH orders the
// cache flush before its own data), and any later FUA write. A plain write
// after the last flush is not durable.
func durable(es []entry, end int) []bool {
	d := make([]bool, end)
	k := -1
	for i := 0; i < end; i++ {
		if es[i].flags&fFlush != 0 {
			k = i
		}
	}
	for i := 0; i < end; i++ {
		switch {
		case i < k:
			d[i] = true
		case i == k:
			d[i] = es[i].flags&fFUA != 0
		default:
			d[i] = es[i].flags&fFUA != 0
		}
	}
	return d
}

// tornWindow returns the half-open index range [lo, hi) of the log entries a
// torn state at the mark at index mark can add: from the entry after the mark
// up to, not including, the next flush entry (len(es) when none follows). The
// flush entry itself is outside the window: PREFLUSH orders the cache flush
// before its own data, so its payload is not in flight at the mark (a PREFLUSH
// bio issued before the mark can still have its data in flight, which the
// window misses). It panics
// when mark is not an index of es.
func tornWindow(es []entry, mark int) (lo, hi int) {
	if mark < 0 || mark >= len(es) {
		panic(fmt.Sprintf("tornWindow: mark %d outside log of %d entries", mark, len(es)))
	}
	hi = len(es)
	for i := mark + 1; i < len(es); i++ {
		if es[i].flags&fFlush != 0 {
			hi = i
			break
		}
	}
	return mark + 1, hi
}

// tornMembers returns the indexes in [lo, hi) of the writes a torn state can
// keep or drop: plain writes with a payload (no flush, FUA, discard or mark).
func tornMembers(es []entry, lo, hi int) []int {
	var s []int
	for i := lo; i < hi; i++ {
		if es[i].flags&(fFlush|fFUA|fDiscard|fMark) == 0 && len(es[i].data) > 0 {
			s = append(s, i)
		}
	}
	return s
}

// Bounds of subsets.
const (
	subsetsAll    = 8   // up to this many members, every subset is enumerated
	randomSubsets = 256 // beyond it, this many seeded random subsets
)

// enumerated reports whether subsets builds all 2^n subsets of n members. It
// is the one place that decides it, for subsets and for the sampled marker.
func enumerated(n int) bool { return n <= subsetsAll }

// sampledMark is the value of the sampled field of a torn line whose window of
// n members was sampled (built of the 2^n subsets), "" when it was enumerated.
func sampledMark(n, built int) string {
	if enumerated(n) {
		return ""
	}
	return fmt.Sprintf("%d/2^%d", built, n)
}

// subsets returns the subsets of n members to replay, each as n flags in member
// order. Up to subsetsAll members it returns all 2^n, in counting order
// (the empty set first). Beyond that it returns the empty set, the full set,
// every singleton, every leave-one-out set and randomSubsets random sets drawn
// from rand.NewPCG(seed, 0), without duplicates, in that order.
func subsets(n int, seed uint64) [][]bool {
	if enumerated(n) {
		out := make([][]bool, 0, 1<<n)
		for m := 0; m < 1<<n; m++ {
			s := make([]bool, n)
			for b := 0; b < n; b++ {
				s[b] = m>>(n-1-b)&1 == 1
			}
			out = append(out, s)
		}
		return out
	}
	var out [][]bool
	seen := map[string]bool{}
	add := func(s []bool) {
		k := maskString(s)
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	add(make([]bool, n))
	full := make([]bool, n)
	for i := range full {
		full[i] = true
	}
	add(full)
	for i := 0; i < n; i++ {
		one := make([]bool, n)
		one[i] = true
		add(one)
	}
	for i := 0; i < n; i++ {
		loo := append([]bool(nil), full...)
		loo[i] = false
		add(loo)
	}
	r := rand.New(rand.NewPCG(seed, 0))
	for k := 0; k < randomSubsets; k++ {
		s := make([]bool, n)
		for i := range s {
			s[i] = r.IntN(2) == 1
		}
		add(s)
	}
	return out
}

// maskString renders a subset as the digits of a torn state name: one per
// member in log order, "0" when there are no members.
func maskString(s []bool) string {
	if len(s) == 0 {
		return "0"
	}
	b := make([]byte, len(s))
	for i, v := range s {
		b[i] = '0'
		if v {
			b[i] = '1'
		}
	}
	return string(b)
}

// tornName is the state name of subset s ("torn:0b0101").
func tornName(s []bool) string { return "torn:0b" + maskString(s) }

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	logPath := fs.String("log", "", "dm-log-writes log file")
	base := fs.String("base", "", "pristine base image (state when logging began)")
	work := fs.String("work", "", "scratch directory")
	fsType := fs.String("fs", "", "ext4|xfs")
	variant := fs.String("variant", "", "variant name (copied into output)")
	flushes := fs.Bool("flushes", false, "also build the state after every flush")
	torn := fs.Bool("torn", false, "also build torn states: the flushed state plus a subset of the plain writes up to the next flush")
	seed := fs.Uint64("seed", 1, "seed of the random subsets -torn draws when a window holds over 8 writes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *logPath == "" || *base == "" || *work == "" || *fsType == "" || *variant == "" {
		return fmt.Errorf("-log -base -work -fs -variant are all required")
	}
	raw, err := os.ReadFile(*logPath)
	if err != nil {
		return err
	}
	es, err := parseLog(raw)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*work, 0o755); err != nil {
		return err
	}
	return replay(os.Stdout, es, *variant, replayOpts{flushes: *flushes, torn: *torn, seed: *seed}, func(es []entry, keep []bool) (map[string]string, error) {
		return materialise(*base, *work, *fsType, *variant, es, keep)
	})
}

// stateName is the state of a flushed crash state (see the package doc); a
// torn one is named by tornName.
const stateName = "flushed"

// replayOpts selects the extra crash states replay builds.
type replayOpts struct {
	flushes bool   // the state after every flush
	torn    bool   // the torn states at every probe mark
	seed    uint64 // seed of subsets
}

// crashState is one replayable point of a log.
type crashState struct {
	mark  string // mark name as logged by the probe
	state string // stateName or a tornName
	at    int    // entries [0, at) are candidates (the mark's index; a torn state's window end)
	keep  []bool // len at; true = the entry is kept (durable at the mark, or in the subset)
	// sampled is "<built>/2^<members>" for a torn state of a sampled window
	// (sampledMark), "" for an enumerated window and for a flushed state.
	sampled string
}

// crashStates returns one flushed state per probe mark after the last
// "setup" mark, in log order, each followed by its torn states with o.torn. The end mark dm-log-writes logs at removal is
// not a probe mark. With flushes, it also returns the state just after each
// flush entry after setup, named "f<index>". A log without a setup mark is
// an error.
func crashStates(es []entry, o replayOpts) ([]crashState, error) {
	setupAt := -1
	for i, e := range es {
		if e.flags&fMark != 0 && e.mark == "setup" {
			setupAt = i
		}
	}
	if setupAt < 0 {
		return nil, fmt.Errorf("no setup mark in log")
	}
	var out []crashState
	for i := setupAt + 1; i < len(es); i++ {
		if o.flushes && es[i].flags&fFlush != 0 {
			out = append(out, crashState{mark: fmt.Sprintf("f%d", i), state: stateName, at: i + 1, keep: durable(es, i+1)})
		}
		if es[i].flags&fMark == 0 || es[i].mark == "dm-log-writes-end" {
			continue
		}
		out = append(out, crashState{mark: es[i].mark, state: stateName, at: i, keep: durable(es, i)})
		if o.torn {
			out = append(out, tornStates(es, i, o.seed)...)
		}
	}
	return out, nil
}

// tornStates returns the torn states at the mark at index at: one per subset
// of the window's members (tornMembers), each keeping what is durable at the
// mark plus its subset, replayed in log order.
func tornStates(es []entry, at int, seed uint64) []crashState {
	lo, hi := tornWindow(es, at)
	members := tornMembers(es, lo, hi)
	base := durable(es, at)
	var out []crashState
	subs := subsets(len(members), seed)
	sampled := sampledMark(len(members), len(subs))
	for _, sub := range subs {
		keep := make([]bool, hi)
		copy(keep, base)
		for k, idx := range members {
			keep[idx] = sub[k]
		}
		out = append(out, crashState{mark: es[at].mark, state: tornName(sub), at: hi, keep: keep, sampled: sampled})
	}
	return out
}

// replay emits the d2r lines for log es: a header, then one line per crash
// state with what mat found on the materialised image, then OK.
func replay(w io.Writer, es []entry, variant string, o replayOpts, mat func(es []entry, keep []bool) (map[string]string, error)) error {
	sts, err := crashStates(es, o)
	if err != nil {
		return err
	}
	probe.EmitTo(w, "d2r", "variant", variant, "entries", len(es))
	for _, cs := range sts {
		r, err := mat(es[:cs.at], cs.keep)
		if err != nil {
			return fmt.Errorf("mark %s: %w", cs.mark, err)
		}
		kv := []any{"variant", variant, "mark", cs.mark, "state", cs.state}
		for _, k := range []string{"mount", "base_dir", "nd_dir", "file", "size", "content"} {
			v, ok := r[k]
			if !ok {
				return fmt.Errorf("mark %s: inspection lacks %s", cs.mark, k)
			}
			kv = append(kv, k, v)
		}
		if v, ok := r["zero_chunks"]; ok {
			kv = append(kv, "zero_chunks", v) // append_nofsync only
		}
		if v, ok := r["dat_size"]; ok {
			kv = append(kv, "dat_size", v) // nutsdb_meta only (B5 pilot)
		}
		for _, k := range []string{"x", "y", "d1f"} { // the names row D21 moved or made
			if v, ok := r[k]; ok {
				kv = append(kv, k, v)
			}
		}
		if cs.sampled != "" {
			kv = append(kv, "sampled", cs.sampled) // a torn state of a sampled window
		}
		probe.EmitTo(w, "d2r", kv...)
	}
	fmt.Fprintf(w, "PROBE d2r OK\n")
	return nil
}

// apply writes the kept, non-mark entries of es with a payload to w at their
// sector offsets, in log order.
func apply(w io.WriterAt, es []entry, keep []bool) error {
	for i, e := range es {
		if !keep[i] || e.flags&fMark != 0 || len(e.data) == 0 {
			continue
		}
		if _, err := w.WriteAt(e.data, int64(e.sector)*512); err != nil {
			return fmt.Errorf("apply entry %d: %w", i, err)
		}
	}
	return nil
}

// materialise builds an image from base with the kept writes of es applied,
// mounts it (recovery runs), inspects it and unmounts.
func materialise(base, work, fsType, variant string, es []entry, keep []bool) (map[string]string, error) {
	img := filepath.Join(work, "state.img")
	mnt := filepath.Join(work, "mnt")
	os.Remove(img)
	if out, err := exec.Command("cp", "--sparse=always", base, img).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("cp: %v: %s", err, out)
	}
	f, err := os.OpenFile(img, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	if err := apply(f, es, keep); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return nil, err
	}
	r := map[string]string{"base_dir": "?", "nd_dir": "?", "file": "?", "size": "-", "content": "-"}
	out, err := exec.Command("mount", "-t", fsType, "-o", "loop", img, mnt).CombinedOutput()
	if err != nil {
		r["mount"] = "fail"
		r["content"] = strings.TrimSpace(string(out))
		return r, nil
	}
	defer func() {
		if out, err := exec.Command("umount", mnt).CombinedOutput(); err != nil {
			exec.Command("umount", "-l", mnt).Run()
			fmt.Fprintf(os.Stderr, "replay: umount: %v: %s\n", err, out)
		}
	}()
	r["mount"] = "ok"
	r["base_dir"] = yesNo(isDir(filepath.Join(mnt, "base")))
	r["nd_dir"] = yesNo(isDir(filepath.Join(mnt, "nd")))
	if probe.IsClnRename(variant) { // row D21: which of the renamed names a power loss leaves
		r["x"] = nameState(filepath.Join(mnt, "base", "x"))
		r["y"] = nameState(filepath.Join(mnt, "base", "y"))
	} else if probe.IsCln(variant) { // the create variants: d1/f's existence
		r["d1f"] = nameState(filepath.Join(mnt, "base", "d1", "f"))
	}
	path := filepath.Join(mnt, "base", "a")
	if probe.IsL1(variant) {
		path = filepath.Join(mnt, "base", probe.L1File)
	} else if variant == probe.B5Variant {
		path = filepath.Join(mnt, "base", probe.B5MetaFile)
		r["dat_size"] = "absent"
		if st, err := os.Stat(filepath.Join(mnt, "base", probe.B5DatFile)); err == nil {
			r["dat_size"] = fmt.Sprint(st.Size())
		}
	} else if r["nd_dir"] == "yes" {
		path = filepath.Join(mnt, "nd", "a")
	}
	st, err := os.Stat(path)
	if err != nil {
		r["file"] = "absent"
		return r, nil
	}
	r["file"] = "present"
	r["size"] = fmt.Sprint(st.Size())
	b, err := os.ReadFile(path)
	if err != nil {
		r["content"] = "unreadable"
	} else {
		r["content"] = classify(variant, b)
		if variant == "append_nofsync" {
			r["zero_chunks"] = zeroChunks(b)
		}
	}
	return r, nil
}

// zeroChunks lists the 4 KiB chunks of b that are all zero bytes, as
// ranges ("3-5,9"); "-" = none.
func zeroChunks(b []byte) string {
	var out []string
	z := make([]byte, 4096)
	for i, lo := 0, -1; i <= (len(b)+4095)/4096; i++ { // i = the chunk count closes a last range
		end := min((i+1)*4096, len(b))
		isZero := i*4096 < len(b) && bytes.Equal(b[i*4096:end], z[:end-i*4096])
		switch {
		case isZero && lo < 0:
			lo = i
		case !isZero && lo >= 0:
			if lo == i-1 {
				out = append(out, fmt.Sprint(lo))
			} else {
				out = append(out, fmt.Sprintf("%d-%d", lo, i-1))
			}
			lo = -1
		}
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ",")
}

// classify names what the probe file holds. Every variant: "empty" (0
// bytes), "zeros" (all zero bytes), "other". The create variants and
// renameover_nofsync: "full" (the 4096 bytes of 'A' written); also "old" for
// renameover_nofsync (the 4096 bytes of 'O' it replaced); also "dirty" for
// dirty_file_fsync_rename (the 'B' its 1-byte pwrite left at offset 0 of a).
// append_nofsync: "prefix" (every byte equals the appended content at its
// offset, so the size says how much of the append persisted) or "hole" (some
// byte differs, and every byte that differs is zero) instead of other. The
// trunc_* variants (row D9): probe.ClassifyTrunc.
func classify(variant string, b []byte) string {
	if variant == probe.B5Variant {
		return classifyB5(b)
	}
	if probe.IsL1(variant) {
		return classifyL1(b)
	}
	if probe.IsTrunc(variant) {
		return probe.ClassifyTrunc(variant, b) // row D9
	}
	if probe.IsPageEnd(variant) {
		return probe.ClassifyPageEnd(variant, b) // the page-end probe (../pageend)
	}
	if variant == probe.ClnDirtyRename && len(b) == 4096 && b[0] == probe.ClnByte &&
		bytes.Equal(b[1:], bytes.Repeat([]byte{'A'}, 4095)) {
		return "dirty" // row D21's 1-byte write landed
	}
	switch {
	case len(b) == 0:
		return "empty"
	case variant != "append_nofsync" && bytes.Equal(b, bytes.Repeat([]byte{'A'}, 4096)):
		return "full"
	case variant == "renameover_nofsync" && bytes.Equal(b, bytes.Repeat([]byte{'O'}, 4096)):
		return "old"
	case bytes.Equal(b, make([]byte, len(b))):
		return "zeros"
	case variant != "append_nofsync" || len(b) > probe.AppendChunks*4096:
		return "other"
	}
	hole := false
	for i, c := range b {
		if c != probe.AppendByte(i/4096) {
			if c != 0 {
				return "other"
			}
			hole = true
		}
	}
	if hole {
		return "hole"
	}
	return "prefix"
}

// classifyB5 names what bucket.Meta holds in the B5 pilot: "empty", "zeros" (all zero bytes; at
// size B5MetaLen this is the sim's size-ahead state, whose first header read panics nutsdb),
// "full" (the written bytes), "prefix" (a shorter correct prefix), "hole" (some zero, some
// written), "other".
func classifyB5(b []byte) string {
	want := probe.B5Meta()
	switch {
	case len(b) == 0:
		return "empty"
	case bytes.Equal(b, want):
		return "full"
	case bytes.Equal(b, make([]byte, len(b))):
		return "zeros"
	case len(b) < len(want) && bytes.Equal(b, want[:len(b)]):
		return "prefix"
	case len(b) <= len(want):
		for i, c := range b {
			if c != want[i] && c != 0 {
				return "other"
			}
		}
		return "hole"
	}
	return "other"
}

// classifyL1 is probe.ClassifyL1, which disk/conform_test.go classifies the sim with too.
func classifyL1(b []byte) string { return probe.ClassifyL1(b) }

func isDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// nameState is p's existence for a row D21 name: "present" or "absent".
func nameState(p string) string {
	if _, err := os.Stat(p); err == nil {
		return "present"
	}
	return "absent"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// Fixture is one committed measurement: provenance plus the observations.
type Fixture = probe.Fixture

func cmdAssemble(args []string) error {
	fs := flag.NewFlagSet("assemble", flag.ContinueOnError)
	var fx Fixture
	fs.StringVar(&fx.Row, "row", "", "grounding row id(s), comma separated")
	fs.StringVar(&fx.FS, "fs", "", "filesystem type")
	fs.StringVar(&fx.Kernel, "kernel", "", "uname -r")
	fs.StringVar(&fx.Mkfs, "mkfs", "", "mkfs command line")
	fs.StringVar(&fx.Mount, "mount", "", "mount options as the kernel reports them")
	fs.StringVar(&fx.Tool, "tool", "", "tool versions")
	envDir := fs.String("env", "", "directory with one file per recorded setting")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fx.Date = time.Now().UTC().Format("2006-01-02")
	if *envDir == "" {
		return fmt.Errorf("-env is required")
	}
	ents, err := os.ReadDir(*envDir)
	if err != nil {
		return err
	}
	fx.Env = map[string]string{}
	for _, de := range ents {
		b, err := os.ReadFile(filepath.Join(*envDir, de.Name()))
		if err != nil {
			return err
		}
		fx.Env[de.Name()] = strings.TrimRight(string(b), "\n")
	}
	for _, p := range fs.Args() {
		fh, err := os.Open(p)
		if err != nil {
			return err
		}
		obs, err := probe.Parse(fh)
		fh.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		fx.Obs = append(fx.Obs, obs...)
	}
	if err := fx.Validate(); err != nil {
		return err
	}
	enc := json.NewEncoder(io.Writer(os.Stdout))
	enc.SetIndent("", " ")
	return enc.Encode(fx)
}
