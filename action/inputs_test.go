package action

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// pinnedInput is one row of the public input interface of action.yml: the
// name a workflow file passes under `with:` and the default a missing `with:`
// value gets. The order is action.yml's order.
type pinnedInput struct {
	name string
	def  string
}

// pinnedInputs is the public interface of the action. A user's workflow file
// names these inputs, so a rename, a new input or a changed default is a
// breaking change and must be made here on purpose.
var pinnedInputs = []pinnedInput{
	{"packages", "./..."},
	{"seeds", ""},
	{"schedmode", ""},
	{"std", ""},
	{"faults", ""},
	{"race", "auto"},
	{"fail-on", ""},
	{"fault-fail", "true"},
	{"working-directory", "."},
	{"go-version-file", ""},
	{"mangosim-path", ""},
	{"mangosim-ref", ""},
	{"artifact-name", "mangosim-repro"},
}

var (
	// inputRowRE matches one body row of README.md's Inputs table in the
	// canonical form: a leading pipe, a backticked input name, another pipe.
	// A row without the leading pipe, or indented by up to 3 spaces, is not
	// canonical: GitHub still renders it as a table row, so it is a problem
	// (see readmeInputTable), never a line to skip.
	inputRowRE = regexp.MustCompile("^\\| `([a-z-]+)` \\|")
	// tableSepRE matches the table separator, for example |---|---|---|.
	tableSepRE = regexp.MustCompile(`^\|(-+\|)+$`)
)

const (
	inputTableHeader = "| input | default | meaning |"
	inputsHeading    = "## Inputs"
)

// checkInputs returns one message per problem it finds in the public input
// interface: action.yml's inputs against pinnedInputs, and README.md's Inputs
// table against the same list. It fails closed: a missing section, an empty
// table or a line it cannot parse is a problem, never a pass.
func checkInputs(inputs map[string]input, readme string) []string {
	msgs := checkActionInputs(inputs)
	return append(msgs, checkReadmeInputs(readme)...)
}

// checkActionInputs compares action.yml's inputs with pinnedInputs.
func checkActionInputs(inputs map[string]input) []string {
	var msgs []string

	golden := make(map[string]string, len(pinnedInputs))
	for _, p := range pinnedInputs {
		golden[p.name] = p.def
	}

	for _, p := range pinnedInputs {
		in, ok := inputs[p.name]
		if !ok {
			msgs = append(msgs, fmt.Sprintf("action.yml: input %q is not declared", p.name))
			continue
		}
		if in.Default == nil {
			msgs = append(msgs, fmt.Sprintf("action.yml: input %q has no default, want %q", p.name, p.def))
			continue
		}
		if *in.Default != p.def {
			msgs = append(msgs, fmt.Sprintf("action.yml: input %q default is %q, want %q", p.name, *in.Default, p.def))
		}
	}
	for name := range inputs {
		if _, ok := golden[name]; !ok {
			msgs = append(msgs, fmt.Sprintf("action.yml: input %q is not in the pinned list; add it to the golden in inputs_test.go and to README's Inputs table", name))
		}
	}

	return msgs
}

// checkReadmeInputs compares README.md's Inputs table with pinnedInputs.
func checkReadmeInputs(readme string) []string {
	rows, _, msgs, ok := readmeInputTable(readme)
	if !ok {
		return msgs
	}

	golden := make(map[string]string, len(pinnedInputs))
	goldenNames := make([]string, len(pinnedInputs))
	for i, p := range pinnedInputs {
		golden[p.name] = p.def
		goldenNames[i] = p.name
	}

	rowNames := make([]string, len(rows))
	count := map[string]int{}
	for i, r := range rows {
		rowNames[i] = r.name
		count[r.name]++
	}
	for _, p := range pinnedInputs {
		if count[p.name] == 0 {
			msgs = append(msgs, fmt.Sprintf("README.md Inputs: no row for input %q", p.name))
		}
	}
	dupDone := map[string]bool{}
	for _, r := range rows {
		if _, ok := golden[r.name]; !ok {
			msgs = append(msgs, fmt.Sprintf("README.md Inputs: row %q is not a pinned input; add it to the golden in inputs_test.go", r.name))
		}
		if count[r.name] > 1 && !dupDone[r.name] {
			dupDone[r.name] = true
			msgs = append(msgs, fmt.Sprintf("README.md Inputs: input %q has more than one row", r.name))
		}
	}
	if !slices.Equal(rowNames, goldenNames) {
		msgs = append(msgs, "README.md Inputs: rows are not in the pinned order")
	}
	if len(rows) == 0 {
		msgs = append(msgs, "README.md '## Inputs' section has no input rows")
	}

	// A non-empty default must appear in backticks in its row's second cell.
	for _, p := range pinnedInputs {
		if p.def == "" {
			continue
		}
		for _, r := range rows {
			if r.name != p.name {
				continue
			}
			cell := secondCell(r.line)
			if !strings.Contains(cell, "`"+p.def+"`") {
				msgs = append(msgs, fmt.Sprintf("README.md Inputs: row %q default cell %q does not show %q in backticks", p.name, cell, p.def))
			}
			break
		}
	}

	return msgs
}

// readmeRow is one parsed body row of README.md's Inputs table.
type readmeRow struct {
	name string
	line string
}

// readmeInputSection returns the lines between the "## Inputs" heading and
// the next "## " heading.
func readmeInputSection(readme string) ([]string, bool) {
	lines := strings.Split(readme, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == inputsHeading {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "## ") {
			end = i
			break
		}
	}
	return lines[start+1 : end], true
}

// readmeInputTable parses README.md's Inputs table as one block: the first
// non-blank line after the heading (the header row), the next line (the
// separator row), then body rows through the first blank line. Only the first
// two lines are exempt; every later line in the block must be a canonical
// input row, and a line outside the block but in the section that holds a pipe
// is a table row GitHub renders too. It returns the parsed rows, the raw body
// lines, one message per problem in the table's shape, and ok=false when
// there is no "## Inputs" section.
func readmeInputTable(readme string) (rows []readmeRow, body, msgs []string, ok bool) {
	section, found := readmeInputSection(readme)
	if !found {
		return nil, nil, []string{"README.md: no '## Inputs' section"}, false
	}

	blockStart := -1
	for i, l := range section {
		if strings.TrimSpace(l) != "" {
			blockStart = i
			break
		}
	}
	if blockStart < 0 {
		return nil, nil, []string{"README.md '## Inputs' section has no input rows"}, true
	}
	blockEnd := len(section)
	for i := blockStart; i < len(section); i++ {
		if strings.TrimSpace(section[i]) == "" {
			blockEnd = i
			break
		}
	}
	for _, l := range section[:blockStart] {
		if strings.Contains(l, "|") {
			msgs = append(msgs, fmt.Sprintf("README.md Inputs section: line %q holds a table pipe outside the Inputs table", l))
		}
	}
	for _, l := range section[blockEnd:] {
		if strings.Contains(l, "|") {
			msgs = append(msgs, fmt.Sprintf("README.md Inputs section: line %q holds a table pipe outside the Inputs table", l))
		}
	}

	block := section[blockStart:blockEnd]
	if len(block) < 2 {
		return nil, nil, append(msgs, "README.md Inputs table: header row and separator row are missing"), true
	}
	if block[0] != inputTableHeader {
		msgs = append(msgs, fmt.Sprintf("README.md Inputs table: header row is %q, want %q", block[0], inputTableHeader))
	}
	if !tableSepRE.MatchString(block[1]) {
		msgs = append(msgs, fmt.Sprintf("README.md Inputs table: separator row is %q", block[1]))
	}

	body = block[2:]
	for _, l := range body {
		m := inputRowRE.FindStringSubmatch(l)
		if m == nil {
			msgs = append(msgs, fmt.Sprintf("README.md Inputs section: line %q is not an input row", l))
			continue
		}
		rows = append(rows, readmeRow{m[1], l})
	}

	return rows, body, msgs, true
}

// secondCell returns the second cell of a markdown table row.
func secondCell(line string) string {
	parts := strings.Split(line, "|")
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

// TestActionInputsPinned checks that action.yml's inputs and README.md's
// Inputs table both match the pinned public interface.
func TestActionInputsPinned(t *testing.T) {
	a := load(t)
	readme := readFile(t, "README.md")
	for _, m := range checkInputs(a.Inputs, readme) {
		t.Error(m)
	}
}

// TestActionInputsPinnedCatches plants one break at a time in copies of the
// real files and checks that checkInputs reports it. Each row's edit must
// change the file; a replacement that matches nothing is a test failure.
func TestActionInputsPinnedCatches(t *testing.T) {
	a := load(t)
	readme := readFile(t, "README.md")

	cases := []struct {
		name  string
		apply func(t *testing.T, in map[string]input, readme string) (map[string]input, string)
		want  []string
	}{
		{"N1_README_row_removed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "artifact-name")
			return in, replaceOnce(t, readme, row+"\n", "")
		}, []string{`"artifact-name"`}},
		{"N2_input_renamed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			m := cloneInputs(in)
			v, ok := m["artifact-name"]
			if !ok {
				t.Fatal("artifact-name is missing from action.yml")
			}
			delete(m, "artifact-name")
			m["artifact"] = v
			return m, readme
		}, []string{`"artifact-name"`, `"artifact"`}},
		{"N3_README_default_changed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			return in, replaceOnce(t, readme, "`./...`", "`./..`")
		}, []string{`"packages"`}},
		{"N4_README_row_added", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			return in, replaceOnce(t, readme, "|---|---|---|\n", "|---|---|---|\n| `bogus` | `x` | nothing |\n")
		}, []string{`"bogus"`}},
		{"N5_README_row_duplicated", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "seeds")
			return in, replaceOnce(t, readme, row, row+"\n"+row)
		}, []string{`"seeds"`}},
		{"N6_README_rows_swapped", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			seed := rowLine(t, readme, "seeds")
			sched := rowLine(t, readme, "schedmode")
			return in, replaceOnce(t, readme, seed+"\n"+sched, sched+"\n"+seed)
		}, []string{"order"}},
		{"N7_fault_fail_default_changed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			m := cloneInputs(in)
			v, ok := m["fault-fail"]
			if !ok {
				t.Fatal("fault-fail is missing from action.yml")
			}
			if v.Default != nil && *v.Default == "false" {
				t.Fatal("fault-fail default is already false")
			}
			d := "false"
			v.Default = &d
			m["fault-fail"] = v
			return m, readme
		}, []string{`"fault-fail"`}},
		{"N8_default_set_to_nil", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			m := cloneInputs(in)
			v, ok := m["faults"]
			if !ok {
				t.Fatal("faults is missing from action.yml")
			}
			if v.Default == nil {
				t.Fatal("faults default is already nil")
			}
			v.Default = nil
			m["faults"] = v
			return m, readme
		}, []string{`"faults"`}},
		{"N9_README_heading_removed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			return in, replaceOnce(t, readme, "## Inputs\n", "")
		}, []string{"section"}},
		{"N10_README_rows_removed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			var kept []string
			removed := 0
			for _, l := range strings.Split(readme, "\n") {
				if inputRowRE.MatchString(l) {
					removed++
					continue
				}
				kept = append(kept, l)
			}
			if removed != len(pinnedInputs) {
				t.Fatalf("removed %d README rows, want %d", removed, len(pinnedInputs))
			}
			return in, strings.Join(kept, "\n")
		}, []string{"no input rows"}},
		{"N11_README_unparsed_row", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			return in, replaceOnce(t, readme, "|---|---|---|\n", "|---|---|---|\n| packages | x | y |\n")
		}, []string{"| packages | x | y |"}},
		{"N12_README_pipeless_row", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "artifact-name")
			return in, replaceOnce(t, readme, row+"\n", row+"\n`bogus` | `x` | nothing |\n")
		}, []string{"bogus"}},
		{"N13_README_indented_row", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "artifact-name")
			return in, replaceOnce(t, readme, row+"\n", row+"\n  | `bogus` | `x` | nothing |\n")
		}, []string{"bogus"}},
		{"N14_README_heading_ends_section", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "fail-on")
			return in, replaceOnce(t, readme, row+"\n", row+"\n## Bogus\n")
		}, []string{"fault-fail"}},
		{"N15_README_default_without_backticks", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "working-directory")
			edited := strings.Replace(row, "| `.` |", "| . |", 1)
			if edited == row {
				t.Fatalf("working-directory row does not hold the backticked default: %q", row)
			}
			return in, replaceOnce(t, readme, row, edited)
		}, []string{"working-directory"}},
		{"N16_README_separator_shaped_body_row", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			row := rowLine(t, readme, "artifact-name")
			return in, replaceOnce(t, readme, row+"\n", row+"\n|---|---|---|\n")
		}, []string{"|---|---|---|"}},
		{"N17_README_header_malformed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			return in, replaceOnce(t, readme, inputTableHeader, "| input | default |")
		}, []string{"header row"}},
		{"N18_README_separator_malformed", func(t *testing.T, in map[string]input, readme string) (map[string]input, string) {
			return in, replaceOnce(t, readme, "|---|---|---|", "|---")
		}, []string{"separator row"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in, rd := c.apply(t, a.Inputs, readme)
			msgs := checkInputs(in, rd)
			for _, want := range c.want {
				found := false
				for _, m := range msgs {
					if strings.Contains(m, want) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("want a message containing %q; got %v", want, msgs)
				}
			}
		})
	}
}

// TestActionInputsEveryRowEdit plants each single-line edit a person could
// make to a body row of the real README table, and to the action.yml default
// of its input, and requires the check to fail: a delete, a duplicate, a
// rename, a changed default and a dropped leading pipe. Table-driven, no
// randomness.
func TestActionInputsEveryRowEdit(t *testing.T) {
	a := load(t)
	readme := readFile(t, "README.md")
	_, body, msgs, ok := readmeInputTable(readme)
	if !ok {
		t.Fatal("README.md has no '## Inputs' section")
	}
	if len(msgs) != 0 {
		t.Fatalf("README.md Inputs table is already malformed: %v", msgs)
	}
	if len(body) != len(pinnedInputs) {
		t.Fatalf("README.md has %d Inputs body rows, want %d", len(body), len(pinnedInputs))
	}

	for _, line := range body {
		line := line
		m := inputRowRE.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("README.md body row %q is not an input row", line)
		}
		name := m[1]
		t.Run(name, func(t *testing.T) {
			edits := []struct {
				name  string
				apply func(t *testing.T) (map[string]input, string)
			}{
				{"delete", func(t *testing.T) (map[string]input, string) {
					return a.Inputs, replaceOnce(t, readme, line+"\n", "")
				}},
				{"duplicate", func(t *testing.T) (map[string]input, string) {
					return a.Inputs, replaceOnce(t, readme, line+"\n", line+"\n"+line+"\n")
				}},
				{"rename", func(t *testing.T) (map[string]input, string) {
					renamed := strings.Replace(line, "`"+name+"`", "`"+name+"x`", 1)
					if renamed == line {
						t.Fatalf("row %q does not name input %q", line, name)
					}
					return a.Inputs, replaceOnce(t, readme, line, renamed)
				}},
				{"change_default", func(t *testing.T) (map[string]input, string) {
					in := cloneInputs(a.Inputs)
					v, ok := in[name]
					if !ok {
						t.Fatalf("input %q is missing from action.yml", name)
					}
					def := "changed-default"
					if v.Default != nil && *v.Default == def {
						t.Fatalf("input %q default is already %q", name, def)
					}
					v.Default = &def
					in[name] = v
					return in, readme
				}},
				{"drop_leading_pipe", func(t *testing.T) (map[string]input, string) {
					if !strings.HasPrefix(line, "|") {
						t.Fatalf("row %q has no leading pipe", line)
					}
					return a.Inputs, replaceOnce(t, readme, line, line[1:])
				}},
			}
			for _, e := range edits {
				t.Run(e.name, func(t *testing.T) {
					in, rd := e.apply(t)
					if got := checkInputs(in, rd); len(got) == 0 {
						t.Errorf("%s of row %q passed the check", e.name, line)
					}
				})
			}
		})
	}
}

// cloneInputs copies an action.yml inputs map so a test edit cannot reach the
// real one.
func cloneInputs(in map[string]input) map[string]input {
	out := make(map[string]input, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// rowLine returns the README.md Inputs-table line for the named input.
func rowLine(t *testing.T, readme, name string) string {
	t.Helper()
	for _, l := range strings.Split(readme, "\n") {
		if m := inputRowRE.FindStringSubmatch(l); m != nil && m[1] == name {
			return l
		}
	}
	t.Fatalf("no README row for input %q", name)
	return ""
}

// replaceOnce replaces old with new in s and fails if old does not occur, so
// a test edit can never silently change nothing.
func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	out := strings.Replace(s, old, new, 1)
	if out == s {
		t.Fatalf("edit did not change README: %q not found", old)
	}
	return out
}
