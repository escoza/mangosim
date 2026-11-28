package disk

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// The conformance table (Lane B of the plan document,
// grounding.md row D16) says, per litmus, filesystem and crash mark, which
// post-crash states the sim reaches in a plain power cut and in a torn one
// (Mode.Torn), and which each of the three measured kernels reached (5 reps
// each for the plain tables, testdata/b5 and testdata/l1; 3 reps each for the
// torn tables, testdata/b5torn and testdata/l1torn, tornReps; all QEMU,
// probes/linux/disk replay). Each side is checked both ways:
//
//   - kernel-only: some kernel reached it and a plain sim crash does not. A
//     sim coverage gap.
//   - sim-only: a plain sim crash reaches it and no kernel did. A sim
//     artifact.
//   - the torn side, the same two ways between the torn kernel replays
//     (probes/linux/disk replay -torn) and a torn sim crash: a state only a
//     torn sim crash reaches that no kernel's torn replay built is sim-only,
//     one a kernel's torn replay built and no torn sim crash reaches is
//     kernel-only. A torn miss is only ever "not seen" (see tornReach), so
//     these verdicts defer through convExceptions like any other.
//
// A kernel-only or sim-only difference passes only through convExceptions,
// keyed "kind litmus fs mark state" with its reason. An exception no cell
// uses, or a malformed one, fails, as does a difference with none. The golden file
// testdata/conform-table.txt is the generated table, one row per state, so a
// change in either side shows up in review. Kernel results are reachability
// only: a state a kernel did not reach in its reps was not shown to be unreachable.

var updateConform = flag.Bool("update-conform", false, "rewrite testdata/conform-table.txt from the sim and the kernel tables")

const conformGolden = "testdata/conform-table.txt"

// conformL1Files are the L1 kernel tables (testdata/l1) and the kernels
// each holds rows for.
var conformL1Files = []struct {
	file    string   // file name under testdata/l1
	kernels []string // the kernels the file holds rows for
}{
	{"tab-6.1.190.txt", []string{"6.1.190"}},
	{"tab-6.18.60_7.2.15.txt", []string{"6.18.60", "7.2.15"}},
}

// conformFS are the filesystems the table compares, and their sim profile.
var conformFS = []struct {
	name string    // "ext4" or "xfs", as the kernel tables name them
	p    FSProfile // the sim profile of that filesystem
}{{"ext4", FSExt4}, {"xfs", FSXFS}}

// conformL1Variants are the L1 variants, as probe.L1* name them, and the
// marks the table compares: the flush points have no sim counterpart (the
// sim crashes at marks), so they are listed apart.
var conformL1Variants = []string{probe.L1Commit, probe.L1Wait, probe.L1Ctl}

var conformL1Marks = []string{"appended", "committed"}

// l1States are the states probe.ClassifyL1 names, plus absent.
var l1States = []string{"absent", "empty", "zeros", "old", "prefix", "full", "zerotail", "tailpart", "zeropart", "hole", "other"}

// conformStates is every state name a cell can hold.
func conformStates() []string {
	all := slices.Concat(b5States, l1States)
	slices.Sort(all)
	return slices.Compact(all)
}

// l1Sim runs litmus L1 in the sim (probes/linux/disk/l1/main.go), ops at
// virtual time 0, and powers off at mark ("appended": after the unfsynced
// append; "committed": after the variant's step), returning what ClassifyL1
// says f holds.
func l1Sim(m Mode, seed uint64, variant, mark string) string {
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
	data := probe.L1Data()
	f := open("base/" + probe.L1File)
	fs.WriteAt(f, data[:probe.L1Prefix], 0)
	fs.Fsync(f)
	fs.Fsync(base)
	fs.WriteAt(f, data[probe.L1Prefix:], probe.L1Prefix)
	if mark == "committed" {
		switch variant {
		case probe.L1Commit:
			g := open("base/" + probe.L1Other)
			fs.WriteAt(g, bytes.Repeat([]byte{'G'}, 4096), 0)
			fs.Fsync(g)
		case probe.L1Wait:
			now += int64(probe.L1WaitSecs * float64(time.Second))
		case probe.L1Ctl:
			fs.Fsync(f)
		default:
			panic("unknown variant " + variant)
		}
	} else if mark != "appended" {
		panic("unknown mark " + mark)
	}
	fs.Crash()
	in, e := fs.Lookup(fs.Root(), "base/"+probe.L1File)
	if e != OK {
		return "absent"
	}
	got := make([]byte, len(data)+4096)
	n, _ := fs.ReadAt(in, got, 0)
	return probe.ClassifyL1(got[:n])
}

// conformSet is the sorted set of states run gives over profileSeeds seeds.
func conformSet(p FSProfile, torn bool, run func(Mode, uint64) string) []string {
	seen := map[string]bool{}
	for seed := uint64(1); seed <= profileSeeds; seed++ {
		seen[run(Mode{FS: p, Torn: torn}, seed)] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

var l1RepRE = regexp.MustCompile(`^r[1-5]$`)
var l1FlushRE = regexp.MustCompile(`^f[0-9]+$`)

// l1Rep is what one rep's rows add up to.
type l1Rep struct {
	appended, committed, flush, summaries int            // rows per mark, and SUMMARY rows, in the rep
	committedState                        string         // the state of the committed row, "" before it is read
	hist, summary                         map[string]int // "size state" -> rows, counted and as the SUMMARY says
}

// l1Real reads the L1 kernel tables and counts.txt: "kernel fs variant
// mark" -> sorted states, mark one of appended, committed, flush (the fNN
// rows together). It fails closed: a row it cannot read, an unknown kernel,
// fs, variant, rep, mark or state, a mount or file column other than
// mount=ok file=present, a size that does not match the state, a rep without
// exactly one appended row, one committed row, a flush row and a SUMMARY
// whose counts equal the rep's rows, a (kernel, fs, variant) without reps
// r1..r5, a missing combination, and a counts.txt that differs from the
// zerotail "committed" rows, are errors.
func l1Real(tabs map[string]string, counts string) (map[string][]string, error) {
	out := map[string][]string{}
	reps := map[string]map[string]*l1Rep{} // "kernel fs variant" -> rep -> rows
	for _, tf := range conformL1Files {
		for i, l := range strings.Split(strings.TrimRight(tabs[tf.file], "\n"), "\n") {
			f := strings.Fields(l)
			bad := func(why string) error { return fmt.Errorf("%s line %d: %s: %q", tf.file, i+1, why, l) }
			if len(f) < 9 || !slices.Contains(tf.kernels, f[0]) {
				return nil, bad("cannot read")
			}
			k, fs, rep, variant, mark := f[0], f[1], f[2], f[3], f[4]
			if fs != "ext4" && fs != "xfs" {
				return nil, bad("unknown fs")
			}
			if !probe.IsL1(variant) {
				return nil, bad("unknown variant")
			}
			if !l1RepRE.MatchString(rep) {
				return nil, bad("unknown rep")
			}
			key := k + " " + fs + " " + variant
			if reps[key] == nil {
				reps[key] = map[string]*l1Rep{}
			}
			r := reps[key][rep]
			if r == nil {
				r = &l1Rep{hist: map[string]int{}, summary: map[string]int{}}
				reps[key][rep] = r
			}
			if mark == "SUMMARY:" {
				if (len(f)-5)%5 != 0 {
					return nil, bad("cannot read the summary")
				}
				for _, e := range strings.Split(strings.Join(f[5:], " "), ";") {
					e = strings.TrimSpace(e)
					if e == "" {
						continue
					}
					g := strings.Fields(e)
					n, err := strconv.Atoi(g[0])
					if len(g) != 5 || err != nil || n <= 0 || g[1] != "mount=ok" || g[2] != "file=present" || !strings.HasPrefix(g[3], "size=") {
						return nil, bad("cannot read the summary")
					}
					r.summary[g[3]+" "+g[4]] += n
				}
				r.summaries++
				continue
			}
			if len(f) != 9 || f[5] != "mount=ok" || f[6] != "file=present" || !strings.HasPrefix(f[7], "size=") {
				return nil, bad("cannot read")
			}
			size, err := strconv.Atoi(strings.TrimPrefix(f[7], "size="))
			state := f[8]
			if err != nil || !slices.Contains(l1States, state) {
				return nil, bad("unknown state or size")
			}
			if want := map[string]int{"old": probe.L1Prefix, "full": probe.L1Prefix + probe.L1Tail, "zerotail": probe.L1Prefix + probe.L1Tail}; want[state] != 0 && want[state] != size {
				return nil, bad("size does not match the state")
			}
			switch {
			case mark == "appended":
				r.appended++
			case mark == "committed":
				r.committed++
				r.committedState = state
			case l1FlushRE.MatchString(mark):
				r.flush++
				mark = "flush"
			default:
				return nil, bad("unknown mark")
			}
			r.hist[f[7]+" "+state]++
			ok := k + " " + fs + " " + variant + " " + mark
			if !slices.Contains(out[ok], state) {
				out[ok] = append(out[ok], state)
			}
		}
	}
	zerotail := map[string]int{}
	for _, k := range conformKernels() {
		for _, fs := range conformFS {
			for _, v := range conformL1Variants {
				key := k + " " + fs.name + " " + v
				if len(reps[key]) != b5Reps {
					return nil, fmt.Errorf("%s: %d reps, want %d", key, len(reps[key]), b5Reps)
				}
				for rep, r := range reps[key] {
					if r.appended != 1 || r.committed != 1 || r.flush < 1 || r.summaries != 1 || !maps.Equal(r.hist, r.summary) {
						return nil, fmt.Errorf("%s %s: rows do not add up (appended %d, committed %d, flush %d, summaries %d, rows %v, summary %v)", key, rep, r.appended, r.committed, r.flush, r.summaries, r.hist, r.summary)
					}
					if r.committedState == "zerotail" {
						zerotail[key]++
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	for i, l := range strings.Split(strings.TrimRight(counts, "\n"), "\n") {
		f := strings.Fields(l)
		if len(f) != 4 {
			return nil, fmt.Errorf("counts line %d: cannot read %q", i+1, l)
		}
		key := f[0] + " " + f[1] + " " + f[2]
		if seen[key] || reps[key] == nil {
			return nil, fmt.Errorf("counts line %d: %q repeated or unknown", i+1, l)
		}
		seen[key] = true
		if want := fmt.Sprintf("%d/%d", zerotail[key], b5Reps); f[3] != want {
			return nil, fmt.Errorf("counts %s: %s, but the table has %s committed zerotail", key, f[3], want)
		}
	}
	if len(seen) != len(reps) {
		return nil, fmt.Errorf("counts has %d of %d lines", len(seen), len(reps))
	}
	for _, ss := range out {
		sort.Strings(ss)
	}
	return out, nil
}

// conformKernels are the kernels every cell has rows for.
func conformKernels() []string { return b5Kernels }

// conformCell is one litmus, filesystem and crash mark: what each kernel
// reached and what the sim reaches.
type conformCell struct {
	litmus, fs, mark string              // the cell: litmus (b5, l1_commit, ...), filesystem, crash mark
	kernel           map[string][]string // kernel -> states its flushed crash states reached; every conformKernels() key, non-empty
	plain, torn      []string            // states a plain and a torn sim crash reach; nil makes the checker error
	// tornKernel is what each kernel's torn replay reached (probes/linux/disk
	// replay -torn), by kernel. A kernel with no entry has no record yet.
	tornKernel map[string]tornRec
}

// tornRec is what one kernel's torn replay reached in a cell.
type tornRec struct {
	states  []string // states some torn subset built
	sampled bool     // some window of the cell was sampled (a d2r line carried sampled=), not enumerated
}

// Torn reach of one state, as tornReach says it.
const (
	tornSeen       = "seen"                   // some kernel's torn replay built it
	tornSampled    = "not seen (sampled)"     // none did, but a window was sampled: it may be reachable
	tornAllSubsets = "not seen (all subsets)" // none did, though every window's subsets were all built: not a claim that it is unreachable
	tornUnknown    = "unknown"                // some kernel has no record: an error conformCheck reports, so the committed table never says it
)

// tornReach says what the torn replays showed of one state. It never says
// "unreachable": a write in flight at a mark that is not a candidate (FUA,
// discard) is never applied, and one that completes after the next flush lies
// in a later window, so even a full enumeration cannot rule a state out.
// "not seen (all subsets)" is the strongest it says: every kernel has a
// record, none built the state and none sampled. A sampled miss is "not seen
// (sampled)". A kernel without a record is an error conformCheck reports;
// until it is fixed the reach is "unknown", which claims nothing.
func (c conformCell) tornReach(state string) string {
	seen, sampled, missing := false, false, false
	for _, k := range conformKernels() {
		r, ok := c.tornKernel[k]
		if !ok {
			missing = true // conformCheck reports the missing record
			continue
		}
		seen = seen || slices.Contains(r.states, state)
		sampled = sampled || r.sampled
	}
	switch {
	case seen:
		return tornSeen
	case missing:
		return tornUnknown
	case sampled:
		return tornSampled
	}
	return tornAllSubsets
}

func (c conformCell) name() string { return c.litmus + " " + c.fs + " " + c.mark }

// conformVerdict is the one place that decides a table cell: k is whether any
// kernel reached the state in a plain power cut, p and t whether a plain and a
// torn sim crash do, tk whether any kernel's torn replay built it. The plain
// side is decided first, so a state that differs on both sides keeps its
// plain-side kind.
func conformVerdict(k, p, t, tk bool) string {
	switch {
	case p && !k, t && !tk:
		return "sim-only"
	case k && !p, tk && !t:
		return "kernel-only"
	}
	return "ok"
}

// conformStatesOf is the sorted union of c's states, and who reached each
// (k: a plain kernel crash; p, t: a plain and torn sim crash; tk: a kernel
// torn replay).
func (c conformCell) rows() (states []string, k, p, t, tk map[string]bool) {
	k, p, t, tk = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, ss := range c.kernel {
		for _, s := range ss {
			k[s] = true
		}
	}
	for _, s := range c.plain {
		p[s] = true
	}
	for _, s := range c.torn {
		t[s] = true
	}
	for _, r := range c.tornKernel {
		for _, s := range r.states {
			tk[s] = true
		}
	}
	all := map[string]bool{}
	for _, m := range []map[string]bool{k, p, t, tk} {
		maps.Copy(all, m)
	}
	return slices.Sorted(maps.Keys(all)), k, p, t, tk
}

// conformKinds are the exception kinds.
var conformKinds = []string{"kernel-only", "sim-only"}

// conformCheck returns what is wrong with cells: a state with a verdict other
// than ok and no exception, a cell with no sim states, an expected kernel
// (plain or torn) that is absent or has no states, a kernel nobody expects,
// and every exception that is malformed (not "kind litmus fs mark state",
// unknown kind, cell or state, no reason) or that no cell uses.
func conformCheck(cells []conformCell, exc map[string]string) []string {
	var errs []string
	used := map[string]bool{}
	names := map[string]bool{}
	for _, c := range cells {
		names[c.name()] = true
		states, k, p, t, tk := c.rows()
		if len(c.plain) == 0 || len(c.torn) == 0 {
			errs = append(errs, fmt.Sprintf("%s: no sim states (plain %v, torn %v)", c.name(), c.plain, c.torn))
		}
		for _, kn := range conformKernels() {
			if states, ok := c.kernel[kn]; !ok {
				errs = append(errs, fmt.Sprintf("%s: kernel %s missing", c.name(), kn))
			} else if len(states) == 0 {
				errs = append(errs, fmt.Sprintf("%s: kernel %s has no states", c.name(), kn))
			}
			if r, ok := c.tornKernel[kn]; !ok {
				errs = append(errs, fmt.Sprintf("%s: torn kernel %s missing", c.name(), kn))
			} else if len(r.states) == 0 {
				errs = append(errs, fmt.Sprintf("%s: torn kernel %s has no states", c.name(), kn))
			}
		}
		for kn := range c.kernel {
			if !slices.Contains(conformKernels(), kn) {
				errs = append(errs, fmt.Sprintf("%s: unexpected kernel %s", c.name(), kn))
			}
		}
		for kn := range c.tornKernel {
			if !slices.Contains(conformKernels(), kn) {
				errs = append(errs, fmt.Sprintf("%s: unexpected torn kernel %s", c.name(), kn))
			}
		}
		for _, s := range states {
			v := conformVerdict(k[s], p[s], t[s], tk[s])
			if v == "ok" {
				continue
			}
			key := v + " " + c.name() + " " + s
			if _, ok := exc[key]; ok {
				used[key] = true
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: state %q is %s and has no exception %q", c.name(), s, v, key))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(exc)) {
		f := strings.Fields(key)
		switch {
		case len(f) != 5 || !slices.Contains(conformKinds, f[0]) || !names[strings.Join(f[1:4], " ")] || !slices.Contains(conformStates(), f[4]):
			errs = append(errs, fmt.Sprintf("exception %q: malformed or names no cell or state", key))
		case strings.TrimSpace(exc[key]) == "":
			errs = append(errs, fmt.Sprintf("exception %q: no reason", key))
		case !used[key]:
			errs = append(errs, fmt.Sprintf("exception %q: unused (the verdict is now ok or another kind): drop it", key))
		}
	}
	return errs
}

func yn(b bool) string {
	if b {
		return "y"
	}
	return "n"
}

// conformTable is the golden table: one row per state of each cell.
func conformTable(cells []conformCell, exc map[string]string) string {
	var sb strings.Builder
	sb.WriteString("# Generated by disk/conform_test.go (go test ./disk -run TestConformTable -update-conform); do not edit.\n")
	sb.WriteString("# litmus fs mark state | sim plain, sim torn | kernels | tornk: kernel torn reach, 3 reps each (a miss is only ever \"not seen\", never unreachable: FUA and discard writes in a window are not applied; sampled windows are marked) | verdict (exception: listed in convExceptions)\n")
	for _, c := range cells {
		states, k, p, t, tk := c.rows()
		for _, s := range states {
			fmt.Fprintf(&sb, "%s %s plain=%s torn=%s", c.name(), s, yn(p[s]), yn(t[s]))
			for _, kn := range conformKernels() {
				fmt.Fprintf(&sb, " %s=%s", kn, yn(slices.Contains(c.kernel[kn], s)))
			}
			v := conformVerdict(k[s], p[s], t[s], tk[s])
			fmt.Fprintf(&sb, " tornk=%s %s", strings.ReplaceAll(c.tornReach(s), " ", "_"), v)
			if _, ok := exc[v+" "+c.name()+" "+s]; ok {
				sb.WriteString(" exception")
			}
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// conformFlush lists the flush-point states of L1, which the sim does not
// enumerate, so they are information, not cells.
func conformFlush(l1 map[string][]string) string {
	var sb strings.Builder
	sb.WriteString("# L1 flush points (not compared: the sim crashes at marks): kernel fs variant states\n")
	for _, k := range slices.Sorted(maps.Keys(l1)) {
		if f := strings.Fields(k); f[3] == "flush" {
			fmt.Fprintf(&sb, "# %s %s %s %s\n", f[0], f[1], f[2], strings.Join(l1[k], "|"))
		}
	}
	return sb.String()
}

// conformCells builds the cells from the kernel tables (plain and torn) and
// the sim.
func conformCells(b5tabs, l1tabs map[string]string, l1counts string, b5torn, l1torn tornTable) ([]conformCell, map[string][]string, error) {
	b5 := map[string]map[string]map[string][]string{} // kernel -> fs -> mark -> states
	for _, k := range conformKernels() {
		one, err := b5RealKernel(k, b5tabs[k])
		if err != nil {
			return nil, nil, err
		}
		b5[k] = one
	}
	l1, err := l1Real(l1tabs, l1counts)
	if err != nil {
		return nil, nil, err
	}
	var cells []conformCell
	for _, fs := range conformFS {
		for _, mk := range b5Marks {
			c := conformCell{litmus: "b5", fs: fs.name, mark: mk.name, kernel: map[string][]string{}}
			for _, k := range conformKernels() {
				c.kernel[k] = b5[k][fs.name][mk.name]
			}
			c.tornKernel = tornRecs(b5torn, fs.name+" "+mk.name)
			run := func(m Mode, seed uint64) string { return b5Sim(m, seed, mk.at) }
			c.plain, c.torn = conformSet(fs.p, false, run), conformSet(fs.p, true, run)
			cells = append(cells, c)
		}
	}
	for _, v := range conformL1Variants {
		for _, fs := range conformFS {
			for _, mark := range conformL1Marks {
				c := conformCell{litmus: v, fs: fs.name, mark: mark, kernel: map[string][]string{}}
				for _, k := range conformKernels() {
					c.kernel[k] = l1[k+" "+fs.name+" "+v+" "+mark]
				}
				c.tornKernel = tornRecs(l1torn, fs.name+" "+v+" "+mark)
				run := func(m Mode, seed uint64) string { return l1Sim(m, seed, v, mark) }
				c.plain, c.torn = conformSet(fs.p, false, run), conformSet(fs.p, true, run)
				cells = append(cells, c)
			}
		}
	}
	return cells, l1, nil
}

// tornRecs is one cell's per-kernel torn records, keyed by every kernel the
// table compares; a kernel whose table lacks the cell gets the zero record,
// which conformCheck flags.
func tornRecs(tab tornTable, cell string) map[string]tornRec {
	rec := map[string]tornRec{}
	for _, k := range conformKernels() {
		rec[k] = tab[k][cell]
	}
	return rec
}

// convExceptions are the differences kept on purpose, "kind litmus fs mark
// state" -> reason.
var convExceptions = map[string]string{
	"sim-only b5 ext4 n7.52 full": convEarly,
	"sim-only b5 ext4 n20 full":   convEarly,

	// L1, plain side: after
	// a journal commit ext4 gives the full size with a zero tail. A plain sim crash gives the old size; only a
	// torn one reaches the zero tail (torn=y in the golden table). This is the
	// known gap the torn probe was built for: the exceptions stay until a
	// plain crash after a commit can leave the size ahead of the data. The
	// torn kernel rows agree with the kernels (they build zerotail at
	// committed too), so they do not lift these.
	"kernel-only l1_commit ext4 committed zerotail": "ext4 l1_commit committed was zerotail in 5 of 5 runs on each of 6.1.190, 6.18.60 and 7.2.15 (testdata/l1/counts.txt); a plain sim crash after the unrelated fsync leaves only the old size (sim-only old, below), and the torn replays build zerotail at committed as well (testdata/l1torn/6.1.190/r1/l1torn-ext4.json: the l1_commit committed window's 128 subsets, 64 of them zerotail)",
	"sim-only l1_commit ext4 committed old":         "the other side of the zerotail gap above: no kernel run left f at the old size after the commit (5 of 5 zerotail on 3 kernels)",
	"kernel-only l1_wait ext4 committed zerotail":   "ext4 l1_wait committed was zerotail in 1 of 5 runs on 6.18.60 and 4 of 5 on 7.2.15 (counts.txt), old in 5 of 5 on 6.1.190. The torn replays are one log-order timeline (testdata/l1torn/<kernel>/r<n>/l1torn-ext4.json, l1_wait): flush point f32 (after appended) is old at 52664 bytes, and in 6.1.190 r1-r3 and 6.18.60 r1-r2 the periodic jbd2 commit lands between f32 and the committed mark, so the mark's flushed state is already zerotail at 52757 bytes (the 93-byte tail ends inside the block the prefix fsync wrote; by the ext4 write path, not yet probed: delalloc write-end updates i_disksize at write time for an in-block append and the commit carries it with no ordered data) and its torn window holds the data page, zerotail or full; in 6.18.60 r3 and 7.2.15 r1-r3 the commit had not landed (257 rows old each). The sim gives full (wbAt 5 s, 75 of 200 crashes at 5.5 s) or old (125 of 200), never zerotail, plain or torn: the in-block append arms the 5.1 s commit (FS.sizeRaised) and that commit records the size it carries (Inode.commitSize), but only a tear inside the file's own fsync reads it (tearSynced); commitAll makes only a new file's size durable (zeroSize), so outside an own fsync an appended size becomes durable only with its data (persistFile). Sim under-reach (in-block size commit): a state the sim never builds, so a bug that needs it is missed, never invented; follow-up (d) of the plan document revision 3",
	"sim-only l1_wait ext4 committed full":          convEarly,
}

// convEarly is the reason of the sim-only full states of ext4 at 5.5 to 20
// s after a write.
const convEarly = "the sim's ext4 profile draws a data delay of 5 s (fsProfile.early, writeback.go) and then persists the whole file; no plain kernel run was full that soon after the write (B5 at 7.52 s and 20 s: empty in 15 of 15 runs; L1 5.5 s after the append: old or zerotail)"

func conformInputs(t *testing.T) (b5tabs, l1tabs map[string]string, l1counts string, b5torn, l1torn tornTable) {
	t.Helper()
	l1tabs = map[string]string{}
	for _, tf := range conformL1Files {
		b, err := os.ReadFile("testdata/l1/" + tf.file)
		if err != nil {
			t.Fatal(err)
		}
		l1tabs[tf.file] = string(b)
	}
	b, err := os.ReadFile("testdata/l1/counts.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range []string{"b5torn", "l1torn"} {
		tab, err := tornLoad(set, tornInputs(t, set))
		if err != nil {
			t.Fatal(err)
		}
		if set == "b5torn" {
			b5torn = tab
		} else {
			l1torn = tab
		}
	}
	return b5Tabs(t), l1tabs, string(b), b5torn, l1torn
}

// TestConformTable: the sim and the three measured kernels agree on every
// state of every litmus cell but the listed exceptions, in both directions and
// on both the plain and the torn side, and the generated table is the
// committed one.
func TestConformTable(t *testing.T) {
	b5tabs, l1tabs, l1counts, b5torn, l1torn := conformInputs(t)
	cells, l1, err := conformCells(b5tabs, l1tabs, l1counts, b5torn, l1torn)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range conformCheck(cells, convExceptions) {
		t.Error(e)
	}
	got := conformTable(cells, convExceptions) + conformFlush(l1)
	if *updateConform {
		if err := os.WriteFile(conformGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(conformGolden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s is stale: run go test ./disk -run TestConformTable -update-conform and review the diff\n--- got\n%s", conformGolden, got)
	}
}
