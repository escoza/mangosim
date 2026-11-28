package disk

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"go.escoza.com/mangosim/probes/linux"
	"go.escoza.com/mangosim/probes/linux/probe"
)

// The TestGrounding_<row> tests run the d2 probe's guest sequence
// (probes/linux/disk/d2/main.go) on the sim under each Mode.FS profile, power
// off at each mark's measured elapsed time, and compare what survives with
// the real-Linux fixture of that filesystem (probes/linux/testdata/d2-*.json):
// the state the fixture saw must be one the sim gives over groundSeeds
// seeds (the profiles draw their delays). That the sim gives nothing else
// is TestProfileSets' and probes/linux TestKernelCrossCheck's, against
// every kernel measured.

// groundSeeds is how many seeds a row test tries per mark.
const groundSeeds = 64

// groundState is what a power loss left of the probe's file: "absent",
// "empty" (name durable, size 0), "zeros" (4096 zero bytes), "full" (the
// 4096 bytes written) or "other".
type groundState string

// groundVariants is the probe's variants: whether the file is in a new
// directory, and which fsyncs it makes after create and write.
var groundVariants = map[string]struct{ newdir, fsyncFile, fsyncDir bool }{
	"newfile_fsync":     {false, true, false},
	"newfile_bothfsync": {false, true, true},
	"newdir_fsync":      {true, true, false},
	"newfile_nofsync":   {false, false, false},
	"newdir_nofsync":    {true, false, false},
}

// groundObs is one fixture observation: the mark's elapsed time and the state.
type groundObs struct {
	mark    string        // n0, n1, n5, n10, n30, n45
	elapsed time.Duration // wall time from the create to the mark
	state   groundState   // what the replayed disk held at the mark
}

// loadGround reads d2-<fs>.json into variant -> observations in mark order.
func loadGround(t *testing.T, fs string) map[string][]groundObs {
	t.Helper()
	b, err := linux.Fixtures.ReadFile("testdata/" + "d2-" + fs + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx probe.Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	if fx.FS != fs {
		t.Fatalf("d2-%s.json is for %q", fs, fx.FS)
	}
	el := map[[2]string]time.Duration{}
	for _, o := range fx.Obs {
		if o.ID == "d2" && o.KV["mark"] != "" {
			ms, err := strconv.Atoi(o.KV["elapsed_ms"])
			if err != nil {
				t.Fatalf("%s: elapsed_ms %q", fs, o.KV["elapsed_ms"])
			}
			el[[2]string{o.KV["variant"], o.KV["mark"]}] = time.Duration(ms) * time.Millisecond
		}
	}
	out := map[string][]groundObs{}
	for _, o := range fx.Obs {
		v, m := o.KV["variant"], o.KV["mark"]
		if o.ID != "d2r" || m == "" {
			continue
		}
		e, ok := el[[2]string{v, m}]
		if !ok || o.KV["state"] != "flushed" || o.KV["mount"] != "ok" {
			t.Fatalf("%s %s %s: no elapsed time, or not a mounted flushed state: %v", fs, v, m, o.KV)
		}
		st := groundState("absent")
		if o.KV["file"] == "present" {
			st = groundState(o.KV["content"])
			switch {
			case st == "empty" && o.KV["size"] == "0":
			case o.KV["size"] != "4096" || (st != "full" && st != "zeros"):
				st = "other"
			}
		}
		out[v] = append(out[v], groundObs{m, e, st})
	}
	for v := range groundVariants {
		if len(out[v]) != 6 {
			t.Fatalf("%s %s: %d marks, want 6", fs, v, len(out[v]))
		}
	}
	return out
}

// simGround is the set of states simGroundSeed leaves over seeds
// 1..groundSeeds.
func simGround(m Mode, variant string, at time.Duration) []groundState {
	var out []groundState
	for seed := uint64(1); seed <= groundSeeds; seed++ {
		if st := simGroundSeed(m, variant, at, seed); !slices.Contains(out, st) {
			out = append(out, st)
		}
	}
	slices.Sort(out)
	return out
}

// simGroundSeed runs variant on a fresh disk under m and seed with the
// guest's ops at virtual time 0, powers off at at, and returns what is left
// of the file.
func simGroundSeed(m Mode, variant string, at time.Duration, seed uint64) groundState {
	g := groundVariants[variant]
	var now int64
	fs := newFS(m, seed)
	fs.Clock = func() int64 { return now }
	must := func(e Errno) {
		if e != OK {
			panic(fmt.Sprintf("%s: %v", variant, e))
		}
	}
	must(fs.Mkdir(fs.Root(), "base")) // made durable before the probe starts
	base, _ := fs.Lookup(fs.Root(), "base")
	fs.Fsync(fs.Root())
	fs.Fsync(base)
	dir, path := base, "base/a"
	if g.newdir {
		must(fs.Mkdir(fs.Root(), "nd"))
		dir, _ = fs.Lookup(fs.Root(), "nd")
		path = "nd/a"
	}
	in, e := fs.Open(fs.Root(), path, OpenFlags{Create: true, Write: true})
	must(e)
	want := bytes.Repeat([]byte{'A'}, 4096)
	_, e = fs.WriteAt(in, want, 0)
	must(e)
	if g.fsyncFile {
		fs.Fsync(in)
	}
	if g.fsyncDir {
		fs.Fsync(dir)
	}
	now = int64(at)
	fs.Crash()
	f, e := fs.Lookup(fs.Root(), path)
	if e != OK {
		return "absent"
	}
	got := make([]byte, 8192)
	n, _ := fs.ReadAt(f, got, 0)
	switch {
	case n == 0:
		return "empty"
	case bytes.Equal(got[:n], want):
		return "full"
	case n == 4096 && bytes.Equal(got[:n], make([]byte, 4096)):
		return "zeros"
	}
	return "other"
}

// groundProblems compares profile p with the fixture of fs for variants,
// one line per disagreement.
func groundProblems(t *testing.T, p FSProfile, fs string, variants ...string) []string {
	t.Helper()
	var bad []string
	fx := loadGround(t, fs)
	for _, v := range variants {
		for _, o := range fx[v] {
			if got := simGround(Mode{FS: p}, v, o.elapsed); !slices.Contains(got, o.state) {
				bad = append(bad, fmt.Sprintf("-fs %v %s at %s (%v): sim %v, %s measured %s", p, v, o.mark, o.elapsed, got, fs, o.state))
			}
		}
	}
	return bad
}

var groundProfiles = map[string]FSProfile{"ext4": FSExt4, "xfs": FSXFS}

// D1: a file fsync without a directory fsync keeps the new name and data
// at every mark on ext4 and XFS; -fs ext4 and -fs xfs agree, and the posix
// default is stricter (it loses the file), as its doc says.
func TestGrounding_D1(t *testing.T) {
	for fs, p := range groundProfiles {
		for _, b := range groundProblems(t, p, fs, "newfile_fsync", "newfile_bothfsync", "newdir_fsync") {
			t.Error(b)
		}
		for _, v := range []string{"newfile_fsync", "newdir_fsync"} {
			for _, o := range loadGround(t, fs)[v] {
				if got := simGround(Mode{}, v, o.elapsed); !slices.Equal(got, []groundState{"absent"}) || o.state != "full" {
					t.Errorf("posix %s at %s: sim %s, %s %s; want the sim stricter (absent where Linux kept the file)", v, o.mark, got, fs, o.state)
				}
			}
		}
	}
}

// P2: with no fsync at all the name and data become durable after the
// measured delays: ext4 name between 5.022 and 10.025 s (zeros until the
// data, full by 30.100 s), XFS both between 10.028 and 45.076 s.
func TestGrounding_P2(t *testing.T) {
	for fs, p := range groundProfiles {
		for _, b := range groundProblems(t, p, fs, "newfile_nofsync", "newdir_nofsync") {
			t.Error(b)
		}
		if b := groundProblems(t, FSPosix, fs, "newfile_nofsync", "newdir_nofsync"); len(b) == 0 {
			t.Errorf("posix agrees with the %s no-fsync fixture; its doc says it never commits", fs)
		}
	}
}

// D2: an fsync that returns OK and does nothing (-lostfsync) is rescued by
// the same periodic commit: a guest whose fsyncs were all lost is where the
// guest that made none is, at every mark. Under posix the loss never ends.
func TestGrounding_D2(t *testing.T) {
	for fs, p := range groundProfiles {
		for _, b := range lostProblems(t, p, fs) {
			t.Error(b)
		}
		for _, o := range loadGround(t, fs)["newdir_nofsync"] {
			if got := simGround(Mode{LostFsyncProb: 1}, "newdir_fsync", o.elapsed); !slices.Equal(got, []groundState{"absent"}) {
				t.Errorf("posix -lostfsync 1 newdir_fsync at %s: %s, want absent (the loss lasts until a later fsync)", o.mark, got)
			}
		}
	}
}

// lostAs maps a no-fsync fixture variant to the sim guest that makes the
// fsyncs, all of them lost.
var lostAs = map[string]string{"newfile_nofsync": "newfile_bothfsync", "newdir_nofsync": "newdir_fsync"}

// lostProblems is groundProblems for D2: every fsync lost, against the
// fixture's no-fsync observations.
func lostProblems(t *testing.T, p FSProfile, fs string) []string {
	t.Helper()
	var bad []string
	fx := loadGround(t, fs)
	for v, as := range lostAs {
		for _, o := range fx[v] {
			if got := simGround(Mode{FS: p, LostFsyncProb: 1}, as, o.elapsed); !slices.Contains(got, o.state) {
				bad = append(bad, fmt.Sprintf("-fs %v -lostfsync 1 %s at %s (%v): sim %v, %s %s measured %s", p, as, o.mark, o.elapsed, got, fs, v, o.state))
			}
		}
	}
	return bad
}

// Each planted wrong profile (a mutant of fsProfiles) fails the row it
// breaks, so the row tests above tell the measured rules from near misses.
func TestGrounding_Mutants(t *testing.T) {
	rows := map[string]func(p FSProfile, fs string) []string{
		"D1": func(p FSProfile, fs string) []string {
			return groundProblems(t, p, fs, "newfile_fsync", "newfile_bothfsync", "newdir_fsync")
		},
		"P2": func(p FSProfile, fs string) []string {
			return groundProblems(t, p, fs, "newfile_nofsync", "newdir_nofsync")
		},
		"D2": func(p FSProfile, fs string) []string { return lostProblems(t, p, fs) },
	}
	for _, tc := range []struct {
		name, row string
		p         FSProfile
		mut       func(*fsProfile)
	}{
		{"ext4 file fsync leaves names", "D1", FSExt4, func(f *fsProfile) { f.fileSyncCommits = false }},
		{"xfs file fsync leaves names", "D1", FSXFS, func(f *fsProfile) { f.fileSyncCommits = false }},
		{"ext4 commits at 5 s", "P2", FSExt4, func(f *fsProfile) { f.commit = 5 * time.Second }},
		{"ext4 commits at 10.1 s", "P2", FSExt4, func(f *fsProfile) { f.commit = 10100 * time.Millisecond }},
		{"ext4 never commits", "P2", FSExt4, func(f *fsProfile) { f.commit = 0 }},
		{"ext4 no zero-size state", "P2", FSExt4, func(f *fsProfile) { f.zeroSize = false }},
		{"ext4 data at 10 s", "P2", FSExt4, func(f *fsProfile) { f.data = 10 * time.Second }},
		{"ext4 data never", "P2", FSExt4, func(f *fsProfile) { f.data = 0 }},
		{"xfs commits at 10 s", "P2", FSXFS, func(f *fsProfile) { f.commit = 10 * time.Second }},
		{"xfs commits at 46 s", "P2", FSXFS, func(f *fsProfile) { f.commit = 46 * time.Second }},
		{"xfs zero-size state", "P2", FSXFS, func(f *fsProfile) { f.zeroSize, f.data = true, 40*time.Second }},
		{"xfs data never", "P2", FSXFS, func(f *fsProfile) { f.data = 0 }},
		{"ext4 lost fsync not rescued", "D2", FSExt4, func(f *fsProfile) { f.commit, f.data = 0, 0 }},
		{"xfs lost fsync not rescued", "D2", FSXFS, func(f *fsProfile) { f.commit = 0 }},
	} {
		saved := fsProfiles[tc.p]
		tc.mut(&fsProfiles[tc.p])
		fs := tc.p.String()
		bad := rows[tc.row](tc.p, fs)
		fsProfiles[tc.p] = saved
		if len(bad) == 0 {
			t.Errorf("mutant %q survives TestGrounding_%s", tc.name, tc.row)
		}
		if len(rows[tc.row](tc.p, fs)) != 0 {
			t.Fatalf("restoring %q left %s failing", tc.name, tc.row)
		}
	}
}
