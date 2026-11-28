package linux

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// The kernel table in docs/grounding.md ("Kernel versions") is
// computed here from testdata/kernel-sets.txt: every line kernelTable returns
// must appear in the document verbatim, so the table cannot drift from the
// data. `go test -run TestKernelTable -v ./probes/linux/` prints it.

// newestKernels are the kernels the -fs profiles are judged against.
var newestKernels = []string{"6.18.60", "7.2.15"}

// tableLine is one table row: what is compared, on which variant.
type tableLine struct {
	row, variant, what string
}

var tableLines = []tableLine{
	{"D1", "newfile_fsync", "file fsync, no dir fsync"},
	{"D1", "newdir_fsync", "file + new dir fsync, no parent fsync"},
	{"D2,P2", "newfile_nofsync", "new file, no fsync"},
	{"D2,P2", "newdir_nofsync", "new dir + file, no fsync"},
	{"D3", "append_nofsync", "40 x 4 KiB appends 1 s apart, no fsync"},
	{"D7", "renameover_nofsync", "rename over a durable file, no fsync"},
}

// profileExceptions are profile states ("<fs> <variant> <mark>: <class>")
// that no kernel gave at that row and mark but did give at the twin row
// of the same race: the profile cannot tell the rows apart (one namespace
// op and 4 KiB of data at 0 s, one log or journal commit), and each was
// seen in few runs (TestKernelCrossCheck logs them). An unused entry fails.
var profileExceptions = map[string]string{
	"xfs newdir_nofsync n30: empty":    "7.2.15 gave empty at n30 for the twin newfile_nofsync (1 of 5 runs): the log worker committed the name before the data's size update",
	"xfs append_nofsync n30: prefix":   "6.1 gave full at n30 for the twins newfile_nofsync (2 of 6 VM runs) and newdir_nofsync (1 of 6), whose data was written at 0 s as D3's first chunk is: the 30 s expiry wrote the inode back and the log worker fired before the mark; D3 lost that race in its runs (the profile's prefix:30 is the whole inode at the expiry)",
	"xfs renameover_nofsync n30: full": "6.1 gave full at n30 for the twins newfile_nofsync (2 of 6 VM runs) and newdir_nofsync (1 of 6): the log worker fired before the mark with the data written back; D7 lost that race in its 6 runs",
}

// spell is a set for a table cell: the outcomes comma-separated (a pipe
// would split the markdown cell).
func spell(ls *legalSet) string {
	if ls == nil {
		return "?"
	}
	return strings.ReplaceAll(ls.String(), "|", ",")
}

// marksCell is a variant's per-mark sets as runs of equal sets:
// "n0-n5 absent; n10 empty,zeros; n30-n45 full".
func marksCell(set map[string]*legalSet, fs, variant string) string {
	var parts []string
	start, prev, last := "", "", ""
	flush := func() {
		if start == "" {
			return
		}
		if start == last {
			parts = append(parts, start+" "+prev)
		} else {
			parts = append(parts, start+"-"+last+" "+prev)
		}
	}
	for _, mk := range probeMarks {
		s := spell(set[fs+" "+variant+" "+mk])
		if s != prev || start == "" {
			flush()
			start, prev = mk, s
		}
		last = mk
	}
	flush()
	return strings.Join(parts, "; ")
}

// classes is a set's content classes, its counted ones without the count
// (D3's chunk counts depend on the sim's write timing).
func classes(ls *legalSet) []string {
	cs := slices.Collect(maps.Keys(ls.plain))
	for c := range ls.counts {
		cs = append(cs, c)
	}
	slices.Sort(cs)
	return slices.Compact(cs)
}

// unionSet is every kernel's outcomes at key (setOrder: the 6.1 VM, 6.1.190
// and the idle 6.18/7.2 guests). The profiles are judged against it, since
// a busy machine gives 6.1's outcomes on every kernel.
func unionSet(sets kernelSets, key string) *legalSet {
	u := newLegalSet()
	for _, k := range setOrder {
		ls := sets[k][key]
		if ls == nil {
			continue
		}
		for c := range ls.plain {
			u.plain[c] = true
		}
		for c, r := range ls.counts {
			u.add(fmt.Sprintf("%s:%d", c, r[0]))
			u.add(fmt.Sprintf("%s:%d", c, r[1]))
		}
	}
	return u
}

// profileVerdict compares the profile (sets[profileSet]) with kernel k
// per mark, by content class: the profile classes no kernel gave at that
// mark ("out", a crash state the sim can produce that Linux did not,
// judged against unionSet), and the classes k gave at that mark that the
// profile cannot give there ("misses"); empty both = inside. A profile
// class in profileExceptions is not out; it is returned in excused.
func profileVerdict(sets kernelSets, k, fs, variant string) (out, misses, excused []string) {
	prof, kern := sets[profileSet], sets[k]
	for _, mk := range probeMarks {
		key := fs + " " + variant + " " + mk
		ps, ks := prof[key], kern[key]
		if ps == nil || ks == nil {
			out = append(out, mk+" (no profile or kernel data)")
			continue
		}
		pc, uc := classes(ps), classes(unionSet(sets, key))
		var o, m []string
		for _, c := range pc {
			switch ex := key + ": " + c; {
			case slices.Contains(uc, c):
			case profileExceptions[ex] != "":
				excused = append(excused, ex)
			default:
				o = append(o, c)
			}
		}
		for _, c := range classes(ks) {
			if !slices.Contains(pc, c) {
				m = append(m, c)
			}
		}
		if len(o) > 0 {
			out = append(out, mk+" "+strings.Join(o, ","))
		}
		if len(m) > 0 {
			misses = append(misses, mk+" "+strings.Join(m, ","))
		}
	}
	return out, misses, excused
}

func verdictCell(sets kernelSets, fs, variant string) string {
	var parts []string
	for _, k := range newestKernels {
		out, misses, _ := profileVerdict(sets, k, fs, variant)
		switch {
		case len(out) == 0 && len(misses) == 0:
			parts = append(parts, k+": inside")
		default:
			s := k + ":"
			if len(out) > 0 {
				s += " outside " + strings.Join(out, ", ")
			} else {
				s += " inside"
			}
			if len(misses) > 0 {
				s += "; misses " + strings.Join(misses, ", ")
			}
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " / ")
}

func kernelTable(t *testing.T) []string {
	t.Helper()
	sets := readSets(t)
	out := []string{
		"| Row, fs | Probe | 6.1 VM (Debian 6.1.0-54) | 6.1.190 QEMU | 6.18.60 QEMU | 7.2.15 QEMU | `-fs` profile vs 6.18.60 / 7.2.15 |",
		"|---|---|---|---|---|---|---|",
	}
	for _, fs := range probeFS {
		for _, l := range tableLines {
			cells := []string{l.row + " " + fs, l.what}
			for _, k := range setOrder {
				cells = append(cells, marksCell(sets[k], fs, l.variant))
			}
			cells = append(cells, verdictCell(sets, fs, l.variant))
			out = append(out, "| "+strings.Join(cells, " | ")+" |")
		}
	}
	return out
}

// d9Lines are the rows of the D9 table in docs/grounding.md (qemu set d9, the trunc_*
// variants of disk/d2), measured on d9Kernels only.
var d9Lines = []tableLine{
	{"D9", probe.TruncDownPart, "16 blocks shrunk to 5 blocks + 100 B, no fsync"},
	{"D9", probe.TruncDownBlock, "16 blocks shrunk to 8 blocks, no fsync"},
	{"D9", probe.TruncDownFsync, "16 blocks shrunk to 5 blocks + 100 B, then fsync"},
	{"D9", probe.TruncUpFull, "full filesystem, 4 KiB grown to 1 MiB, then fsync"},
}

// d9Ops is what a D9 variant's ops gave over runs: each distinct "ftruncate <result> size <n>"
// and "fsync <result> size <n>" (the size by fstat after the op), and the crash state at the
// mark "truncated" (trunc_up_full: after the grow, before its fsync), sorted and joined with
// ", "; "" if there is none.
func d9Ops(runs []kernelRun, fs, variant string) string {
	seen := map[string]bool{}
	for _, r := range runs {
		for _, o := range r.fxs["d9-"+fs+".json"].Obs {
			switch kv := o.KV; {
			case kv["variant"] != variant:
			case o.ID == "d2" && (kv["op"] == "ftruncate" || kv["op"] == "fsync"):
				seen[kv["op"]+" "+kv["err"]+" size "+kv["size"]] = true
			case o.ID == "d2r" && kv["mark"] == "truncated":
				seen["power loss before the fsync "+label(kv)] = true
			}
		}
	}
	return strings.Join(slices.Sorted(maps.Keys(seen)), ", ")
}

// d9Table is the D9 table: per variant and kernel, the crash states per mark (kernel-sets.txt)
// and then the ops' results (d9Ops).
func d9Table(t *testing.T) []string {
	t.Helper()
	sets, runs := readSets(t), allRuns(t)
	out := []string{
		"| Row, fs | Probe | 6.1.190 QEMU | 6.18.60 QEMU | 7.2.15 QEMU |",
		"|---|---|---|---|---|",
	}
	for _, fs := range probeFS {
		for _, l := range d9Lines {
			cells := []string{l.row + " " + fs, l.what}
			for _, k := range d9Kernels {
				c := marksCell(sets[k], fs, l.variant)
				if ops := d9Ops(runs[k], fs, l.variant); ops != "" {
					c += "; " + ops
				}
				cells = append(cells, c)
			}
			out = append(out, "| "+strings.Join(cells, " | ")+" |")
		}
	}
	return out
}

func TestKernelTable(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "grounding.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range append(kernelTable(t), d9Table(t)...) {
		t.Log(l)
		if !strings.Contains(string(doc), l+"\n") {
			t.Errorf("grounding.md lacks the kernel table line (regenerate with -v):\n%s", l)
		}
	}
}

// TestKernelProfileVerdict: a profile outcome no kernel gave is "out", one
// that another kernel gave is not, an outcome kernel k gave that the
// profile cannot give is "misses", a profileExceptions state is excused,
// and D3 compares classes.
func TestKernelProfileVerdict(t *testing.T) {
	marks := func(states ...string) map[string]*legalSet {
		m := map[string]*legalSet{}
		for i, mk := range probeMarks {
			ls := newLegalSet()
			for _, s := range strings.Split(states[i], ",") {
				ls.add(s)
			}
			m["xfs newfile_nofsync "+mk] = ls
		}
		return m
	}
	sets := kernelSets{
		vmSet:      marks("absent", "absent", "absent", "absent", "absent,full", "full"),
		"7.2.15":   marks("absent", "absent", "absent", "absent", "empty", "empty"),
		profileSet: marks("absent", "absent", "absent", "zeros", "absent,full", "full"),
	}
	out, misses, ex := profileVerdict(sets, "7.2.15", "xfs", "newfile_nofsync")
	if fmt.Sprint(out) != "[n10 zeros]" || fmt.Sprint(misses) != "[n10 absent n30 empty n45 empty]" || len(ex) != 0 {
		t.Errorf("out=%q misses=%q excused=%q, want [n10 zeros] [n10 absent n30 empty n45 empty] []", out, misses, ex)
	}
	if out, misses, _ = profileVerdict(sets, vmSet, "xfs", "newfile_nofsync"); fmt.Sprint(out) != "[n10 zeros]" || fmt.Sprint(misses) != "[n10 absent]" {
		t.Errorf("vs 6.1: out=%q misses=%q, want [n10 zeros] [n10 absent]", out, misses)
	}
	sets[profileSet] = marks("absent", "absent", "absent", "absent", "absent,empty,full", "empty,full")
	if out, misses, _ = profileVerdict(sets, "7.2.15", "xfs", "newfile_nofsync"); len(out)+len(misses) != 0 {
		t.Errorf("union profile vs 7.2.15: out=%q misses=%q, want inside", out, misses)
	}
	if out, misses, _ = profileVerdict(sets, vmSet, "xfs", "newfile_nofsync"); len(out)+len(misses) != 0 {
		t.Errorf("union profile vs 6.1: out=%q misses=%q, want inside", out, misses)
	}
	// d3 adds labels at mark mk to empty at every mark: D3 compares classes
	// per mark, so a count outside the kernels' range is not out, a class
	// the kernels gave only at another mark is.
	d3 := func(mk string, labels ...string) map[string]*legalSet {
		m := map[string]*legalSet{}
		for _, mk := range probeMarks {
			m["ext4 append_nofsync "+mk] = newLegalSet()
			m["ext4 append_nofsync "+mk].add("empty")
		}
		for _, l := range labels {
			m["ext4 append_nofsync "+mk].add(l)
		}
		return m
	}
	sets = kernelSets{vmSet: d3("n10", "hole:3", "prefix:4"), "7.2.15": d3("n10"), profileSet: d3("n10", "prefix:9", "zeros:1")}
	out, misses, ex = profileVerdict(sets, vmSet, "ext4", "append_nofsync")
	if fmt.Sprint(out) != "[n10 zeros]" || fmt.Sprint(misses) != "[n10 hole]" || len(ex) != 0 {
		t.Errorf("d3 out=%q misses=%q excused=%q, want [n10 zeros] [n10 hole] []", out, misses, ex)
	}
	sets[profileSet] = d3("n1", "prefix:1")
	sets[profileSet]["ext4 append_nofsync n10"] = sets[vmSet]["ext4 append_nofsync n10"]
	if out, misses, _ = profileVerdict(sets, vmSet, "ext4", "append_nofsync"); fmt.Sprint(out) != "[n1 prefix]" || len(misses) != 0 {
		t.Errorf("d3 prefix at n1, kernels only at n10: out=%q misses=%q, want [n1 prefix] []", out, misses)
	}
	if c := marksCell(marks("absent", "absent", "absent", "absent", "empty", "empty,full"), "xfs", "newfile_nofsync"); c != "n0-n10 absent; n30 empty; n45 empty,full" {
		t.Errorf("marksCell = %q", c)
	}
}
