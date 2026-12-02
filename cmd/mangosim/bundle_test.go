package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// synthHeader is an exec trace header with a distinct value in every field
// the document copies (docHeaderPairs).
func synthHeader() host.Header {
	h := host.NewHeader([]byte("\x00asm synthetic guest"), 18446744073709551615, []string{"-test.run=^TestDistinct$", "-test.v=true", "-flag"}, disk.Strict)
	h.Target = "exec:TestDistinct"
	h.Host, h.Go = "host-revision-x", "go-version-y"
	h.Exec = map[string]string{
		"test": "TestDistinct", "pkg": "example.com/m/sub/pkg", "pkg_rel": "sub/pkg", "guest_dir": "/mangosim/pkg",
		"mount_sha256": strings.Repeat("ab", 32), "dir": "", "wasm": "", "zoneinfo_src": "", "timeout": "1m0s",
	}
	h.Env = []string{"KEY=value", "EMPTY=", "EQ=a=b"}
	return h
}

// synthBundle writes a bundle for h and body into a new directory: the
// document as report writes it, with a fixed class and git facts. With
// zone, the header names a time zone database and the bundle holds it.
func synthBundle(t *testing.T, h host.Header, body []byte, zone []byte) (string, *viewer.Report) {
	t.Helper()
	data := map[bundleRole][]byte{roleWasm: []byte("\x00asm synthetic guest")}
	if zone != nil {
		h.Exec = mapCopy(h.Exec)
		h.Exec["zoneinfo_sha256"] = fileRow("z", zone).SHA256
		data[roleZone] = zone
	}
	data[roleTrace] = h.Marshal(body)
	ph, _, err := host.ReadTraceFile(data[roleTrace], host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	doc := docFromHeader(ph)
	doc.Format, doc.Kind, doc.Repo, doc.Commit = viewer.ReportFormat, "exec", testRepo, testCommit
	doc.Class = clsFail
	doc.Tool.ModuleVersion, doc.Tool.OS, doc.Tool.Arch = "v0.1.0", "linux", "amd64"
	doc.Tool.InstallVersion = viewer.InstallVersion(doc.Tool.ModuleVersion)
	doc.Files = []viewer.ReportFile{}
	for _, f := range bundleFiles {
		if b, ok := data[f.role]; ok {
			doc.Files = append(doc.Files, fileRow(f.name, b))
		}
	}
	doc.Trace = viewer.Cut(data[roleTrace])
	dir := t.TempDir()
	if err := writeBundle(dir, &doc, data); err != nil {
		t.Fatal(err)
	}
	return dir, &doc
}

// TestReportDocMatchesHeader: one row per docHeaderPairs row, each with a
// distinct value in the header: the document's copy is the header's value.
func TestReportDocMatchesHeader(t *testing.T) {
	h := synthHeader()
	h.TraceSHA256 = strings.Repeat("cd", 32)
	want := map[string]string{
		"pkg":          "./sub/pkg",
		"test":         "TestDistinct",
		"seed":         "18446744073709551615",
		"tool.host":    "host-revision-x",
		"tool.go":      "go-version-y",
		"hashes.guest": h.GuestSHA256,
		"hashes.mount": strings.Repeat("ab", 32),
		"hashes.trace": strings.Repeat("cd", 32),
		"args":         "\"-test.run\"=\"^TestDistinct$\"\n\"-test.v\"=\"true\"\n\"-flag\"=\"\"\n",
		"env":          "\"KEY\"=\"value\"\n\"EMPTY\"=\"\"\n\"EQ\"=\"a=b\"\n",
	}
	var ek []string
	for _, kv := range execList(h.Exec) {
		ek = append(ek, kv.Key)
	}
	if strings.Join(ek, " ") != "dir guest_dir mount_sha256 pkg pkg_rel test timeout wasm zoneinfo_src" {
		t.Errorf("exec keys in order %q", ek)
	}
	want["exec"] = pairList(execList(h.Exec))
	doc := docFromHeader(h)
	if len(want) != len(docHeaderPairs) {
		t.Errorf("%d rows for %d docHeaderPairs", len(want), len(docHeaderPairs))
	}
	seen := map[string]bool{}
	for _, p := range docHeaderPairs {
		w, ok := want[p.field]
		if !ok {
			t.Errorf("pair %s has no row", p.field)
			continue
		}
		if seen[w] {
			t.Errorf("pair %s: value %q is not distinct", p.field, w)
		}
		seen[w] = true
		if got := p.doc(&doc); got != w {
			t.Errorf("document %s = %q, want %q", p.field, got, w)
		}
		if got := p.hdr(h); got != w {
			t.Errorf("header %s = %q, want %q", p.field, got, w)
		}
	}
	h.Exec["pkg_rel"] = "."
	if got := docFromHeader(h).Pkg; got != "." {
		t.Errorf("root package: pkg %q, want .", got)
	}
}

// TestDocHeaderPairsCoverHeader: every host.Header field is copied by a
// pair or listed as not shown with a reason, and neither list names a field
// the header does not have.
func TestDocHeaderPairsCoverHeader(t *testing.T) {
	fields := map[string]bool{}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(host.Header{})) {
		fields[f.Name] = true
	}
	paired := map[string]bool{}
	for _, p := range docHeaderPairs {
		if !fields[p.header] {
			t.Errorf("pair %s copies %s, not a host.Header field", p.field, p.header)
		}
		paired[p.header] = true
	}
	for n, why := range headerNotShown {
		switch {
		case !fields[n]:
			t.Errorf("headerNotShown lists %s, not a host.Header field", n)
		case paired[n]:
			t.Errorf("%s is both paired and listed as not shown", n)
		case strings.TrimSpace(why) == "":
			t.Errorf("headerNotShown %s has no reason", n)
		}
	}
	for n := range fields {
		if _, ok := headerNotShown[n]; !paired[n] && !ok {
			t.Errorf("host.Header.%s is neither copied by docHeaderPairs nor listed in headerNotShown", n)
		}
	}
}

// TestLoadBundle: loadBundle refuses, naming the file or field, each kind of
// bad bundle; a whole bundle (with extra files the table does not name)
// loads; and reproduceBundle exits 2 on a refusal. For each listed file,
// rows generated from bundleFiles change only its sha256 (a same-size
// flip), only its recorded size, or remove it.
func TestLoadBundle(t *testing.T) {
	body := []byte("line one\nline two\n")
	zone := []byte("PK zone database")
	edit := func(dir string, name string, f func([]byte) []byte) {
		p := filepath.Join(dir, name)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rewriteDoc := func(dir string, doc *viewer.Report) {
		if err := writeBundle(dir, doc, map[bundleRole][]byte{}); err != nil {
			t.Fatal(err)
		}
	}
	appendByte := func(b []byte) []byte { return append(b, 'x') }
	type row struct {
		name   string
		zone   bool
		break_ func(dir string, doc *viewer.Report)
		want   string // in the error; "" = loads
	}
	rows := []row{
		{"whole", false, func(string, *viewer.Report) {}, ""},
		{"whole, with zoneinfo", true, func(string, *viewer.Report) {}, ""},
		{"extra file the table does not name", false, func(dir string, _ *viewer.Report) {
			if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"no run.json", false, func(dir string, _ *viewer.Report) { os.Remove(filepath.Join(dir, "run.json")) }, "not a report bundle (no run.json in"},
		{"format 2", false, func(dir string, _ *viewer.Report) {
			edit(dir, "run.json", func(b []byte) []byte {
				return bytes.Replace(b, []byte(viewer.ReportFormat), []byte("mangosim-report/2"), 1)
			})
		}, "mangosim-report/2"},
		{"format prefix", false, func(dir string, _ *viewer.Report) {
			edit(dir, "run.json", func(b []byte) []byte {
				return bytes.Replace(b, []byte(viewer.ReportFormat), []byte(viewer.ReportFormat+"x"), 1)
			})
		}, "format"},
		{"unknown field", false, func(dir string, _ *viewer.Report) {
			edit(dir, "run.json", func(b []byte) []byte { return bytes.Replace(b, []byte("{\n"), []byte("{\n  \"extra\": \"x\",\n"), 1) })
		}, "extra"},
		{"no trace.txt", false, func(dir string, _ *viewer.Report) { os.Remove(filepath.Join(dir, "trace.txt")) }, "bundle file trace.txt"},
		{"failing cut guard", false, func(dir string, doc *viewer.Report) {
			doc.Trace.HeadBytes++
			rewriteDoc(dir, doc)
		}, "head_bytes"},
		{"files: an added name that exists", false, func(dir string, doc *viewer.Report) {
			if err := os.WriteFile(filepath.Join(dir, "extra.bin"), []byte("e"), 0o644); err != nil {
				t.Fatal(err)
			}
			doc.Files = append(doc.Files, fileRow("extra.bin", []byte("e")))
			rewriteDoc(dir, doc)
		}, "files list"},
		{"files: test.wasm left out and tampered", false, func(dir string, doc *viewer.Report) {
			edit(dir, "test.wasm", appendByte)
			doc.Files = doc.Files[:1]
			rewriteDoc(dir, doc)
		}, "files list"},
		{"files: zoneinfo listed, header has none", false, func(dir string, doc *viewer.Report) {
			if err := os.WriteFile(filepath.Join(dir, "zoneinfo"), zone, 0o644); err != nil {
				t.Fatal(err)
			}
			doc.Files = append(doc.Files, fileRow("zoneinfo", zone))
			rewriteDoc(dir, doc)
		}, "files list"},
		{"files: reordered", false, func(dir string, doc *viewer.Report) {
			doc.Files[0], doc.Files[1] = doc.Files[1], doc.Files[0]
			rewriteDoc(dir, doc)
		}, "files list"},
		// checkTool's tie, through the bundle reader: an install line for
		// a release the recording build was not.
		{"install_version untied from module_version", false, func(dir string, doc *viewer.Report) {
			doc.Tool.ModuleVersion, doc.Tool.InstallVersion = "(devel)", "v9.9.9"
			rewriteDoc(dir, doc)
		}, `run.json: tool.install_version is "v9.9.9"; module_version "(devel)" makes it ""`},
		{"not an exec trace", false, func(dir string, doc *viewer.Report) {
			h := synthHeader()
			h.Target = "sim:TestDistinct"
			if err := os.WriteFile(filepath.Join(dir, "trace.txt"), h.Marshal(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "is not a mangosim exec trace"},
	}
	for _, f := range bundleFiles {
		name := f.name
		want := "bundle file " + name + " is damaged or was edited"
		flip := flipLastLetter
		switch f.role {
		case roleDoc:
			want = "run.json is not one JSON value"
		case roleTrace:
			// A body its header does not name: the parser refuses it
			// before the files list is read. The same-size flip below
			// re-hashes the header (flipBody), so the files row is what
			// refuses it.
			want = "bundle file " + name + ": trace body does not match its header (edited or truncated)"
			flip = flipBody(t)
		}
		rows = append(rows, row{"tampered " + name, true, func(dir string, _ *viewer.Report) { edit(dir, name, appendByte) }, want})
		if f.role == roleDoc {
			continue // run.json lists no row for itself; "no run.json" is above
		}
		damaged := "bundle file " + name + " is damaged or was edited"
		rows = append(rows,
			// Same size, one byte flipped: only the sha256 differs.
			row{"same-size flip in " + name, true, func(dir string, _ *viewer.Report) { edit(dir, name, flip) }, damaged},
			// The file as written, its recorded size edited: only the size differs.
			row{"size edited for " + name, true, func(dir string, doc *viewer.Report) {
				for i := range doc.Files {
					if doc.Files[i].Name == name {
						doc.Files[i].Size++
					}
				}
				rewriteDoc(dir, doc)
			}, damaged},
			// A file the list names is not in the directory.
			row{"missing " + name, true, func(dir string, _ *viewer.Report) {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}, "bundle file " + name + ":"},
		)
	}
	for _, p := range docHeaderPairs {
		p := p
		rows = append(rows, row{"pair " + p.field, false, func(dir string, doc *viewer.Report) {
			pairSetters[p.field](doc)
			rewriteDoc(dir, doc)
		}, "disagree on " + p.field})
	}
	for _, p := range docHeaderPairs {
		if pairSetters[p.field] == nil {
			t.Errorf("pair %s has no setter in pairSetters", p.field)
		}
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			var z []byte
			if r.zone {
				z = zone
			}
			dir, doc := synthBundle(t, synthHeader(), body, z)
			r.break_(dir, doc)
			b, err := loadBundle(dir, host.TraceForView)
			if r.want == "" {
				if err != nil || b == nil || !bytes.Equal(b.body, body) {
					t.Errorf("a whole bundle: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), r.want) {
				t.Fatalf("got %v, want an error containing %q", err, r.want)
			}
			var so, se bytes.Buffer
			if rc, _ := reproduceBundle(dir, &so, &se); rc != 2 || !strings.Contains(se.String(), r.want) {
				t.Errorf("reproduceBundle: exit %d, stderr %q; want 2", rc, se.String())
			}
		})
	}
	dir := t.TempDir()
	if _, err := loadBundle(dir, host.TraceForView); !errors.Is(err, errNotBundle) {
		t.Errorf("empty directory: %v, want errNotBundle", err)
	}
}

// flipLastLetter is b with its last lower-case ASCII letter upper-cased: the
// same size, other bytes.
func flipLastLetter(b []byte) []byte {
	out := append([]byte{}, b...)
	for i := len(out) - 1; i >= 0; i-- {
		if out[i] >= 'a' && out[i] <= 'z' {
			out[i] -= 'a' - 'A'
			return out
		}
	}
	panic("no lower-case letter to flip")
}

// pairSetters moves the document's copy of each docHeaderPairs field away
// from the header's value.
var pairSetters = map[string]func(*viewer.Report){
	"pkg":          func(d *viewer.Report) { d.Pkg = "./other" },
	"test":         func(d *viewer.Report) { d.Test = "TestOther" },
	"seed":         func(d *viewer.Report) { d.Seed = 7 },
	"tool.host":    func(d *viewer.Report) { d.Tool.Host = "other-host" },
	"tool.go":      func(d *viewer.Report) { d.Tool.Go = "go-other" },
	"hashes.guest": func(d *viewer.Report) { d.Hashes.Guest = strings.Repeat("0", 64) },
	"hashes.mount": func(d *viewer.Report) { d.Hashes.Mount = strings.Repeat("1", 64) },
	"hashes.trace": func(d *viewer.Report) { d.Hashes.Trace = strings.Repeat("2", 64) },
	"args":         func(d *viewer.Report) { d.Args = d.Args[1:] },
	"exec":         func(d *viewer.Report) { d.Exec[0].Value = "edited" },
	"env":          func(d *viewer.Report) { d.Env[0].Value = "edited" },
}
