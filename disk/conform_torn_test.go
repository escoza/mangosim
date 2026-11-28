package disk

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// The torn kernel tables (Lane B part 2): what each kernel's torn replay
// (probes/linux/disk replay -torn) built per litmus cell, QEMU TCG, REPS=3
// reps per kernel (tornReps; the plain tables hold 5). The fixtures land in
// testdata/<set>/<kernel>/r<N>/<set>-<fs>.json by probes/linux/qemu/
// collect.sh's renaming of run-kernel.sh's output. A cell is "fs mark" for b5
// and "fs variant mark" for L1, the same marks the plain tables compare; the
// pNN, fNN and base marks are flush points the table does not compare (the
// sim crashes at marks), and a fixture's flushed rows are the plain tables'
// business (testdata/b5, testdata/l1).

// tornReps is the rep count of every torn kernel table (REPS at collection).
const tornReps = 3

// tornTable is one litmus set's torn kernel tables: kernel -> cell -> what
// that kernel's torn replays built over tornReps reps.
type tornTable map[string]map[string]tornRec

// tornFlushRE matches the marks that are flush points, not cells: b5's p<put>
// and f<idx> marks, and L1's f<idx> marks. L1's "base" mark (the state before
// the append) is named apart below.
var tornFlushRE = regexp.MustCompile(`^[pf][0-9]+$`)

// tornMaskRE matches a torn state name: "torn:0b" plus one 0/1 digit per
// window member, in log order (replay/main.go).
var tornMaskRE = regexp.MustCompile(`^torn:0b[01]+$`)

// tornSampledRE matches the sampled flag a torn line of a sampled window
// carries: <built>/2^<members> (replay/main.go sampledMark).
var tornSampledRE = regexp.MustCompile(`^[0-9]+/2\^[0-9]+$`)

// tornFSCells are the cells of one set and fs a single fixture must hold.
func tornFSCells(set, fs string) []string {
	var cells []string
	if set == "b5torn" {
		for _, mk := range b5Marks {
			cells = append(cells, fs+" "+mk.name)
		}
		return cells
	}
	for _, v := range conformL1Variants {
		for _, mark := range conformL1Marks {
			cells = append(cells, fs+" "+v+" "+mark)
		}
	}
	return cells
}

// tornCells are the cells one set's tables must hold, over both filesystems.
func tornCells(set string) []string {
	var cells []string
	for _, fs := range conformFS {
		cells = append(cells, tornFSCells(set, fs.name)...)
	}
	return cells
}

// tornCell is the conformance cell a torn row of set belongs to, "" when its
// mark is a flush point the table does not compare. An unknown variant or
// mark is an error.
func tornCell(set, fs, variant, mark string) (string, error) {
	l1 := set == "l1torn"
	switch {
	case set == "b5torn":
	case l1:
		if !probe.IsL1(variant) {
			return "", fmt.Errorf("unknown variant %q", variant)
		}
	default:
		return "", fmt.Errorf("unknown set %q", set)
	}
	cell := mark == "appended" || mark == "committed"
	if !l1 {
		cell = slices.ContainsFunc(b5Marks, func(mk struct {
			name string
			at   time.Duration
		}) bool {
			return mk.name == mark
		})
	}
	if cell {
		if l1 {
			return fs + " " + variant + " " + mark, nil
		}
		return fs + " " + mark, nil
	}
	if tornFlushRE.MatchString(mark) || mark == "base" {
		return "", nil
	}
	return "", fmt.Errorf("unknown mark %q", mark)
}

// tornState is the state a torn row's file and content columns name, checked
// against the size that state shows (the sizes l1Real and the pilot's b5
// table pin). An unknown state, or a size the state cannot show, is an error.
func tornState(set, file, content, size string) (string, error) {
	if file == "absent" {
		return "absent", nil
	}
	if file != "present" {
		return "", fmt.Errorf("unknown file %q", file)
	}
	states := b5States
	sizes := map[string]int{"empty": 0, "full": b5MetaLen, "zeros": b5MetaLen}
	if set == "l1torn" {
		states = l1States
		sizes = map[string]int{"old": probe.L1Prefix, "full": probe.L1Prefix + probe.L1Tail, "zerotail": probe.L1Prefix + probe.L1Tail}
	}
	if !slices.Contains(states, content) {
		return "", fmt.Errorf("unknown state %q", content)
	}
	if want, ok := sizes[content]; ok {
		n, err := strconv.Atoi(size)
		if err != nil || n != want {
			return "", fmt.Errorf("size %q does not match the state %q", size, content)
		}
	}
	return content, nil
}

// tornParse is one fixture: the torn rows of one kernel's one rep, as
// cell -> states, plus which cells some window of was sampled. It reads the
// fixture's text and leaves the rules to tornParseFx.
func tornParse(set, kernel, rep, fs, fixture string) (map[string][]string, map[string]bool, error) {
	var fx probe.Fixture
	if err := json.Unmarshal([]byte(fixture), &fx); err != nil {
		return nil, nil, fmt.Errorf("%s %s %s: cannot read the fixture: %w", set, kernel, rep, err)
	}
	return tornParseFx(set, kernel, rep, fs, fx)
}

// tornParseFx is tornParse on a parsed fixture. The fixture must first pass
// probe.Fixture.Validate (provenance, env, no status but OK, a terminal OK
// per probe id). A status line is then the bare terminal OK only: an OK that
// carries any field (a state, a mount, anything) is an error, so a torn row
// with a status never leaves the union unread. A flushed row is the plain
// table's business and skipped; every other rule is in tornLoad's doc, which
// this enforces.
func tornParseFx(set, kernel, rep, fs string, fx probe.Fixture) (map[string][]string, map[string]bool, error) {
	if err := fx.Validate(); err != nil {
		return nil, nil, fmt.Errorf("%s %s %s: %w", set, kernel, rep, err)
	}
	if fx.FS != fs {
		return nil, nil, fmt.Errorf("%s %s %s: fixture is for fs %q", set, kernel, rep, fx.FS)
	}
	if !strings.HasPrefix(fx.Kernel, kernel) {
		return nil, nil, fmt.Errorf("%s %s %s: fixture is for kernel %q", set, kernel, rep, fx.Kernel)
	}
	litmus := "b5"
	if set == "l1torn" {
		litmus = "l1"
	}
	states := map[string][]string{}
	sampled := map[string]bool{}
	torn := map[string]int{} // cell -> torn rows
	for i, o := range fx.Obs {
		bad := func(why string) error {
			return fmt.Errorf("%s %s %s obs %d: %s", set, kernel, rep, i+1, why)
		}
		if o.ID != "d2r" && o.ID != litmus {
			return nil, nil, bad(fmt.Sprintf("unknown id %q", o.ID))
		}
		if o.Status != "" {
			// Validate admits no status but OK, and the probe writes its OK
			// bare (probe.Done; parseLine gives it no fields)
			if len(o.KV) != 0 {
				return nil, nil, bad(fmt.Sprintf("status %q with fields %v: only a bare OK ends a probe", o.Status, o.Keys()))
			}
			continue // a terminal line
		}
		if o.ID != "d2r" {
			continue // the litmus's own timing obs
		}
		st, hasState := o.KV["state"]
		if !hasState {
			// the fixture's one stateless shape: the entries count a section
			// opens with ({"entries", "variant"}); anything else stateless is
			// malformed
			if o.KV["entries"] == "" {
				return nil, nil, bad("row without a state")
			}
			continue
		}
		if st == "flushed" {
			continue // the plain table's row (testdata/b5, testdata/l1)
		}
		if !tornMaskRE.MatchString(st) {
			return nil, nil, bad(fmt.Sprintf("state %q is neither flushed nor a torn mask", st))
		}
		cell, err := tornCell(set, fs, o.KV["variant"], o.KV["mark"])
		if err != nil {
			return nil, nil, bad(err.Error())
		}
		if cell == "" {
			continue // a flush point
		}
		if o.KV["mount"] != "ok" {
			return nil, nil, bad(fmt.Sprintf("mount %q", o.KV["mount"]))
		}
		state, err := tornState(set, o.KV["file"], o.KV["content"], o.KV["size"])
		if err != nil {
			return nil, nil, bad(err.Error())
		}
		if set == "b5torn" && o.KV["dat_size"] != fmt.Sprint(b5Puts*100) {
			return nil, nil, bad(fmt.Sprintf("dat_size %q", o.KV["dat_size"]))
		}
		if sm := o.KV["sampled"]; sm != "" {
			if !tornSampledRE.MatchString(sm) {
				return nil, nil, bad(fmt.Sprintf("sampled %q", sm))
			}
			sampled[cell] = true
		}
		torn[cell]++
		if !slices.Contains(states[cell], state) {
			states[cell] = append(states[cell], state)
		}
	}
	for _, cell := range tornFSCells(set, fs) {
		if torn[cell] == 0 {
			return nil, nil, fmt.Errorf("%s %s %s %s: no torn rows", set, kernel, rep, cell)
		}
	}
	return states, sampled, nil
}

// tornLoad parses one set's torn fixtures, files keyed by their testdata path
// "<set>/<kernel>/r<N>/<set>-<fs>.json", into kernel -> cell -> tornRec: the
// states unioned over the reps, sampled when any rep's window was sampled.
// It fails closed (tornParseFx's doc lists the row rules): a file missing,
// unexpected or unreadable, or a cell with no torn rows in some rep, is an
// error.
func tornLoad(set string, files map[string]string) (tornTable, error) {
	if set != "b5torn" && set != "l1torn" {
		return nil, fmt.Errorf("unknown set %q", set)
	}
	tab := tornTable{}
	for _, k := range conformKernels() {
		tab[k] = map[string]tornRec{}
		for r := 1; r <= tornReps; r++ {
			for _, fs := range conformFS {
				p := fmt.Sprintf("%s/%s/r%d/%s-%s.json", set, k, r, set, fs.name)
				b, ok := files[p]
				if !ok {
					return nil, fmt.Errorf("%s: missing (every kernel x rep x fs must be present)", p)
				}
				states, sampled, err := tornParse(set, k, fmt.Sprintf("r%d", r), fs.name, b)
				if err != nil {
					return nil, err
				}
				for cell, ss := range states {
					rec := tab[k][cell]
					for _, s := range ss {
						if !slices.Contains(rec.states, s) {
							rec.states = append(rec.states, s)
						}
					}
					rec.sampled = rec.sampled || sampled[cell]
					tab[k][cell] = rec
				}
			}
		}
		for _, cell := range tornCells(set) {
			if len(tab[k][cell].states) == 0 {
				return nil, fmt.Errorf("%s %s %s: no states", set, k, cell)
			}
		}
	}
	for p := range files {
		seen := false
		for _, k := range conformKernels() {
			for r := 1; r <= tornReps; r++ {
				for _, fs := range conformFS {
					if p == fmt.Sprintf("%s/%s/r%d/%s-%s.json", set, k, r, set, fs.name) {
						seen = true
					}
				}
			}
		}
		if !seen {
			return nil, fmt.Errorf("%s: unexpected file", p)
		}
	}
	return tab, nil
}

// tornInputs reads one set's torn fixtures from testdata, keyed by their
// path under testdata.
func tornInputs(t *testing.T, set string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, k := range conformKernels() {
		for r := 1; r <= tornReps; r++ {
			for _, fs := range conformFS {
				p := filepath.Join("testdata", set, k, fmt.Sprintf("r%d", r), set+"-"+fs.name+".json")
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				files[set+"/"+k+fmt.Sprintf("/r%d/", r)+set+"-"+fs.name+".json"] = string(b)
			}
		}
	}
	return files
}

// tornMut re-reads one fixture, applies f, and puts it back in a copy of
// files: a malformed-row test edits the parsed fixture, not its text.
func tornMut(t *testing.T, files map[string]string, path string, f func(*probe.Fixture)) map[string]string {
	t.Helper()
	var fx probe.Fixture
	if err := json.Unmarshal([]byte(files[path]), &fx); err != nil {
		t.Fatal(err)
	}
	f(&fx)
	b, err := json.Marshal(fx)
	if err != nil {
		t.Fatal(err)
	}
	bad := maps.Clone(files)
	bad[path] = string(b)
	return bad
}

// tornRowIdx lists one cell's torn row indexes in a parsed fixture (mark, and
// variant for L1), in obs order. The malformed-row cases edit the first, a
// middle and the last of them, so a reader that validates only one of the
// three fails a test (checklist 14: a first-only and a last-only mutant).
func tornRowIdx(fx *probe.Fixture, mark, variant string) []int {
	var rows []int
	for i, o := range fx.Obs {
		if o.ID != "d2r" || !tornMaskRE.MatchString(o.KV["state"]) {
			continue
		}
		if o.KV["mark"] == mark && (variant == "" || o.KV["variant"] == variant) {
			rows = append(rows, i)
		}
	}
	return rows
}

// TestTornLoad: the committed torn tables parse to the known reach — states
// unioned over the reps (a state one rep built alone survives; a window one
// rep sampled alone stays sampled), sampled only where a kernel sampled — and
// every malformed or short variant of them is an error naming the cause: a
// rep, a kernel or an fs dropped, first, middle or last, never a silent pass
// (harness checklist items 14 and 16).
func TestTornLoad(t *testing.T) {
	for _, set := range []string{"b5torn", "l1torn"} {
		files := tornInputs(t, set)
		if len(files) != len(conformKernels())*tornReps*len(conformFS) {
			t.Errorf("%s: %d files, want %d", set, len(files), len(conformKernels())*tornReps*len(conformFS))
		}
		tab, err := tornLoad(set, files)
		if err != nil {
			t.Fatalf("%s: %v", set, err)
		}
		for _, k := range conformKernels() { // every kernel holds every cell
			for _, cell := range tornCells(set) {
				if len(tab[k][cell].states) == 0 {
					t.Errorf("%s %s %s: no states", set, k, cell)
				}
			}
		}
		if set == "b5torn" {
			// 6.1.190 enumerated every window at ext4 n7.52 (6- and
			// 8-member windows) and only ever built empty; 6.18.60 sampled
			// 255/2^11 there, and on xfs its r1 sampled (213/2^9) while r2
			// and r3 enumerated: the union over
			// reps keeps the one sampled window.
			if got := fmt.Sprint(tab["6.1.190"]["ext4 n7.52"].states); got != "[empty]" || tab["6.1.190"]["ext4 n7.52"].sampled {
				t.Errorf("b5torn 6.1.190 ext4 n7.52 = %+v, want [empty] not sampled", tab["6.1.190"]["ext4 n7.52"])
			}
			for _, cell := range []string{"ext4 n7.52", "xfs n7.52"} {
				if !tab["6.18.60"][cell].sampled {
					t.Errorf("b5torn 6.18.60 %s: not sampled (r1 sampled 255/2^11)", cell)
				}
			}
		} else {
			// 6.18.60's l1_wait committed rows: full and zerotail in r1 and
			// r2, old only in r3 — first-only and last-only rep readers each
			// lose a state here. No L1 window was ever sampled.
			r := tab["6.18.60"]["ext4 "+probe.L1Wait+" committed"]
			for _, s := range []string{"full", "zerotail", "old"} {
				if !slices.Contains(r.states, s) {
					t.Errorf("l1torn 6.18.60 ext4 l1_wait committed = %v, want %s among them", r.states, s)
				}
			}
			for k, cells := range tab {
				for cell, rec := range cells {
					if rec.sampled {
						t.Errorf("l1torn %s %s: sampled (every L1 window was enumerated)", k, cell)
					}
				}
			}
		}

		// malformed rows and fixtures
		mark, variant, flush := "n7.52", "", "p149"
		if set == "l1torn" {
			mark, variant, flush = "committed", probe.L1Commit, "f1"
		}
		path := set + "/6.1.190/r1/" + set + "-ext4.json"
		nth := func(fx *probe.Fixture, n int) int {
			rows := tornRowIdx(fx, mark, variant)
			if len(rows) < 3 {
				t.Fatalf("%s: %s has %d torn rows at %s %s, want at least 3 (first, middle and last)", set, path, len(rows), variant, mark)
			}
			if n < 0 {
				n += len(rows)
			}
			return rows[n]
		}
		row := func(fx *probe.Fixture) int { return nth(fx, 0) } // the cell's first torn row
		midRow := func(fx *probe.Fixture) int {
			return nth(fx, len(tornRowIdx(fx, mark, variant))/2)
		}
		lastRow := func(fx *probe.Fixture) int { return nth(fx, -1) }
		litmus := "b5"
		if set == "l1torn" {
			litmus = "l1"
		}
		termRow := func(fx *probe.Fixture, id string) int { // id's first terminal OK
			for i, o := range fx.Obs {
				if o.ID == id && o.Status == "OK" {
					return i
				}
			}
			t.Fatalf("%s: %s has no terminal OK for %s", set, path, id)
			return 0
		}
		for _, c := range []struct {
			name string
			mut  func(fx *probe.Fixture)
			want string
		}{
			{"state typo", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["content"] = "emptyy" }, "unknown state"},
			{"mark typo", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["mark"] = "nowhere" }, "unknown mark"},
			{"mask typo", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["state"] = "torn:0b2" }, "neither flushed nor a torn mask"},
			{"state column dropped", func(fx *probe.Fixture) { delete(fx.Obs[row(fx)].KV, "state") }, "row without a state"},
			{"mount failed", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["mount"] = "fail" }, `mount "fail"`},
			{"middle torn row mount failed", func(fx *probe.Fixture) { fx.Obs[midRow(fx)].KV["mount"] = "fail" }, `mount "fail"`},
			{"last torn row content typo", func(fx *probe.Fixture) { fx.Obs[lastRow(fx)].KV["content"] = "emptyy" }, "unknown state"},
			// status and provenance cases: one fault each on an otherwise
			// valid fixture (the torn row keeps mount=ok), so only the check
			// under test can refuse it
			{"status OK on a torn row", func(fx *probe.Fixture) {
				if fx.Obs[row(fx)].KV["mount"] != "ok" {
					t.Fatalf("%s: the first torn row's mount is %q, want ok", set, fx.Obs[row(fx)].KV["mount"])
				}
				fx.Obs[row(fx)].Status = "OK"
			}, `status "OK" with fields`},
			{"status SKIP on a torn row", func(fx *probe.Fixture) { fx.Obs[row(fx)].Status = "SKIP" }, `probe d2r reported SKIP`},
			{"status ERR on the terminal line", func(fx *probe.Fixture) { fx.Obs[termRow(fx, "d2r")].Status = "ERR" }, `probe d2r reported ERR`},
			{"terminal OK with a field", func(fx *probe.Fixture) {
				fx.Obs[termRow(fx, "d2r")].KV = map[string]string{"extra": "1"}
			}, `status "OK" with fields [extra]`},
			{"litmus terminal OK with a field", func(fx *probe.Fixture) {
				fx.Obs[termRow(fx, litmus)].KV = map[string]string{"extra": "1"}
			}, `status "OK" with fields [extra]`},
			{"no terminal OK", func(fx *probe.Fixture) {
				fx.Obs = slices.DeleteFunc(fx.Obs, func(o probe.Obs) bool { return o.ID == "d2r" && o.Status == "OK" })
			}, "probe d2r has observations but no terminal OK"},
			{"env not recorded", func(fx *probe.Fixture) { delete(fx.Env, "uname_v") }, "env uname_v not recorded"},
			{"provenance dropped", func(fx *probe.Fixture) { fx.Date = "" }, "empty date"},
			{"file column typo", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["file"] = "there" }, `unknown file "there"`},
			{"size does not match the state", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["size"] = "1" }, `size "1" does not match the state`},
			{"sampled format", func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["sampled"] = "many" }, `sampled "many"`},
			{"probe failed", func(fx *probe.Fixture) {
				fx.Obs = append(fx.Obs, probe.Obs{ID: "d2r", Status: "FAIL", KV: map[string]string{"reason": "x"}})
			}, "probe d2r reported FAIL"},
			{"unknown id", func(fx *probe.Fixture) { // with its own terminal OK, so Validate passes
				fx.Obs = append(fx.Obs, probe.Obs{ID: "zzz", KV: map[string]string{"x": "1"}}, probe.Obs{ID: "zzz", Status: "OK"})
			}, `unknown id "zzz"`},
			{"unknown fs", func(fx *probe.Fixture) { fx.FS = "ext5" }, `no provenance rule for fs "ext5"`},
			{"wrong fs", func(fx *probe.Fixture) { // with the xfs env, so Validate passes
				fx.FS = "xfs"
				fx.Env["fs.xfs.xfssyncd_centisecs"], fx.Env["xfs_info"] = "3000", "x"
			}, `fixture is for fs "xfs"`},
			{"wrong kernel", func(fx *probe.Fixture) { fx.Kernel = "9.9.9-mangosim-e" }, `fixture is for kernel "9.9.9-mangosim-e"`},
			{"no torn rows at a cell", func(fx *probe.Fixture) {
				for _, o := range fx.Obs {
					if o.ID == "d2r" && o.KV["mark"] == mark && (variant == "" || o.KV["variant"] == variant) {
						o.KV["mark"] = flush // a flush point: the row is skipped
					}
				}
			}, "no torn rows"},
		} {
			bad := tornMut(t, files, path, c.mut)
			if _, err := tornLoad(set, bad); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s %s: err = %v, want %q", set, c.name, err, c.want)
			}
		}

		// Every id × every line shape × every position. The ids are d2r, the
		// set's own litmus, the other set's litmus (an id known elsewhere, so
		// the likeliest stray) and an unknown id; the shapes are a data line,
		// a bare OK and an OK with a field; the line goes first, just before
		// d2r's terminal OK, or last. One inserted line per case, nothing
		// else, so for an id with no OK of its own Validate is the check that
		// refuses its data line. Each case has exactly one verdict: an
		// accepted line leaves the table unchanged, a refused one names its
		// reason. A guard that reads only data lines, only status lines, one
		// position, or one of the two litmus ids fails a case here.
		other := "l1"
		if litmus == "l1" {
			other = "b5"
		}
		base := fmt.Sprint(tab)
		for _, id := range []string{"d2r", litmus, other, "zzz"} {
			for _, shape := range []string{"data", "ok", "okfield"} {
				var want string // "" = accepted, table unchanged
				switch {
				case id == "d2r" && shape == "data":
					want = "row without a state"
				case (id == "d2r" || id == litmus) && shape == "okfield":
					want = `status "OK" with fields [extra]`
				case id == "d2r" || id == litmus:
					want = ""
				case shape == "data":
					want = fmt.Sprintf("probe %s has observations but no terminal OK", id)
				default:
					want = fmt.Sprintf("unknown id %q", id)
				}
				line := probe.Obs{ID: id}
				switch shape {
				case "data":
					line.KV = map[string]string{"extra": "1"}
				case "ok":
					line.Status = "OK"
				case "okfield":
					line.Status, line.KV = "OK", map[string]string{"extra": "1"}
				}
				for _, pos := range []string{"first", "before d2r OK", "last"} {
					bad := tornMut(t, files, path, func(fx *probe.Fixture) {
						at := map[string]int{"first": 0, "before d2r OK": termRow(fx, "d2r"), "last": len(fx.Obs)}[pos]
						fx.Obs = slices.Insert(fx.Obs, at, line)
					})
					got, err := tornLoad(set, bad)
					switch {
					case want == "" && err != nil:
						t.Errorf("%s %s %s line %s: err = %v, want accepted", set, id, shape, pos, err)
					case want == "" && fmt.Sprint(got) != base:
						t.Errorf("%s %s %s line %s: table changed:\n%v\nwant\n%v", set, id, shape, pos, got, base)
					case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
						t.Errorf("%s %s %s line %s: err = %v, want %q", set, id, shape, pos, err, want)
					}
				}
			}
		}
		if set == "b5torn" {
			bad := tornMut(t, files, path, func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["dat_size"] = "14999" })
			if _, err := tornLoad(set, bad); err == nil || !strings.Contains(err.Error(), `dat_size "14999"`) {
				t.Errorf("b5torn dat_size: err = %v, want dat_size 14999", err)
			}
		} else {
			bad := tornMut(t, files, path, func(fx *probe.Fixture) { fx.Obs[row(fx)].KV["variant"] = "l1_comit" })
			if _, err := tornLoad(set, bad); err == nil || !strings.Contains(err.Error(), "unknown variant") {
				t.Errorf("l1torn variant typo: err = %v, want unknown variant", err)
			}
		}

		// A size the state cannot show, one case per sized state of the set
		// (tornState's size map): a dropped entry must fail one of these
		// (checklist 14, one mutant per entry). b5torn holds no zeros row (no
		// kernel built zeros), so that case renames a real full row of the
		// same cell to zeros and gives it a size zeros cannot show.
		sized := []struct{ name, mk, v, from, to string }{
			{"full size", "n35", "", "full", ""},
			{"zeros size", "n35", "", "full", "zeros"},
		}
		if set == "l1torn" {
			sized = []struct{ name, mk, v, from, to string }{
				{"full size", "committed", probe.L1Commit, "full", ""},
				{"zerotail size", "committed", probe.L1Commit, "zerotail", ""},
				{"old size", "appended", probe.L1Wait, "old", ""},
			}
		}
		for _, c := range sized {
			bad := tornMut(t, files, path, func(fx *probe.Fixture) {
				for _, i := range tornRowIdx(fx, c.mk, c.v) {
					if fx.Obs[i].KV["content"] != c.from {
						continue
					}
					if c.to != "" {
						fx.Obs[i].KV["content"] = c.to
					}
					fx.Obs[i].KV["size"] = "1"
					return
				}
				t.Fatalf("%s %s: no %s torn row at %s %s", set, c.name, c.from, c.v, c.mk)
			})
			state := c.from
			if c.to != "" {
				state = c.to
			}
			want := fmt.Sprintf("size %q does not match the state %q", "1", state)
			if _, err := tornLoad(set, bad); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: err = %v, want %q", set, c.name, err, want)
			}
		}

		// a rep, a kernel or an fs dropped — first, middle or last — and an
		// extra file: each is an error, never a smaller table
		drop := func(mut func(bad map[string]string)) {
			bad := maps.Clone(files)
			mut(bad)
			if _, err := tornLoad(set, bad); err == nil {
				t.Errorf("%s: files dropped with no error", set)
			}
		}
		for _, rep := range []int{1, 2, 3} {
			drop(func(bad map[string]string) { delete(bad, fmt.Sprintf("%s/6.1.190/r%d/%s-ext4.json", set, rep, set)) })
		}
		for _, k := range conformKernels() {
			drop(func(bad map[string]string) {
				for r := 1; r <= tornReps; r++ {
					for _, fs := range conformFS {
						delete(bad, fmt.Sprintf("%s/%s/r%d/%s-%s.json", set, k, r, set, fs.name))
					}
				}
			})
		}
		lastK := conformKernels()[len(conformKernels())-1]
		drop(func(bad map[string]string) {
			delete(bad, fmt.Sprintf("%s/%s/r%d/%s-xfs.json", set, lastK, tornReps, set))
		})
		extra := maps.Clone(files)
		extra[set+"/6.1.190/r1/extra.json"] = "{}"
		if _, err := tornLoad(set, extra); err == nil || !strings.Contains(err.Error(), "unexpected file") {
			t.Errorf("%s extra file: err = %v, want unexpected file", set, err)
		}
	}
	if _, err := tornLoad("b5", nil); err == nil || !strings.Contains(err.Error(), `unknown set "b5"`) {
		t.Errorf("plain set name: err = %v, want unknown set", err)
	}
}

// TestTornParseEveryRow: every malformed-row edit, applied to every torn row
// of one fixture per set in turn (one edit, one row, the rest valid), is
// refused, and the refusal names that row. A reader that checks only some rows
// of a cell or a state (the first per state, the last per state, a row whose
// state the union already holds) fails here: each fixture holds at least 2
// torn rows of every state it holds (checklist 14, the first-only and
// last-only class).
func TestTornParseEveryRow(t *testing.T) {
	type edit struct {
		name string
		mut  func(o *probe.Obs)
	}
	for _, set := range []string{"b5torn", "l1torn"} {
		const kernel, rep, fs = "6.1.190", "r1", "ext4"
		path := filepath.Join("testdata", set, kernel, rep, set+"-"+fs+".json")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fx probe.Fixture
		if err := json.Unmarshal(b, &fx); err != nil {
			t.Fatal(err)
		}
		if _, _, err := tornParseFx(set, kernel, rep, fs, fx); err != nil {
			t.Fatalf("%s: the unedited fixture: %v", set, err)
		}
		edits := []edit{
			{"mount failed", func(o *probe.Obs) { o.KV["mount"] = "fail" }},
			{"size the state cannot show", func(o *probe.Obs) { o.KV["size"] = "1" }},
			{"content typo", func(o *probe.Obs) { o.KV["content"] = "emptyy" }},
			{"file typo", func(o *probe.Obs) { o.KV["file"] = "there" }},
			{"status OK on the row", func(o *probe.Obs) { o.Status = "OK" }},
			{"mask typo", func(o *probe.Obs) { o.KV["state"] = "torn:0b2" }},
			{"state column dropped", func(o *probe.Obs) { delete(o.KV, "state") }},
			{"mark typo", func(o *probe.Obs) { o.KV["mark"] = "nowhere" }},
			{"sampled format", func(o *probe.Obs) { o.KV["sampled"] = "many" }},
		}
		if set == "b5torn" {
			edits = append(edits, edit{"dat_size", func(o *probe.Obs) { o.KV["dat_size"] = "14999" }})
		} else {
			edits = append(edits, edit{"variant typo", func(o *probe.Obs) { o.KV["variant"] = "l1_comit" }})
		}
		perState := map[string]int{}
		for i, o := range fx.Obs {
			mark := o.KV["mark"]
			if o.ID != "d2r" || o.Status != "" || !tornMaskRE.MatchString(o.KV["state"]) || tornFlushRE.MatchString(mark) || mark == "base" {
				continue // not a torn row of a cell
			}
			perState[o.KV["content"]]++
			for _, e := range edits {
				fx.Obs[i] = probe.Obs{ID: o.ID, Status: o.Status, KV: maps.Clone(o.KV)}
				e.mut(&fx.Obs[i])
				_, _, err := tornParseFx(set, kernel, rep, fs, fx)
				fx.Obs[i] = o
				if want := fmt.Sprintf(" obs %d: ", i+1); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s %s obs %d (%s): err = %v, want a refusal naming obs %d", set, e.name, i+1, o.KV["content"], err, i+1)
				}
			}
		}
		if len(perState) == 0 {
			t.Fatalf("%s: %s holds no torn rows", set, path)
		}
		for st, n := range perState {
			if n < 2 {
				t.Errorf("%s: %s holds %d torn %s rows, want at least 2 (first and last differ)", set, path, n, st)
			}
		}
	}
}

// TestTornParseEveryID: every id × every line shape × every insert index, on a
// small fixture per set (the 6.1.190 ext4 r1 fixture cut to one row per
// distinct torn row, the flush and stateless lines once each, two litmus
// lines; it must parse to the same union as the whole fixture). One inserted
// line per case, or for the "pair" shapes a data line at the index plus a bare
// OK of the same id at the end, so Validate passes and the id guard alone
// must refuse it. The ids are d2r, the set's litmus, the other set's litmus,
// an unknown id, and ids derived from the three known ones: empty, upper
// case, a suffix, a proper prefix, a leading and a trailing space. Each case
// has one verdict: accepted leaves the union unchanged; refused names the
// reason and, when it is the line's own, the line's obs number. A guard that
// is case-blind, prefix-based, blank-tolerant, or checks only some
// positions or only status or data lines fails a case here (review 1022).
func TestTornParseEveryID(t *testing.T) {
	const kernel, rep, fs = "6.1.190", "r1", "ext4"
	for _, set := range []string{"b5torn", "l1torn"} {
		litmus, other := "b5", "l1"
		if set == "l1torn" {
			litmus, other = "l1", "b5"
		}
		b, err := os.ReadFile(filepath.Join("testdata", set, kernel, rep, set+"-"+fs+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var full probe.Fixture
		if err := json.Unmarshal(b, &full); err != nil {
			t.Fatal(err)
		}
		wantSt, wantSm, err := tornParseFx(set, kernel, rep, fs, full)
		if err != nil {
			t.Fatalf("%s: the whole fixture: %v", set, err)
		}
		// cut it down: one row per distinct torn row (its state is the
		// union's input), one flushed and one stateless line, two litmus
		// data lines, every terminal OK
		fx := full
		fx.Obs = nil
		seen := map[string]bool{}
		var tornKV map[string]string
		lit := 0
		for _, o := range full.Obs {
			key := ""
			switch {
			case o.Status != "":
			case o.ID == litmus:
				if lit++; lit > 2 {
					continue
				}
			case o.KV["state"] == "flushed":
				key = "flushed"
			case o.KV["state"] == "":
				key = "stateless"
			default:
				key = strings.Join([]string{o.KV["variant"], o.KV["mark"], o.KV["file"], o.KV["content"], o.KV["size"], fmt.Sprint(o.KV["sampled"] != "")}, "|")
				if tornKV == nil {
					if c, _ := tornCell(set, fs, o.KV["variant"], o.KV["mark"]); c != "" {
						tornKV = o.KV
					}
				}
			}
			if key != "" && seen[key] {
				continue
			}
			seen[key] = true
			fx.Obs = append(fx.Obs, o)
		}
		st, sm, err := tornParseFx(set, kernel, rep, fs, fx)
		if err != nil || fmt.Sprint(st, sm) != fmt.Sprint(wantSt, wantSm) {
			t.Fatalf("%s: the cut fixture (%d of %d obs) parses to %v %v, %v; want the whole fixture's %v %v", set, len(fx.Obs), len(full.Obs), st, sm, err, wantSt, wantSm)
		}
		if lit < 2 || tornKV == nil || !seen["flushed"] || !seen["stateless"] {
			t.Fatalf("%s: the cut fixture lacks a shape: %d litmus lines, torn row %v, flushed %v, stateless %v", set, lit, tornKV != nil, seen["flushed"], seen["stateless"])
		}
		base := fmt.Sprint(st, sm)

		// every id one edit away from each known id (delete, substitute or
		// insert at each position), plus case and space variants: a guard
		// that ignores any one character position, or the length, fails
		ids := []string{"zzz"}
		for _, v := range []string{"d2r", litmus, other} {
			ids = append(ids, v, "", strings.ToUpper(v), " "+v, v+" ")
			for i := 0; i <= len(v); i++ {
				ids = append(ids, v[:i]+"x"+v[i:])
				if i == len(v) {
					break
				}
				ids = append(ids, v[:i]+v[i+1:])
				for _, c := range []string{"x", "9", strings.ToUpper(v[i : i+1])} {
					if c != v[i:i+1] {
						ids = append(ids, v[:i]+c+v[i+1:])
					}
				}
			}
		}
		slices.Sort(ids)
		ids = slices.Compact(ids)
		for _, id := range ids {
			known := id == "d2r" || id == litmus
			for _, shape := range []string{"data", "torn", "ok", "okfield", "data pair", "torn pair", "ok pair"} {
				var want string // "" = accepted, union unchanged
				own := true     // the refusal names the inserted line
				switch {
				case known && shape == "okfield":
					want = `status "OK" with fields [extra]`
				case id == "d2r" && strings.HasPrefix(shape, "data"):
					want = "row without a state"
				case known:
				case shape == "data" || shape == "torn":
					want, own = fmt.Sprintf("probe %s has observations but no terminal OK", id), false
				default:
					want = fmt.Sprintf("unknown id %q", id)
				}
				line := probe.Obs{ID: id}
				switch strings.TrimSuffix(shape, " pair") {
				case "data":
					line.KV = map[string]string{"extra": "1"}
				case "torn":
					line.KV = maps.Clone(tornKV)
				case "ok":
					line.Status = "OK"
				case "okfield":
					line.Status, line.KV = "OK", map[string]string{"extra": "1"}
				}
				for at := 0; at <= len(fx.Obs); at++ {
					mut := fx
					mut.Obs = slices.Insert(slices.Clone(fx.Obs), at, line)
					if strings.HasSuffix(shape, " pair") {
						mut.Obs = append(mut.Obs, probe.Obs{ID: id, Status: "OK"})
					}
					st, sm, err := tornParseFx(set, kernel, rep, fs, mut)
					name := fmt.Sprintf("%s id %q %s at %d of %d", set, id, shape, at, len(fx.Obs))
					switch {
					case want == "" && err != nil:
						t.Errorf("%s: err = %v, want accepted", name, err)
					case want == "" && fmt.Sprint(st, sm) != base:
						t.Errorf("%s: union changed: %v %v, want %s", name, st, sm, base)
					case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
						t.Errorf("%s: err = %v, want %q", name, err, want)
					case want != "" && own && !strings.Contains(err.Error(), fmt.Sprintf(" obs %d: ", at+1)):
						t.Errorf("%s: err = %v, want it to name obs %d", name, err, at+1)
					}
				}
			}
		}
	}
}
