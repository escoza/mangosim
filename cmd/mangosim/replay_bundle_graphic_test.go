package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// strSite is one string position in a document or trace header: its JSON
// path as viewer.CheckGraphic names it, whether it is a map key, and a setter
// that puts v there in an addressable root value.
type strSite struct {
	path string
	key  bool
	set  func(root reflect.Value, v string)
}

// stringSites walks typ's fields by reflection and returns every string
// position a value of it holds (this test's own walk, independent of the
// checker's): each string field; each element of a slice, or one appended
// element of an empty one; each key and value of a map[string]string; the
// fields behind a nil pointer, which the setter allocates. Any other map or
// an interface fails the test, so a new field of a new shape needs a row
// form here before it passes.
func stringSites(t *testing.T, v reflect.Value, path string, nav func(root reflect.Value) reflect.Value) []strSite {
	t.Helper()
	join := func(name string) string {
		if path == "" {
			return name
		}
		return path + "." + name
	}
	var out []strSite
	switch v.Kind() {
	case reflect.String:
		out = append(out, strSite{path: path, set: func(root reflect.Value, s string) { nav(root).SetString(s) }})
	case reflect.Pointer:
		e := v
		if v.IsNil() {
			e = reflect.New(v.Type().Elem())
		}
		out = stringSites(t, e.Elem(), path, func(root reflect.Value) reflect.Value {
			p := nav(root)
			if p.IsNil() {
				p.Set(reflect.New(p.Type().Elem()))
			}
			return p.Elem()
		})
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			i := i
			out = append(out, stringSites(t, v.Field(i), join(name), func(root reflect.Value) reflect.Value { return nav(root).Field(i) })...)
		}
	case reflect.Slice:
		n := v.Len()
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			i := i
			e := reflect.New(v.Type().Elem()).Elem()
			if i < v.Len() {
				e = v.Index(i)
			}
			out = append(out, stringSites(t, e, path+"["+strconv.Itoa(i)+"]", func(root reflect.Value) reflect.Value {
				s := nav(root)
				for s.Len() <= i {
					s.Set(reflect.Append(s, reflect.New(s.Type().Elem()).Elem()))
				}
				return s.Index(i)
			})...)
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.Type().Elem().Kind() != reflect.String {
			t.Fatalf("%s: a %s: add its row form to stringSites", path, v.Type())
		}
		var keys []string
		for _, k := range v.MapKeys() {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		for _, k := range keys {
			k := k
			out = append(out, strSite{path: join(k), set: func(root reflect.Value, s string) {
				m := nav(root)
				c := reflect.MakeMap(m.Type())
				for _, kk := range m.MapKeys() {
					c.SetMapIndex(kk, m.MapIndex(kk))
				}
				c.SetMapIndex(reflect.ValueOf(k), reflect.ValueOf(s))
				m.Set(c)
			}})
			out = append(out, strSite{path: path, key: true, set: func(root reflect.Value, s string) {
				m := nav(root)
				c := reflect.MakeMap(m.Type())
				for _, kk := range m.MapKeys() {
					if kk.String() != k {
						c.SetMapIndex(kk, m.MapIndex(kk))
					}
				}
				c.SetMapIndex(reflect.ValueOf(k+s), m.MapIndex(reflect.ValueOf(k)))
				m.Set(c)
			}})
		}
	case reflect.Interface:
		t.Fatalf("%s: an interface: add its row form to stringSites", path)
	}
	return out
}

// TestReplayBundleGraphicFields is B1's class (RR4): no string of a bundle's
// document or trace header reaches the terminal as it is. One row per string
// position of both, found by reflection over a real bundle's values (so a new
// field gets a row without an edit here), each holding a line break, a forged
// verdict line and an ESC sequence: replay exits 2 with the refusal naming the
// position, and neither stdout nor stderr holds an ESC byte or the forged line.
// The run's own text (viewer.ReportFreeText) is replayed instead, and printed
// by no line.
func TestReplayBundleGraphicFields(t *testing.T) {
	dir, _ := rrBundle(t)
	const forged = "mangosim replay: exec:TestFail seed 1: identical trace 00; class fail"
	nl, esc := string(rune(0x0a)), string(rune(0x1b))
	payload := nl + forged + esc + "[2K"
	clean := func(t *testing.T, so, se string) {
		t.Helper()
		all := so + se
		if strings.ContainsRune(all, 0x1b) || strings.Contains(all, nl+forged) || strings.HasPrefix(all, forged) {
			t.Errorf("output holds the forged line or an ESC byte:\nstdout %q\nstderr %q", so, se)
		}
	}
	free := map[string]bool{"reason": true, "output.head": true, "output.tail": true, "analysis": true}
	if !reflect.DeepEqual(free, viewer.ReportFreeText()) {
		t.Errorf("viewer.ReportFreeText() is %v; this test's free-text paths are %v", viewer.ReportFreeText(), free)
	}

	doc := readDoc(t, dir)
	docSites := stringSites(t, reflect.ValueOf(doc).Elem(), "", func(r reflect.Value) reflect.Value { return r })
	for _, s := range docSites {
		t.Run("run.json/"+s.path, func(t *testing.T) {
			b := copyDir(t, dir)
			forgeBundle(t, b, nil, func(d *viewer.Report) { s.set(reflect.ValueOf(d).Elem(), payload) })
			rc, so, se := runReplay(b)
			clean(t, so, se)
			if s.path == "format" {
				// The format is checked first, JSON-quoted (an unknown
				// format names the formats this build reads).
				if want := "unknown report format: its format is "; rc != 2 || so != "" || !strings.Contains(se, want) {
					t.Errorf("exit %d, stdout %q, stderr %q; want 2, nothing, %q", rc, so, se, want)
				}
				return
			}
			if free[s.path] {
				if rc != 1 || strings.Contains(se, "graphic") {
					t.Errorf("free text: exit %d, stderr %q; want 1 (replayed)", rc, se)
				}
				return
			}
			if want := "run.json: " + s.path + " is "; rc != 2 || so != "" || !strings.Contains(se, want) || !strings.Contains(se, "want graphic characters only") {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2, nothing, a refusal naming %q", rc, so, se, want)
			}
		})
	}

	h, _, err := host.ReadTraceFile([]byte(mustRead(t, filepath.Join(dir, bundleName(roleTrace)))), host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	// Header fields host.ReadTraceFile checks itself, with the refusal it
	// prints (the value %q-quoted).
	parserRefuses := map[string]string{
		"disk":         "bad trace header (written by another mangosim?): unknown disk model ",
		"trace_sha256": "trace body does not match its header (edited or truncated): body sha256 ",
	}
	hdrSites := stringSites(t, reflect.ValueOf(&h).Elem(), "", func(r reflect.Value) reflect.Value { return r })
	for _, s := range hdrSites {
		name := "trace.txt/" + s.path
		want := "trace.txt header: " + s.path + " is "
		if s.key {
			name += "/key"
			want = "trace.txt header: a key in " + s.path + " is "
		}
		t.Run(name, func(t *testing.T) {
			b := copyDir(t, dir)
			edit := setHeader(t, func(h *host.Header) { s.set(reflect.ValueOf(h).Elem(), payload) })
			if s.path == "trace_sha256" {
				// Marshal writes it from the body: forge the header's text.
				edit = func(tr []byte) []byte {
					j, _ := json.Marshal(payload)
					old := []byte(`"trace_sha256":"` + h.TraceSHA256 + `"`)
					if bytes.Count(tr, old) != 1 {
						t.Fatalf("trace.txt does not hold %s once", old)
					}
					return bytes.Replace(tr, old, append([]byte(`"trace_sha256":`), j...), 1)
				}
			}
			forgeBundle(t, b, edit, nil)
			rc, so, se := runReplay(b)
			clean(t, so, se)
			if why, ok := parserRefuses[s.path]; ok {
				// The header parser refuses it first, the value quoted.
				if rc != 2 || so != "" || !strings.Contains(se, why) {
					t.Errorf("exit %d, stdout %q, stderr %q; want 2, nothing, the parser's %q", rc, so, se, why)
				}
				return
			}
			if rc != 2 || so != "" || !strings.Contains(se, want) || !strings.Contains(se, "want graphic characters only") {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2, nothing, a refusal naming %q", rc, so, se, want)
			}
		})
	}
	for _, p := range []string{"exec.pkg", "exec.pkg_rel", "exec.mount_sha256", "guest_sha256", "trace_sha256", "target", "go", "host"} {
		found := false
		for _, s := range hdrSites {
			found = found || s.path == p
		}
		if !found {
			t.Errorf("no header row for %s: the bundle's header has no such field", p)
		}
	}
}

// TestReplayBundleForgedPairs: the review's forms, with both copies of a
// field (document and header) forged so every pair agrees, and the header
// target's guard: each refused (exit 2) with no forged line and no ESC byte.
func TestReplayBundleForgedPairs(t *testing.T) {
	dir, _ := rrBundle(t)
	const forged = "mangosim replay: exec:TestFail seed 1: identical trace 00; class fail"
	nl, esc := string(rune(0x0a)), string(rune(0x1b))
	bad := "ab" + nl + forged + esc + "[2K"
	setExec := func(d *viewer.Report, k, v string) {
		for i := range d.Exec {
			if d.Exec[i].Key == k {
				d.Exec[i].Value = v
			}
		}
	}
	rows := []struct {
		name  string
		trace func([]byte) []byte
		doc   func(*viewer.Report)
		want  string
	}{
		{"hashes.guest", setHeader(t, func(h *host.Header) { h.GuestSHA256 = bad }), func(d *viewer.Report) { d.Hashes.Guest = bad }, "run.json: hashes.guest is "},
		{"hashes.mount", setHeader(t, func(h *host.Header) {
			h.Exec = mapCopy(h.Exec)
			h.Exec["mount_sha256"] = bad
		}), func(d *viewer.Report) { d.Hashes.Mount = bad; setExec(d, "mount_sha256", bad) }, "run.json: exec["},
		{"exec pkg and pkg_rel", setHeader(t, func(h *host.Header) {
			h.Exec = mapCopy(h.Exec)
			h.Exec["pkg"], h.Exec["pkg_rel"] = "x"+bad, "nope"+nl+forged
		}), func(d *viewer.Report) {
			d.Pkg = "./nope" + nl + forged
			setExec(d, "pkg", "x"+bad)
			setExec(d, "pkg_rel", "nope"+nl+forged)
		}, "run.json: exec["},
		{"hashes.guest, graphic but not hex", setHeader(t, func(h *host.Header) { h.GuestSHA256 = "mangosim replay: forged" }), func(d *viewer.Report) { d.Hashes.Guest = "mangosim replay: forged" }, "run.json: hashes.guest is "},
		// The header's target, alone: with a line break the header check
		// refuses it; graphic but longer than exec:<test>, the target guard
		// does (a prefix match would replay and print it on the verdict line).
		{"target with a line break", setHeader(t, func(h *host.Header) { h.Target = "exec:TestFail" + nl + forged }), nil, "trace.txt header: target is "},
		{"target with a graphic suffix", setHeader(t, func(h *host.Header) { h.Target = "exec:TestFail; " + forged }), nil, "trace.txt's target is "},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			b := copyDir(t, dir)
			forgeBundle(t, b, r.trace, r.doc)
			rc, so, se := runReplay(b)
			all := so + se
			if rc != 2 || so != "" || !strings.Contains(se, r.want) {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2, nothing, a refusal naming %q", rc, so, se, r.want)
			}
			if strings.ContainsRune(all, 0x1b) || strings.Contains(all, nl+forged) {
				t.Errorf("output %q holds the forged line or an ESC byte", all)
			}
		})
	}
}

// TestLoadBundleQuotesParserText: a header the parser refuses with the value
// in its error as it is (a duration that is neither a string nor a number,
// holding a bidi override) is refused with the text quoted.
func TestLoadBundleQuotesParserText(t *testing.T) {
	dir, _ := rrBundle(t)
	bidi := string(rune(0x202e))
	b := copyDir(t, dir)
	forgeBundle(t, b, func(tr []byte) []byte {
		const prefix = "# mangosim-trace-header {"
		if !bytes.HasPrefix(tr, []byte(prefix)) {
			t.Fatalf("trace starts %q", tr[:40])
		}
		return append([]byte(prefix+`"liveness":{"at":["`+bidi+`"],"bound":"1s"},`), tr[len(prefix):]...)
	}, nil)
	rc, so, se := runReplay(b)
	if rc != 2 || so != "" || !strings.Contains(se, "bad trace header") {
		t.Errorf("exit %d, stdout %q, stderr %q; want 2 and the parser's refusal", rc, so, se)
	}
	if strings.Contains(so+se, bidi) {
		t.Errorf("stderr %q holds the bidi override as it is", se)
	}
}

// TestBuildHint: the install line's GOTOOLCHAIN is a toolchain name, without
// a GOEXPERIMENT suffix in either form; the build line keeps the version.
func TestBuildHint(t *testing.T) {
	for _, r := range []struct {
		install, goV, want string
	}{
		{"v0.1.0", "go1.27.3", "GOTOOLCHAIN=go1.27.3 go install " + mangosimInstallPath + "@v0.1.0"},
		{"v0.1.0", "go1.27.3-X:cgocheck2", "GOTOOLCHAIN=go1.27.3 go install " + mangosimInstallPath + "@v0.1.0"},
		{"v0.1.0", "go1.27.3-X:arenas,cgocheck2", "GOTOOLCHAIN=go1.27.3 go install " + mangosimInstallPath + "@v0.1.0"},
		{"v0.1.0", "go1.25.0 X:nodwarf5", "GOTOOLCHAIN=go1.25.0 go install " + mangosimInstallPath + "@v0.1.0"},
		{"", "go1.27.3-X:arenas,cgocheck2", "build mangosim at abc123 with go1.27.3-X:arenas,cgocheck2"},
	} {
		got := buildHint(viewer.ReportTool{Host: "abc123", Go: r.goV, InstallVersion: r.install})
		if !strings.HasSuffix(got, r.want) {
			t.Errorf("buildHint(install %q, go %q) = %q, want it to end %q", r.install, r.goV, got, r.want)
		}
	}
}
