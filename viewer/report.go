package viewer

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// reportFS holds the report page's template and the two assets the browser
// renderer adds to it. A bundle holds none of them: they reach a site through
// `serve` or its export (SPEC.md).
//
//go:embed report.html report.js report.css
var reportFS embed.FS

// ReportFormat is the document format this build writes: the newest
// reportFormats row.
const ReportFormat = "mangosim-report/1"

// reportFormat is one document format this build reads and renders.
type reportFormat struct {
	name     string             // the document's "format" value, matched exactly
	template string             // the page template's file name in reportFS
	fixture  string             // the row's worked example (run.json, trace.txt), a directory under testdata/
	tmpl     *template.Template // template, parsed once at init
}

// reportFormats is every format this build reads, one row each. Dropping a
// row drops a format; adding a field to Report adds a row (the reader refuses
// unknown fields). TestReportFormatsHaveFixtures holds each row to its
// template, fixture and shell golden.
var reportFormats = parseFormats([]reportFormat{
	{name: ReportFormat, template: "report.html", fixture: "testdata/report/v1"},
})

// reportFuncs are the template's functions: data-if's truth rule and its
// negation, the same rule report.js applies, and unlinked, the rows of a list
// whose element leaves names out (data-except).
var reportFuncs = template.FuncMap{"on": slotOn, "off": func(v any) bool { return !slotOn(v) }, "unlinked": unlinked}

func parseFormats(rows []reportFormat) []reportFormat {
	for i := range rows {
		rows[i].tmpl = template.Must(template.New(rows[i].template).Funcs(reportFuncs).ParseFS(reportFS, rows[i].template))
	}
	return rows
}

func lookupFormat(name string) *reportFormat {
	for i := range reportFormats {
		if reportFormats[i].name == name {
			return &reportFormats[i]
		}
	}
	return nil
}

// slotOn is the truth rule of a data-if or data-unless slot, the same in
// report.js: true, a string other than "" and "0", or a non-zero integer
// (which the document holds as a decimal string). Anything else is false.
func slotOn(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != "" && x != "0"
	case int64:
		return x != 0
	case uint64:
		return x != 0
	}
	return false
}

// maxInlineTrace is the largest trace (in bytes) a page shows whole, and the
// most it shows of a longer one (Cut, CheckCut). report.html states it again
// as the static data-cap attribute, which report.js reads.
const maxInlineTrace = 4 << 20

// traceEdgeLines is how many lines of a cut trace the page keeps at each end.
const traceEdgeLines = 2000

// ReportLinks is every relative name the report template references: href,
// src, data-file and data-doc values. They are the routes a server of a
// bundle answers (the bundle's files, the two pages and the two assets);
// TestReportLinks requires the template's references to equal this list.
var ReportLinks = []string{"client.html", "index.html", "report.css", "report.js", "run.json", "test.wasm", "trace.txt"}

// noteLinks are the bundle files the page's bundle-files sentence links to.
// The sentence then names, as text and in the document's order, every file of
// the document's list that is not one of them (unlinked; on the shell
// report.js leaves the same names out by the list's data-except), so a reader
// who takes what the sentence names gets a bundle that replays. A file a
// bundle may lack is never linked: the link would be dead without the file.
// TestReportLinks holds the sentence's links and TestReportSlotPaths the
// data-except to this list.
var noteLinks = []string{"run.json", "test.wasm", "trace.txt"}

// unlinked is the files of list whose name noteLinks does not hold, in the
// list's order. report.js makes the same comparison for the shell: a row is
// left out when its first field, the name, is one of data-except's names.
func unlinked(files []ReportFile) []ReportFile {
	var out []ReportFile
	for _, f := range files {
		if !slices.Contains(noteLinks, f.Name) {
			out = append(out, f)
		}
	}
	return out
}

// reportAssets is what ReportAsset serves: the browser renderer and the style
// sheet both pages load.
var reportAssets = []string{"report.js", "report.css"}

// Report is the report document, run.json in a bundle: one run of
// `mangosim exec` that failed and reproduced. It is the one source of the
// format; DecodeReport is its one reader. Every scalar a page shows is a JSON
// string or a boolean (integers carry the ",string" tag, since a browser
// rounds a JSON number above 2^53), and every list is an array, never an
// object, so a browser keeps its order.
type Report struct {
	Format string       `json:"format"`      // the format's name and version, a reportFormats row; DecodeReport refuses any other
	Kind   string       `json:"kind"`        // the run's kind; "exec" (a mangosim exec run) is the only one
	Repo   string       `json:"repo"`        // URL of the project under test, without userinfo; shown as text, never as a link
	Commit string       `json:"commit"`      // the commit the package directory was at
	Dirty  bool         `json:"dirty"`       // the package directory had uncommitted changes; false = no warning
	Pkg    string       `json:"pkg"`         // the package under test, module-relative, from the trace header
	Test   string       `json:"test"`        // the test's name, from the trace header
	Seed   uint64       `json:"seed,string"` // the run's seed, from the trace header
	Class  string       `json:"class"`       // the failure class the reproduction gave
	Reason string       `json:"reason"`      // the failure's text the reproduction gave
	Output ReportText   `json:"output"`      // the run's output, cut by the trace rule above 1 MiB when it was written
	Tool   ReportTool   `json:"tool"`        // the mangosim and Go that recorded the run
	Hashes ReportHashes `json:"hashes"`      // the trace header's three sha256s
	Args   []ReportKV   `json:"args"`        // the header's arguments, in recorded order; [] = none
	Exec   []ReportKV   `json:"exec"`        // the header's exec parameters, sorted by key, host paths blanked; [] = none
	Env    []ReportKV   `json:"env"`         // the guest environment, in recorded order; [] = none
	Files  []ReportFile `json:"files"`       // each bundle file but run.json, in the bundle's table order
	Trace  ReportTrace  `json:"trace"`       // trace.txt's size and the part a page shows inline

	// Analysis is the text of `mangosim report -analysis FILE`, an AI-drafted
	// analysis shown as the page's last section; "" = none, and then no
	// section. The one field that may be absent (CheckAnalysis).
	Analysis string `json:"analysis,omitempty"`
}

// ReportText is a text that may be cut: the whole of it in Head, or its first
// and last lines with the count of lines between.
type ReportText struct {
	Head         string `json:"head"`                 // the text, or its first lines when it is cut
	Tail         string `json:"tail"`                 // the last lines of a cut text; "" = not cut
	OmittedLines int64  `json:"omitted_lines,string"` // lines between Head and Tail; 0 = not cut
}

// ReportTool names the build that recorded the run.
type ReportTool struct {
	Host           string `json:"host"`            // host.HostVersion() of the recording build
	ModuleVersion  string `json:"module_version"`  // mangosim's module version from its build info, as stamped ("(devel)" included)
	InstallVersion string `json:"install_version"` // Host when it is a release (InstallVersion), else "" (an older writer: ModuleVersion when a release): non-empty prints the go install line, empty the build line
	Go             string `json:"go"`              // the Go toolchain the recording build was built with
	OS             string `json:"os"`              // runtime.GOOS of the recording machine
	Arch           string `json:"arch"`            // runtime.GOARCH of the recording machine
}

// ReportHashes are the trace header's sha256s, lowercase hex.
type ReportHashes struct {
	Guest string `json:"guest"` // the test binary's, the header's guest_sha256
	Mount string `json:"mount"` // the package directory's, the header's mount_sha256
	Trace string `json:"trace"` // the trace body's: the run's identity
}

// ReportKV is one row of an ordered key/value list. A list of these, never a
// map, so both renderers keep the recorded order.
type ReportKV struct {
	Key   string `json:"key"`   // the name
	Value string `json:"value"` // its value
}

// ReportFile is one row of the bundle's file table.
type ReportFile struct {
	Name   string `json:"name"`        // file name inside the bundle
	SHA256 string `json:"sha256"`      // lowercase hex sha256 of the file
	Size   int64  `json:"size,string"` // size in bytes
}

// ReportTrace is trace.txt's size and the cut a page shows: bytes
// [0, HeadBytes) and the last TailBytes. Cut computes it once, when the bundle
// is written; renderers only check it (CheckCut) and apply it.
type ReportTrace struct {
	Bytes        int64 `json:"bytes,string"`         // trace.txt's length
	Lines        int64 `json:"lines,string"`         // trace.txt's line count (a last line without a newline counts)
	HeadBytes    int64 `json:"head_bytes,string"`    // bytes shown from the start; Bytes when the trace is whole
	TailBytes    int64 `json:"tail_bytes,string"`    // bytes shown from the end; 0 when the trace is whole
	OmittedLines int64 `json:"omitted_lines,string"` // lines between the two parts; 0 when the trace is whole
}

// ErrReportFormat is wrapped by DecodeReport's refusal of a format this build
// does not read, and by the renderers' refusal of one.
var ErrReportFormat = errors.New("unknown report format")

// ErrCut is wrapped by CheckCut's refusal.
var ErrCut = errors.New("the document's trace cut does not fit trace.txt")

// decimalRE is the one form of an integer in the document: no sign, no
// leading zero, no space, so both renderers show the same digits.
var decimalRE = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// DecodeReport is the one reader of a report document. It refuses, in this
// order: input that is not one JSON value; text that is not valid UTF-8, or a
// \uD800-\uDFFF escape that is not half of a pair (encoding/json and a
// browser's JSON.parse read those differently, so the two renderers would show
// different strings); a format that is not a
// reportFormats row (ErrReportFormat); an unknown field or a value of the
// wrong JSON type (a number where a decimal string is required, an object
// where a list is); a field that is missing (other than analysis, the one
// optional field), null, or spelled in another case; an integer that is not
// a plain decimal string; a kind other than "exec"; a tool field outside its
// value rule (checkTool); a hashes value that is not a lowercase hex sha256
// (checkHashes); a present analysis outside its limits (CheckAnalysis).
// Right after the format, it refuses a key or string value with a rune that
// is not graphic (CheckGraphic), other than in the run's own text
// (ReportFreeText).
func DecodeReport(r io.Reader) (*Report, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil, fmt.Errorf("run.json is not one JSON value: %w", err)
	}
	if err := checkText(data); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	obj, ok := tree.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("run.json is not a JSON object")
	}
	if f, ok := obj["format"].(string); !ok || lookupFormat(f) == nil {
		got := "missing"
		if b, err := json.Marshal(obj["format"]); err == nil && obj["format"] != nil {
			got = string(b)
		}
		if !isGraphic(got) {
			// JSON leaves DEL and format characters (a bidi override)
			// as they are: this refusal precedes CheckGraphic.
			got = strconv.QuoteToASCII(got)
		}
		return nil, fmt.Errorf("%w: its format is %s and this mangosim reads %s", ErrReportFormat, got, formatNames())
	}
	// Before the typed decode: its refusal may print a key as it is
	// (encoding/json's unknown field). The format refusal above prints the
	// format JSON-quoted.
	if err := CheckGraphic(tree, reportFreeText); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	var doc Report
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	if err := checkShape(tree, reflect.TypeOf(doc), ""); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	if doc.Kind != "exec" {
		return nil, fmt.Errorf("run.json: kind is %q, want \"exec\"", doc.Kind)
	}
	if err := checkTool(doc.Tool); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	if err := checkHashes(doc.Hashes); err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	if _, ok := obj["analysis"]; ok {
		if err := CheckAnalysis(doc.Analysis); err != nil {
			return nil, fmt.Errorf("run.json: analysis %w", err)
		}
	}
	return &doc, nil
}

// MaxAnalysisBytes is the largest analysis, in bytes, a document holds: the
// limit `mangosim report -analysis` and DecodeReport both apply (CheckAnalysis).
const MaxAnalysisBytes = 64 << 10

// CheckAnalysis refuses an analysis outside the limits `mangosim report
// -analysis` and DecodeReport share, so a bundle edited by hand meets the
// flag's: text with no visible character (empty, white space or format
// characters only), the text "0" (the slot rule, slotOn, reads it as off, so
// neither renderer would show it), text that is not valid UTF-8, and text
// over MaxAnalysisBytes. The refusal names the rule, never the text, which
// may span lines. The callers prefix it: what was refused and where.
func CheckAnalysis(s string) error {
	// A visible character is a graphic one that is not a space.
	visible := func(r rune) bool { return unicode.IsGraphic(r) && !unicode.IsSpace(r) }
	switch {
	case !strings.ContainsFunc(s, visible):
		return errors.New("is empty or holds no visible character")
	case !slotOn(s):
		return errors.New(`is "0", which a page reads as no analysis`)
	case !utf8.ValidString(s):
		return errors.New("is not valid UTF-8")
	case len(s) > MaxAnalysisBytes:
		return fmt.Errorf("is %d bytes, over the %d-byte limit", len(s), MaxAnalysisBytes)
	}
	return nil
}

// Value rules for the fields mangosim replay <bundle-dir> prints as text and the
// page prints as its reproduce block (RR4: a bundle someone sends you): each
// is a value the writer can produce, never a line break, an escape byte or a
// shell metacharacter. versionTokenRE is a build identity token:
// host.HostVersion's forms (a revision, "+dirty", a module version,
// "exe:<hex>", "unknown") and a Go toolchain name.
var (
	platformRE     = regexp.MustCompile(`^[a-z0-9]+$`)
	versionTokenRE = regexp.MustCompile(`^[0-9A-Za-z.+_:/-]+$`)

	// goTokenRE is a token of runtime.Version: a versionTokenRE token whose
	// GOEXPERIMENT list may hold commas ("go1.27.3-X:arenas,cgocheck2").
	goTokenRE   = `[0-9A-Za-z.+_:/-]+(,[0-9A-Za-z.+_:/-]+)*`
	goVersionRE = regexp.MustCompile(`^` + goTokenRE + `( ` + goTokenRE + `)*$`)
	goOneRE     = regexp.MustCompile(`^` + goTokenRE + `$`)

	// hashRE is a sha256 as the writer prints it.
	hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// checkTool refuses a tool field outside its value rule: os and arch are a
// GOOS/GOARCH word; install_version is InstallVersion(host), the value the
// writer gives it, or InstallVersion(module_version), the value writers
// before the host tie gave it, so the install line names the recording
// build's own release or is absent; host is one versionTokenRE token; go is
// runtime.Version's shape (tokens
// joined by single spaces: a devel toolchain or a GOEXPERIMENT suffix, whose
// list may hold commas), and one token when install_version is set, since the
// install line passes it to GOTOOLCHAIN. The value is quoted in the refusal,
// so the refusal adds no line or escape either.
func checkTool(t ReportTool) error {
	switch {
	case !platformRE.MatchString(t.OS):
		return fmt.Errorf("tool.os is %q, want a GOOS word ([a-z0-9]+)", t.OS)
	case !platformRE.MatchString(t.Arch):
		return fmt.Errorf("tool.arch is %q, want a GOARCH word ([a-z0-9]+)", t.Arch)
	case t.InstallVersion != InstallVersion(t.Host) && t.InstallVersion != InstallVersion(t.ModuleVersion):
		return fmt.Errorf("tool.install_version is %q; module_version %q makes it %q, host %q makes it %q", t.InstallVersion, t.ModuleVersion, InstallVersion(t.ModuleVersion), t.Host, InstallVersion(t.Host))
	case !versionTokenRE.MatchString(t.Host):
		return fmt.Errorf("tool.host is %q, want one build revision or version token", t.Host)
	case !goVersionRE.MatchString(t.Go):
		return fmt.Errorf("tool.go is %q, want a Go toolchain version", t.Go)
	case t.InstallVersion != "" && !goOneRE.MatchString(t.Go):
		return fmt.Errorf("tool.go is %q with an install_version, want one toolchain name for GOTOOLCHAIN", t.Go)
	}
	return nil
}

// checkHashes refuses a hashes value that is not a lowercase hex sha256
// (hashRE): mangosim replay prints the header's copies when the build or the
// mount differs.
func checkHashes(h ReportHashes) error {
	for _, f := range []struct {
		name string // the key under hashes, named in the refusal
		v    string // its value as the document has it
	}{{"guest", h.Guest}, {"mount", h.Mount}, {"trace", h.Trace}} {
		if !hashRE.MatchString(f.v) {
			return fmt.Errorf("hashes.%s is %q, want a lowercase hex sha256", f.name, f.v)
		}
	}
	return nil
}

// ReportFreeText is every document path whose value is the run's own text,
// which may span lines and hold any character the test printed: CheckGraphic
// does not apply to these values. mangosim replay never prints them, and the page
// prints them as escaped text. reportFreeText is the table; ReportFreeText
// returns a copy, so no caller can change what DecodeReport accepts.
var reportFreeText = map[string]bool{"reason": true, "output.head": true, "output.tail": true, "analysis": true}

// ReportFreeText returns a new map of the document paths whose value is the
// run's own text (reportFreeText).
func ReportFreeText() map[string]bool {
	m := make(map[string]bool, len(reportFreeText))
	for k, v := range reportFreeText {
		m[k] = v
	}
	return m
}

// CheckGraphic refuses a decoded JSON value (encoding/json's any form) with a
// key or string value holding a rune that is not graphic (unicode.IsGraphic,
// the rule a test name had before: no line break, tab, escape byte or format
// character such as a bidi override), so a document or trace header someone
// sends cannot add a line or a terminal escape to what mangosim prints. free
// holds the paths (dotted keys, "[i]" for an array element) whose values may
// hold any text. The refusal names the path and quotes the value.
func CheckGraphic(v any, free map[string]bool) error {
	return checkGraphic(v, "", free)
}

func checkGraphic(v any, path string, free map[string]bool) error {
	switch v := v.(type) {
	case string:
		if !free[path] && !isGraphic(v) {
			return fmt.Errorf("%s is %q, want graphic characters only", path, v)
		}
	case []any:
		for i, e := range v {
			if err := checkGraphic(e, fmt.Sprintf("%s[%d]", path, i), free); err != nil {
				return err
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !isGraphic(k) {
				where := "the top level"
				if path != "" {
					where = path
				}
				return fmt.Errorf("a key in %s is %q, want graphic characters only", where, k)
			}
			p := k
			if path != "" {
				p = path + "." + k
			}
			if err := checkGraphic(v[k], p, free); err != nil {
				return err
			}
		}
	}
	return nil
}

// isGraphic reports whether every rune of s is graphic.
func isGraphic(s string) bool {
	for _, r := range s {
		if !unicode.IsGraphic(r) {
			return false
		}
	}
	return true
}

// checkText refuses what encoding/json reads one way and a browser another:
// bytes that are not valid UTF-8 (the first replaces each bad byte, the second
// each maximal bad run), and a \uD800-\uDFFF escape that is not a high half
// followed at once by a low half (the first makes U+FFFD, the second keeps the
// lone half). data is already known to be one JSON value, so every backslash
// in a string starts a well-formed escape.
func checkText(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("is not valid UTF-8")
	}
	inString := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case !inString:
			inString = c == '"'
		case c == '"':
			inString = false
		case c == '\\':
			if data[i+1] != 'u' {
				i++ // the escaped byte: an escaped quote or backslash is not syntax
				continue
			}
			u := hex4(data[i+2 : i+6])
			i += 5
			switch {
			case u >= 0xDC00 && u <= 0xDFFF:
				return fmt.Errorf("has the lone surrogate escape \\u%04x", u)
			case u >= 0xD800 && u <= 0xDBFF:
				if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
					return fmt.Errorf("has the lone surrogate escape \\u%04x", u)
				}
				if lo := hex4(data[i+3 : i+7]); lo < 0xDC00 || lo > 0xDFFF {
					return fmt.Errorf("has the lone surrogate escape \\u%04x", u)
				}
				i += 6
			}
		}
	}
	return nil
}

// hex4 is the value of four hex digits.
func hex4(b []byte) rune {
	var r rune
	for _, c := range b {
		switch {
		case c >= 'a':
			c -= 'a' - 10
		case c >= 'A':
			c -= 'A' - 10
		default:
			c -= '0'
		}
		r = r<<4 | rune(c)
	}
	return r
}

func formatNames() string {
	var n []string
	for _, f := range reportFormats {
		n = append(n, f.name)
	}
	return strings.Join(n, ", ")
}

// checkShape walks the decoded JSON tree beside t and refuses what
// encoding/json lets through: a field that is missing (unless it may be,
// optional) or null, a key that matches a field only without regard to case
// (encoding/json takes it, a browser does not), and an integer that is not
// a plain decimal string. A value of the wrong JSON type is the decoder's to
// refuse, so the walk skips it.
func checkShape(v any, t reflect.Type, path string) error {
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		names := map[string]bool{}
		for i := 0; i < t.NumField(); i++ {
			names[jsonName(t.Field(i))] = true
		}
		for k := range obj {
			for n := range names {
				if k != n && strings.EqualFold(k, n) {
					return fmt.Errorf("key %q is %q in another case", join(path, k), join(path, n))
				}
			}
		}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			p := join(path, jsonName(f))
			fv, ok := obj[jsonName(f)]
			if !ok && optional(f) {
				continue
			}
			if !ok {
				return fmt.Errorf("%s is missing", p)
			}
			if fv == nil {
				return fmt.Errorf("%s is null", p)
			}
			if strings.HasSuffix(f.Tag.Get("json"), ",string") {
				if s, ok := fv.(string); ok && !decimalRE.MatchString(s) {
					return fmt.Errorf("%s is %q, want a decimal string with no sign or leading zero", p, s)
				}
				continue
			}
			if err := checkShape(fv, f.Type, p); err != nil {
				return err
			}
		}
	case reflect.Slice:
		list, _ := v.([]any)
		for i, e := range list {
			if err := checkShape(e, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// jsonName is f's key in the document: its json tag's name.
func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name
}

// optional reports whether f may be absent from the document: its json tag
// has the omitempty option, so absent is its zero value and null is still
// refused.
func optional(f reflect.StructField) bool {
	_, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
	return strings.Contains(opts, "omitempty")
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// Cut computes the part of a trace a page shows. A trace of at most
// maxInlineTrace bytes is shown whole. A longer one is cut: its first and its
// last lines, at most traceEdgeLines each and at most maxInlineTrace/2 bytes
// each (so a trace of few, very long lines is cut too), and the count of the
// lines between. The report command calls it once, on the trace as written.
func Cut(trace []byte) ReportTrace {
	c := ReportTrace{Bytes: int64(len(trace)), Lines: int64(bytes.Count(trace, []byte("\n")))}
	if len(trace) > 0 && trace[len(trace)-1] != '\n' {
		c.Lines++
	}
	if len(trace) <= maxInlineTrace {
		c.HeadBytes = c.Bytes
		return c
	}
	lines := bytes.SplitAfter(trace, []byte("\n"))
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	h, hb := 0, 0
	for h < len(lines) && h < traceEdgeLines && hb+len(lines[h]) <= maxInlineTrace/2 {
		hb += len(lines[h])
		h++
	}
	// No check that head and tail do not meet: both are at most half the
	// cap in bytes and the trace is over the cap, so they cannot.
	t, tb := 0, 0
	for t < traceEdgeLines && tb+len(lines[len(lines)-1-t]) <= maxInlineTrace/2 {
		tb += len(lines[len(lines)-1-t])
		t++
	}
	c.HeadBytes, c.TailBytes, c.OmittedLines = int64(hb), int64(tb), int64(len(lines)-h-t)
	return c
}

// CheckCut is the one guard on a stored cut, which RenderReport and the
// bundle reader call and report.js repeats: neither part is negative,
// head_bytes + tail_bytes <= maxInlineTrace, head_bytes + tail_bytes <= the
// file's length, and bytes == the file's length.
func CheckCut(c ReportTrace, fileLen int64) error {
	h, t := c.HeadBytes, c.TailBytes
	switch {
	case h < 0 || t < 0:
		return fmt.Errorf("%w: head_bytes %d and tail_bytes %d, want both >= 0", ErrCut, h, t)
	case t > maxInlineTrace-h: // h+t > cap, without overflow
		return fmt.Errorf("%w: head_bytes %d + tail_bytes %d is over the %d-byte cap", ErrCut, h, t, maxInlineTrace)
	case h+t > fileLen:
		return fmt.Errorf("%w: head_bytes %d + tail_bytes %d is over trace.txt's %d bytes", ErrCut, h, t, fileLen)
	case c.Bytes != fileLen:
		return fmt.Errorf("%w: trace.bytes is %d, trace.txt has %d", ErrCut, c.Bytes, fileLen)
	}
	return nil
}

// reportView is what the template runs on: the document, whether this is the
// shell, and the two parts of the trace the stored cut names.
type reportView struct {
	*Report
	Shell      bool   // render the shell: every optional part present, rows as <template>, the script and its policy
	TraceFirst string // trace bytes [0, head_bytes); "" in the shell
	TraceLast  string // the last tail_bytes of the trace; "" in the shell
}

// RenderReport writes the server-rendered report page for r, whose trace.txt
// is trace: the format row's template, no script. The same input gives the
// same bytes. A format this build does not read and a cut that fails
// CheckCut are refused before anything is written; any other error is w's.
func RenderReport(w io.Writer, r *Report, trace []byte) error {
	f := lookupFormat(r.Format)
	if f == nil {
		return fmt.Errorf("%w: %q", ErrReportFormat, r.Format)
	}
	if err := CheckCut(r.Trace, int64(len(trace))); err != nil {
		return err
	}
	n := int64(len(trace))
	v := reportView{Report: r, TraceFirst: string(trace[:r.Trace.HeadBytes]), TraceLast: string(trace[n-r.Trace.TailBytes:])}
	return f.tmpl.Execute(w, v)
}

// RenderReportShell writes the shell of format's page: the same template run
// with no data, every slot empty, every optional part present, each list's
// row as a <template>, and the script that fills it in a browser from the
// page's sibling files.
func RenderReportShell(w io.Writer, format string) error {
	f := lookupFormat(format)
	if f == nil {
		return fmt.Errorf("%w: %q", ErrReportFormat, format)
	}
	r := Report{Format: format}
	v := reflect.ValueOf(&r).Elem()
	for i := 0; i < v.NumField(); i++ {
		if fv := v.Field(i); fv.Kind() == reflect.Slice {
			fv.Set(reflect.MakeSlice(fv.Type(), 1, 1))
		}
	}
	return f.tmpl.Execute(w, reportView{Report: &r, Shell: true})
}

// ReportAsset returns one of the files both pages load beside them
// (reportAssets: report.js, report.css). Any other name is an error.
func ReportAsset(name string) ([]byte, error) {
	for _, a := range reportAssets {
		if a == name {
			return reportFS.ReadFile(a)
		}
	}
	return nil, fmt.Errorf("no report asset %q", name)
}

// InstallVersion is the document's install_version for a build's module
// version: v when `go install ...@v` can fetch it (a release or pre-release
// that names a tag), else "".
func InstallVersion(v string) string {
	if releaseVersion(v) {
		return v
	}
	return ""
}

// releaseRE is a release version: vMAJOR.MINOR.PATCH with an optional
// pre-release suffix of letters, digits, dots and dashes.
var releaseRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

// pseudoRE is a pseudo-version, the version Go stamps on a commit that has no
// tag (a checkout build on Go 1.24+): vX.0.0-<14 digits>-<revision>,
// vX.Y.Z-pre.0.<14 digits>-<revision> and vX.Y.Z-0.<14 digits>-<revision>,
// where pre may hold dots. The revision is Go's own rule for the part after
// the last dash (golang.org/x/mod/module, pseudoVersionRE): one or more ASCII
// letters and digits, of any length, not only the 12 lowercase hex of a git
// commit. Go also allows a "+build" suffix after it; releaseRE refuses "+", so
// releaseVersion is false for such a version either way and the suffix is
// not repeated here.
var pseudoRE = regexp.MustCompile(`^v[0-9]+\.(?:0\.0-|[0-9]+\.[0-9]+-(?:[0-9A-Za-z.-]*\.)?0\.)[0-9]{14}-[A-Za-z0-9]+$`)

// releaseVersion reports whether v can be given to `go install ...@v`: a
// release or pre-release version that names a tag. "(devel)", "", a
// pseudo-version (a commit, maybe one never pushed) and anything else are not.
func releaseVersion(v string) bool { return releaseRE.MatchString(v) && !pseudoRE.MatchString(v) }
