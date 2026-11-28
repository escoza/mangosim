package viewer

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// slotKinds is every slot attribute (data-<attr>) of the report template,
// which report.js reads as dataset.<attr>: what each one does. A kind on one
// side only fails TestReportScriptSlotKinds.
var slotKinds = map[string]string{
	"f":      "the element's text is the document's string at the path",
	"if":     "the element stays when the value at the path is on (slotOn)",
	"unless": "the element stays when the value at the path is off",
	"each":   "one copy of the element's <template> row per item of the list at the path",
	"except": "on a list: the names, separated by spaces, that its rows leave out (a row whose first field holds one gets no row)",
	"slice":  "the element's text is the first or the last part of data-file, by the cut at data-cut",
	"file":   "the bundle file a slice reads",
	"cut":    "the path of the stored cut a slice applies",
	"doc":    "on main: the document's file name",
	"format": "on main: the format the page reads",
	"cap":    "on main: the cut guard's cap, maxInlineTrace",
}

// tok is one token of a template: a tag, an action or text.
type tok struct {
	kind  byte // 't' tag, 'a' action, 'x' text
	s     string
	name  string            // a tag's lower-case name, "/name" for a close tag
	attrs map[string]string // an open tag's attributes
}

var (
	tokRE     = regexp.MustCompile(`(?s)\{\{.*?\}\}|<[^>]*>|[^<{]+|[<{]`)
	openTagRE = regexp.MustCompile(`^<([a-z][a-z0-9]*)((?:\s+[a-z][a-z-]*(?:="[^"]*")?)*)\s*>$`)
	attrRE    = regexp.MustCompile(`([a-z][a-z-]*)(?:="([^"]*)")?`)
	closeRE   = regexp.MustCompile(`^</([a-z][a-z0-9]*)>$`)

	valueRE    = regexp.MustCompile(`^\{\{\.([A-Z][A-Za-z0-9]*(?:\.[A-Z][A-Za-z0-9]*)*)\}\}$`)
	condRE     = regexp.MustCompile(`^\{\{if or \$\.Shell \((on|off) \.([A-Z][A-Za-z0-9]*(?:\.[A-Z][A-Za-z0-9]*)*)\)\}\}$`)
	rangeRE    = regexp.MustCompile(`^\{\{range (?:unlinked )?\.([A-Z][A-Za-z0-9]*)\}\}$`)
	templateRE = regexp.MustCompile(`^\{\{template "([a-z]+)" \.\}\}$`)
	defineRE   = regexp.MustCompile(`^\{\{define "([a-z]+)"\}\}$`)
	shellForms = map[string]bool{"{{if $.Shell}}": true, "{{else}}": true, "{{end}}": true}
)

// tokens splits a template into tags, actions and text. A tag it cannot
// parse is a problem: the checks below would not see its attributes.
func tokens(src string) ([]tok, []string) {
	var out []tok
	var bad []string
	for _, s := range tokRE.FindAllString(src, -1) {
		switch {
		case strings.HasPrefix(s, "{{"):
			out = append(out, tok{kind: 'a', s: s})
		case strings.HasPrefix(s, "<!"):
			out = append(out, tok{kind: 't', s: s, name: "!"})
		case closeRE.MatchString(s):
			out = append(out, tok{kind: 't', s: s, name: "/" + closeRE.FindStringSubmatch(s)[1]})
		case openTagRE.MatchString(s):
			m := openTagRE.FindStringSubmatch(s)
			attrs := map[string]string{}
			for _, a := range attrRE.FindAllStringSubmatch(m[2], -1) {
				if _, dup := attrs[a[1]]; dup {
					bad = append(bad, fmt.Sprintf("tag %q has %s twice", s, a[1]))
				}
				attrs[a[1]] = a[2]
			}
			out = append(out, tok{kind: 't', s: s, name: m[1], attrs: attrs})
		case s == "<" || s == "{" || strings.HasPrefix(s, "<"):
			bad = append(bad, fmt.Sprintf("a tag or action this check cannot read: %q", s))
			out = append(out, tok{kind: 'x', s: s})
		default:
			out = append(out, tok{kind: 'x', s: s})
		}
	}
	return out, bad
}

var voidTags = map[string]bool{"meta": true, "link": true, "br": true, "img": true, "input": true}

// closeOf is the index of the close tag of the element opened at i, or -1.
func closeOf(ts []tok, i int) int {
	if voidTags[ts[i].name] {
		return i
	}
	depth := 0
	for j := i + 1; j < len(ts); j++ {
		switch ts[j].name {
		case ts[i].name:
			depth++
		case "/" + ts[i].name:
			if depth == 0 {
				return j
			}
			depth--
		}
	}
	return -1
}

func (t tok) has(attr string) bool { _, ok := t.attrs["data-"+attr]; return ok }

// slotProblems checks the template conventions that let one script fill the
// shell the way html/template fills the server page:
//   - every action is one of the known forms;
//   - a value action is the whole content of an element with data-f or
//     data-slice, and every such element holds exactly one value action;
//   - a conditional {{if or $.Shell (on|off .X)}} wraps exactly one element
//     with data-if (on) or data-unless (off), and every such element is so
//     wrapped;
//   - a {{range}} is the whole content of an element with data-each, in the
//     one row form, and every data-each element holds one; an unlinked range
//     sits only in a list with data-except, and data-except only there;
//   - every data- attribute is a slotKinds kind; a slice carries data-file and
//     data-cut, which appear nowhere else; doc, format and cap only on main.
func slotProblems(src string) []string {
	ts, bad := tokens(src)
	at := func(i int) tok {
		if i < 0 || i >= len(ts) {
			return tok{}
		}
		return ts[i]
	}
	for i, t := range ts {
		switch {
		case t.kind == 'a' && valueRE.MatchString(t.s):
			if p, n := at(i-1), at(i+1); !(p.has("f") || p.has("slice")) || n.name != "/"+p.name {
				bad = append(bad, fmt.Sprintf("%s is not the whole content of a data-f or data-slice element", t.s))
			}
		case t.kind == 'a' && condRE.MatchString(t.s):
			want := map[string]string{"on": "if", "off": "unless"}[condRE.FindStringSubmatch(t.s)[1]]
			n := at(i + 1)
			if c := closeOf(ts, i+1); n.kind != 't' || !n.has(want) || c < 0 || at(c+1).s != "{{end}}" {
				bad = append(bad, fmt.Sprintf("%s does not wrap exactly one data-%s element", t.s, want))
			}
		case t.kind == 'a' && rangeRE.MatchString(t.s):
			p := at(i - 1)
			m := templateRE.FindStringSubmatch(at(i + 3).s)
			if !p.has("each") || m == nil {
				bad = append(bad, fmt.Sprintf("%s is not the whole content of a data-each element in the row form", t.s))
				continue
			}
			row := []string{"{{if $.Shell}}", "<template>", m[0], "</template>", "{{else}}", m[0], "{{end}}", "{{end}}", "</" + p.name + ">"}
			for k, w := range row {
				if at(i+1+k).s != w {
					bad = append(bad, fmt.Sprintf("%s: the row form has %q where %q belongs", t.s, at(i+1+k).s, w))
					break
				}
			}
			if strings.HasPrefix(t.s, "{{range unlinked ") != p.has("except") {
				bad = append(bad, fmt.Sprintf("%s in %s: an unlinked range and data-except go together", t.s, p.s))
			}
		case t.kind == 'a' && !shellForms[t.s] && !templateRE.MatchString(t.s) && !defineRE.MatchString(t.s):
			bad = append(bad, fmt.Sprintf("action %s is not a known form", t.s))
		case t.kind == 't' && t.attrs != nil:
			for a := range t.attrs {
				if k, ok := strings.CutPrefix(a, "data-"); ok && slotKinds[k] == "" {
					bad = append(bad, fmt.Sprintf("%s: %s is not a slot kind", t.s, a))
				}
			}
			if (t.has("f") || t.has("slice")) && !valueRE.MatchString(at(i+1).s) {
				bad = append(bad, fmt.Sprintf("%s does not hold exactly one value action", t.s))
			}
			if t.has("f") && t.has("slice") {
				bad = append(bad, fmt.Sprintf("%s is both a field and a slice", t.s))
			}
			if (t.has("if") || t.has("unless")) && !condRE.MatchString(at(i-1).s) {
				bad = append(bad, fmt.Sprintf("%s is not wrapped by its conditional", t.s))
			}
			if t.has("each") && !rangeRE.MatchString(at(i+1).s) {
				bad = append(bad, fmt.Sprintf("%s does not hold a range", t.s))
			}
			if t.has("slice") != t.has("file") || t.has("slice") != t.has("cut") {
				bad = append(bad, fmt.Sprintf("%s: data-slice, data-file and data-cut go together", t.s))
			}
			if (t.has("doc") || t.has("format") || t.has("cap")) && (t.name != "main" || !t.has("doc") || !t.has("format") || !t.has("cap")) {
				bad = append(bad, fmt.Sprintf("%s: data-doc, data-format and data-cap go together, on main", t.s))
			}
		}
	}
	return bad
}

// resolve follows a Go field path (".Tool.Go") from t and returns its JSON
// path and the last field.
func resolve(t reflect.Type, goPath string) (string, reflect.StructField, bool) {
	var parts []string
	var f reflect.StructField
	for _, name := range strings.Split(strings.TrimPrefix(goPath, "."), ".") {
		if t.Kind() != reflect.Struct {
			return "", f, false
		}
		var ok bool
		if f, ok = t.FieldByName(name); !ok || jsonName(f) == "" {
			return "", f, false
		}
		parts = append(parts, jsonName(f))
		t = f.Type
	}
	return strings.Join(parts, "."), f, true
}

// textLeaf reports whether f is shown as text: a string, or an integer the
// document holds as a decimal string.
func textLeaf(f reflect.StructField) bool {
	k := f.Type.Kind()
	return k == reflect.String || (k == reflect.Int64 || k == reflect.Uint64) && strings.HasSuffix(f.Tag.Get("json"), ",string")
}

// pathProblems checks that every slot path is a path of the document and
// names what its action names: data-f the value action's field, data-if and
// data-unless the conditional's, data-each the range's (a list of structs,
// whose row template's paths are relative to the row); a data-f leaf is text,
// a conditional's leaf a scalar; a slice's action is the view's TraceFirst or
// TraceLast, its data-cut a ReportTrace and its data-file a ReportLinks name;
// an unlinked list's data-except is noteLinks.
func pathProblems(src string, doc reflect.Type) []string {
	ts, bad := tokens(src)
	scopeOf := map[string]reflect.Type{} // a row template's scope
	for i, t := range ts {
		if m := rangeRE.FindStringSubmatch(t.s); m != nil && i > 0 && i+3 < len(ts) {
			jp, f, ok := resolve(doc, "."+m[1])
			if !ok || f.Type.Kind() != reflect.Slice || f.Type.Elem().Kind() != reflect.Struct || ts[i-1].attrs["data-each"] != jp {
				bad = append(bad, fmt.Sprintf("data-each=%q around %s: not that list of the document", ts[i-1].attrs["data-each"], t.s))
				continue
			}
			if p := ts[i-1]; p.has("except") && p.attrs["data-except"] != strings.Join(noteLinks, " ") {
				bad = append(bad, fmt.Sprintf("data-except=%q: not noteLinks, %q", p.attrs["data-except"], strings.Join(noteLinks, " ")))
			}
			if tm := templateRE.FindStringSubmatch(ts[i+3].s); tm != nil {
				scopeOf[tm[1]] = f.Type.Elem()
			}
		}
	}
	scope := doc
	for i, t := range ts {
		if m := defineRE.FindStringSubmatch(t.s); m != nil {
			if scope = scopeOf[m[1]]; scope == nil {
				bad = append(bad, fmt.Sprintf("row template %q is used by no data-each", m[1]))
				scope = doc
			}
		}
		if t.kind == 't' && t.has("slice") {
			want := map[string]string{"first": "{{.TraceFirst}}", "last": "{{.TraceLast}}"}[t.attrs["data-slice"]]
			_, cf, ok := resolve(doc, "."+goName(doc, t.attrs["data-cut"]))
			if want == "" || i+1 >= len(ts) || ts[i+1].s != want || !ok || cf.Type != reflect.TypeOf(ReportTrace{}) || !contains(ReportLinks, t.attrs["data-file"]) {
				bad = append(bad, fmt.Sprintf("%s: not a slice of a ReportLinks file by a stored cut", t.s))
			}
			continue
		}
		if t.kind == 't' && t.has("f") && i+1 < len(ts) {
			m := valueRE.FindStringSubmatch(ts[i+1].s)
			if m == nil {
				continue // slotProblems reports it
			}
			jp, f, ok := resolve(scope, "."+m[1])
			if !ok || jp != t.attrs["data-f"] || !textLeaf(f) {
				bad = append(bad, fmt.Sprintf("data-f=%q holds %s: not that text field of the document", t.attrs["data-f"], ts[i+1].s))
			}
		}
		if m := condRE.FindStringSubmatch(t.s); m != nil && i+1 < len(ts) {
			attr := map[string]string{"on": "data-if", "off": "data-unless"}[m[1]]
			jp, f, ok := resolve(scope, "."+m[2])
			if !ok || jp != ts[i+1].attrs[attr] || (!textLeaf(f) && f.Type.Kind() != reflect.Bool) {
				bad = append(bad, fmt.Sprintf("%s=%q under %s: not that scalar of the document", attr, ts[i+1].attrs[attr], t.s))
			}
		}
	}
	return bad
}

// goName maps a JSON path to the Go path of the same fields, or "".
func goName(t reflect.Type, jp string) string {
	var parts []string
	for _, k := range strings.Split(jp, ".") {
		found := false
		for i := 0; t.Kind() == reflect.Struct && i < t.NumField(); i++ {
			if f := t.Field(i); jsonName(f) == k {
				parts, t, found = append(parts, f.Name), f.Type, true
				break
			}
		}
		if !found {
			return ""
		}
	}
	return strings.Join(parts, ".")
}

func contains(list []string, s string) bool {
	for _, l := range list {
		if l == s {
			return true
		}
	}
	return false
}

// templates are the report templates, one per reportFormats row.
func templates(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range reportFormats {
		b, err := reportFS.ReadFile(f.template)
		if err != nil {
			t.Fatal(err)
		}
		out[f.template] = string(b)
	}
	return out
}

func TestReportSlotConventions(t *testing.T) {
	for name, src := range templates(t) {
		ts, _ := tokens(src)
		values := 0
		for _, x := range ts {
			if valueRE.MatchString(x.s) {
				values++
			}
		}
		if values < 30 {
			t.Fatalf("%s: only %d value actions; the scan is not reading the template", name, values)
		}
		for _, p := range slotProblems(src) {
			t.Errorf("%s: %s", name, p)
		}
	}
}

// leavesOut is a list over the document's files with the element attribute
// attr, ranged by action: the slotRows form of a list that leaves names out.
func leavesOut(action, attr string) string {
	return `<span data-each="files"` + attr + `>` + action + `{{if $.Shell}}<template>{{template "file" .}}</template>{{else}}{{template "file" .}}{{end}}{{end}}</span>` +
		`{{define "file"}}<tr><td data-f="name">{{.Name}}</td></tr>{{end}}`
}

// slotRows are templates that keep or break one convention each, shared by
// the conventions and the paths meta-tests.
var slotRows = []struct {
	name, src  string
	ok, pathOK bool
}{
	{"field", `<p data-f="test">{{.Test}}</p>`, true, true},
	{"nested field", `<p data-f="tool.go">{{.Tool.Go}}</p>`, true, true},
	{"decimal field", `<p data-f="seed">{{.Seed}}</p>`, true, true},
	{"conditional on", `{{if or $.Shell (on .Dirty)}}<p data-if="dirty">x</p>{{end}}`, true, true},
	{"conditional off", `{{if or $.Shell (off .Tool.InstallVersion)}}<p data-unless="tool.install_version">x</p>{{end}}`, true, true},
	{"list", `<tbody data-each="args">{{range .Args}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "kv" .}}{{end}}{{end}}</tbody>{{define "kv"}}<tr><td data-f="key">{{.Key}}</td></tr>{{end}}`, true, true},
	{"list leaving names out", leavesOut("{{range unlinked .Files}}", ` data-except="run.json test.wasm trace.txt"`), true, true},
	{"slice", `<div data-slice="first" data-file="trace.txt" data-cut="trace">{{.TraceFirst}}</div>`, true, true},
	{"main", `<main data-doc="run.json" data-format="f" data-cap="1">x</main>`, true, true},
	{"shell branch", `{{if $.Shell}}<p>x</p>{{else}}<p>y</p>{{end}}`, true, true},
	// Conventions broken.
	{"value without a slot", `<p>{{.Test}}</p>`, false, true},
	{"value with text before it", `<p data-f="test">x{{.Test}}</p>`, false, true},
	{"value with text after it", `<p data-f="test">{{.Test}} </p>`, false, true},
	{"two values in one slot", `<p data-f="test">{{.Test}}{{.Pkg}}</p>`, false, true},
	{"value in a child of the slot", `<p data-f="test"><b>{{.Test}}</b></p>`, false, true},
	{"slot without a value", `<p data-f="test">x</p>`, false, true},
	{"bare value outside any element", `{{.Test}}`, false, true},
	{"piped value", `<p data-f="test">{{.Test | printf "%s"}}</p>`, false, true},
	{"with block", `{{with .Tool}}<p data-f="go">{{.Go}}</p>{{end}}`, false, false},
	{"plain if", `{{if .Dirty}}<p>x</p>{{end}}`, false, true},
	{"conditional without the shell", `{{if (on .Dirty)}}<p data-if="dirty">x</p>{{end}}`, false, true},
	{"data-if without its conditional", `<p data-if="dirty">x</p>`, false, true},
	{"conditional on a data-unless", `{{if or $.Shell (on .Dirty)}}<p data-unless="dirty">x</p>{{end}}`, false, false},
	{"conditional over two elements", `{{if or $.Shell (on .Dirty)}}<p data-if="dirty">x</p><p>y</p>{{end}}`, false, true},
	{"conditional over text", `{{if or $.Shell (on .Dirty)}}x<p data-if="dirty">x</p>{{end}}`, false, false},
	{"range without data-each", `<tbody>{{range .Args}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "kv" .}}{{end}}{{end}}</tbody>`, false, false},
	{"data-each without a range", `<tbody data-each="args"></tbody>`, false, true},
	{"range without the template row", `<tbody data-each="args">{{range .Args}}{{template "kv" .}}{{end}}</tbody>`, false, true},
	{"range rows differ", `<tbody data-each="args">{{range .Args}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "file" .}}{{end}}{{end}}</tbody>`, false, true},
	{"range with text after it", `<tbody data-each="args">{{range .Args}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "kv" .}}{{end}}{{end}} </tbody>`, false, true},
	{"unlinked range without data-except", leavesOut("{{range unlinked .Files}}", ""), false, true},
	{"data-except without the unlinked range", leavesOut("{{range .Files}}", ` data-except="run.json test.wasm trace.txt"`), false, true},
	{"unknown slot kind", `<p data-x="test">x</p>`, false, true},
	{"slot kind with a suffix", `<p data-ff="test">x</p>`, false, true},
	{"slice without its file", `<div data-slice="first" data-cut="trace">{{.TraceFirst}}</div>`, false, false},
	{"file without a slice", `<p data-file="trace.txt">x</p>`, false, true},
	{"field and slice", `<div data-f="test" data-slice="first" data-file="trace.txt" data-cut="trace">{{.TraceFirst}}</div>`, false, true},
	{"doc off main", `<p data-doc="run.json" data-format="f" data-cap="1">x</p>`, false, true},
	{"main without its cap", `<main data-doc="run.json" data-format="f">x</main>`, false, true},
	{"unquoted slot", `<p data-f=test>{{.Test}}</p>`, false, false},
	{"slot twice", `<p data-f="test" data-f="pkg">{{.Test}}</p>`, false, false},
	{"upper-case tag", `<P data-f="test">{{.Test}}</P>`, false, false},
	{"unclosed tag", `<p data-f="test"`, false, false},
	// Paths broken.
	{"field path differs", `<p data-f="pkg">{{.Test}}</p>`, true, false},
	{"field path in another case", `<p data-f="Test">{{.Test}}</p>`, true, false},
	{"field path with a trailing space", `<p data-f="test ">{{.Test}}</p>`, true, false},
	{"field path prefix", `<p data-f="tool">{{.Tool.Go}}</p>`, true, false},
	{"field path extension", `<p data-f="tool.go.x">{{.Tool.Go}}</p>`, true, false},
	{"field path of two words", `<p data-f="tool go">{{.Tool.Go}}</p>`, true, false},
	{"field of a struct", `<p data-f="tool">{{.Tool}}</p>`, true, false},
	{"field of a bool", `<p data-f="dirty">{{.Dirty}}</p>`, true, false},
	{"field not in the document", `<p data-f="nope">{{.Nope}}</p>`, true, false},
	{"view field as text", `<p data-f="trace_first">{{.TraceFirst}}</p>`, true, false},
	{"conditional path differs", `{{if or $.Shell (on .Dirty)}}<p data-if="test">x</p>{{end}}`, true, false},
	{"conditional on a list", `{{if or $.Shell (on .Args)}}<p data-if="args">x</p>{{end}}`, true, false},
	{"list path differs", `<tbody data-each="env">{{range .Args}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "kv" .}}{{end}}{{end}}</tbody>`, true, false},
	{"list of a scalar", `<tbody data-each="test">{{range .Test}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "kv" .}}{{end}}{{end}}</tbody>`, true, false},
	{"data-except naming another file", leavesOut("{{range unlinked .Files}}", ` data-except="zoneinfo"`), true, false},
	{"data-except empty", leavesOut("{{range unlinked .Files}}", ` data-except=""`), true, false},
	{"row path outside the row", `<tbody data-each="args">{{range .Args}}{{if $.Shell}}<template>{{template "kv" .}}</template>{{else}}{{template "kv" .}}{{end}}{{end}}</tbody>{{define "kv"}}<tr><td data-f="test">{{.Test}}</td></tr>{{end}}`, true, false},
	{"row template no list uses", `{{define "kv"}}<tr><td data-f="key">{{.Key}}</td></tr>{{end}}`, true, false},
	{"slice of an unknown part", `<div data-slice="middle" data-file="trace.txt" data-cut="trace">{{.TraceFirst}}</div>`, true, false},
	{"slice with the other part's action", `<div data-slice="last" data-file="trace.txt" data-cut="trace">{{.TraceFirst}}</div>`, true, false},
	{"slice of another file", `<div data-slice="first" data-file="trace.txt.x" data-cut="trace">{{.TraceFirst}}</div>`, true, false},
	{"slice by a path that is no cut", `<div data-slice="first" data-file="trace.txt" data-cut="output">{{.TraceFirst}}</div>`, true, false},
}

func TestReportSlotConventionsMalformed(t *testing.T) {
	for _, c := range slotRows {
		if got := slotProblems(c.src); (len(got) == 0) != c.ok {
			t.Errorf("%s: problems %v, want ok=%v", c.name, got, c.ok)
		}
	}
}

// Every slot path is a path of Report and names what its action names.
func TestReportSlotPaths(t *testing.T) {
	doc := reflect.TypeOf(reportView{}).Field(0).Type.Elem()
	for name, src := range templates(t) {
		for _, p := range pathProblems(src, doc) {
			t.Errorf("%s: %s", name, p)
		}
	}
	// The view: the document plus TraceFirst and TraceLast, so a slice's
	// action resolves only through its own rule.
	view := reflect.TypeOf(reportView{})
	for i := 1; i < view.NumField(); i++ {
		if n := view.Field(i).Name; n != "Shell" && n != "TraceFirst" && n != "TraceLast" {
			t.Errorf("reportView has field %s, which no slot rule covers", n)
		}
	}
	for _, c := range slotRows {
		if got := pathProblems(c.src, doc); (len(got) == 0) != c.pathOK {
			t.Errorf("%s: path problems %v, want ok=%v", c.name, got, c.pathOK)
		}
	}
}

// scriptForbidden are the tokens report.js may not hold outside comments: the
// markup writers, the attribute and address setters, code from text, and a
// scheme. "//" outside comments is checked on its own.
var scriptForbidden = []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval", "Function(", "setAttribute", ".href", ".src", "http:", "https:", "import", "XMLHttpRequest", "WebSocket", "sendBeacon", "location.assign", "location.replace", "location.href", "window.open", "createElement", "srcdoc"}

// scriptSetters is every property report.js may assign to.
var scriptSetters = map[string]bool{"textContent": true, "hidden": true}

var commentRE = regexp.MustCompile(`(?s)/\*.*?\*/`)

// scriptProblems checks a script against scriptForbidden, "//" outside
// comments, and assignments to a property not in scriptSetters.
func scriptProblems(js string) []string {
	var bad []string
	code := commentRE.ReplaceAllString(js, " ")
	if strings.Contains(code, "/*") {
		bad = append(bad, "a comment is not closed")
	}
	if strings.Contains(code, "//") {
		bad = append(bad, `"//" outside a comment`)
	}
	for _, f := range scriptForbidden {
		re := regexp.QuoteMeta(f)
		switch {
		case strings.HasSuffix(f, ":"):
			re = "(?i)" + re // a scheme, in any case
		case f[0] >= 'A' && f[0] <= 'z':
			re = `(^|[^A-Za-z0-9_$])` + re // a word: not the end of a longer one
		}
		if regexp.MustCompile(re).MatchString(code) {
			bad = append(bad, "forbidden token "+f)
		}
	}
	for _, m := range regexp.MustCompile(`\.\s*([A-Za-z_$][A-Za-z0-9_$]*)\s*(=[^=]|\+=)`).FindAllStringSubmatch(code, -1) {
		if !scriptSetters[m[1]] {
			bad = append(bad, "assignment to ."+m[1])
		}
	}
	// The one assignment through an index is to the script's own table of
	// fetched files, got.
	all := len(regexp.MustCompile(`\]\s*(=[^=]|\+=)`).FindAllString(code, -1))
	if own := len(regexp.MustCompile(`(^|[^A-Za-z0-9_$.])got\[[a-z]\]\s*=[^=]`).FindAllString(code, -1)); all != own {
		bad = append(bad, "assignment through an index")
	}
	return bad
}

func TestReportScriptTokens(t *testing.T) {
	js, err := os.ReadFile("report.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "textContent") {
		t.Fatal("report.js has no textContent; the scan is not reading it")
	}
	for _, p := range scriptProblems(string(js)) {
		t.Errorf("report.js: %s", p)
	}
	for _, c := range []struct {
		name, js string
		ok       bool
	}{
		{"clean", `el.textContent = s; /* a // comment, innerHTML */ main.hidden = false;`, true},
		{"comparison", `if (a.b == c) {}`, true},
		{"innerHTML", `el.innerHTML = s;`, false},
		{"outerHTML read", `var x = el.outerHTML;`, false},
		{"insertAdjacentHTML", `el.insertAdjacentHTML("x", s);`, false},
		{"document.write", `document.write(s);`, false},
		{"eval", `eval(s);`, false},
		{"eval with a space", `eval (s);`, false},
		{"Function", `new Function(s)();`, false},
		{"setAttribute", `el.setAttribute("href", s);`, false},
		{"href", `a.href = s;`, false},
		{"src", `img.src = s;`, false},
		{"http", `fetch("http://x");`, false},
		{"https upper case", `fetch("HTTPS://x");`, false},
		{"protocol-relative", `fetch("//x");`, false},
		{"line comment", `x(); // note`, false},
		{"unclosed comment", `x(); /* note`, false},
		{"dynamic import", `import("x");`, false},
		{"createElement", `document.createElement("script");`, false},
		{"assignment to another property", `el.className = s;`, false},
		{"appending to a property", `el.textContent += s; el.title += s;`, false},
		{"assignment through an index", `el["innerText"] = s;`, false},
		{"a word ending in eval", `var retrieval = 1;`, true},
		{"the table of fetched files", `got[n] = b;`, true},
		{"another table beside it", `got[n] = b; x[n] = b;`, false},
	} {
		if got := scriptProblems(c.js); (len(got) == 0) != c.ok {
			t.Errorf("%s: problems %v, want ok=%v", c.name, got, c.ok)
		}
	}
}

// scriptFieldsAllowed are the document names report.js may hold: the format
// it checks, and the cut fields the slice mechanism reads.
var scriptFieldsAllowed = map[string]bool{"format": true, "head_bytes": true, "tail_bytes": true, "bytes": true}

// documentNames is every key the document can hold, at any depth.
func documentNames(t reflect.Type, out map[string]bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		out[jsonName(f)] = true
		switch f.Type.Kind() {
		case reflect.Struct:
			documentNames(f.Type, out)
		case reflect.Slice:
			documentNames(f.Type.Elem(), out)
		}
	}
}

// scriptNames lists the document names a script's code (comments removed)
// holds as a word, less scriptFieldsAllowed.
func scriptNames(js string, names map[string]bool) []string {
	code := commentRE.ReplaceAllString(js, " ")
	var bad []string
	for n := range names {
		if !scriptFieldsAllowed[n] && regexp.MustCompile(`(^|[^A-Za-z0-9_$])`+regexp.QuoteMeta(n)+`($|[^A-Za-z0-9_$])`).MatchString(code) {
			bad = append(bad, n)
		}
	}
	sort.Strings(bad)
	return bad
}

func TestReportScriptNamesNoField(t *testing.T) {
	names := map[string]bool{}
	documentNames(reflect.TypeOf(Report{}), names)
	if len(names) < 35 {
		t.Fatalf("only %d document names; the walk is not reading Report", len(names))
	}
	js, err := os.ReadFile("report.js")
	if err != nil {
		t.Fatal(err)
	}
	if got := scriptNames(string(js), names); len(got) > 0 {
		t.Errorf("report.js names document fields %v", got)
	}
	for _, c := range []struct {
		name, js string
		ok       bool
	}{
		{"cut fields", `num(cut.head_bytes) + num(cut.tail_bytes) + num(cut.bytes) + doc.format`, true},
		{"a field in a comment", `/* the test name */ x();`, true},
		{"a longer word", `var testing = 1, names = [];`, true},
		{"a field", `doc.test`, false},
		{"a nested field", `doc.tool.install_version`, false},
		{"a field as a string", `look(doc, "dirty")`, false},
		{"a list", `doc.files.forEach(f)`, false},
		{"a row field", `item.key`, false},
		{"another cut field", `cut.omitted_lines`, false},
	} {
		if got := scriptNames(c.js, names); (len(got) == 0) != c.ok {
			t.Errorf("%s: names %v, want ok=%v", c.name, got, c.ok)
		}
	}
}

// The script's dataset names and the template's data- attributes are both
// exactly slotKinds: no slot kind is handled on one side only.
func TestReportScriptSlotKinds(t *testing.T) {
	js, err := os.ReadFile("report.js")
	if err != nil {
		t.Fatal(err)
	}
	set := func(re, s string) map[string]bool {
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(s, -1) {
			out[m[1]] = true
		}
		return out
	}
	want := map[string]bool{}
	for k := range slotKinds {
		want[k] = true
	}
	code := commentRE.ReplaceAllString(string(js), " ")
	if got := set(`dataset\.([A-Za-z]+)`, code); !reflect.DeepEqual(got, want) {
		t.Errorf("report.js reads dataset %v, want slotKinds %v", sortedKeys(got), sortedKeys(want))
	}
	if strings.Contains(code, "dataset[") || strings.Contains(code, "getAttribute") {
		t.Error("report.js reads an attribute by a computed name")
	}
	if got := set(`\[data-([a-z]+)`, code); len(got) == 0 {
		t.Error("report.js selects no slot; the selector scan is not reading it")
	} else {
		for k := range got {
			if !want[k] {
				t.Errorf("report.js selects data-%s, not a slot kind", k)
			}
		}
	}
	for name, src := range templates(t) {
		if got := set(`\sdata-([a-z]+)=`, src); !reflect.DeepEqual(got, want) {
			t.Errorf("%s has data- attributes %v, want slotKinds %v", name, sortedKeys(got), sortedKeys(want))
		}
	}
}

// networkImport reports whether an import path reaches the network or runs a
// program.
func networkImport(path string) bool {
	return path == "net" || strings.HasPrefix(path, "net/") || path == "os/exec" || path == "plugin"
}

// No non-test file of viewer imports a network package or os/exec: the
// package renders pages; serving them is the caller's.
func TestViewerImportsNoNetwork(t *testing.T) {
	srcs, err := filepath.Glob("*.go")
	if err != nil || len(srcs) == 0 {
		t.Fatalf("no sources: %v", err)
	}
	n := 0
	for _, src := range srcs {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), src, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			n++
			p, _ := strconv.Unquote(imp.Path.Value)
			if networkImport(p) {
				t.Errorf("%s imports %s", src, p)
			}
		}
	}
	if n < 5 {
		t.Fatalf("only %d imports found; the scan is not reading the package", n)
	}
	for p, bad := range map[string]bool{"net": true, "net/http": true, "net/http/httptest": true, "os/exec": true, "plugin": true,
		"network": false, "nett": false, "os": false, "os/execx": false, "golang.org/x/net/html": false, "netip": false} {
		if networkImport(p) != bad {
			t.Errorf("networkImport(%q) = %v, want %v", p, !bad, bad)
		}
	}
}
