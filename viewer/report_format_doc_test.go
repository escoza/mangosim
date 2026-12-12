package viewer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// docField is one documented field row: its leaf JSON path, its documented type
// string (without the optional marker), and whether it is marked optional.
type docField struct {
	path     string
	typ      string
	optional bool
}

// formatDocRows extracts (path, type, optional) rows from the first markdown
// table in text, skipping the header and separator rows and reading only the
// first two columns (Path and Type).
func formatDocRows(text string) ([]docField, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	i := 0
	for i < len(lines) && !isTableRow(lines[i]) {
		i++
	}
	if i >= len(lines) {
		return nil, errors.New("no markdown table found")
	}
	// Skip the header row.
	i++
	var rows []docField
	for ; i < len(lines) && isTableRow(lines[i]); i++ {
		cells := splitTableCells(lines[i])
		if len(cells) == 0 || isSeparatorCell(cells[0]) {
			continue
		}
		p := strings.Trim(strings.TrimSpace(cells[0]), "`")
		if p == "" {
			continue
		}
		var typ string
		var opt bool
		if len(cells) >= 2 {
			typ, opt = parseDocType(cells[1])
		}
		rows = append(rows, docField{path: p, typ: typ, optional: opt})
	}
	return rows, nil
}

// parseDocType splits a Type cell into its base type string and whether it
// carries the " (optional)" suffix.
func parseDocType(cell string) (typ string, opt bool) {
	s := strings.TrimSpace(cell)
	if base, ok := strings.CutSuffix(s, " (optional)"); ok {
		return strings.TrimSpace(base), true
	}
	return s, false
}

func isTableRow(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "|")
}

func splitTableCells(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	return strings.Split(s, "|")
}

func isSeparatorCell(cell string) bool {
	s := strings.TrimSpace(cell)
	if s == "" {
		return false
	}
	hasDash := false
	for _, r := range s {
		switch r {
		case '-':
			hasDash = true
		case ':':
		default:
			return false
		}
	}
	return hasDash
}

// jsonStringOpt reports whether f's json tag carries the ",string" option.
func jsonStringOpt(f reflect.StructField) bool {
	_, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
	for _, opt := range strings.Split(opts, ",") {
		if opt == "string" {
			return true
		}
	}
	return false
}

// fieldDocSpec derives the expected Type cell and optional flag for leaf field f.
func fieldDocSpec(f reflect.StructField) (typ string, opt bool) {
	opt = optional(f)
	switch f.Type.Kind() {
	case reflect.Bool:
		return "boolean", opt
	case reflect.String:
		return "string", opt
	case reflect.Int64:
		if jsonStringOpt(f) {
			return "string (int64)", opt
		}
		return "int64", opt
	case reflect.Uint64:
		if jsonStringOpt(f) {
			return "string (uint64)", opt
		}
		return "uint64", opt
	default:
		return f.Type.Kind().String(), opt
	}
}

// structDocFields walks t the same way typeLeaves does, recording the expected
// (path, type, optional) for every leaf field.
func structDocFields(t reflect.Type, path string, out map[string]docField) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		p := join(path, jsonName(f))
		switch f.Type.Kind() {
		case reflect.Struct:
			structDocFields(f.Type, p, out)
		case reflect.Slice:
			structDocFields(f.Type.Elem(), p+"[]", out)
		default:
			typ, opt := fieldDocSpec(f)
			out[p] = docField{path: p, typ: typ, optional: opt}
		}
	}
}

// docTableProblems checks text against root's reflected JSON leaf paths, types,
// optional markers, and format string. It returns a non-empty slice naming each
// problem found.
func docTableProblems(text string, root reflect.Type, format string) []string {
	var probs []string
	if !strings.Contains(text, format) {
		probs = append(probs, fmt.Sprintf("does not contain format %q", format))
	}
	rows, err := formatDocRows(text)
	if err != nil {
		return append(probs, err.Error())
	}
	got := make(map[string]docField, len(rows))
	var dups []string
	for _, r := range rows {
		if _, seen := got[r.path]; seen {
			dups = append(dups, r.path)
			continue
		}
		got[r.path] = r
	}
	if len(dups) > 0 {
		sort.Strings(dups)
		probs = append(probs, fmt.Sprintf("duplicate path(s) in table: %v", dups))
	}

	want := map[string]docField{}
	structDocFields(root, "", want)

	var missing, extra []string
	for p := range want {
		if _, ok := got[p]; !ok {
			missing = append(missing, p)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			extra = append(extra, p)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		probs = append(probs, fmt.Sprintf("missing Report path(s): %v", missing))
	}
	if len(extra) > 0 {
		probs = append(probs, fmt.Sprintf("extra path(s) not in Report: %v", extra))
	}

	wantPaths := make([]string, 0, len(want))
	for p := range want {
		wantPaths = append(wantPaths, p)
	}
	sort.Strings(wantPaths)
	for _, p := range wantPaths {
		g, ok := got[p]
		if !ok {
			continue
		}
		w := want[p]
		if g.typ != w.typ {
			probs = append(probs, fmt.Sprintf("%s: doc type %q, want %q", p, g.typ, w.typ))
		}
		if g.optional != w.optional {
			probs = append(probs, fmt.Sprintf("%s: doc optional=%v, want %v", p, g.optional, w.optional))
		}
	}
	return probs
}

// formatDocExample extracts the 4-space indented JSON block under "## Example".
func formatDocExample(text string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) != "## Example" {
		i++
	}
	if i >= len(lines) {
		return "", errors.New("no ## Example section found")
	}
	i++
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	var out []string
	for ; i < len(lines) && strings.HasPrefix(lines[i], "    "); i++ {
		out = append(out, strings.TrimPrefix(lines[i], "    "))
	}
	if len(out) == 0 {
		return "", errors.New("no 4-space indented example found under ## Example")
	}
	return strings.Join(out, "\n"), nil
}

// TestReportFormatDocMatchesStruct holds docs/report-format.md's field table
// (paths, types, and optional markers) to viewer.Report, checks ReportFormat,
// and checks that the page's example decodes through DecodeReport.
func TestReportFormatDocMatchesStruct(t *testing.T) {
	path := filepath.Join("..", "docs", "report-format.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := string(data)
	for _, p := range docTableProblems(text, reflect.TypeOf(Report{}), ReportFormat) {
		t.Errorf("%s: %s", path, p)
	}
	ex, err := formatDocExample(text)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if _, err := DecodeReport(strings.NewReader(ex)); err != nil {
		t.Errorf("%s example rejected by DecodeReport: %v", path, err)
	}
}

func TestFormatDocPaths(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		want    []docField
		wantErr string
	}{
		{
			name: "complete two-row table ignores third column",
			text: "# Doc\n\n| Path | Type | Meaning |\n|---|---|---|\n| `alpha` | boolean | see `tool.other` |\n| `beta.gamma` | string (optional) | second row |\n",
			want: []docField{
				{path: "alpha", typ: "boolean", optional: false},
				{path: "beta.gamma", typ: "string", optional: true},
			},
		},
		{
			name: "typed int64 and uint64 rows",
			text: "| Path | Type |\n|---|---|\n| `seed` | string (uint64) |\n| `size` | string (int64) |\n",
			want: []docField{
				{path: "seed", typ: "string (uint64)", optional: false},
				{path: "size", typ: "string (int64)", optional: false},
			},
		},
		{
			name: "separator row not returned",
			text: "| Path | Type | Meaning |\n|---|---|---|\n| :--- | ---: | --- |\n| `only` | string | `other.path` |\n",
			want: []docField{
				{path: "only", typ: "string", optional: false},
			},
		},
		{
			name:    "no table",
			text:    "# Doc\n\nJust prose, no table here.\n",
			wantErr: "no markdown table found",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := formatDocRows(c.text)
			if c.wantErr != "" {
				if err == nil {
					t.Fatalf("got rows %v with nil error, want error %q", got, c.wantErr)
				}
				if err.Error() != c.wantErr {
					t.Fatalf("got error %q, want %q", err.Error(), c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestDocTableProblems(t *testing.T) {
	path := filepath.Join("..", "docs", "report-format.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	realDoc := string(data)

	replaceOnce := func(old, new string) string {
		if !strings.Contains(realDoc, old) {
			t.Fatalf("fixture text %q not found in %s", old, path)
		}
		return strings.Replace(realDoc, old, new, 1)
	}

	type droppedStringOpt struct {
		N int64 `json:"n"`
	}
	type droppedOmitempty struct {
		A string `json:"a"`
	}

	cases := []struct {
		name     string
		text     string
		root     reflect.Type
		wantProb string // empty means zero problems expected
	}{
		{
			name: "real doc passes",
			text: realDoc,
			root: reflect.TypeOf(Report{}),
		},
		{
			name:     "missing row",
			text:     replaceOnce("| `tool.arch` | string | Recording machine's `runtime.GOARCH` (`[a-z0-9]+`). |\n", ""),
			root:     reflect.TypeOf(Report{}),
			wantProb: "missing Report path(s): [tool.arch]",
		},
		{
			name:     "extra row",
			text:     replaceOnce("| `tool.arch` | string | Recording machine's `runtime.GOARCH` (`[a-z0-9]+`). |\n", "| `tool.arch` | string | Recording machine's `runtime.GOARCH` (`[a-z0-9]+`). |\n| `tool.build` | string | Extra field. |\n"),
			root:     reflect.TypeOf(Report{}),
			wantProb: "extra path(s) not in Report: [tool.build]",
		},
		{
			name:     "duplicate row",
			text:     replaceOnce("| `format` | string | Format name and version (`mangosim-report/1`); an unknown value is refused. |\n", "| `format` | string | Format name and version (`mangosim-report/1`); an unknown value is refused. |\n| `format` | string | Duplicate format row. |\n"),
			root:     reflect.TypeOf(Report{}),
			wantProb: "duplicate path(s) in table: [format]",
		},
		{
			name:     "wrong type bool documented as string",
			text:     replaceOnce("| `dirty` | boolean |", "| `dirty` | string |"),
			root:     reflect.TypeOf(Report{}),
			wantProb: `dirty: doc type "string", want "boolean"`,
		},
		{
			name:     "wrong type uint64 documented as number",
			text:     replaceOnce("| `seed` | string (uint64) |", "| `seed` | number |"),
			root:     reflect.TypeOf(Report{}),
			wantProb: `seed: doc type "number", want "string (uint64)"`,
		},
		{
			name:     "optional marker dropped from analysis",
			text:     replaceOnce("| `analysis` | string (optional) |", "| `analysis` | string |"),
			root:     reflect.TypeOf(Report{}),
			wantProb: "analysis: doc optional=false, want true",
		},
		{
			name:     "optional marker added to commit",
			text:     replaceOnce("| `commit` | string |", "| `commit` | string (optional) |"),
			root:     reflect.TypeOf(Report{}),
			wantProb: "commit: doc optional=true, want false",
		},
		{
			name:     "missing format string",
			text:     strings.ReplaceAll(realDoc, ReportFormat, "mangosim-report/2"),
			root:     reflect.TypeOf(Report{}),
			wantProb: fmt.Sprintf("does not contain format %q", ReportFormat),
		},
		{
			name:     "struct drops string option on int64",
			text:     ReportFormat + "\n\n| Path | Type |\n|---|---|\n| `n` | string (int64) |\n",
			root:     reflect.TypeOf(droppedStringOpt{}),
			wantProb: `n: doc type "string (int64)", want "int64"`,
		},
		{
			name:     "struct drops omitempty on optional field",
			text:     ReportFormat + "\n\n| Path | Type |\n|---|---|\n| `a` | string (optional) |\n",
			root:     reflect.TypeOf(droppedOmitempty{}),
			wantProb: "a: doc optional=true, want false",
		},
		{
			name:     "no table",
			text:     ReportFormat + "\n\nNo table here.\n",
			root:     reflect.TypeOf(Report{}),
			wantProb: "no markdown table found",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := docTableProblems(c.text, c.root, ReportFormat)
			if c.wantProb == "" {
				if len(got) != 0 {
					t.Errorf("got problems %v, want none", got)
				}
				return
			}
			if !slices.Contains(got, c.wantProb) {
				t.Errorf("got problems %v, want one equal to %q", got, c.wantProb)
			}
		})
	}
}
