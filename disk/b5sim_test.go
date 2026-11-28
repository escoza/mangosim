package disk

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// The B5 pilot replays on
// real kernels the file operations nutsdb does before sim seed 3's power
// loss: bucket.Meta created and written with no fsync, then 100-byte
// appends to 0.dat each followed by its fsync, every 36 ms from t=2 s
// (probes/linux/disk/b5). b5Sim runs that sequence in the sim and powers
// off at at; the state of bucket.Meta is one of absent, empty, full, zeros,
// other, as probes/linux/disk/replay classifyB5 spells it.

const (
	b5MetaLen = 43
	b5Puts    = 150
	b5Every   = 36 * time.Millisecond
)

func b5Sim(m Mode, seed uint64, at time.Duration) string {
	var now int64
	fs := newFS(m, seed)
	fs.Clock = func() int64 { return now }
	if e := fs.Mkdir(fs.Root(), "base"); e != OK {
		panic(fmt.Sprint("mkdir: ", e))
	}
	base, _ := fs.Lookup(fs.Root(), "base")
	fs.Fsync(fs.Root())
	fs.Fsync(base)
	open := func(p string) *Inode {
		in, e := fs.Open(fs.Root(), p, OpenFlags{Create: true, Write: true})
		if e != OK {
			panic(fmt.Sprint("open ", p, ": ", e))
		}
		return in
	}
	want := bytes.Repeat([]byte{'B'}, b5MetaLen)
	meta := open("base/bucket.Meta")
	fs.WriteAt(meta, want, 0)
	dat := open("base/0.dat")
	rec := bytes.Repeat([]byte{'D'}, 100)
	for i := 0; i < b5Puts; i++ {
		t := 2*time.Second + time.Duration(i)*b5Every
		if t > at {
			break
		}
		now = int64(t)
		fs.WriteAt(dat, rec, int64(i)*100)
		fs.Fsync(dat)
	}
	now = int64(at)
	fs.Crash()
	f, e := fs.Lookup(fs.Root(), "base/bucket.Meta")
	if e != OK {
		return "absent"
	}
	got := make([]byte, 4096)
	n, _ := fs.ReadAt(f, got, 0)
	switch {
	case n == 0:
		return "empty"
	case bytes.Equal(got[:n], want):
		return "full"
	case n == b5MetaLen && bytes.Equal(got[:n], make([]byte, n)):
		return "zeros"
	}
	return "other"
}

// b5Marks are the pilot's crash points, as probe marks n<s>.
var b5Marks = []struct {
	name string
	at   time.Duration
}{
	{"n7.52", 7520 * time.Millisecond},
	{"n20", 20 * time.Second},
	{"n35", 35 * time.Second},
	{"n45", 45 * time.Second},
}

func b5Set(p FSProfile, torn bool, at time.Duration) string {
	seen := map[string]bool{}
	for seed := uint64(1); seed <= profileSeeds; seed++ {
		seen[b5Sim(Mode{FS: p, Torn: torn}, seed, at)] = true
	}
	var out []string
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return strings.Join(out, "|")
}

// b5Kernels are the kernels the pilot ran the litmus on (5 reps each, QEMU
// TCG, probes/linux/disk replay; the pilot file has the tables). Each one's
// mark rows are in testdata/b5/tab-<kernel>.txt, as the pilot's tab.sh
// prints them.
var b5Kernels = []string{"6.1.190", "6.18.60", "7.2.15"}

const b5Reps = 5

// b5States are the states classifyB5 names, plus absent.
var b5States = []string{"absent", "empty", "full", "zeros", "prefix", "hole", "other"}

// b5Key checks that fs, mark and state are ones the pilot knows.
func b5Key(fs, mark, state string) error {
	if fs != "ext4" && fs != "xfs" {
		return fmt.Errorf("unknown fs %q", fs)
	}
	known := false
	for _, mk := range b5Marks {
		known = known || mk.name == mark
	}
	if !known {
		return fmt.Errorf("unknown mark %q", mark)
	}
	if !slices.Contains(b5States, state) {
		return fmt.Errorf("unknown state %q", state)
	}
	return nil
}

// b5Real is what the real kernels left for bucket.Meta at each mark, per fs:
// the union over b5Kernels of the tables' mark rows. "empty" is a present
// file of size 0: the dat fsync's journal commit carries the create. A
// kernel result is reachability only (B5-14): a state missing here was not
// reached. It fails closed: a line it cannot read, an unknown fs, mark or
// state, a dat size other than the 150 fsynced appends, or a kernel and fs
// without exactly b5Reps rows per mark is an error.
func b5Real(tabs map[string]string) (map[string]map[string][]string, error) {
	real := map[string]map[string][]string{}
	for _, k := range b5Kernels {
		one, err := b5RealKernel(k, tabs[k])
		if err != nil {
			return nil, err
		}
		for fs, marks := range one {
			if real[fs] == nil {
				real[fs] = map[string][]string{}
			}
			for mark, ss := range marks {
				for _, s := range ss {
					if !slices.Contains(real[fs][mark], s) {
						real[fs][mark] = append(real[fs][mark], s)
					}
				}
			}
		}
	}
	for _, m := range real {
		for _, ss := range m {
			sort.Strings(ss)
		}
	}
	return real, nil
}

// b5RealKernel is one kernel's part of b5Real: fs -> mark -> states, sorted.
func b5RealKernel(k, tab string) (map[string]map[string][]string, error) {
	real := map[string]map[string][]string{}
	rows := map[string]int{} // "fs mark" -> reps seen
	for i, l := range strings.Split(strings.TrimRight(tab, "\n"), "\n") {
		f := strings.Fields(l)
		if len(f) >= 4 && f[0] == k && f[3] == "ALL-FLUSH-POINTS:" {
			continue // the flush points of a rep, not a mark
		}
		if len(f) != 8 || f[0] != k || !strings.HasPrefix(f[2], "r") || f[7] != fmt.Sprintf("dat=%d", b5Puts*100) {
			return nil, fmt.Errorf("%s line %d: cannot read %q", k, i+1, l)
		}
		fs, mark, state := f[1], f[3], f[6]
		if f[4] == "absent" {
			state = "absent"
		}
		if err := b5Key(fs, mark, state); err != nil {
			return nil, fmt.Errorf("%s line %d: %v", k, i+1, err)
		}
		rows[fs+" "+mark]++
		if real[fs] == nil {
			real[fs] = map[string][]string{}
		}
		if !slices.Contains(real[fs][mark], state) {
			real[fs][mark] = append(real[fs][mark], state)
		}
	}
	for _, fs := range []string{"ext4", "xfs"} {
		for _, mk := range b5Marks {
			if n := rows[fs+" "+mk.name]; n != b5Reps {
				return nil, fmt.Errorf("%s %s %s: %d rows, want %d", k, fs, mk.name, n, b5Reps)
			}
		}
	}
	for _, m := range real {
		for _, ss := range m {
			sort.Strings(ss)
		}
	}
	return real, nil
}

// b5Tabs reads testdata/b5.
func b5Tabs(t *testing.T) map[string]string {
	tabs := map[string]string{}
	for _, k := range b5Kernels {
		b, err := os.ReadFile("testdata/b5/tab-" + k + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		tabs[k] = string(b)
	}
	return tabs
}

// b5Gap lists real states the sim does not leave at a mark, keyed "fs mark
// state", each with its reason. An unused entry fails, as does a key with
// an unknown fs, mark or state.
var b5Gap = map[string]string{}

// b5Missing returns the real states that sim does not contain, minus the
// known gaps, and the gap keys it used.
func b5Missing(fs, mark string, real, sim []string, known map[string]string) (missing, used []string) {
	for _, r := range real {
		if slices.Contains(sim, r) {
			continue
		}
		k := fs + " " + mark + " " + r
		if _, ok := known[k]; ok {
			used = append(used, k)
			continue
		}
		missing = append(missing, r)
	}
	return missing, used
}

// b5Unused returns the gap keys that are malformed or that no fs and mark
// used, sorted.
func b5Unused(known map[string]string, used map[string]bool) []string {
	var out []string
	for k := range known {
		f := strings.Fields(k)
		if len(f) != 3 || b5Key(f[0], f[1], f[2]) != nil || !used[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// TestB5SimSets: every state a real kernel left for the nutsdb bucket.Meta
// litmus is a state the sim can leave at that crash point (the reverse of
// the pilot's question), apart from the listed gap, and no crash leaves
// zeros: a never-fsynced new file has no allocated block, so no committed
// size may cover it (tearOrdered's ahead bound, ext4 data=ordered).
func TestB5SimSets(t *testing.T) {
	real, err := b5Real(b5Tabs(t))
	if err != nil {
		t.Fatal(err)
	}
	zeros := map[string]bool{}
	used := map[string]bool{}
	for _, fs := range []struct {
		name string
		p    FSProfile
	}{{"ext4", FSExt4}, {"xfs", FSXFS}} {
		for _, mk := range b5Marks {
			plain, torn := b5Set(fs.p, false, mk.at), b5Set(fs.p, true, mk.at)
			t.Logf("B5SIM %s %s plain=%s torn=%s real=%s", fs.name, mk.name, plain, torn, strings.Join(real[fs.name][mk.name], "|"))
			if strings.Contains(plain, "zeros") {
				zeros[fs.name+" "+mk.name] = true
			}
			if strings.Contains(torn, "zeros") {
				zeros[fs.name+" "+mk.name] = true
			}
			sim := append(strings.Split(plain, "|"), strings.Split(torn, "|")...)
			missing, u := b5Missing(fs.name, mk.name, real[fs.name][mk.name], sim, b5Gap)
			for _, r := range missing {
				t.Errorf("%s %s: a real kernel left bucket.Meta %q; the sim gives only %v", fs.name, mk.name, r, sim)
			}
			for _, k := range u {
				used[k] = true
			}
		}
	}
	for _, k := range b5Unused(b5Gap, used) {
		t.Errorf("b5Gap %q: unused or malformed (the sim now gives that state, or no fs, mark or state matches): drop or fix the entry", k)
	}
	for k := range zeros {
		t.Errorf("%s: a crash left zeros at B5: a never-fsynced new file has no allocated block, so no committed size may cover it (tearOrdered ahead)", k)
	}
}

// TestB5Missing: a true violation (a real state the sim lacks) is still
// reported when a gap is listed, a gap covers only its own fs, mark and
// state, and a gap no fs and mark uses, or with an unknown fs, mark or
// state, is reported.
func TestB5Missing(t *testing.T) {
	known := map[string]string{"ext4 n35 empty": "r"}
	for _, c := range []struct {
		name, fs, mark string
		real, sim      []string
		miss, used     []string
	}{
		{"covered by sim", "ext4", "n35", []string{"full"}, []string{"full"}, nil, nil},
		{"known gap", "ext4", "n35", []string{"empty"}, []string{"full"}, nil, []string{"ext4 n35 empty"}},
		{"other state still caught", "ext4", "n35", []string{"empty", "zeros"}, []string{"full"}, []string{"zeros"}, []string{"ext4 n35 empty"}},
		{"other mark still caught", "ext4", "n45", []string{"empty"}, []string{"full"}, []string{"empty"}, nil},
		{"other fs still caught", "xfs", "n35", []string{"empty"}, []string{"full"}, []string{"empty"}, nil},
		{"gap closed", "ext4", "n35", []string{"empty"}, []string{"empty", "full"}, nil, nil},
	} {
		miss, used := b5Missing(c.fs, c.mark, c.real, c.sim, known)
		if !slices.Equal(miss, c.miss) || !slices.Equal(used, c.used) {
			t.Errorf("%s: missing=%v used=%v, want %v %v", c.name, miss, used, c.miss, c.used)
		}
	}
	gaps := map[string]string{"ext4 n35 empty": "r", "xfs n45 empty": "r", "xfs n99 empty": "r", "ext4 n20 empty other": "r", "ext5 n20 empty": "r", "ext4 n20 emtpy": "r"}
	got := b5Unused(gaps, map[string]bool{"ext4 n35 empty": true, "xfs n99 empty": true, "ext4 n20 emtpy": true})
	want := []string{"ext4 n20 empty other", "ext4 n20 emtpy", "ext5 n20 empty", "xfs n45 empty", "xfs n99 empty"}
	if !slices.Equal(got, want) {
		t.Errorf("b5Unused = %v, want %v", got, want)
	}
}

// TestB5Real: the tables read as the pilot file states them, and a table
// that is not whole or not the pilot's fails.
func TestB5Real(t *testing.T) {
	tabs := b5Tabs(t)
	real, err := b5Real(tabs)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]string{
		"ext4": {"n7.52": {"empty"}, "n20": {"empty"}, "n35": {"empty", "full"}, "n45": {"full"}},
		"xfs":  {"n7.52": {"empty"}, "n20": {"empty"}, "n35": {"empty", "full"}, "n45": {"empty", "full"}},
	}
	if fmt.Sprint(real) != fmt.Sprint(want) {
		t.Errorf("b5Real = %v, want %v", real, want)
	}
	k := "6.18.60"
	line := k + " xfs r1 n20 present size=0 empty dat=15000\n"
	if !strings.Contains(tabs[k], line) {
		t.Fatalf("testdata lacks %q", line)
	}
	for _, c := range []struct{ name, old, new, want string }{
		{"mark typo", line, strings.Replace(line, "n20", "n2O", 1), `unknown mark "n2O"`},
		{"state typo", line, strings.Replace(line, "empty", "emtpy", 1), `unknown state "emtpy"`},
		{"fs typo", line, strings.Replace(line, "xfs", "xfz", 1), `unknown fs "xfz"`},
		{"row dropped", line, "", "xfs n20: 4 rows, want 5"},
		{"row doubled", line, line + line, "xfs n20: 6 rows, want 5"},
		{"dat short", line, strings.Replace(line, "15000", "14900", 1), "cannot read"},
		{"summary line", line, line + "17:16:34 6.18.60 r1 ext4 b5 rc=0 host_wall_s=74.0\n", "cannot read"},
	} {
		bad := maps.Clone(tabs)
		bad[k] = strings.Replace(tabs[k], c.old, c.new, 1)
		if _, err := b5Real(bad); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := b5Real(map[string]string{}); err == nil {
		t.Error("no tables: no error")
	}
}
