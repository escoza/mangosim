package linux

import (
	"bufio"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// Per-kernel disk fixtures. The timed marks near a kernel period (ext4
// commit=5, dirty expire and the XFS log worker at 30 s) are races: which
// side of the timer a mark lands on varies run to run on one machine, so a
// kernel's fixture is the SET of crash states seen over repeated runs, per
// (fs, variant, mark), not one run.
//
//   - testdata/<name>.json is the E0/E1 fixture measured once on the spot
//     VM's Debian kernel (6.1.0-54-cloud-amd64 = 6.1.190, HZ=250, NO_HZ_FULL);
//     testdata/vm-6.1/r<N>/<name>.json are repeats of it on the same VM, and
//     testdata/vm-6.1/x<N>/ the partial runs of the cross-check's verify job
//     on that VM (D2 and D3 ext4, D3 xfs; x1-x3 quiet, x4-x6 with global
//     dirty over the background threshold; recorded before the fixtures had
//     kernel.hz). Together they are real 6.1's set ("6.1").
//   - testdata/<version>/r<N>/<name>.json are runs under QEMU TCG of the
//     kernel.org kernel <version> (qemu/kernels.txt), built with Debian's timer
//     config (qemu/config.fragment: HZ=250, NO_HZ_FULL; qemu/run-kernel.sh).
//
// testdata/kernel-sets.txt holds every kernel's set, computed from the runs
// (TestKernelSets; regenerate with -update-sets). The cross-check
// (TestKernelCrossCheck) is that every QEMU run of 6.1.190, the VM kernel's
// upstream base, falls inside the VM's set: QEMU TCG and the build reproduce
// real 6.1, so their 6.18 and 7.2 sets stand for those kernels.

var updateSets = flag.Bool("update-sets", false, "rewrite testdata/kernel-sets.txt from the runs")

// crossKernel is the QEMU run of the VM's kernel (Debian 6.1.0-54 is 6.1.190).
const crossKernel = "6.1.190"

// vmSet is the set name of the VM's runs; vmRunsDir holds its repeats.
const (
	vmSet     = "6.1"
	vmRunsDir = "vm-6.1"
	vmKernel  = "6.1.0-54-cloud-amd64"
)

// minRuns is the fewest runs a kernel's set may come from.
const minRuns = 5

// wantTimer is the timer config every repeated run must record (the VM's).
var wantTimer = map[string]string{"kernel.hz": "250", "kernel.no_hz": "full"}

// fixtureRows is the row list each fixture name prefix carries.
var fixtureRows = map[string]string{"d2": "D1,D2,P2", "d3": "D3", "d7": "D7", "d9": "D9", "d10": "D10", "d17": "D21"}

// The D9 truncate and D10 full-filesystem write fixtures (qemu sets d9 and d10) were measured
// later than the other rows and only under QEMU: a run directory holds either the six core
// fixtures (d2, d3, d7 on both filesystems) or only d9Fixtures, or only d10Fixtures. d9Kernels
// and d10Kernels are the sets that must have at least d9MinRuns (d10MinRuns) runs of that row;
// no other set may have one (the VM never ran them). Two runs, not minRuns: neither row's
// outcome is a writeback timer racing a timed mark — a truncate is ordered by the journal
// commit and a full-filesystem write result is not a crash state — and the two runs of every
// cell agreed (docs/grounding.md rows D9 and D10). The D17 clean-fsync fixtures (set
// d17) are the same shape: one boot per (kernel, fs, repeat), its marks named by meaning
// (done, late), not at the fixed seconds the writeback timers race.
var (
	d9Fixtures = []string{"d9-ext4.json", "d9-xfs.json"}
	d9Kernels  = []string{crossKernel, "6.18.60", "7.2.15"}

	d10Fixtures = []string{"d10-ext4.json", "d10-xfs.json"}
	d10Kernels  = []string{crossKernel, "6.18.60", "7.2.15"}

	d17Fixtures = []string{"d17-ext4.json", "d17-xfs.json"}
	d17Kernels  = []string{crossKernel, "6.18.60", "7.2.15"}
)

const (
	d9MinRuns  = 2
	d10MinRuns = 2
	d17MinRuns = 2
)

// isOnlyRun reports whether a run holds exactly the named fixtures.
func isOnlyRun(r kernelRun, names []string) bool {
	if len(r.fxs) != len(names) {
		return false
	}
	for _, n := range names {
		if _, ok := r.fxs[n]; !ok {
			return false
		}
	}
	return true
}

// isD9Run reports whether a run holds exactly the D9 fixtures.
func isD9Run(r kernelRun) bool { return isOnlyRun(r, d9Fixtures) }

// isD10Run reports whether a run holds exactly the D10 fixtures.
func isD10Run(r kernelRun) bool { return isOnlyRun(r, d10Fixtures) }

// isD17Run reports whether a run holds exactly the D17 fixtures.
func isD17Run(r kernelRun) bool { return isOnlyRun(r, d17Fixtures) }

var (
	kernelFixtureName = regexp.MustCompile(`^(d2|d3|d7|d9|d10|d17)-(ext4|xfs)\.json$`)
	runDirName        = regexp.MustCompile(`^r[0-9]+$`)
	partialRunDirName = regexp.MustCompile(`^x[0-9]+$`) // vm-6.1 only
)

func pinnedKernels(t *testing.T) []string {
	t.Helper()
	f, err := os.Open(filepath.Join("qemu", "kernels.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var vs []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.Fields(sc.Text())
		if len(l) == 0 || strings.HasPrefix(l[0], "#") {
			continue
		}
		if len(l) != 2 || len(l[1]) != 64 {
			t.Fatalf("kernels.txt: bad line %q (want <version> <sha256>)", sc.Text())
		}
		vs = append(vs, l[0])
	}
	return vs
}

// kernelRun is one run's fixtures, by file name.
type kernelRun struct {
	dir     string // testdata-relative, for messages
	partial bool   // an x<N> run: some fixtures, no timer env
	fxs     map[string]probe.Fixture
}

// kernelRuns loads the repeated runs: set name ("6.1" for the VM, else the
// kernel version) -> runs. It fails on a directory that is not a pinned
// kernel, the VM's or a run, and on a file that is not a known fixture name
// or does not match its directory.
func kernelRuns(t *testing.T) map[string][]kernelRun {
	t.Helper()
	pinned := pinnedKernels(t)
	ents, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]kernelRun{}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		set, kernel := e.Name(), e.Name()+"-mangosim-e"
		switch {
		case set == vmRunsDir:
			set, kernel = vmSet, vmKernel
		case !slices.Contains(pinned, set):
			t.Errorf("testdata/%s: not a kernel in qemu/kernels.txt or %s", set, vmRunsDir)
			continue
		}
		rds, _ := os.ReadDir(filepath.Join("testdata", e.Name()))
		for _, rd := range rds {
			dir := filepath.Join(e.Name(), rd.Name())
			partial := set == vmSet && partialRunDirName.MatchString(rd.Name())
			if !rd.IsDir() || !runDirName.MatchString(rd.Name()) && !partial {
				t.Errorf("testdata/%s: not a run directory r<N> (or x<N> under %s)", dir, vmRunsDir)
				continue
			}
			run := kernelRun{dir: dir, partial: partial, fxs: map[string]probe.Fixture{}}
			files, _ := os.ReadDir(filepath.Join("testdata", dir))
			for _, f := range files {
				m := kernelFixtureName.FindStringSubmatch(f.Name())
				if m == nil {
					t.Errorf("testdata/%s/%s: not a d2|d3|d7|d9-ext4|xfs.json fixture", dir, f.Name())
					continue
				}
				fx, err := loadFixture(filepath.Join("testdata", dir, f.Name()))
				if err != nil {
					t.Errorf("testdata/%s/%s: %v", dir, f.Name(), err)
					continue
				}
				if fx.Kernel != kernel {
					t.Errorf("testdata/%s/%s: kernel %q, want %q", dir, f.Name(), fx.Kernel, kernel)
				}
				if fx.FS != m[2] || fx.Row != fixtureRows[m[1]] {
					t.Errorf("testdata/%s/%s: fs=%q row=%q, want %q %q", dir, f.Name(), fx.FS, fx.Row, m[2], fixtureRows[m[1]])
				}
				run.fxs[f.Name()] = fx
			}
			out[set] = append(out[set], run)
		}
	}
	return out
}

// vmFixtures is the single E0/E1 VM run (testdata/<name>.json). The
// testdata/d9-*.json, d10-*.json and d17-*.json are not VM runs: they are byte
// copies of a QEMU run (d9CopyOf, d10CopyOf, d17CopyOf, checked by
// TestGrounding_D9, TestGrounding_D10 and TestGrounding_D21), which kernelRuns
// already loads.
func vmFixtures(t *testing.T) kernelRun {
	t.Helper()
	run := kernelRun{dir: ".", fxs: map[string]probe.Fixture{}}
	files, _ := os.ReadDir("testdata")
	for _, f := range files {
		if f.IsDir() || !kernelFixtureName.MatchString(f.Name()) || slices.Contains(d9Fixtures, f.Name()) || slices.Contains(d10Fixtures, f.Name()) || slices.Contains(d17Fixtures, f.Name()) {
			continue
		}
		fx, err := loadFixture(filepath.Join("testdata", f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		run.fxs[f.Name()] = fx
	}
	return run
}

// allRuns is kernelRuns with the VM's single E0/E1 run added to its set.
func allRuns(t *testing.T) map[string][]kernelRun {
	t.Helper()
	rs := kernelRuns(t)
	rs[vmSet] = append([]kernelRun{vmFixtures(t)}, rs[vmSet]...)
	return rs
}

// label is one replayed crash state in the table's words: the file's
// absence, or its content class, with D3's chunk count (size / 4 KiB) after
// a colon: "absent", "zeros", "prefix:24", "hole:40".
func label(kv map[string]string) string {
	if kv["file"] != "present" {
		return kv["file"]
	}
	if kv["variant"] == "append_nofsync" && kv["content"] != "empty" {
		n, _ := strconv.Atoi(kv["size"])
		return fmt.Sprintf("%s:%d", kv["content"], n/4096)
	}
	return kv["content"]
}

// stateKey is "<fs> <variant> <mark>" of a timed crash state (n0..n45, the
// marks at fixed elapsed seconds; D3's f<k> marks sit at flush k, whose
// number depends on timing, and are not compared).
func stateKey(fs string, kv map[string]string) (string, bool) {
	if !strings.HasPrefix(kv["mark"], "n") {
		return "", false
	}
	return fs + " " + kv["variant"] + " " + kv["mark"], true
}

// states is one fixture's timed crash states: stateKey -> label.
func states(fx probe.Fixture) map[string]string {
	m := map[string]string{}
	for _, o := range fx.Obs {
		if o.ID != "d2r" {
			continue
		}
		if k, ok := stateKey(fx.FS, o.KV); ok {
			m[k] = label(o.KV)
		}
	}
	return m
}

// legalSet is the outcomes seen at one (fs, variant, mark): classes without
// a count, and per counted class (D3) the range of chunk counts seen. A
// count between two seen ones is legal: a run's chunk count at a mark is a
// timing race, not a set of discrete outcomes.
type legalSet struct {
	plain  map[string]bool
	counts map[string][2]int // class -> [min, max]
}

func newLegalSet() *legalSet {
	return &legalSet{plain: map[string]bool{}, counts: map[string][2]int{}}
}

func splitLabel(l string) (class string, n int, counted bool) {
	c, num, ok := strings.Cut(l, ":")
	if !ok {
		return l, 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil {
		return l, 0, false
	}
	return c, n, true
}

func (s *legalSet) add(l string) {
	c, n, counted := splitLabel(l)
	if !counted {
		s.plain[c] = true
		return
	}
	r, ok := s.counts[c]
	if !ok {
		r = [2]int{n, n}
	}
	r[0], r[1] = min(r[0], n), max(r[1], n)
	s.counts[c] = r
}

func (s *legalSet) has(l string) bool {
	c, n, counted := splitLabel(l)
	if !counted {
		return s.plain[c]
	}
	r, ok := s.counts[c]
	return ok && r[0] <= n && n <= r[1]
}

// String is the set's spelling in kernel-sets.txt and the table, sorted:
// "absent|full", "empty|prefix:21-28".
func (s *legalSet) String() string {
	var parts []string
	for c := range s.plain {
		parts = append(parts, c)
	}
	for c, r := range s.counts {
		if r[0] == r[1] {
			parts = append(parts, fmt.Sprintf("%s:%d", c, r[0]))
		} else {
			parts = append(parts, fmt.Sprintf("%s:%d-%d", c, r[0], r[1]))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

func parseLegalSet(s string) (*legalSet, error) {
	ls := newLegalSet()
	for _, p := range strings.Split(s, "|") {
		c, rng, counted := strings.Cut(p, ":")
		if !counted {
			if c == "" {
				return nil, fmt.Errorf("empty outcome in %q", s)
			}
			ls.plain[c] = true
			continue
		}
		lo, hi, isRange := strings.Cut(rng, "-")
		if !isRange {
			hi = lo
		}
		a, err1 := strconv.Atoi(lo)
		b, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || a > b {
			return nil, fmt.Errorf("bad count range %q in %q", p, s)
		}
		ls.counts[c] = [2]int{a, b}
	}
	return ls, nil
}

// kernelSets is set name -> stateKey -> the legal set over its runs.
type kernelSets map[string]map[string]*legalSet

func computeSets(runs map[string][]kernelRun) kernelSets {
	ks := kernelSets{}
	for set, rs := range runs {
		ks[set] = map[string]*legalSet{}
		for _, r := range rs {
			for _, fx := range r.fxs {
				for k, l := range states(fx) {
					if ks[set][k] == nil {
						ks[set][k] = newLegalSet()
					}
					ks[set][k].add(l)
				}
			}
		}
	}
	return ks
}

// setOrder is kernel-sets.txt's and the table's kernel order.
var setOrder = []string{vmSet, crossKernel, "6.18.60", "7.2.15"}

const setsFile = "testdata/kernel-sets.txt"

const setsHeader = `# Legal crash states per kernel, fs, variant and timed mark: the union over
# every run of the kernel (testdata/kernels_test.go). "6.1" is the spot VM's
# Debian 6.1.0-54 (testdata/<name>.json plus testdata/vm-6.1/r<N>/); the
# others are QEMU TCG runs, testdata/<version>/r<N>/. Outcomes: absent, or the
# content class; D3 (append_nofsync) adds the chunk count or its range seen.
# Generated: go test -run TestKernelSets -update-sets ./probes/linux/
`

func (ks kernelSets) format() string {
	var b strings.Builder
	b.WriteString(setsHeader)
	for _, set := range setOrder {
		var keys []string
		for k := range ks[set] {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return stateLess(keys[i], keys[j]) })
		for _, k := range keys {
			fmt.Fprintf(&b, "%s %s %s\n", set, k, ks[set][k])
		}
	}
	return b.String()
}

// stateLess orders "<fs> <variant> <mark>" by fs, variant, then mark time.
func stateLess(a, b string) bool {
	fa, fb := strings.Fields(a), strings.Fields(b)
	if fa[0] != fb[0] || fa[1] != fb[1] {
		return a < b
	}
	return slices.Index(probeMarks, fa[2]) < slices.Index(probeMarks, fb[2])
}

// profileFile is what the -fs profiles give at the same marks, set
// "profile" (disk TestProfileSets writes it from the sim).
const (
	profileFile = "testdata/profile-sets.txt"
	profileSet  = "profile"
)

// readSets reads setsFile and profileFile; a set name in both, or the
// profile's under another name, fails.
func readSets(t *testing.T) kernelSets {
	t.Helper()
	ks := kernelSets{}
	for _, file := range []string{setsFile, profileFile} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for i, line := range strings.Split(string(data), "\n") {
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			f := strings.Fields(line)
			if len(f) != 5 {
				t.Fatalf("%s:%d: want <kernel> <fs> <variant> <mark> <set>, got %q", file, i+1, line)
			}
			if (f[0] == profileSet) != (file == profileFile) || (ks[f[0]] != nil && !seen[f[0]]) {
				t.Fatalf("%s:%d: set %q in the wrong file or in both", file, i+1, f[0])
			}
			ls, err := parseLegalSet(f[4])
			if err != nil {
				t.Fatalf("%s:%d: %v", file, i+1, err)
			}
			if ks[f[0]] == nil {
				ks[f[0]] = map[string]*legalSet{}
			}
			seen[f[0]] = true
			ks[f[0]][strings.Join(f[1:4], " ")] = ls
		}
	}
	if len(ks[profileSet]) == 0 {
		t.Fatalf("%s: no profile states", profileFile)
	}
	return ks
}

// outside lists a run's states that are not in set (keyed by stateKey); a
// state with no set entry at all is outside too.
func outside(set map[string]*legalSet, fx probe.Fixture) []string {
	var bad []string
	st := states(fx)
	var keys []string
	for k := range st {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return stateLess(keys[i], keys[j]) })
	for _, k := range keys {
		ls := set[k]
		if ls == nil || !ls.has(st[k]) {
			want := "none"
			if ls != nil {
				want = ls.String()
			}
			bad = append(bad, fmt.Sprintf("%s: %s not in {%s}", k, st[k], want))
		}
	}
	return bad
}

// TestIsD9Run: a run is a D9 run only when it holds both D9 fixtures and
// nothing else, so D9 files copied into a core run do not make it one.
func TestIsD9Run(t *testing.T) {
	run := func(names ...string) kernelRun {
		r := kernelRun{dir: "r1", fxs: map[string]probe.Fixture{}}
		for _, n := range names {
			r.fxs[n] = probe.Fixture{}
		}
		return r
	}
	for _, c := range []struct {
		r    kernelRun // the run's fixture names
		want bool      // isD9Run's answer
	}{
		{run(d9Fixtures...), true},
		{run(append([]string{"d2-ext4.json"}, d9Fixtures...)...), false},
		{run("d2-ext4.json", "d2-xfs.json", "d3-ext4.json", "d3-xfs.json", "d7-ext4.json", "d7-xfs.json", d9Fixtures[0], d9Fixtures[1]), false},
		{run(d9Fixtures[0]), false},
		{run(d9Fixtures[0], "d2-xfs.json"), false},
		{run(), false},
	} {
		if got := isD9Run(c.r); got != c.want {
			t.Errorf("isD9Run(%v) = %v, want %v", slices.Sorted(maps.Keys(c.r.fxs)), got, c.want)
		}
	}
}

// TestIsD10Run: a run is a D10 run only when it holds both D10 fixtures and
// nothing else, so D10 files copied into a core run do not make it one.
func TestIsD10Run(t *testing.T) {
	run := func(names ...string) kernelRun {
		r := kernelRun{dir: "r1", fxs: map[string]probe.Fixture{}}
		for _, n := range names {
			r.fxs[n] = probe.Fixture{}
		}
		return r
	}
	for _, c := range []struct {
		r    kernelRun // the run's fixture names
		want bool      // isD10Run's answer
	}{
		{run(d10Fixtures...), true},
		{run(append([]string{"d2-ext4.json"}, d10Fixtures...)...), false},
		{run("d2-ext4.json", "d2-xfs.json", "d3-ext4.json", "d3-xfs.json", "d7-ext4.json", "d7-xfs.json", d10Fixtures[0], d10Fixtures[1]), false},
		{run(d10Fixtures[0]), false},
		{run(d10Fixtures[0], "d2-xfs.json"), false},
		{run(), false},
	} {
		if got := isD10Run(c.r); got != c.want {
			t.Errorf("isD10Run(%v) = %v, want %v", slices.Sorted(maps.Keys(c.r.fxs)), got, c.want)
		}
	}
}

// TestIsD17Run: a run is a D17 run only when it holds both D17 fixtures and
// nothing else, so D17 files copied into a core run do not make it one.
func TestIsD17Run(t *testing.T) {
	run := func(names ...string) kernelRun {
		r := kernelRun{dir: "r1", fxs: map[string]probe.Fixture{}}
		for _, n := range names {
			r.fxs[n] = probe.Fixture{}
		}
		return r
	}
	for _, c := range []struct {
		r    kernelRun // the run's fixture names
		want bool      // isD17Run's answer
	}{
		{run(d17Fixtures...), true},
		{run(append([]string{"d2-ext4.json"}, d17Fixtures...)...), false},
		{run("d2-ext4.json", "d2-xfs.json", "d3-ext4.json", "d3-xfs.json", "d7-ext4.json", "d7-xfs.json", d17Fixtures[0], d17Fixtures[1]), false},
		{run(d17Fixtures[0]), false},
		{run(d17Fixtures[0], "d10-xfs.json"), false},
		{run(), false},
	} {
		if got := isD17Run(c.r); got != c.want {
			t.Errorf("isD17Run(%v) = %v, want %v", slices.Sorted(maps.Keys(c.r.fxs)), got, c.want)
		}
	}
}

// TestKernelFixtures: every set has at least minRuns full runs (all six
// core fixtures), every D9 kernel at least d9MinRuns D9 runs and no other
// set one, every repeated run recorded the VM's timer config, and every
// timed crash state mounted.
func TestKernelFixtures(t *testing.T) {
	runs := allRuns(t)
	for _, set := range setOrder {
		full, d9, d10, d17 := 0, 0, 0, 0
		for _, r := range runs[set] {
			switch {
			case isD9Run(r) && !r.partial:
				d9++
			case isD10Run(r) && !r.partial:
				d10++
			case isD17Run(r) && !r.partial:
				d17++
			case !r.partial && len(r.fxs) == 6:
				full++
			}
		}
		if full < minRuns {
			t.Errorf("%s: %d full runs, want at least %d", set, full, minRuns)
		}
		if want := slices.Contains(d9Kernels, set); want && d9 < d9MinRuns || !want && d9 > 0 {
			t.Errorf("%s: %d D9 runs, want at least %d on %v and none elsewhere", set, d9, d9MinRuns, d9Kernels)
		}
		if want := slices.Contains(d10Kernels, set); want && d10 < d10MinRuns || !want && d10 > 0 {
			t.Errorf("%s: %d D10 runs, want at least %d on %v and none elsewhere", set, d10, d10MinRuns, d10Kernels)
		}
		if want := slices.Contains(d17Kernels, set); want && d17 < d17MinRuns || !want && d17 > 0 {
			t.Errorf("%s: %d D17 runs, want at least %d on %v and none elsewhere", set, d17, d17MinRuns, d17Kernels)
		}
		for _, r := range runs[set] {
			for _, b := range runProblems(r) {
				t.Error(b)
			}
		}
	}
}

// runProblems lists where one run breaks its shape: a D9, D10 or D17 fixture outside a whole
// run of that row, a fixture count that is neither six nor a partial run's, a fixture with no
// timed crash states outside a D10 or D17 run (D10 fixtures take none; D17 ones take only the
// done and late marks, which are not the fixed-second marks states() keys on), a bad timer
// env or mount.
func runProblems(r kernelRun) (bad []string) {
	_, hasD9 := r.fxs[d9Fixtures[0]]
	_, hasD9x := r.fxs[d9Fixtures[1]]
	_, hasD10 := r.fxs[d10Fixtures[0]]
	_, hasD10x := r.fxs[d10Fixtures[1]]
	_, hasD17 := r.fxs[d17Fixtures[0]]
	_, hasD17x := r.fxs[d17Fixtures[1]]
	switch {
	case hasD9 || hasD9x:
		if !isD9Run(r) || r.partial {
			bad = append(bad, fmt.Sprintf("testdata/%s: a D9 run holds exactly %v", r.dir, d9Fixtures))
		}
	case hasD10 || hasD10x:
		if !isD10Run(r) || r.partial {
			bad = append(bad, fmt.Sprintf("testdata/%s: a D10 run holds exactly %v", r.dir, d10Fixtures))
		}
	case hasD17 || hasD17x:
		if !isD17Run(r) || r.partial {
			bad = append(bad, fmt.Sprintf("testdata/%s: a D17 run holds exactly %v", r.dir, d17Fixtures))
		}
	default:
		if len(r.fxs) != 6 && !(r.partial && len(r.fxs) > 0) {
			bad = append(bad, fmt.Sprintf("testdata/%s: %d fixtures, want 6", r.dir, len(r.fxs)))
		}
	}
	for name, fx := range r.fxs {
		// A D10 fixture has no crash states: the probe takes no timed marks
		// (row D10 measures live write results, not power-loss outcomes). A D17
		// fixture's marks are done and late, so no n-mark states either.
		if len(states(fx)) == 0 && !isD10Run(r) && !isD17Run(r) {
			bad = append(bad, fmt.Sprintf("testdata/%s/%s: no timed crash states", r.dir, name))
		}
		if r.dir != "." && !r.partial {
			for k, v := range wantTimer {
				if fx.Env[k] != v {
					bad = append(bad, fmt.Sprintf("testdata/%s/%s: env %s=%q, want %q (the VM's timer config)", r.dir, name, k, fx.Env[k], v))
				}
			}
		}
		for _, o := range fx.Obs {
			if o.ID == "d2r" && o.KV["mark"] != "" && o.KV["mount"] != "ok" {
				bad = append(bad, fmt.Sprintf("testdata/%s/%s: %s %s did not mount", r.dir, name, o.KV["variant"], o.KV["mark"]))
			}
		}
	}
	return bad
}

// TestRunProblemsRejects: runProblems draws the no-states problem on a stateless fixture
// outside a D10 run, none on a whole D10 run, and the D10 shape problem on an xfs-only
// D10 run — real fixtures, the states removed in memory.
func TestRunProblemsRejects(t *testing.T) {
	// stateless is a real fixture with its states — the d2r lines — removed in memory.
	stateless := func(name string) probe.Fixture {
		fx, err := loadFixture(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		fx.Obs = slices.DeleteFunc(fx.Obs, func(o probe.Obs) bool { return o.ID == "d2r" })
		return fx
	}
	vm := vmFixtures(t) // a whole non-D10 run, one fixture made stateless
	vm.fxs["d2-ext4.json"] = stateless("d2-ext4.json")
	wholeD10 := kernelRun{dir: d10CopyOf, fxs: map[string]probe.Fixture{"d10-ext4.json": stateless("d10-ext4.json"), "d10-xfs.json": stateless("d10-xfs.json")}}
	xfsOnlyD10 := kernelRun{dir: d10CopyOf, fxs: map[string]probe.Fixture{"d10-xfs.json": stateless("d10-xfs.json")}}
	for _, c := range []struct {
		name string
		run  kernelRun
		want []string // a substring of each problem line, in order
	}{
		{"a stateless non-D10 fixture", vm, []string{"no timed crash states"}},
		{"a whole D10 run", wholeD10, nil},
		{"an xfs-only D10 run", xfsOnlyD10, []string{"a D10 run holds exactly", "no timed crash states"}},
	} {
		got := runProblems(c.run)
		ok := len(got) == len(c.want)
		for i := 0; ok && i < len(got); i++ {
			ok = strings.Contains(got[i], c.want[i])
		}
		if !ok {
			t.Errorf("%s: problems %q, want one line each holding %q", c.name, got, c.want)
		}
	}
}

// TestKernelSets: kernel-sets.txt is the union over the runs.
func TestKernelSets(t *testing.T) {
	got := computeSets(allRuns(t)).format()
	if *updateSets {
		if err := os.WriteFile(setsFile, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(setsFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s is not the union over the runs (regenerate with -update-sets); computed:\n%s", setsFile, got)
	}
}

// TestKernelCrossCheck: every run falls inside its kernel's set in
// kernel-sets.txt, every QEMU run of 6.1.190 inside the VM's 6.1 set, and
// every row of the -fs profiles (profile-sets.txt) inside every kernel
// (profileVerdict: nothing outside the kernels' union, no kernel state
// missed).
func TestKernelCrossCheck(t *testing.T) {
	sets := readSets(t)
	runs := allRuns(t)
	if len(runs[crossKernel]) == 0 {
		t.Fatalf("no testdata/%s runs", crossKernel)
	}
	for set, rs := range runs {
		for _, r := range rs {
			for name, fx := range r.fxs {
				for _, d := range outside(sets[set], fx) {
					t.Errorf("testdata/%s/%s: outside its kernel's set %s: %s", r.dir, name, set, d)
				}
			}
		}
	}
	used := map[string]bool{}
	for _, r := range runs[crossKernel] {
		for name, fx := range r.fxs {
			if slices.Contains(d9Fixtures, name) || slices.Contains(d10Fixtures, name) {
				continue // the VM has no D9 or D10 runs (TestKernelFixtures)
			}
			for _, d := range outside(sets[vmSet], fx) {
				state, _, _ := strings.Cut(d, " not in ")
				if crossExceptions[state] != "" {
					used[state] = true
					t.Logf("testdata/%s/%s: QEMU-only, allowed: %s (%s)", r.dir, name, d, crossExceptions[state])
					continue
				}
				t.Errorf("testdata/%s/%s: QEMU %s outside the VM's 6.1 set: %s", r.dir, name, crossKernel, d)
			}
		}
	}
	for state := range crossExceptions {
		if !used[state] {
			t.Errorf("crossExceptions[%q] is stale: no QEMU %s run needs it", state, crossKernel)
		}
	}
	excused := map[string]bool{}
	for _, fs := range probeFS {
		for _, l := range tableLines {
			for _, k := range setOrder {
				out, misses, ex := profileVerdict(sets, k, fs, l.variant)
				for _, o := range out {
					t.Errorf("-fs %s %s: the profile gives %s, which no kernel gave", fs, l.variant, o)
				}
				for _, m := range misses {
					t.Errorf("-fs %s %s: %s gave %s, which the profile cannot give", fs, l.variant, k, m)
				}
				for _, e := range ex {
					excused[e] = true
				}
			}
		}
	}
	for state, why := range profileExceptions {
		if !excused[state] {
			t.Errorf("profileExceptions[%q] is stale: the profile no longer gives it", state)
		} else {
			t.Logf("profile state no kernel gave at that mark, allowed: %s (%s)", state, why)
		}
	}
}

// crossExceptions are the QEMU 6.1.190 states ("<fs> <variant> <mark>:
// <label>") the VM's 12 runs never gave, each 1 of 5 QEMU runs, both at
// ext4 n10, where the outcome is a race on every setup measured (verify job,
// 2026-11-05). Each is allowed only with the VM-side reason it is the same
// race; an unused entry fails.
var crossExceptions = map[string]string{
	"ext4 newfile_nofsync n10: empty":   "the VM gave empty at n10 for the twin newdir_nofsync (name and data both before the jbd2 commit that carries them)",
	"ext4 append_nofsync n10: prefix:6": "the VM gave prefix:4 at n10: the count is how many 1 s appends preceded the 5 s flusher wakeup, so 4 vs 6 is its phase",
}

// TestKernelLegalSet: membership accepts what was seen and a count between
// seen ones, and rejects another class, a count off the range and a state
// with no set; the spelling round-trips.
func TestKernelLegalSet(t *testing.T) {
	ls := newLegalSet()
	for _, l := range []string{"empty", "prefix:21", "prefix:28", "absent"} {
		ls.add(l)
	}
	if got := ls.String(); got != "absent|empty|prefix:21-28" {
		t.Errorf("String = %q", got)
	}
	for l, want := range map[string]bool{"empty": true, "prefix:24": true, "prefix:29": false, "prefix:20": false, "full": false, "hole:24": false} {
		if ls.has(l) != want {
			t.Errorf("has(%q) = %v, want %v", l, !want, want)
		}
	}
	back, err := parseLegalSet(ls.String())
	if err != nil || back.String() != ls.String() {
		t.Errorf("round trip: %v %v", back, err)
	}
	if _, err := parseLegalSet("prefix:9-3"); err == nil {
		t.Error("inverted range accepted")
	}
	fx := probe.Fixture{FS: "xfs", Obs: []probe.Obs{
		{ID: "d2r", KV: map[string]string{"variant": "v", "mark": "n10", "file": "present", "content": "full"}},
		{ID: "d2r", KV: map[string]string{"variant": "v", "mark": "n30", "file": "absent"}},
		{ID: "d2r", KV: map[string]string{"variant": "v", "mark": "f3", "file": "present", "content": "hole"}},
	}}
	set := map[string]*legalSet{"xfs v n10": {plain: map[string]bool{"full": true}}}
	if bad := outside(set, fx); len(bad) != 1 || !strings.HasPrefix(bad[0], "xfs v n30: absent not in {none}") {
		t.Errorf("outside = %q, want only n30 (no set), flush mark ignored", bad)
	}
	set["xfs v n30"] = &legalSet{plain: map[string]bool{"empty": true}}
	if bad := outside(set, fx); len(bad) != 1 || !strings.Contains(bad[0], "absent not in {empty}") {
		t.Errorf("outside = %q, want n30 absent not in {empty}", bad)
	}
	set["xfs v n30"].plain["absent"] = true
	if bad := outside(set, fx); len(bad) != 0 {
		t.Errorf("outside = %q, want none", bad)
	}
}
