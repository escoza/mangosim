package linux

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// state is what one replayed crash state showed for the probe file.
type state struct{ file, content string }

// measured maps variant -> mark -> observation of the flushed crash state
// (the only kind the replay tool builds: a drive that loses its whole volatile
// cache), from the committed fixture of one filesystem. The tests below assert
// the claims docs/grounding.md makes for rows D1, D2 and P2 from these.
type measured map[string]map[string]state

func loadMeasured(t *testing.T, fs string) measured {
	m, _ := loadFixtureMeasured(t, fs)
	return m
}

func loadFixtureMeasured(t *testing.T, fs string) (measured, map[string]string) {
	t.Helper()
	fx, err := loadFixture(filepath.Join("testdata", "d2-"+fs+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if fx.FS != fs {
		t.Fatalf("fixture d2-%s.json is for fs %q", fs, fx.FS)
	}
	m := measured{}
	for _, o := range fx.Obs {
		mark := o.KV["mark"]
		if o.ID != "d2r" || mark == "" {
			continue
		}
		if o.KV["mount"] != "ok" {
			t.Fatalf("%s %s %s: replayed state did not mount: %v", fs, o.KV["variant"], mark, o.KV)
		}
		v := o.KV["variant"]
		if o.KV["state"] != "flushed" {
			t.Fatalf("%s %s %s: crash state %q; only flushed states are measured", fs, v, mark, o.KV["state"])
		}
		if m[v] == nil {
			m[v] = map[string]state{}
		}
		if _, dup := m[v][mark]; dup {
			t.Fatalf("%s %s %s: two observations", fs, v, mark)
		}
		m[v][mark] = state{o.KV["file"], o.KV["content"]}
	}
	return m, fx.Env
}

var (
	probeMarks    = []string{"n0", "n1", "n5", "n10", "n30", "n45"}
	probeVariants = []string{"newfile_fsync", "newfile_bothfsync", "newdir_fsync", "newfile_nofsync", "newdir_nofsync"}
	probeFS       = []string{"ext4", "xfs"}
)

// at fails the test unless the variant/mark was observed, and returns it.
func (m measured) at(t *testing.T, fs, variant, mark string) state {
	t.Helper()
	s, ok := m[variant][mark]
	if !ok {
		t.Fatalf("%s: no observation for %s at %s", fs, variant, mark)
	}
	return s
}

func want(t *testing.T, fs, variant, mark string, got state, file, content string) {
	t.Helper()
	if got.file != file || got.content != content {
		t.Errorf("%s %s at %s: file=%s content=%s, want file=%s content=%s", fs, variant, mark, got.file, got.content, file, content)
	}
}

// Every fixture covers every variant and mark: a gap would let a row pass on
// a subset.
func TestGrounding_Coverage(t *testing.T) {
	for _, fs := range probeFS {
		m := loadMeasured(t, fs)
		for _, v := range probeVariants {
			for _, mk := range probeMarks {
				m.at(t, fs, v, mk)
			}
		}
	}
}

// D1: on ext4 and XFS, fsync of the file alone (no directory fsync) leaves the
// new name and the data durable at every mark, even when the drive loses its
// whole cache.
func TestGrounding_D1(t *testing.T) {
	for _, fs := range probeFS {
		m := loadMeasured(t, fs)
		for _, v := range []string{"newfile_fsync", "newfile_bothfsync", "newdir_fsync"} {
			for _, mk := range probeMarks {
				want(t, fs, v, mk, m.at(t, fs, v, mk), "present", "full")
			}
		}
	}
}

// nofsyncWant is, per filesystem, variant and mark, the states grounding.md
// allows for the no-fsync variants after a power loss that empties the drive
// cache. A mark that lies on a writeback period (XFS 30 s: the 30 s expiry and
// the xfssyncd period; measured 30.10 s) allows both states: across three runs
// XFS newfile_nofsync was present once and absent twice, newdir_nofsync absent
// three times, so the cell is a coin flip and only the bound (absent up to
// 10 s, present at 45 s) is claimed. Re-recording a fixture must not flip a test.
var nofsyncWant = func() map[string]map[string]map[string][]state {
	absent, zeros, full := state{"absent", "-"}, state{"present", "zeros"}, state{"present", "full"}
	ext4 := map[string][]state{"n0": {absent}, "n1": {absent}, "n5": {absent}, "n10": {zeros}, "n30": {full}, "n45": {full}}
	xfs := map[string][]state{"n0": {absent}, "n1": {absent}, "n5": {absent}, "n10": {absent}, "n30": {absent, full}, "n45": {full}}
	return map[string]map[string]map[string][]state{
		"ext4": {"newfile_nofsync": ext4, "newdir_nofsync": ext4},
		"xfs":  {"newfile_nofsync": xfs, "newdir_nofsync": xfs},
	}
}()

// D2: a fsync that did nothing (the no-fsync variants are the nearest native
// equivalent) loses the name and data for a bounded time, per filesystem.
func TestGrounding_D2(t *testing.T) { checkNofsync(t) }

// P2: the periodic commit timeline itself (same observations as D2: the sim
// has no periodic commit, Linux does).
func TestGrounding_P2(t *testing.T) { checkNofsync(t) }

func checkNofsync(t *testing.T) {
	t.Helper()
	for _, fs := range probeFS {
		for _, p := range nofsyncProblems(fs, loadMeasured(t, fs)) {
			t.Error(p)
		}
	}
}

// rank orders the states a file goes through: absent, then present with
// zeros, then present with the data. Unknown states rank -1 (fail closed).
func rank(s state) int {
	switch s {
	case state{"absent", "-"}:
		return 0
	case state{"present", "zeros"}:
		return 1
	case state{"present", "full"}:
		return 2
	}
	return -1
}

// nofsyncProblems checks the no-fsync variants of fs in m against nofsyncWant
// and that a variant never goes backwards over the marks (a name or data that
// is durable at one mark stays durable at the next).
func nofsyncProblems(fs string, m measured) []string {
	var out []string
	for _, v := range []string{"newfile_nofsync", "newdir_nofsync"} {
		prev := 0
		for _, mk := range probeMarks {
			allowed, ok := nofsyncWant[fs][v][mk]
			if !ok || len(allowed) == 0 {
				out = append(out, fmt.Sprintf("no expectation for %s %s %s", fs, v, mk))
				continue
			}
			got, ok := m[v][mk]
			if !ok {
				out = append(out, fmt.Sprintf("%s: no observation for %s at %s", fs, v, mk))
				continue
			}
			if !slices.Contains(allowed, got) {
				out = append(out, fmt.Sprintf("%s %s at %s: file=%s content=%s, allowed %v", fs, v, mk, got.file, got.content, allowed))
			}
			r := rank(got)
			if r < prev {
				out = append(out, fmt.Sprintf("%s %s at %s: went backwards (%s/%s after a better state)", fs, v, mk, got.file, got.content))
			}
			if r > prev {
				prev = r
			}
		}
	}
	return out
}

// The XFS 30 s mark is allowed either way, but nothing else is: planted wrong
// fixtures are rejected, and each of the two real outcomes at 30 s passes.
func TestGrounding_NofsyncBoundOnly(t *testing.T) {
	absent, zeros, full := state{"absent", "-"}, state{"present", "zeros"}, state{"present", "full"}
	xfsLine := func(n10, n30, n45 state) map[string]state {
		return map[string]state{"n0": absent, "n1": absent, "n5": absent, "n10": n10, "n30": n30, "n45": n45}
	}
	mk := func(file, dir map[string]state) measured {
		return measured{"newfile_nofsync": file, "newdir_nofsync": dir}
	}
	for name, c := range map[string]struct {
		m    measured
		fail bool
	}{
		"n30 absent in both":       {mk(xfsLine(absent, absent, full), xfsLine(absent, absent, full)), false},
		"n30 full in both":         {mk(xfsLine(absent, full, full), xfsLine(absent, full, full)), false},
		"n30 mixed":                {mk(xfsLine(absent, full, full), xfsLine(absent, absent, full)), false},
		"n10 already full":         {mk(xfsLine(full, full, full), xfsLine(absent, absent, full)), true},
		"n45 still absent":         {mk(xfsLine(absent, absent, absent), xfsLine(absent, absent, full)), true},
		"n30 zeros":                {mk(xfsLine(absent, zeros, full), xfsLine(absent, absent, full)), true},
		"present then absent":      {mk(xfsLine(absent, full, absent), xfsLine(absent, absent, full)), true},
		"missing variant":          {mk(xfsLine(absent, absent, full), nil), true},
		"unknown state":            {mk(xfsLine(absent, state{"present", "?"}, full), xfsLine(absent, absent, full)), true},
		"unknown fs has no expect": {nil, true},
	} {
		fs := "xfs"
		if name == "unknown fs has no expect" {
			fs = "btrfs"
		}
		if got := nofsyncProblems(fs, c.m); (len(got) > 0) != c.fail {
			t.Errorf("%s: problems %v, want failure=%v", name, got, c.fail)
		}
	}
}

// docSettings are the settings docs/grounding.md quotes for the D1, D2
// and P2 measurements; each must be what the fixture recorded (the value, or
// for a multi-line options file, one of its lines).
var docSettings = map[string]map[string][]string{
	"common": {
		"vm.dirty_expire_centisecs":    {"3000"},
		"vm.dirty_writeback_centisecs": {"500"},
		"vm.dirty_ratio":               {"20"},
		"vm.dirty_background_ratio":    {"10"},
		"write_cache.dm":               {"write back"},
		"write_cache.data_loop":        {"write back"},
		"write_cache.log_loop":         {"write back"},
		"fua.dm":                       {"1"},
	},
	"ext4": {"ext4_options": {"data=ordered", "commit=5", "delalloc", "dioread_nolock", "auto_da_alloc", "barrier", "journal_checksum"}},
	"xfs":  {"fs.xfs.xfssyncd_centisecs": {"3000"}},
}

func TestGrounding_Settings(t *testing.T) {
	for _, fs := range probeFS {
		_, env := loadFixtureMeasured(t, fs)
		for _, group := range []string{"common", fs} {
			for k, vals := range docSettings[group] {
				lines := strings.Split(env[k], "\n")
				for _, v := range vals {
					if !slices.Contains(lines, v) {
						t.Errorf("%s: doc quotes %s %q, fixture recorded %q", fs, k, v, env[k])
					}
				}
			}
		}
	}
}
