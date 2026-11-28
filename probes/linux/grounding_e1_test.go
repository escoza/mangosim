package linux

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// rowObs is one replayed crash state of the d3, d7 or d9 fixtures, in log order.
type rowObs struct {
	mark, file, content, zero string
	size                      int
}

// loadRow reads probes/linux/testdata/<row>-<fs>.json (row d3 or d7): its
// d2r observations of variant, in log order (rowStates), and of no other
// variant.
func loadRow(t *testing.T, row, fs, variant string) []rowObs {
	t.Helper()
	name := row + "-" + fs + ".json"
	fx, err := loadFixture(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	byVariant := rowStates(t, name, fx, row, fs)
	for v := range byVariant {
		if v != variant {
			t.Fatalf("%s %s: a state of variant %s, want only %s", row, fs, v, variant)
		}
	}
	out := byVariant[variant]
	if len(out) < 6 {
		t.Fatalf("%s %s: %d states, want the 6 marks at least", row, fs, len(out))
	}
	return out
}

// rowStates is fixture name's d2r observations per variant, in log order,
// after checking the fixture is for row and fs and every state mounted and
// is a flushed state.
func rowStates(t *testing.T, name string, fx probe.Fixture, row, fs string) map[string][]rowObs {
	t.Helper()
	if fx.FS != fs || fx.Row != strings.ToUpper(row) {
		t.Fatalf("%s is for fs %q row %q, want %q %q", name, fx.FS, fx.Row, fs, strings.ToUpper(row))
	}
	out := map[string][]rowObs{}
	for _, o := range fx.Obs {
		if o.ID != "d2r" || o.KV["mark"] == "" {
			continue
		}
		v := o.KV["variant"]
		if o.KV["mount"] != "ok" || o.KV["state"] != "flushed" {
			t.Fatalf("%s %s: not a mounted flushed state of %s: %v", name, row, v, o.KV)
		}
		n, err := strconv.Atoi(o.KV["size"])
		if err != nil && o.KV["file"] == "present" {
			t.Fatalf("%s %s %s: size %q", name, v, o.KV["mark"], o.KV["size"])
		}
		out[v] = append(out[v], rowObs{o.KV["mark"], o.KV["file"], o.KV["content"], o.KV["zero_chunks"], n})
	}
	return out
}

// d3Problems checks the D3 claim on one fixture's append_nofsync states: the
// durable file is always an in-order prefix of the append (never a byte of
// other data, never a zero hole followed by data), its size never shrinks,
// the last state holds the whole append, and a zero-filled part is allowed
// only where tail says so: a tail of whole chunks up to the size (ext4,
// dioread_nolock), never under XFS.
func d3Problems(obs []rowObs, tail bool) []string {
	var bad []string
	prev := 0
	for _, o := range obs {
		switch {
		case o.file != "present":
			bad = append(bad, fmt.Sprintf("%s: file %s; it was durable before setup", o.mark, o.file))
		case o.content == "hole" && tail:
			if !zeroTail(o.zero, o.size) {
				bad = append(bad, fmt.Sprintf("%s: zero chunks %q are not a tail of the %d-byte file", o.mark, o.zero, o.size))
			}
		case o.content != "empty" && o.content != "prefix":
			bad = append(bad, fmt.Sprintf("%s: content %s, size %d: not an in-order prefix", o.mark, o.content, o.size))
		}
		if o.size < prev {
			bad = append(bad, fmt.Sprintf("%s: size %d after %d", o.mark, o.size, prev))
		}
		prev = o.size
	}
	if last := obs[len(obs)-1]; last.size != probe.AppendChunks*4096 || last.content != "prefix" {
		bad = append(bad, fmt.Sprintf("last state %s: %d bytes %s, want the whole append", last.mark, last.size, last.content))
	}
	return bad
}

// zeroTail reports whether zero (the replay's zero_chunks: "lo" or
// "lo-hi") is one range of whole chunks that ends at the last chunk of a
// size-byte file and leaves data before it.
func zeroTail(zero string, size int) bool {
	n := size / 4096
	lo, hi, ok := strings.Cut(zero, "-")
	if !ok {
		hi = lo
	}
	l, err1 := strconv.Atoi(lo)
	h, err2 := strconv.Atoi(hi)
	return size%4096 == 0 && err1 == nil && err2 == nil && 0 < l && l <= h && h == n-1
}

// D3: an un-fsynced append persists as an in-order prefix on XFS (5 runs:
// 3 recorded on 2026-11-05, every state a prefix); on ext4 (5 runs) the
// data is a prefix too, but the committed size may run ahead of it over
// chunks that read as zeros (2 of 5 runs, at the 45 s mark; chunks 36-39
// of 40 in the run that recorded which). The committed fixtures are a run with the zero tail (ext4) and a
// prefix-only run (XFS).
func TestGrounding_D3(t *testing.T) {
	for fs, tail := range map[string]bool{"ext4": true, "xfs": false} {
		for _, b := range d3Problems(loadRow(t, "d3", fs, "append_nofsync"), tail) {
			t.Errorf("%s: %s", fs, b)
		}
	}
	// The committed ext4 run is the one with the zero tail, so the
	// fixture keeps the state that TornOrdered alone cannot make.
	if !slices.ContainsFunc(loadRow(t, "d3", "ext4", "append_nofsync"), func(o rowObs) bool { return o.content == "hole" }) {
		t.Error("d3-ext4.json has no zero-tail state; the doc cites one")
	}
}

// d3Problems rejects what the D3 claim rules out, and accepts the shapes
// the real runs showed.
func TestGrounding_D3Rejects(t *testing.T) {
	full := rowObs{"f9", "present", "prefix", "-", probe.AppendChunks * 4096}
	for _, c := range []struct {
		name string
		o    rowObs
		tail bool
		bad  bool
	}{
		{"prefix", rowObs{"n30", "present", "prefix", "-", 98304}, false, false},
		{"empty", rowObs{"n5", "present", "empty", "-", 0}, false, false},
		{"zero tail on ext4", rowObs{"n45", "present", "hole", "36-39", 163840}, true, false},
		{"one zero chunk at the end", rowObs{"n45", "present", "hole", "39", 163840}, true, false},
		{"zero tail on xfs", rowObs{"n45", "present", "hole", "36-39", 163840}, false, true},
		{"zero hole in the middle", rowObs{"n45", "present", "hole", "20-25", 163840}, true, true},
		{"two zero ranges", rowObs{"n45", "present", "hole", "3,36-39", 163840}, true, true},
		{"all zero", rowObs{"n45", "present", "hole", "0-39", 163840}, true, true},
		{"zeros", rowObs{"n45", "present", "zeros", "0-39", 163840}, true, true},
		{"other data", rowObs{"n45", "present", "other", "-", 163840}, true, true},
		{"file lost", rowObs{"n45", "absent", "-", "", 0}, true, true},
	} {
		obs := []rowObs{{"n0", "present", "empty", "-", 0}, c.o, full}
		if got := d3Problems(obs, c.tail); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %v, want failure=%v", c.name, got, c.bad)
		}
	}
	if got := d3Problems([]rowObs{{"n1", "present", "prefix", "-", 8192}, {"n5", "present", "prefix", "-", 4096}, full}, true); len(got) == 0 {
		t.Error("a size that shrinks passes")
	}
	if got := d3Problems([]rowObs{{"n0", "present", "empty", "-", 0}, {"n45", "present", "prefix", "-", 8192}}, true); len(got) == 0 {
		t.Error("an append that never fully persisted passes")
	}
}

// d7Want is the D7 result per mark, which held in every run (ext4 5 of 5,
// XFS 3 of 3): the file renamed over a durable one holds the old data until
// the rename commits and the new data from then on, never empty or zeros.
var d7Want = map[string]map[string]string{
	"ext4": {"n0": "old", "n1": "old", "n5": "old", "n10": "full", "n30": "full", "n45": "full"},
	"xfs":  {"n0": "old", "n1": "old", "n5": "old", "n10": "old", "n30": "old", "n45": "full"},
}

// D7: a rename over a durable name of a file whose data was never fsynced
// does not lose the data on ext4 (auto_da_alloc) or XFS: old or new, at
// every mark.
func TestGrounding_D7(t *testing.T) {
	for fs, want := range d7Want {
		obs := loadRow(t, "d7", fs, "renameover_nofsync")
		seen := map[string]bool{}
		for _, o := range obs {
			seen[o.mark] = true
			if o.file != "present" || o.size != 4096 || o.content != want[o.mark] {
				t.Errorf("%s %s: %s %d bytes %s, want %s", fs, o.mark, o.file, o.size, o.content, want[o.mark])
			}
		}
		if len(seen) != len(want) {
			t.Errorf("%s: marks %v, want %d", fs, seen, len(want))
		}
	}
}

// d9State is one D9 crash state.
type d9State struct {
	content string // the replay's class of the file (probe.ClassifyTrunc): old, new, ...
	size    int    // the file's size after the power loss, in bytes
}

// The D9 states the runs hold.
var (
	d9Old   = d9State{"old", 65536}   // the durable 16 blocks, before the shrink
	d9Part  = d9State{"new", 20580}   // shrunk to 5 blocks + 100 B, the kept bytes intact
	d9Block = d9State{"new", 32768}   // shrunk to 8 blocks, the kept bytes intact
	d9Small = d9State{"old", 4096}    // trunc_up_full's 4 KiB file before the grow's fsync
	d9Grown = d9State{"new", 1048576} // grown to 1 MiB, the new part zeros
)

// d9Want is the D9 result per fs, variant and mark: the states a run may
// hold there, as the 12 runs held them (6.1.190, 6.18.60 and 7.2.15, 2 runs
// each per fs). A shrink with no fsync is the old file until the journal
// commits it, then the new size with the kept bytes intact; XFS's unaligned
// shrink at n30 was old on 6.18.60 and new on 6.1.190 and 7.2.15 (a race
// with the 30 s commit). With an fsync the shrink is new at every mark. The
// grow under a full filesystem is the old 4 KiB file at "truncated" (power
// loss before its fsync) and 1 MiB at every mark after it. No run held
// zeros, a hole or another size.
var d9Want = map[string]map[string]map[string][]d9State{
	"ext4": {
		probe.TruncDownPart:  {"n0": {d9Old}, "n1": {d9Old}, "n5": {d9Old}, "n10": {d9Part}, "n30": {d9Part}, "n45": {d9Part}},
		probe.TruncDownBlock: {"n0": {d9Old}, "n1": {d9Old}, "n5": {d9Old}, "n10": {d9Block}, "n30": {d9Block}, "n45": {d9Block}},
		probe.TruncDownFsync: {"n0": {d9Part}, "n1": {d9Part}, "n5": {d9Part}, "n10": {d9Part}, "n30": {d9Part}, "n45": {d9Part}},
		probe.TruncUpFull:    {"truncated": {d9Small}, "n0": {d9Grown}, "n1": {d9Grown}, "n5": {d9Grown}, "n10": {d9Grown}, "n30": {d9Grown}, "n45": {d9Grown}},
	},
	"xfs": {
		probe.TruncDownPart:  {"n0": {d9Old}, "n1": {d9Old}, "n5": {d9Old}, "n10": {d9Old}, "n30": {d9Old, d9Part}, "n45": {d9Part}},
		probe.TruncDownBlock: {"n0": {d9Old}, "n1": {d9Old}, "n5": {d9Old}, "n10": {d9Old}, "n30": {d9Old}, "n45": {d9Block}},
		probe.TruncDownFsync: {"n0": {d9Part}, "n1": {d9Part}, "n5": {d9Part}, "n10": {d9Part}, "n30": {d9Part}, "n45": {d9Part}},
		probe.TruncUpFull:    {"truncated": {d9Small}, "n0": {d9Grown}, "n1": {d9Grown}, "n5": {d9Grown}, "n10": {d9Grown}, "n30": {d9Grown}, "n45": {d9Grown}},
	},
}

// d9WantOps is each D9 variant's ftruncate and fsync results in log order,
// "<op> <err> <size>", the same on both filesystems and every kernel: the
// grow on a full filesystem returns ok, and so does its fsync.
var d9WantOps = map[string][]string{
	probe.TruncDownPart:  {"ftruncate ok 20580"},
	probe.TruncDownBlock: {"ftruncate ok 32768"},
	probe.TruncDownFsync: {"ftruncate ok 20580", "fsync ok 20580"},
	probe.TruncUpFull:    {"ftruncate ok 1048576", "fsync ok 1048576"},
}

// d9CopyOf is the run that testdata/d9-<fs>.json, the D9 row's fixture
// links, are byte copies of.
const d9CopyOf = "6.18.60/r7"

// d9Problems lists where D9 fixture name (filesystem fs) differs from
// d9Want and d9WantOps: a state outside its mark's set, a mark missing or
// held twice, a variant missing or not in the table, an op result.
func d9Problems(t *testing.T, name, fs string, fx probe.Fixture) []string {
	t.Helper()
	want, ok := d9Want[fs]
	if !ok {
		return []string{fmt.Sprintf("%s: fs %q has no D9 table", name, fs)}
	}
	var bad []string
	byVariant := rowStates(t, name, fx, "d9", fs)
	for _, v := range slices.Sorted(maps.Keys(byVariant)) {
		if want[v] == nil {
			bad = append(bad, fmt.Sprintf("%s: variant %s is not in the D9 table", name, v))
		}
	}
	ops := map[string][]string{}
	for _, o := range fx.Obs {
		if op := o.KV["op"]; o.ID == "d2" && (op == "ftruncate" || op == "fsync") {
			ops[o.KV["variant"]] = append(ops[o.KV["variant"]], op+" "+o.KV["err"]+" "+o.KV["size"])
		}
	}
	for _, v := range slices.Sorted(maps.Keys(want)) {
		held := map[string]int{}
		for _, o := range byVariant[v] {
			held[o.mark]++
			if o.file != "present" || !slices.Contains(want[v][o.mark], d9State{o.content, o.size}) {
				bad = append(bad, fmt.Sprintf("%s %s %s: %s %d bytes %s, want one of %v", name, v, o.mark, o.file, o.size, o.content, want[v][o.mark]))
			}
		}
		for _, m := range slices.Sorted(maps.Keys(want[v])) {
			if held[m] != 1 {
				bad = append(bad, fmt.Sprintf("%s %s: %d states at mark %s, want 1", name, v, held[m], m))
			}
		}
		if !slices.Equal(ops[v], d9WantOps[v]) {
			bad = append(bad, fmt.Sprintf("%s %s: ops %q, want %q", name, v, ops[v], d9WantOps[v]))
		}
	}
	return bad
}

// D9: a truncate-down with no fsync is durable with the journal commit and
// never torn, with an fsync at once; a growing truncate on a full ext4 or
// XFS succeeds and survives power loss after its fsync. Every run of every
// kernel is checked against d9Want, not only the linked copies.
func TestGrounding_D9(t *testing.T) {
	for _, name := range d9Fixtures {
		top, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		run, err := os.ReadFile(filepath.Join("testdata", d9CopyOf, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(top, run) {
			t.Errorf("testdata/%s is not a byte copy of testdata/%s/%s", name, d9CopyOf, name)
		}
	}
	runs := kernelRuns(t)
	checked := 0
	for _, set := range slices.Sorted(maps.Keys(runs)) {
		for _, r := range runs[set] {
			for _, name := range d9Fixtures {
				fx, ok := r.fxs[name]
				if !ok {
					continue
				}
				checked++
				fs := strings.TrimSuffix(strings.TrimPrefix(name, "d9-"), ".json")
				for _, b := range d9Problems(t, "testdata/"+r.dir+"/"+name, fs, fx) {
					t.Error(b)
				}
			}
		}
	}
	if want := len(d9Kernels) * d9MinRuns * len(d9Fixtures); checked < want {
		t.Errorf("%d D9 runs checked, want at least %d (%v, %d runs each, %v)", checked, want, d9Kernels, d9MinRuns, d9Fixtures)
	}
}

// TestD9ProblemsRejects: d9Problems finds each way a run can break the D9
// table, one problem line per broken mark, variant or op list, and none on
// the real runs it edits.
func TestD9ProblemsRejects(t *testing.T) {
	// at is the index of variant v's d2r state at mark m.
	at := func(obs []probe.Obs, v, m string) int {
		i := slices.IndexFunc(obs, func(o probe.Obs) bool {
			return o.ID == "d2r" && o.KV["variant"] == v && o.KV["mark"] == m
		})
		if i < 0 {
			t.Fatalf("no d2r state of %s at %s", v, m)
		}
		return i
	}
	// with is o with key k set to val, its KV map copied.
	with := func(o probe.Obs, k, val string) probe.Obs {
		kv := maps.Clone(o.KV)
		kv[k] = val
		return probe.Obs{ID: o.ID, Status: o.Status, KV: kv}
	}
	var upFullMissing []string
	for _, m := range slices.Sorted(maps.Keys(d9Want["ext4"][probe.TruncUpFull])) {
		upFullMissing = append(upFullMissing, probe.TruncUpFull+": 0 states at mark "+m+",")
	}
	for _, c := range []struct {
		name string                            // the break
		edit func(obs []probe.Obs) []probe.Obs // makes it on a copy of the run's observations
		want []string                          // a substring of each problem line, in order
	}{
		{"the real run", func(obs []probe.Obs) []probe.Obs { return obs }, nil},
		{"duplicate mark", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.TruncDownPart, "n5")
			return slices.Insert(obs, i+1, obs[i])
		}, []string{probe.TruncDownPart + ": 2 states at mark n5, want 1"}},
		{"duplicate mark, the grow", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.TruncUpFull, "n45")
			return slices.Insert(obs, i+1, obs[i])
		}, []string{probe.TruncUpFull + ": 2 states at mark n45, want 1"}},
		{"missing mark", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.TruncDownPart, "n5")
			return slices.Delete(obs, i, i+1)
		}, []string{probe.TruncDownPart + ": 0 states at mark n5, want 1"}},
		{"extra mark", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.TruncDownPart, "n45")
			return slices.Insert(obs, i+1, with(obs[i], "mark", "n60"))
		}, []string{probe.TruncDownPart + " n60: present "}},
		{"unknown variant", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.TruncDownPart, "n45")
			return slices.Insert(obs, i+1, with(obs[i], "variant", "trunc_sideways"))
		}, []string{"variant trunc_sideways is not in the D9 table"}},
		{"missing variant", func(obs []probe.Obs) []probe.Obs {
			return slices.DeleteFunc(obs, func(o probe.Obs) bool {
				return o.ID == "d2r" && o.KV["variant"] == probe.TruncUpFull
			})
		}, upFullMissing},
		{"op result", func(obs []probe.Obs) []probe.Obs {
			i := slices.IndexFunc(obs, func(o probe.Obs) bool {
				return o.ID == "d2" && o.KV["variant"] == probe.TruncUpFull && o.KV["op"] == "ftruncate"
			})
			obs[i] = with(obs[i], "err", "ENOSPC")
			return obs
		}, []string{probe.TruncUpFull + ": ops "}},
	} {
		for _, fs := range []string{"ext4", "xfs"} {
			name := "d9-" + fs + ".json"
			fx, err := loadFixture(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			fx.Obs = c.edit(slices.Clone(fx.Obs))
			got := d9Problems(t, name, fs, fx)
			ok := len(got) == len(c.want)
			for i := 0; ok && i < len(got); i++ {
				ok = strings.Contains(got[i], c.want[i])
			}
			if !ok {
				t.Errorf("%s %s: problems %q, want one line each holding %q", c.name, fs, got, c.want)
			}
		}
	}
}

// d10OpLine is one spc_* op line of a D10 fixture, as d10WantOps lists it:
// "fill fsync=<err>"; "space <phase> bfree=<n>"; "open <phase> <file> <err>";
// "pwrite <phase> <file> n=<n> off=<off> w=<w> err=<err> size=<size>"; "fsync <phase> <file>
// err=<err> size=<size>"; "free <err>"; for the name-op variants "mkdir|unlink <phase> <file>
// <err>", "rename|link <phase> <file> to=<to> <err>", "dirsync <phase> <dir> err=<err>
// size=<size>" and "dirfill <dir> n=<names> size=<size>".
func d10OpLine(o probe.Obs) (string, bool) {
	op := o.KV["op"]
	if o.ID != "d2" || op == "" {
		return "", false
	}
	switch op {
	case "fill":
		return "fill fsync=" + o.KV["fsync"], true
	case "space":
		return "space " + o.KV["phase"] + " bfree=" + o.KV["bfree"], true
	case "open":
		return "open " + o.KV["phase"] + " " + o.KV["file"] + " " + o.KV["err"], true
	case "pwrite":
		return fmt.Sprintf("pwrite %s %s n=%s off=%s w=%s err=%s size=%s", o.KV["phase"], o.KV["file"], o.KV["n"], o.KV["off"], o.KV["w"], o.KV["err"], o.KV["size"]), true
	case "fsync":
		return "fsync " + o.KV["phase"] + " " + o.KV["file"] + " err=" + o.KV["err"] + " size=" + o.KV["size"], true
	case "free":
		return "free " + o.KV["err"], true
	case "mkdir", "unlink":
		return op + " " + o.KV["phase"] + " " + o.KV["file"] + " " + o.KV["err"], true
	case "rename", "link":
		return op + " " + o.KV["phase"] + " " + o.KV["file"] + " to=" + o.KV["to"] + " " + o.KV["err"], true
	case "dirsync":
		return "dirsync " + o.KV["phase"] + " " + o.KV["file"] + " err=" + o.KV["err"] + " size=" + o.KV["size"], true
	case "dirfill":
		return "dirfill " + o.KV["file"] + " n=" + o.KV["n"] + " size=" + o.KV["size"], true
	}
	return "", false
}

// d10Want is the D10 result per fs, variant and op position: the op lines a
// run may hold there, in log order, as the 12 runs held them (6.1.190,
// 6.18.60 and 7.2.15, 2 runs each per fs; the two runs of every cell agreed
// and the three kernels gave byte-identical cells, so each position is one
// line). Filled from the committed fixtures: the numbers are measured, not
// derived. On ext4 an allocating write from a block-aligned offset with no
// free space fails whole (w=-1, nothing lands: the size by fstat is
// unchanged) and with 2 free blocks lands a prefix returned as a successful
// short write (w=8192 of 16384, err=ok); from an unaligned offset it does
// not fail whole even at zero — the part inside blocks the file already
// holds lands and the errno is swallowed into a short success (w=3096 at
// zero, w=11288 at small) — syscall level, one raw pwrite: a Go WriteAt of 16384
// bytes sees (8192, ENOSPC), the loop's reading of that short success plus
// the next call's ENOSPC, the same guest shape the sim's fileWrite gives
// with the count and errno together (host/fs.go:473-508); on XFS
// nothing landed in any run, even the 16384-byte hole write at offset 32768
// with 2 free blocks (cause not measured: allocation
// group, or XFS's per-write worst-case extent reservation), and a create fails
// with ENOSPC even with 2 blocks free. An overwrite of allocated blocks
// succeeded on both, at every phase, in every run. The later three variants:
// a len-0 pwrite returns (0, ok) at 0 and at the file's end on both, at
// every phase; a write inside blocks the file already holds succeeds at
// zero on both (the 1000 bytes at 6000 of the 6000-byte file, inside its
// partly filled last block), and a write that crosses into a new block with
// 2 blocks free lands whole on both (4000 bytes: 1 new block); an extending
// 16384-byte write from the unaligned offset 1000 of a 1000-byte file lands
// exactly the part inside the file's held first block at zero on both
// (w=3096, the boundary 4096 minus the offset, returned as a successful
// short write, the errno swallowed) and on ext4 at small lands 2 more
// blocks, w=11288 (the boundary 12288 minus the offset), while XFS at small
// still lands only 3096 (its whole-write refusal for a 16384-byte write
// with 2 free blocks, as spc_extend and spc_hole measured). So a short
// write's landed count always ends at a block boundary of the file offset —
// measured now from an unaligned offset too, not only block-aligned ones.
var d10Want = map[string]map[string][][]string{
	"ext4": {
		probe.SpcOverwrite: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero pre n=4096 off=0 w=4096 err=ok size=16384"},
			{"fsync zero pre err=ok size=16384"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small pre n=4096 off=0 w=4096 err=ok size=16384"},
			{"fsync small pre err=ok size=16384"},
		},
		probe.SpcOverwriteMulti: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero pre n=16384 off=0 w=16384 err=ok size=16384"},
			{"fsync zero pre err=ok size=16384"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small pre n=16384 off=0 w=16384 err=ok size=16384"},
			{"fsync small pre err=ok size=16384"},
		},
		probe.SpcExtend: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero xa n=16384 off=4096 w=-1 err=ENOSPC size=4096"},
			{"fsync zero xa err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small xb n=16384 off=4096 w=8192 err=ok size=12288"},
			{"fsync small xb err=ok size=12288"},
		},
		probe.SpcCreate: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"open zero c1 ok"},
			{"pwrite zero c1 n=16384 off=0 w=-1 err=ENOSPC size=0"},
			{"fsync zero c1 err=ok size=0"},
			{"free ok"},
			{"space small bfree=2623"},
			{"open small c2 ok"},
			{"pwrite small c2 n=16384 off=0 w=8192 err=ok size=8192"},
			{"fsync small c2 err=ok size=8192"},
		},
		probe.SpcHole: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero h1 n=16384 off=32768 w=-1 err=ENOSPC size=65536"},
			{"fsync zero h1 err=ok size=65536"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small h2 n=16384 off=32768 w=8192 err=ok size=65536"},
			{"fsync small h2 err=ok size=65536"},
		},
		probe.SpcZerolen: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero za n=0 off=0 w=0 err=ok size=4096"},
			{"fsync zero za err=ok size=4096"},
			{"pwrite zero za n=0 off=4096 w=0 err=ok size=4096"},
			{"fsync zero za err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small zb n=0 off=0 w=0 err=ok size=4096"},
			{"fsync small zb err=ok size=4096"},
			{"pwrite small zb n=0 off=4096 w=0 err=ok size=4096"},
			{"fsync small zb err=ok size=4096"},
		},
		probe.SpcTail: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero ta n=1000 off=6000 w=1000 err=ok size=7000"},
			{"fsync zero ta err=ok size=7000"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small tb n=4000 off=6000 w=4000 err=ok size=10000"},
			{"fsync small tb err=ok size=10000"},
		},
		probe.SpcUnaligned: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"pwrite zero ua n=16384 off=1000 w=3096 err=ok size=4096"},
			{"fsync zero ua err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"pwrite small ub n=16384 off=1000 w=11288 err=ok size=12288"},
			{"fsync small ub err=ok size=12288"},
		},
		probe.SpcEmpty: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"open zero e1 ok"},
			{"fsync zero e1 err=ok size=0"},
			{"dirsync zero base err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"open small e2 ok"},
			{"fsync small e2 err=ok size=0"},
			{"dirsync small base err=ok size=4096"},
		},
		probe.SpcMkdir: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"mkdir zero m1 ENOSPC"},
			{"dirsync zero base err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"mkdir small m2 ok"},
			{"dirsync small base err=ok size=4096"},
		},
		probe.SpcRenameOver: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"rename zero os1 to=od1 ok"},
			{"dirsync zero base err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"rename small os2 to=od2 ok"},
			{"dirsync small base err=ok size=4096"},
		},
		probe.SpcRenameNew: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"rename zero ns1 to=nn1 ok"},
			{"dirsync zero base err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"rename small ns2 to=nn2 ok"},
			{"dirsync small base err=ok size=4096"},
		},
		probe.SpcRenameFull: {
			{"dirfill fd1 n=15 size=4096"},
			{"dirfill fd2 n=15 size=4096"},
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"rename zero fs1 to=fd1/long ENOSPC"},
			{"dirsync zero fd1 err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"rename small fs2 to=fd2/long ok"},
			{"dirsync small fd2 err=ok size=12288"},
		},
		probe.SpcLink: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"link zero lk1 to=ln1 ok"},
			{"dirsync zero base err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"link small lk2 to=ln2 ok"},
			{"dirsync small base err=ok size=4096"},
		},
		probe.SpcUnlink: {
			{"fill fsync=ok"},
			{"space zero bfree=2621"},
			{"unlink zero ul1 ok"},
			{"dirsync zero base err=ok size=4096"},
			{"free ok"},
			{"space small bfree=2623"},
			{"unlink small ul2 ok"},
			{"dirsync small base err=ok size=4096"},
		},
	},
	"xfs": {
		probe.SpcOverwrite: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero pre n=4096 off=0 w=4096 err=ok size=16384"},
			{"fsync zero pre err=ok size=16384"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small pre n=4096 off=0 w=4096 err=ok size=16384"},
			{"fsync small pre err=ok size=16384"},
		},
		probe.SpcOverwriteMulti: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero pre n=16384 off=0 w=16384 err=ok size=16384"},
			{"fsync zero pre err=ok size=16384"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small pre n=16384 off=0 w=16384 err=ok size=16384"},
			{"fsync small pre err=ok size=16384"},
		},
		probe.SpcExtend: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero xa n=16384 off=4096 w=-1 err=ENOSPC size=4096"},
			{"fsync zero xa err=ok size=4096"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small xb n=16384 off=4096 w=-1 err=ENOSPC size=4096"},
			{"fsync small xb err=ok size=4096"},
		},
		probe.SpcCreate: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"open zero c1 ENOSPC"},
			{"free ok"},
			{"space small bfree=6"},
			{"open small c2 ENOSPC"},
		},
		probe.SpcHole: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero h1 n=16384 off=32768 w=-1 err=ENOSPC size=65536"},
			{"fsync zero h1 err=ok size=65536"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small h2 n=16384 off=32768 w=-1 err=ENOSPC size=65536"},
			{"fsync small h2 err=ok size=65536"},
		},
		probe.SpcZerolen: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero za n=0 off=0 w=0 err=ok size=4096"},
			{"fsync zero za err=ok size=4096"},
			{"pwrite zero za n=0 off=4096 w=0 err=ok size=4096"},
			{"fsync zero za err=ok size=4096"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small zb n=0 off=0 w=0 err=ok size=4096"},
			{"fsync small zb err=ok size=4096"},
			{"pwrite small zb n=0 off=4096 w=0 err=ok size=4096"},
			{"fsync small zb err=ok size=4096"},
		},
		probe.SpcTail: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero ta n=1000 off=6000 w=1000 err=ok size=7000"},
			{"fsync zero ta err=ok size=7000"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small tb n=4000 off=6000 w=4000 err=ok size=10000"},
			{"fsync small tb err=ok size=10000"},
		},
		probe.SpcUnaligned: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"pwrite zero ua n=16384 off=1000 w=3096 err=ok size=4096"},
			{"fsync zero ua err=ok size=4096"},
			{"free ok"},
			{"space small bfree=6"},
			{"pwrite small ub n=16384 off=1000 w=3096 err=ok size=4096"},
			{"fsync small ub err=ok size=4096"},
		},
		probe.SpcEmpty: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"open zero e1 ENOSPC"},
			{"dirsync zero base err=ok size=31"},
			{"free ok"},
			{"space small bfree=6"},
			{"open small e2 ENOSPC"},
			{"dirsync small base err=ok size=31"},
		},
		probe.SpcMkdir: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"mkdir zero m1 ENOSPC"},
			{"dirsync zero base err=ok size=31"},
			{"free ok"},
			{"space small bfree=6"},
			{"mkdir small m2 ENOSPC"},
			{"dirsync small base err=ok size=31"},
		},
		probe.SpcRenameOver: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"rename zero os1 to=od1 ok"},
			{"dirsync zero base err=ok size=64"},
			{"free ok"},
			{"space small bfree=6"},
			{"rename small os2 to=od2 ok"},
			{"dirsync small base err=ok size=53"},
		},
		probe.SpcRenameNew: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"rename zero ns1 to=nn1 ok"},
			{"dirsync zero base err=ok size=53"},
			{"free ok"},
			{"space small bfree=6"},
			{"rename small ns2 to=nn2 ok"},
			{"dirsync small base err=ok size=53"},
		},
		probe.SpcRenameFull: {
			{"dirfill fd1 n=14 size=4096"},
			{"dirfill fd2 n=14 size=4096"},
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"rename zero fs1 to=fd1/long ENOSPC"},
			{"dirsync zero fd1 err=ok size=4096"},
			{"free ok"},
			{"space small bfree=6"},
			{"rename small fs2 to=fd2/long ENOSPC"},
			{"dirsync small fd2 err=ok size=4096"},
		},
		probe.SpcLink: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"link zero lk1 to=ln1 ok"},
			{"dirsync zero base err=ok size=64"},
			{"free ok"},
			{"space small bfree=6"},
			{"link small lk2 to=ln2 ok"},
			{"dirsync small base err=ok size=75"},
		},
		probe.SpcUnlink: {
			{"fill fsync=ok"},
			{"space zero bfree=4"},
			{"unlink zero ul1 ok"},
			{"dirsync zero base err=ok size=42"},
			{"free ok"},
			{"space small bfree=6"},
			{"unlink small ul2 ok"},
			{"dirsync small base err=ok size=31"},
		},
	},
}

// d10Problems lists where D10 fixture name (filesystem fs) differs from
// d10Want: an op line outside its position's set, a missing or extra op, a
// variant missing (every key of the fs's table is required — the required
// list is d10Want's keys themselves, not a second list that can drift from
// the table) or not in the table, or a small-phase bfree that is not the
// zero-phase one plus exactly SpcFreeLoose/4096 blocks (the fill file is fully
// fallocated, so the shrink frees exactly that; a write with no free space
// allocates nothing, so nothing else moves the count between the phases).
func d10Problems(t *testing.T, name, fs string, fx probe.Fixture) []string {
	t.Helper()
	var bad []string
	wantFS := d10Want[fs]
	if wantFS == nil {
		return []string{fmt.Sprintf("%s: fs %q has no D10 table", name, fs)}
	}
	ops := map[string][]string{}
	bfree := map[string]map[string]int{"zero": {}, "small": {}}
	for _, o := range fx.Obs {
		if o.KV["op"] == "space" && o.ID == "d2" {
			n, err := strconv.Atoi(o.KV["bfree"])
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: space bfree %q", name, o.KV["bfree"]))
				continue
			}
			bfree[o.KV["phase"]][o.KV["variant"]] = n
		}
		if l, ok := d10OpLine(o); ok {
			ops[o.KV["variant"]] = append(ops[o.KV["variant"]], l)
		}
	}
	for _, v := range slices.Sorted(maps.Keys(ops)) {
		table, ok := wantFS[v]
		if !ok {
			bad = append(bad, fmt.Sprintf("%s: variant %s is not in the D10 table", name, v))
			continue
		}
		if len(ops[v]) != len(table) {
			bad = append(bad, fmt.Sprintf("%s %s: %d op lines, want %d (%q)", name, v, len(ops[v]), len(table), ops[v]))
			continue
		}
		for i, l := range ops[v] {
			if !slices.Contains(table[i], l) {
				bad = append(bad, fmt.Sprintf("%s %s op %d: %s, want one of %v", name, v, i+1, l, table[i]))
			}
		}
		for _, phase := range []string{"zero", "small"} {
			z, ok := bfree[phase][v]
			if !ok {
				bad = append(bad, fmt.Sprintf("%s %s: no %s space line", name, v, phase))
				continue
			}
			if phase == "small" && z-bfree["zero"][v] != probe.SpcFreeLoose/4096 {
				bad = append(bad, fmt.Sprintf("%s %s: small bfree %d, zero %d, want +2 blocks", name, v, z, bfree["zero"][v]))
			}
		}
	}
	// Every variant of the fs's table is required, the table's own keys:
	// a variant added to d10Want is required with no second list to update,
	// and a run that lost one variant's op lines is rejected however many
	// other runs still hold it.
	for _, v := range slices.Sorted(maps.Keys(wantFS)) {
		if _, ok := ops[v]; !ok {
			bad = append(bad, fmt.Sprintf("%s: variant %s has no op lines", name, v))
		}
	}
	return bad
}

// d10CopyOf is the run that testdata/d10-<fs>.json, the D10 row's fixture
// links, are byte copies of.
const d10CopyOf = "6.18.60/r8"

// D10: on a full ext4 and XFS, a pwrite over already-allocated blocks
// succeeds (never ENOSPC); a write that allocates from a block-aligned offset
// fails with ENOSPC and lands nothing, and ext4's short write is a count
// returned as a success — but an allocating write from an unaligned offset
// does not fail whole: the part inside the file's held blocks lands as a
// short success — syscall level; a Go WriteAt reads the short success plus the
// next call's ENOSPC as (k, ENOSPC), the shape the sim's fileWrite returns
// directly. Every run of
// every kernel is checked against d10Want, not only the linked copies.
func TestGrounding_D10(t *testing.T) {
	for _, name := range d10Fixtures {
		top, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		run, err := os.ReadFile(filepath.Join("testdata", d10CopyOf, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(top, run) {
			t.Errorf("testdata/%s is not a byte copy of testdata/%s/%s", name, d10CopyOf, name)
		}
	}
	runs := kernelRuns(t)
	checked := 0
	for _, set := range slices.Sorted(maps.Keys(runs)) {
		for _, r := range runs[set] {
			for _, name := range d10Fixtures {
				fx, ok := r.fxs[name]
				if !ok {
					continue
				}
				checked++
				fs := strings.TrimSuffix(strings.TrimPrefix(name, "d10-"), ".json")
				for _, b := range d10Problems(t, "testdata/"+r.dir+"/"+name, fs, fx) {
					t.Error(b)
				}
			}
		}
	}
	if want := len(d10Kernels) * d10MinRuns * len(d10Fixtures); checked < want {
		t.Errorf("%d D10 runs checked, want at least %d (%v, %d runs each, %v)", checked, want, d10Kernels, d10MinRuns, d10Fixtures)
	}
}

// d17State is one D21 crash state: the existence of the names the variant moved or made (x and
// y for the rename variants, d1/f for the create ones; "" is the other family's shape, whose
// d2r line carries no such key) and the inspected anchor base/a (file, size, content class:
// present/4096/full for the rename variants, whose a is durable; the dirty control holds
// "dirty"; absent/-/- for the create variants, which make no a).
type d17State struct {
	x    string // the moved-away name x of the rename variants: "present" or "absent"
	y    string // the moved-to name y of the rename variants: "present" or "absent"
	d1f  string // the created file d1/f of the create variants: "present" or "absent"
	file string // the anchor base/a: "present" for the rename variants, "absent" for the create ones
	size string // base/a's byte size ("4096" on the rename variants, "-" on the create ones)
	ct   string // base/a's content class: "full" (durable), "dirty" (the control's 1-byte write), "-" (no a)
}

// d17Want is the D21 result per fs, variant and mark: the states a run may hold
// there, as the 12 runs held them (6.1.190, 6.18.60 and 7.2.15, 2 runs each per
// fs). Every run of every kernel held the same state at every cell, so each
// cell is one state, not a set: at "done", right after the ops, the
// clean-file fsync left the rename uncommitted (x present, y absent — the same
// state as nofsync_rename) on both filesystems, and the dirty control held y;
// at "late", 40 s past the next periodic commit, every variant held its
// committed name (y, d1/f). The create variants' d1/f is already present at
// "done": the file's own fsync committed it (row D1), so the dir fsync — clean
// or dirty — is not the carrier there.
var d17Want = map[string]map[string]map[string][]d17State{
	"ext4": {
		probe.ClnFileRename: {
			probe.ClnDoneMark: {d17State{"present", "absent", "", "present", "4096", "full"}},
			probe.ClnLateMark: {d17State{"absent", "present", "", "present", "4096", "full"}},
		},
		probe.ClnDirCreate: {
			probe.ClnDoneMark: {d17State{"", "", "present", "absent", "-", "-"}},
			probe.ClnLateMark: {d17State{"", "", "present", "absent", "-", "-"}},
		},
		probe.ClnDirtyRename: {
			probe.ClnDoneMark: {d17State{"absent", "present", "", "present", "4096", "dirty"}},
			probe.ClnLateMark: {d17State{"absent", "present", "", "present", "4096", "dirty"}},
		},
		probe.ClnNofsync: {
			probe.ClnDoneMark: {d17State{"present", "absent", "", "present", "4096", "full"}},
			probe.ClnLateMark: {d17State{"absent", "present", "", "present", "4096", "full"}},
		},
		probe.ClnDirtyCreate: {
			probe.ClnDoneMark: {d17State{"", "", "present", "absent", "-", "-"}},
			probe.ClnLateMark: {d17State{"", "", "present", "absent", "-", "-"}},
		},
	},
	"xfs": {
		probe.ClnFileRename: {
			probe.ClnDoneMark: {d17State{"present", "absent", "", "present", "4096", "full"}},
			probe.ClnLateMark: {d17State{"absent", "present", "", "present", "4096", "full"}},
		},
		probe.ClnDirCreate: {
			probe.ClnDoneMark: {d17State{"", "", "present", "absent", "-", "-"}},
			probe.ClnLateMark: {d17State{"", "", "present", "absent", "-", "-"}},
		},
		probe.ClnDirtyRename: {
			probe.ClnDoneMark: {d17State{"absent", "present", "", "present", "4096", "dirty"}},
			probe.ClnLateMark: {d17State{"absent", "present", "", "present", "4096", "dirty"}},
		},
		probe.ClnNofsync: {
			probe.ClnDoneMark: {d17State{"present", "absent", "", "present", "4096", "full"}},
			probe.ClnLateMark: {d17State{"absent", "present", "", "present", "4096", "full"}},
		},
		probe.ClnDirtyCreate: {
			probe.ClnDoneMark: {d17State{"", "", "present", "absent", "-", "-"}},
			probe.ClnLateMark: {d17State{"", "", "present", "absent", "-", "-"}},
		},
	},
}

// d17WantOps is each D21 variant's op results in log order, the same on both
// filesystems and every kernel (the 12 runs' op lines agree per cell; every op
// succeeded in every run).
var d17WantOps = map[string][]string{
	probe.ClnFileRename:  {"rename x to=y ok", "open a ok", "fsync a err=ok"},
	probe.ClnDirCreate:   {"open f dir=d1 ok", "pwrite f dir=d1 n=4096 off=0 w=4096 err=ok size=4096", "fsync f dir=d1 err=ok size=4096", "open d2 ok", "fsync d2 err=ok"},
	probe.ClnDirtyRename: {"rename x to=y ok", "open a ok", "pwrite a n=1 off=0 w=1 err=ok size=4096", "fsync a err=ok"},
	probe.ClnNofsync:     {"rename x to=y ok"},
	probe.ClnDirtyCreate: {"open f dir=d1 ok", "pwrite f dir=d1 n=4096 off=0 w=4096 err=ok size=4096", "fsync f dir=d1 err=ok size=4096", "open d1 ok", "fsync d1 err=ok"},
}

// d17OpLine is one cln_* op line of a D21 fixture, as d17WantOps lists it:
// "rename <from> to=<to> <err>"; "open <file>[ dir=<dir>] <err>"; "pwrite
// <file>[ dir=<dir>] n=<n> off=<off> w=<w> err=<err> size=<size>"; "fsync
// <file>[ dir=<dir>] err=<err>[ size=<size>]".
func d17OpLine(o probe.Obs) (string, bool) {
	op := o.KV["op"]
	if o.ID != "d2" || op == "" {
		return "", false
	}
	name := o.KV["file"]
	if d := o.KV["dir"]; d != "" {
		name += " dir=" + d
	}
	switch op {
	case "rename":
		return "rename " + o.KV["file"] + " to=" + o.KV["to"] + " " + o.KV["err"], true
	case "open":
		return "open " + name + " " + o.KV["err"], true
	case "pwrite":
		return fmt.Sprintf("pwrite %s n=%s off=%s w=%s err=%s size=%s", name, o.KV["n"], o.KV["off"], o.KV["w"], o.KV["err"], o.KV["size"]), true
	case "fsync":
		if sz := o.KV["size"]; sz != "" {
			return "fsync " + name + " err=" + o.KV["err"] + " size=" + sz, true
		}
		return "fsync " + name + " err=" + o.KV["err"], true
	}
	return "", false
}

// d17Problems lists where D21 fixture name (filesystem fs) differs from d17Want and
// d17WantOps: a state outside its mark's set, a mark missing or held twice, a variant missing
// or not in the table, an op line off the table. Every run of every kernel is checked against
// the table (TestGrounding_D21), so the run-dir walk keeps failing on any state outside it.
func d17Problems(t *testing.T, name, fs string, fx probe.Fixture) []string {
	t.Helper()
	want, ok := d17Want[fs]
	if !ok {
		return []string{fmt.Sprintf("%s: fs %q has no D21 table", name, fs)}
	}
	var bad []string
	held := map[string]map[string]int{}
	ops := map[string][]string{}
	for _, o := range fx.Obs {
		if o.ID == "d2r" && o.KV["mark"] != "" {
			v := o.KV["variant"]
			if o.KV["mount"] != "ok" || o.KV["state"] != "flushed" {
				bad = append(bad, fmt.Sprintf("%s %s %s: not a mounted flushed state: %v", name, v, o.KV["mark"], o.KV))
				continue
			}
			if held[v] == nil {
				held[v] = map[string]int{}
			}
			held[v][o.KV["mark"]]++
			if want[v] == nil {
				continue // reported below: not in the D21 table
			}
			st := d17State{o.KV["x"], o.KV["y"], o.KV["d1f"], o.KV["file"], o.KV["size"], o.KV["content"]}
			if !slices.Contains(want[v][o.KV["mark"]], st) {
				bad = append(bad, fmt.Sprintf("%s %s %s: x=%s y=%s d1f=%s a=%s/%s/%s, want one of %v", name, v, o.KV["mark"], st.x, st.y, st.d1f, st.file, st.size, st.ct, want[v][o.KV["mark"]]))
			}
		}
		if l, ok := d17OpLine(o); ok {
			ops[o.KV["variant"]] = append(ops[o.KV["variant"]], l)
		}
	}
	for _, v := range slices.Sorted(maps.Keys(held)) {
		if want[v] == nil {
			bad = append(bad, fmt.Sprintf("%s: variant %s is not in the D21 table", name, v))
		}
	}
	for _, v := range slices.Sorted(maps.Keys(want)) {
		for _, m := range []string{probe.ClnDoneMark, probe.ClnLateMark} {
			if held[v][m] != 1 {
				bad = append(bad, fmt.Sprintf("%s %s: %d states at mark %s, want 1", name, v, held[v][m], m))
			}
		}
		if !slices.Equal(ops[v], d17WantOps[v]) {
			bad = append(bad, fmt.Sprintf("%s %s: ops %q, want %q", name, v, ops[v], d17WantOps[v]))
		}
	}
	return bad
}

// d17CopyOf is the run that testdata/d17-<fs>.json, the D17 row's fixture
// links, are byte copies of.
const d17CopyOf = "6.18.60/r10"

// D21: does an fsync of a file (the directory half is pending, see the row)
// with nothing of its own in the
// running transaction commit an unrelated, uncommitted name change? Every run
// of every kernel is checked against d17Want, not only the linked copies.
func TestGrounding_D21(t *testing.T) {
	for _, name := range d17Fixtures {
		top, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		run, err := os.ReadFile(filepath.Join("testdata", d17CopyOf, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(top, run) {
			t.Errorf("testdata/%s is not a byte copy of testdata/%s/%s", name, d17CopyOf, name)
		}
	}
	runs := kernelRuns(t)
	checked := 0
	for _, set := range slices.Sorted(maps.Keys(runs)) {
		for _, r := range runs[set] {
			for _, name := range d17Fixtures {
				fx, ok := r.fxs[name]
				if !ok {
					continue
				}
				checked++
				fs := strings.TrimSuffix(strings.TrimPrefix(name, "d17-"), ".json")
				for _, b := range d17Problems(t, "testdata/"+r.dir+"/"+name, fs, fx) {
					t.Error(b)
				}
			}
		}
	}
	if want := len(d17Kernels) * d17MinRuns * len(d17Fixtures); checked < want {
		t.Errorf("%d D17 runs checked, want at least %d (%v, %d runs each, %v)", checked, want, d17Kernels, d17MinRuns, d17Fixtures)
	}
}

// TestD21ProblemsRejects: d17Problems finds each way a run can break the D21
// table — a flipped x/y state, a missing or duplicated mark, an unknown
// variant, an op line changed or dropped — and none on the real run it edits;
// a missing variant draws one problem per variant in the table, on both
// filesystems, so the required set is pinned whole.
func TestD21ProblemsRejects(t *testing.T) {
	// at is the index of variant v's d2r state at mark m.
	at := func(obs []probe.Obs, v, m string) int {
		i := slices.IndexFunc(obs, func(o probe.Obs) bool {
			return o.ID == "d2r" && o.KV["variant"] == v && o.KV["mark"] == m
		})
		if i < 0 {
			t.Fatalf("no d2r state of %s at %s", v, m)
		}
		return i
	}
	// with is o with key k set to val, its KV map copied.
	with := func(o probe.Obs, k, val string) probe.Obs {
		kv := maps.Clone(o.KV)
		kv[k] = val
		return probe.Obs{ID: o.ID, Status: o.Status, KV: kv}
	}
	// without is o with key k removed, its KV map copied.
	without := func(o probe.Obs, k string) probe.Obs {
		kv := maps.Clone(o.KV)
		delete(kv, k)
		return probe.Obs{ID: o.ID, Status: o.Status, KV: kv}
	}
	var createMissing []string
	for _, v := range slices.Sorted(maps.Keys(d17Want["ext4"])) {
		if v != probe.ClnDirCreate {
			continue
		}
		for _, m := range []string{probe.ClnDoneMark, probe.ClnLateMark} {
			createMissing = append(createMissing, fmt.Sprintf("%s: 0 states at mark %s, want 1", v, m))
		}
	}
	for _, c := range []struct {
		name string                            // the break
		edit func(obs []probe.Obs) []probe.Obs // makes it on a copy of the run's observations
		want []string                          // a substring of each problem line, in order
	}{
		{"the real run", func(obs []probe.Obs) []probe.Obs { return obs }, nil},
		{"flipped names at done", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.ClnFileRename, probe.ClnDoneMark)
			obs[i] = with(with(obs[i], "x", "absent"), "y", "present")
			return obs
		}, []string{probe.ClnFileRename + " done: x=absent y=present"}},
		{"flipped names at late", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.ClnFileRename, probe.ClnLateMark)
			obs[i] = with(with(obs[i], "x", "present"), "y", "absent")
			return obs
		}, []string{probe.ClnFileRename + " late: x=present y=absent"}},
		{"create state flipped", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.ClnDirCreate, probe.ClnDoneMark)
			obs[i] = with(obs[i], "d1f", "absent")
			return obs
		}, []string{probe.ClnDirCreate + " done: x= y= d1f=absent"}},
		{"a name key dropped", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.ClnNofsync, probe.ClnDoneMark)
			obs[i] = without(obs[i], "y")
			return obs
		}, []string{probe.ClnNofsync + " done: x=present y= d1f="}},
		{"anchor lost", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.ClnFileRename, probe.ClnDoneMark)
			obs[i] = with(obs[i], "file", "absent")
			return obs
		}, []string{probe.ClnFileRename + " done: x=present y=absent d1f= a=absent"}},
		{"duplicate mark", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.ClnFileRename, probe.ClnDoneMark)
			return slices.Insert(obs, i+1, obs[i])
		}, []string{probe.ClnFileRename + ": 2 states at mark done, want 1"}},
		{"missing mark", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.ClnDirtyCreate, probe.ClnLateMark)
			return slices.Delete(obs, i, i+1)
		}, []string{probe.ClnDirtyCreate + ": 0 states at mark late, want 1"}},
		{"extra mark", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.ClnFileRename, probe.ClnLateMark)
			return slices.Insert(obs, i+1, with(obs[i], "mark", "n0"))
		}, []string{probe.ClnFileRename + " n0: x="}},
		{"unknown variant", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.ClnFileRename, probe.ClnDoneMark)
			obs[i] = with(obs[i], "variant", "clean_sideways_fsync")
			return obs
		}, []string{"variant clean_sideways_fsync is not in the D21 table",
			probe.ClnFileRename + ": 0 states at mark done, want 1"}},
		{"missing variant", func(obs []probe.Obs) []probe.Obs {
			return slices.DeleteFunc(obs, func(o probe.Obs) bool {
				return o.ID == "d2r" && o.KV["variant"] == probe.ClnDirCreate
			})
		}, createMissing},
		{"rename op result", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := slices.IndexFunc(obs, func(o probe.Obs) bool {
				return o.ID == "d2" && o.KV["variant"] == probe.ClnFileRename && o.KV["op"] == "rename"
			})
			obs[i] = with(obs[i], "err", "ENOENT")
			return obs
		}, []string{probe.ClnFileRename + ": ops "}},
		{"fsync op dropped", func(obs []probe.Obs) []probe.Obs {
			i := slices.IndexFunc(obs, func(o probe.Obs) bool {
				return o.ID == "d2" && o.KV["variant"] == probe.ClnFileRename && o.KV["op"] == "fsync"
			})
			return slices.Delete(obs, i, i+1)
		}, []string{probe.ClnFileRename + ": ops "}},
		{"dir fsync target changed", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := slices.IndexFunc(obs, func(o probe.Obs) bool {
				return o.ID == "d2" && o.KV["variant"] == probe.ClnDirCreate && o.KV["op"] == "fsync" && o.KV["file"] == "d2"
			})
			obs[i] = with(obs[i], "file", "d1")
			return obs
		}, []string{probe.ClnDirCreate + ": ops "}},
	} {
		for _, fs := range []string{"ext4", "xfs"} {
			name := "d17-" + fs + ".json"
			fx, err := loadFixture(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			fx.Obs = c.edit(slices.Clone(fx.Obs))
			got := d17Problems(t, name, fs, fx)
			ok := len(got) == len(c.want)
			for i := 0; ok && i < len(got); i++ {
				ok = strings.Contains(got[i], c.want[i])
			}
			if !ok {
				t.Errorf("%s %s: problems %q, want one line each holding %q", c.name, fs, got, c.want)
			}
		}
	}
	// Missing variant: one case per variant in the fs's table, on both filesystems — not
	// only one hand-picked: every key of d17Want's per-fs table must draw a problem.
	for _, fs := range []string{"ext4", "xfs"} {
		t.Run(fs, func(t *testing.T) {
			for _, v := range slices.Sorted(maps.Keys(d17Want[fs])) {
				name := "d17-" + fs + ".json"
				fx, err := loadFixture(filepath.Join("testdata", name))
				if err != nil {
					t.Fatal(err)
				}
				fx.Obs = slices.DeleteFunc(slices.Clone(fx.Obs), func(o probe.Obs) bool {
					return o.ID == "d2r" && o.KV["variant"] == v
				})
				want := []string{v + ": 0 states at mark done, want 1", v + ": 0 states at mark late, want 1"}
				got := d17Problems(t, name, fs, fx)
				ok := len(got) == len(want)
				for i := 0; ok && i < len(got); i++ {
					ok = strings.Contains(got[i], want[i])
				}
				if !ok {
					t.Errorf("%s: problems %q, want one line each holding %q", name, got, want)
				}
			}
		})
	}
}

// TestD10ProblemsRejects: d10Problems finds each way a run can break the D10
// table — a changed returned count or errno, a changed write length or
// offset, a missing or duplicated op, an unknown variant, a missing variant
// (one case per variant in the table, so the required set is pinned whole),
// a broken free-block delta — and none on the real run it edits.
func TestD10ProblemsRejects(t *testing.T) {
	// at is the index of variant v's first d2 op line with op op.
	at := func(obs []probe.Obs, v, op string) int {
		i := slices.IndexFunc(obs, func(o probe.Obs) bool {
			return o.ID == "d2" && o.KV["variant"] == v && o.KV["op"] == op
		})
		if i < 0 {
			t.Fatalf("no d2 %s line of %s", op, v)
		}
		return i
	}
	// with is o with key k set to val, its KV map copied.
	with := func(o probe.Obs, k, val string) probe.Obs {
		kv := maps.Clone(o.KV)
		kv[k] = val
		return probe.Obs{ID: o.ID, Status: o.Status, KV: kv}
	}
	// d10Break is one planted break of a run and the problem lines it must
	// draw.
	type d10Break struct {
		name string                            // the break
		edit func(obs []probe.Obs) []probe.Obs // makes it on a copy of the run's observations
		want []string                          // a substring of each problem line, in order
	}
	breaks := []d10Break{
		{"the real run", func(obs []probe.Obs) []probe.Obs { return obs }, nil},
		{"returned count", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.SpcOverwrite, "pwrite")
			obs[i] = with(obs[i], "w", "0")
			return obs
		}, []string{probe.SpcOverwrite + " op 3: pwrite zero"}},
		{"errno", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.SpcOverwrite, "pwrite")
			obs[i] = with(obs[i], "err", "EIO")
			return obs
		}, []string{probe.SpcOverwrite + " op 3: pwrite zero"}},
		{"hole write length and offset", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.SpcHole, "pwrite")
			obs[i] = with(with(obs[i], "n", "4096"), "off", "0")
			return obs
		}, []string{probe.SpcHole + " op 3: pwrite zero h1 n=4096 off=0"}},
		{"unaligned short count", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.SpcUnaligned, "pwrite")
			obs[i] = with(obs[i], "w", "2048")
			return obs
		}, []string{probe.SpcUnaligned + " op 3: pwrite zero ua n=16384 off=1000 w=2048"}},
		{"duplicated op", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.SpcOverwrite, "pwrite")
			return slices.Insert(obs, i+1, obs[i])
		}, []string{probe.SpcOverwrite + ": 9 op lines, want 8"}},
		{"missing op", func(obs []probe.Obs) []probe.Obs {
			i := at(obs, probe.SpcExtend, "fsync")
			return slices.Delete(obs, i, i+1)
		}, []string{probe.SpcExtend + ": 7 op lines, want 8"}},
		{"unknown variant", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := at(obs, probe.SpcExtend, "pwrite")
			obs[i] = with(obs[i], "variant", "spc_sideways")
			return obs
		}, []string{probe.SpcExtend + ": 7 op lines, want 8", "variant spc_sideways is not in the D10 table"}},
		{"free-block delta", func(obs []probe.Obs) []probe.Obs {
			obs = slices.Clone(obs)
			i := -1 // the last space line of spc_create is the small phase's
			for j, o := range obs {
				if o.ID == "d2" && o.KV["variant"] == probe.SpcCreate && o.KV["op"] == "space" && o.KV["phase"] == probe.SpcSmall {
					i = j
				}
			}
			if i < 0 {
				t.Fatalf("no small space line of %s", probe.SpcCreate)
			}
			obs[i] = with(obs[i], "bfree", "1048576")
			return obs
		}, []string{probe.SpcCreate + " op 7: space small bfree=1048576", probe.SpcCreate + ": small bfree"}},
	}
	for _, c := range breaks {
		name := "d10-ext4.json"
		fx, err := loadFixture(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		fx.Obs = c.edit(slices.Clone(fx.Obs))
		got := d10Problems(t, name, "ext4", fx)
		ok := len(got) == len(c.want)
		for i := 0; ok && i < len(got); i++ {
			ok = strings.Contains(got[i], c.want[i])
		}
		if !ok {
			t.Errorf("%s: problems %q, want one line each holding %q", c.name, got, c.want)
		}
	}
	// Missing variant: one case per variant in the fs's table, on both filesystems — not
	// only one hand-picked: every key of d10Want's per-fs table must draw a problem.
	for _, fs := range []string{"ext4", "xfs"} {
		t.Run(fs, func(t *testing.T) {
			for _, v := range slices.Sorted(maps.Keys(d10Want[fs])) {
				name := "d10-" + fs + ".json"
				fx, err := loadFixture(filepath.Join("testdata", name))
				if err != nil {
					t.Fatal(err)
				}
				fx.Obs = slices.DeleteFunc(slices.Clone(fx.Obs), func(o probe.Obs) bool {
					return o.ID == "d2" && o.KV["variant"] == v
				})
				if got, want := d10Problems(t, name, fs, fx), "variant "+v+" has no op lines"; len(got) != 1 || !strings.Contains(got[0], want) {
					t.Errorf("%s: problems %q, want one line holding %q", name, got, want)
				}
			}
		})
	}
}
