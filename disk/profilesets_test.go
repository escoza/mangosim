package disk

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/probes/linux"
	"go.escoza.com/mangosim/probes/linux/probe"
)

// TestProfileSets records what each -fs profile can leave at each timed
// mark of the probes (rows D1, D2, P2, D3, D7) in
// probes/linux/testdata/profile-sets.txt, in kernel-sets.txt's layout with
// "profile" for the kernel. probes/linux TestKernelCrossCheck then holds
// every recorded state inside the measured kernels' union and requires
// every state a kernel gave to be recorded. The sim runs each probe
// sequence with its ops at virtual time 0 and powers off at the mark's
// elapsed time in the 6.1 E0 fixture, over profileSeeds seeds, so every
// draw of the profile's delays (writeback.go) is taken. D2 and D7 are
// plain power losses, as the probes' flushed states are; D3 is plain and
// torn, as TestGrounding_D3 compares (ext4's size-ahead hole is a torn
// crash's draw).

var updateProfileSets = flag.Bool("update-profile-sets", false, "rewrite ../probes/linux/testdata/profile-sets.txt from the sim")

const profileSetsFile = "../probes/linux/testdata/profile-sets.txt"

// profileSeeds is how many seeds each (profile, variant, mark) runs.
const profileSeeds = 200

// probeMarks are the probes' timed marks, in time order.
var probeMarks = []string{"n0", "n1", "n5", "n10", "n30", "n45"}

// profileVariants are the probe variants recorded, with the fixture row
// whose elapsed times they use.
var profileVariants = []struct{ variant, fixture string }{
	{"append_nofsync", "d3"},
	{"newdir_fsync", "d2"},
	{"newdir_nofsync", "d2"},
	{"newfile_bothfsync", "d2"},
	{"newfile_fsync", "d2"},
	{"newfile_nofsync", "d2"},
	{"renameover_nofsync", "d7"},
}

// markElapsed is variant -> mark -> elapsed time, from the "d2" records of
// the E0 fixture <row>-<fs>.json.
func markElapsed(t *testing.T, row, fs string) map[string]map[string]time.Duration {
	t.Helper()
	b, err := linux.Fixtures.ReadFile("testdata/" + row + "-" + fs + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fx probe.Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]time.Duration{}
	for _, o := range fx.Obs {
		if o.ID != "d2" || o.KV["mark"] == "" {
			continue
		}
		ms, err := strconv.Atoi(o.KV["elapsed_ms"])
		if err != nil {
			t.Fatalf("%s-%s.json: elapsed_ms %q", row, fs, o.KV["elapsed_ms"])
		}
		v := o.KV["variant"]
		if out[v] == nil {
			out[v] = map[string]time.Duration{}
		}
		out[v][o.KV["mark"]] = time.Duration(ms) * time.Millisecond
	}
	return out
}

// simLabels is the set of probe labels (probes/linux label(): absent, a
// content class, D3's class:chunks) the sim leaves for variant under
// profile p at at, over seeds 1..profileSeeds.
func simLabels(p FSProfile, variant string, at time.Duration) map[string]bool {
	out := map[string]bool{}
	for seed := uint64(1); seed <= profileSeeds; seed++ {
		switch variant {
		case "append_nofsync":
			for _, torn := range []bool{false, true} {
				class, n := simAppendState(Mode{FS: p, Torn: torn}, seed, at)
				if class != "empty" && class != "absent" {
					class = fmt.Sprintf("%s:%d", class, n/4096)
				}
				out[class] = true
			}
		case "renameover_nofsync":
			out[simRename(Mode{FS: p}, seed, at)] = true
		default:
			out[string(simGroundSeed(Mode{FS: p}, variant, at, seed))] = true
		}
	}
	return out
}

// spellSet is a label set in kernel-sets.txt's spelling: sorted, counted
// labels of one class as the range seen ("prefix:3-30").
func spellSet(ls map[string]bool) string {
	rng := map[string][2]int{}
	var parts []string
	for l := range ls {
		c, num, ok := strings.Cut(l, ":")
		n, err := strconv.Atoi(num)
		if !ok || err != nil {
			parts = append(parts, l)
			continue
		}
		r, seen := rng[c]
		if !seen {
			r = [2]int{n, n}
		}
		rng[c] = [2]int{min(r[0], n), max(r[1], n)}
	}
	for c, r := range rng {
		if r[0] == r[1] {
			parts = append(parts, fmt.Sprintf("%s:%d", c, r[0]))
		} else {
			parts = append(parts, fmt.Sprintf("%s:%d-%d", c, r[0], r[1]))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

const profileSetsHeader = `# Crash states each -fs profile can leave at the probes' timed marks (rows
# D1, D2, P2, D3, D7): the sim runs the probe's sequence and powers off at
# the mark's elapsed time in the 6.1 E0 fixture, over 200 seeds; D3 plain
# and torn, the rest plain. Layout as kernel-sets.txt, kernel "profile".
# probes/linux TestKernelCrossCheck holds it inside the kernels' union.
# Generated: go test ./disk/ -run TestProfileSets -update-profile-sets
`

// profileSets is the file's content as the sim gives it now.
func profileSets(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(profileSetsHeader)
	for _, fs := range []string{"ext4", "xfs"} {
		p, err := ParseFSProfile(fs)
		if err != nil {
			t.Fatal(err)
		}
		el := map[string]map[string]map[string]time.Duration{}
		for _, v := range profileVariants {
			if el[v.fixture] == nil {
				el[v.fixture] = markElapsed(t, v.fixture, fs)
			}
			for _, mk := range probeMarks {
				at, ok := el[v.fixture][v.variant][mk]
				if !ok {
					t.Fatalf("%s-%s.json: no elapsed time for %s %s", v.fixture, fs, v.variant, mk)
				}
				fmt.Fprintf(&b, "profile %s %s %s %s\n", fs, v.variant, mk, spellSet(simLabels(p, v.variant, at)))
			}
		}
	}
	return b.String()
}

func TestProfileSets(t *testing.T) {
	got := profileSets(t)
	if *updateProfileSets {
		if err := os.WriteFile(profileSetsFile, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(profileSetsFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		w, g := strings.Split(string(want), "\n"), strings.Split(got, "\n")
		for _, l := range g {
			if !slices.Contains(w, l) {
				t.Errorf("the sim gives %q; %s lacks it", l, profileSetsFile)
			}
		}
		for _, l := range w {
			if !slices.Contains(g, l) {
				t.Errorf("%s has %q; the sim does not give it", profileSetsFile, l)
			}
		}
		t.Errorf("%s is not what the profiles give (regenerate with -update-profile-sets)", profileSetsFile)
	}
}

// recordedSet is profile-sets.txt's set at key ("<fs> <variant> <mark>");
// "" if it has none.
func recordedSet(t *testing.T, key string) string {
	t.Helper()
	b, err := os.ReadFile(profileSetsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 5 && f[0] == "profile" && strings.Join(f[1:4], " ") == key {
			return f[4]
		}
	}
	return ""
}

// kernelGave reports whether some kernel in kernel-sets.txt gave label at
// key ("<fs> <variant> <mark>"); a counted label matches its class.
func kernelGave(t *testing.T, key, label string) bool {
	t.Helper()
	b, err := os.ReadFile("../probes/linux/testdata/kernel-sets.txt")
	if err != nil {
		t.Fatal(err)
	}
	class, _, _ := strings.Cut(label, ":")
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 5 || strings.HasPrefix(line, "#") || strings.Join(f[1:4], " ") != key {
			continue
		}
		for _, l := range strings.Split(f[4], "|") {
			if c, _, _ := strings.Cut(l, ":"); c == class {
				return true
			}
		}
	}
	return false
}

// Each state the union added for 6.18/7.2 (and the 6.1 ones the old
// profile missed) has a planted mutant that removes it: the sim no longer
// gives the state at that mark, and some kernel gave it, so after
// -update-profile-sets TestKernelCrossCheck reports the profile missing a
// kernel state.
func TestProfileSetsMutants(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    FSProfile
		mut  func(*fsProfile)
		// variant, mark and the label the mutant loses
		variant, mark, label string
	}{
		{"ext4 no idle delay: never empty at n30", FSExt4, func(f *fsProfile) { f.late = 0 }, "newfile_nofsync", "n30", "empty"},
		{"ext4 no idle delay: never empty at n10", FSExt4, func(f *fsProfile) { f.late = 0 }, "newdir_nofsync", "n10", "empty"},
		{"ext4 idle data by the 30 s expiry, phase included", FSExt4, func(f *fsProfile) { f.late = 30*time.Second - f.flusher }, "newfile_nofsync", "n30", "empty"},
		{"ext4 no flusher-wakeup delay: never full at n10", FSExt4, func(f *fsProfile) { f.early = 0 }, "newdir_nofsync", "n10", "full"},
		{"xfs no idle delay: never empty at n30", FSXFS, func(f *fsProfile) { f.late = 0 }, "newfile_nofsync", "n30", "empty"},
		{"xfs idle data always by n45", FSXFS, func(f *fsProfile) { f.late = 44 * time.Second }, "newfile_nofsync", "n45", "empty"},
		{"xfs no zero-length replacement at n30", FSXFS, func(f *fsProfile) { f.late = 0 }, "renameover_nofsync", "n30", "empty"},
		{"xfs no zero-length replacement at n45", FSXFS, func(f *fsProfile) { f.late = 44 * time.Second }, "renameover_nofsync", "n45", "empty"},
		{"xfs commit always after n30: never full there", FSXFS, func(f *fsProfile) { f.commit, f.commitSlack = 32048*time.Millisecond, 0 }, "newfile_nofsync", "n30", "full"},
		{"xfs no commit slack: never absent at n30", FSXFS, func(f *fsProfile) { f.commitSlack = 0 }, "newfile_nofsync", "n30", "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := tc.p.String()
			key := fs + " " + tc.variant + " " + tc.mark
			if !kernelGave(t, key, tc.label) {
				t.Fatalf("no kernel gave %s at %s: the mutant would not fail the cross-check", tc.label, key)
			}
			row := "d2"
			if tc.variant == "renameover_nofsync" {
				row = "d7"
			}
			at := markElapsed(t, row, fs)[tc.variant][tc.mark]
			if !simLabels(tc.p, tc.variant, at)[tc.label] {
				t.Fatalf("the profile does not give %s at %s", tc.label, key)
			}
			saved := fsProfiles[tc.p]
			tc.mut(&fsProfiles[tc.p])
			got := simLabels(tc.p, tc.variant, at)
			fsProfiles[tc.p] = saved
			if got[tc.label] {
				t.Errorf("mutant %q still gives %s at %s (%s)", tc.name, tc.label, key, spellSet(got))
			}
		})
	}
}
