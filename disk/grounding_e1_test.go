package disk

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"go.escoza.com/mangosim/probes/linux"
	"go.escoza.com/mangosim/probes/linux/probe"
)

// TestGrounding_D3 and TestGrounding_D7 run the d2 probe's append_nofsync
// and renameover_nofsync sequences (probes/linux/disk/d2/main.go) on the sim
// and compare with the fixtures probes/linux/testdata/d3-*.json and
// d7-*.json. The row claims on the fixtures themselves are asserted in
// probes/linux (TestGrounding_D3, TestGrounding_D7 there).

// fixtureContents is the set of content classes the replayed states of
// <row>-<fs>.json showed.
func fixtureContents(t *testing.T, row, fs string) map[string]bool {
	t.Helper()
	b, err := linux.Fixtures.ReadFile("testdata/" + row + "-" + fs + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx probe.Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, o := range fx.Obs {
		if o.ID == "d2r" && o.KV["mark"] != "" {
			out[o.KV["content"]] = true
		}
	}
	return out
}

// appendClass names what a crash left of the append: "empty", "prefix"
// (every byte the appended one at its offset), "hole" (a prefix, then only
// zero bytes to the end: the size ran past the data, and Linux's replay
// calls it hole), "zeros" (nothing but zeros), "other" (data after a zero
// hole, or a wrong byte).
func appendClass(b []byte) string {
	m := 0
	for m < len(b) && b[m] == probe.AppendByte(m/4096) {
		m++
	}
	switch {
	case len(b) == 0:
		return "empty"
	case m == len(b) && len(b) <= probe.AppendChunks*4096:
		return "prefix"
	case !bytes.Equal(b[m:], make([]byte, len(b)-m)):
		return "other"
	case m == 0:
		return "zeros"
	}
	return "hole"
}

// simAppend appends the probe's chunks, chunk i at i s, to a durable empty
// file and powers off at at; it returns appendClass of what is left.
func simAppend(m Mode, seed uint64, at time.Duration) string {
	c, _ := simAppendState(m, seed, at)
	return c
}

// simAppendState is simAppend's class and the file's size.
func simAppendState(m Mode, seed uint64, at time.Duration) (string, int) {
	var now int64
	fs := newFS(m, seed)
	fs.Clock = func() int64 { return now }
	if e := fs.Mkdir(fs.Root(), "base"); e != OK {
		panic(e)
	}
	base, _ := fs.Lookup(fs.Root(), "base")
	in, e := fs.Open(fs.Root(), "base/a", OpenFlags{Create: true, Write: true})
	if e != OK {
		panic(e)
	}
	fs.Fsync(in)
	fs.Fsync(base)
	fs.Fsync(fs.Root())
	for i := 0; i < probe.AppendChunks && time.Duration(i)*time.Second <= at; i++ {
		now = int64(time.Duration(i) * time.Second)
		if _, e := fs.WriteAt(in, bytes.Repeat([]byte{probe.AppendByte(i)}, 4096), int64(i)*4096); e != OK {
			panic(e)
		}
	}
	now = int64(at)
	fs.Crash()
	f, e := fs.Lookup(fs.Root(), "base/a")
	if e != OK {
		return "absent", 0
	}
	got := make([]byte, (probe.AppendChunks+1)*4096)
	n, _ := fs.ReadAt(f, got, 0)
	return appendClass(got[:n]), n
}

// appendCrashes are the power-loss times the D3 tests try: within the
// appends, around the 30 s writeback, and after the last append.
var appendCrashes = []time.Duration{500 * time.Millisecond, 5 * time.Second, 12 * time.Second, 29500 * time.Millisecond, 31 * time.Second, 36500 * time.Millisecond, 45 * time.Second}

// simAppendClasses is every appendClass a torn (or plain) crash under m
// leaves over seeds 1..120 and appendCrashes.
func simAppendClasses(m Mode) map[string]bool {
	out := map[string]bool{}
	for seed := uint64(1); seed <= 120; seed++ {
		for _, at := range appendCrashes {
			out[simAppend(m, seed, at)] = true
		}
	}
	return out
}

// d3Allowed is what a crash may leave of an un-fsynced append, per the
// measurement (probes/linux TestGrounding_D3): an in-order prefix on both,
// and on ext4 also a prefix with a zero tail up to the committed size, or
// zeros only (the d2-ext4.json newfile_nofsync state at 10 s, the same
// size-before-data commit with no data written yet).
var d3Allowed = map[string][]string{"xfs": {"empty", "prefix"}, "ext4": {"empty", "prefix", "hole", "zeros"}}

// d3Problems compares the sim's states under profile p, torn, with the
// fixture of fs: the sim must leave only allowed states and must be able
// to leave every state Linux showed.
func d3Problems(t *testing.T, p FSProfile, fs string) []string {
	t.Helper()
	var bad []string
	sim := simAppendClasses(Mode{FS: p, Torn: true})
	for c := range sim {
		if !slices.Contains(d3Allowed[fs], c) {
			bad = append(bad, fmt.Sprintf("-fs %v -torn: the sim leaves %s; %s leaves only %v", p, c, fs, d3Allowed[fs]))
		}
	}
	for c := range fixtureContents(t, "d3", fs) {
		if !sim[c] {
			bad = append(bad, fmt.Sprintf("-fs %v -torn: %s showed %s, the sim never leaves it (sim: %v)", p, fs, c, slices.Sorted(maps.Keys(sim))))
		}
	}
	plain := simAppendClasses(Mode{FS: p})
	for c := range plain {
		if c != "empty" && c != "prefix" {
			bad = append(bad, fmt.Sprintf("-fs %v (no -torn): the sim leaves %s", p, c))
		}
	}
	return bad
}

// D3: under -fs ext4 and -fs xfs a torn crash leaves an un-fsynced append
// as Linux does (an in-order prefix; on ext4 the size may run ahead over
// zeros), and the posix default is stricter (data after a zero hole).
func TestGrounding_D3(t *testing.T) {
	for fs, p := range groundProfiles {
		for _, b := range d3Problems(t, p, fs) {
			t.Error(b)
		}
	}
	if c := simAppendClasses(Mode{Torn: true}); !c["other"] {
		t.Errorf("posix -torn leaves only %v; its doc says non-prefix loss", slices.Sorted(maps.Keys(c)))
	}
}

// simRename replaces a durable 4 KiB file of 'O' by renaming a new,
// never-fsynced 4 KiB file of 'A' over it at virtual time 0, powers off at
// at, and names what base/a holds: "old", "full", "empty", "zeros",
// "absent" or "other".
func simRename(m Mode, seed uint64, at time.Duration) string {
	var now int64
	fs := newFS(m, seed)
	fs.Clock = func() int64 { return now }
	must := func(e Errno) {
		if e != OK {
			panic(e)
		}
	}
	must(fs.Mkdir(fs.Root(), "base"))
	base, _ := fs.Lookup(fs.Root(), "base")
	old, e := fs.Open(fs.Root(), "base/a", OpenFlags{Create: true, Write: true})
	must(e)
	_, e = fs.WriteAt(old, bytes.Repeat([]byte{'O'}, 4096), 0)
	must(e)
	fs.Fsync(old)
	fs.Fsync(base)
	fs.Fsync(fs.Root())
	tmp, e := fs.Open(fs.Root(), "base/a.tmp", OpenFlags{Create: true, Write: true})
	must(e)
	_, e = fs.WriteAt(tmp, bytes.Repeat([]byte{'A'}, 4096), 0)
	must(e)
	must(fs.Rename(fs.Root(), "base/a.tmp", fs.Root(), "base/a"))
	now = int64(at)
	fs.Crash()
	f, e := fs.Lookup(fs.Root(), "base/a")
	if e != OK {
		return "absent"
	}
	got := make([]byte, 8192)
	n, _ := fs.ReadAt(f, got, 0)
	switch b := got[:n]; {
	case n == 0:
		return "empty"
	case bytes.Equal(b, bytes.Repeat([]byte{'A'}, 4096)):
		return "full"
	case bytes.Equal(b, bytes.Repeat([]byte{'O'}, 4096)):
		return "old"
	case bytes.Equal(b, make([]byte, n)):
		return "zeros"
	}
	return "other"
}

// d7Problems compares profile p with the d7 fixture of fs at every mark:
// a plain crash leaves the measured state (either at the XFS 30 s mark, as
// for D2), a torn one old or new data, never empty or zeros.
func d7Problems(t *testing.T, p FSProfile, fs string) []string {
	t.Helper()
	var bad []string
	b, err := linux.Fixtures.ReadFile("testdata/" + "d7-" + fs + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx probe.Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	el := map[string]time.Duration{}
	for _, o := range fx.Obs {
		if o.ID == "d2" && o.KV["mark"] != "" {
			var ms int
			fmt.Sscan(o.KV["elapsed_ms"], &ms)
			el[o.KV["mark"]] = time.Duration(ms) * time.Millisecond
		}
	}
	n := 0
	for _, o := range fx.Obs {
		mk := o.KV["mark"]
		if o.ID != "d2r" || mk == "" {
			continue
		}
		n++
		set := simLabels(p, "renameover_nofsync", el[mk])
		plain := slices.Sorted(maps.Keys(set))
		if want := o.KV["content"]; !set[want] {
			bad = append(bad, fmt.Sprintf("-fs %v at %s (%v): sim %v, %s measured %s", p, mk, el[mk], plain, fs, want))
		}
		// The states beyond the fixture's are the other kernels' (6.18/7.2:
		// XFS's zero-length replacement): the plain set must be the one
		// profile-sets.txt records, which TestKernelCrossCheck holds inside
		// the kernels' union.
		key := fs + " renameover_nofsync " + mk
		if rec := recordedSet(t, key); spellSet(set) != rec {
			bad = append(bad, fmt.Sprintf("-fs %v at %s: sim %s, profile-sets.txt records %q", p, mk, spellSet(set), rec))
		}
		// A torn crash keeps old or new data, or what a plain crash at the
		// mark leaves (XFS's rename durable before its data, after the
		// commit); never a state no plain crash gives.
		torn := append([]string{"old", "full"}, plain...)
		for seed := uint64(1); seed <= 40; seed++ {
			if got := simRename(Mode{FS: p, Torn: true}, seed, el[mk]); !slices.Contains(torn, got) {
				bad = append(bad, fmt.Sprintf("-fs %v -torn seed %d at %s: sim %s, %s never leaves it", p, seed, mk, got, fs))
			}
		}
	}
	if n != 6 || len(el) != 6 {
		bad = append(bad, fmt.Sprintf("d7-%s.json: %d states, %d marks, want 6", fs, n, len(el)))
	}
	return bad
}

// D7: under -fs ext4 and -fs xfs a rename over a durable name keeps old or
// new data at every mark, as measured; the posix default is stricter (a
// torn crash can keep the rename without the data).
func TestGrounding_D7(t *testing.T) {
	for fs, p := range groundProfiles {
		for _, b := range d7Problems(t, p, fs) {
			t.Error(b)
		}
	}
	lost := false
	for seed := uint64(1); seed <= 40 && !lost; seed++ {
		lost = simRename(Mode{Torn: true}, seed, time.Second) == "empty"
	}
	if !lost {
		t.Error("posix -torn never loses the renamed file's data; its doc says strict")
	}
}

// Each planted wrong D3 or D7 profile fails its row.
func TestGrounding_MutantsE1(t *testing.T) {
	for _, tc := range []struct {
		name, row string
		p         FSProfile
		mut       func(*fsProfile)
	}{
		{"ext4 size never ahead", "D3", FSExt4, func(f *fsProfile) { f.sizeAhead = false }},
		{"xfs size ahead", "D3", FSXFS, func(f *fsProfile) { f.sizeAhead = true }},
		{"xfs posix tears", "D3", FSXFS, func(f *fsProfile) { f.torn = TornPosix }},
		{"ext4 posix tears", "D3", FSExt4, func(f *fsProfile) { f.torn = TornPosix }},
		{"ext4 no rename flush", "D7", FSExt4, func(f *fsProfile) { f.renameFlush = false }},
		{"xfs data never written back", "D7", FSXFS, func(f *fsProfile) { f.data = 0 }},
		{"xfs rename never commits", "D7", FSXFS, func(f *fsProfile) { f.commit = 0 }},
	} {
		check := d3Problems
		if tc.row == "D7" {
			check = d7Problems
		}
		saved := fsProfiles[tc.p]
		tc.mut(&fsProfiles[tc.p])
		bad := check(t, tc.p, tc.p.String())
		fsProfiles[tc.p] = saved
		if len(bad) == 0 {
			t.Errorf("mutant %q survives TestGrounding_%s", tc.name, tc.row)
		}
		if len(check(t, tc.p, tc.p.String())) != 0 {
			t.Fatalf("restoring %q left %s failing", tc.name, tc.row)
		}
	}
}

// d10Cell is the kv of the one op line of variant in the D10 fixture of fs
// (probes/linux/testdata/d10-<fs>.json) with the given op and phase.
func d10Cell(t *testing.T, fs, variant, op, phase string) map[string]string {
	t.Helper()
	b, err := linux.Fixtures.ReadFile("testdata/d10-" + fs + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx probe.Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	for _, o := range fx.Obs {
		if o.ID == "d2" && o.KV["variant"] == variant && o.KV["op"] == op && o.KV["phase"] == phase {
			if out != nil {
				t.Fatalf("d10-%s.json: two %s %s lines at %s", fs, variant, op, phase)
			}
			out = o.KV
		}
	}
	if out == nil || out["err"] == "" {
		t.Fatalf("d10-%s.json: no %s %s line at %s", fs, variant, op, phase)
	}
	return out
}

// D10: each -fs profile's ENOSPC rule for name ops and the write prefix is
// the one its fixture measured, so a profile field that drifts from the
// measurement fails here, not against a hand-copied constant:
//   - createSpace iff spc_empty's create failed with ENOSPC at zero;
//   - renameSpace iff spc_rename_over's and spc_rename_new's renames failed
//     at zero (the two must agree: the profile has one field);
//   - Mkdir passes true on every profile: spc_mkdir failed at zero on both;
//   - drawPrefix iff spc_extend's and spc_hole's small-phase writes (2
//     blocks freed, 16384 bytes) landed a short prefix, not nothing (w=-1).
func TestD10ProfileRule(t *testing.T) {
	for fs, p := range groundProfiles {
		pr := fsProfiles[p]
		create := d10Cell(t, fs, probe.SpcEmpty, "open", probe.SpcZero)["err"] == "ENOSPC"
		if pr.createSpace != create {
			t.Errorf("-fs %v: createSpace %v, but %s's spc_empty create at zero gave %v", p, pr.createSpace, fs, create)
		}
		over := d10Cell(t, fs, probe.SpcRenameOver, "rename", probe.SpcZero)["err"] == "ENOSPC"
		renew := d10Cell(t, fs, probe.SpcRenameNew, "rename", probe.SpcZero)["err"] == "ENOSPC"
		if over != renew || pr.renameSpace != over {
			t.Errorf("-fs %v: renameSpace %v, but %s's renames at zero: over ENOSPC %v, new ENOSPC %v", p, pr.renameSpace, fs, over, renew)
		}
		if e := d10Cell(t, fs, probe.SpcMkdir, "mkdir", probe.SpcZero)["err"]; e != "ENOSPC" {
			t.Errorf("%s's spc_mkdir at zero gave %s; Mkdir's spaceErr(true) assumes ENOSPC", fs, e)
		}
		var lands []bool
		for _, v := range []string{probe.SpcExtend, probe.SpcHole} {
			lands = append(lands, d10Cell(t, fs, v, "pwrite", probe.SpcSmall)["w"] != "-1")
		}
		if lands[0] != lands[1] || pr.drawPrefix != lands[0] {
			t.Errorf("-fs %v: drawPrefix %v, but %s's small-phase extend and hole writes landed %v", p, pr.drawPrefix, fs, lands)
		}
	}
	if pr := fsProfiles[FSPosix]; !pr.createSpace || !pr.renameSpace || !pr.drawPrefix {
		t.Errorf("posix must keep the strict rule (every name op and the drawn prefix): %+v", pr)
	}
}
