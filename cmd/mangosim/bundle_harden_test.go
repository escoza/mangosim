package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// setFileRow sets the document's files row for name to b's.
func setFileRow(d *viewer.Report, name string, b []byte) {
	for i := range d.Files {
		if d.Files[i].Name == name {
			d.Files[i] = fileRow(name, b)
		}
	}
}

// TestLoadBundleHeaderTies (BH2, BH3): one row per bundleFiles row but the
// document. The file is replaced and run.json's row updated to match, the
// trace header left as it was: loadBundle refuses naming the header key, and
// for trace.txt (whose tie is host.ReadTraceFile's, in takeTrace) naming
// both sha256s of the parser's body refusal. A role with no forge here fails
// the test. The control row of each loads. The test.wasm row also replays
// with the header's host and Go set to this build: exit 2 with no toolchain
// hint, which could not mend it.
func TestLoadBundleHeaderTies(t *testing.T) {
	body, forged := []byte("0.0 n0.0 a\n"), "0.0 n0.0 forged\n"
	forge := map[bundleRole]func(t *testing.T, dir string){
		roleTrace: func(t *testing.T, dir string) {
			// The body gains a line; the header (its trace_sha256) is kept.
			forgeBundle(t, dir, func(b []byte) []byte { return append(b, forged...) }, nil)
		},
		roleWasm: func(t *testing.T, dir string) {
			other := []byte("\x00asm another guest")
			if err := os.WriteFile(filepath.Join(dir, bundleName(roleWasm)), other, 0o644); err != nil {
				t.Fatal(err)
			}
			forgeBundle(t, dir, nil, func(d *viewer.Report) { setFileRow(d, bundleName(roleWasm), other) })
		},
		roleZone: func(t *testing.T, dir string) {
			other := []byte("PK another database")
			if err := os.WriteFile(filepath.Join(dir, bundleName(roleZone)), other, 0o644); err != nil {
				t.Fatal(err)
			}
			forgeBundle(t, dir, nil, func(d *viewer.Report) { setFileRow(d, bundleName(roleZone), other) })
		},
	}
	for _, f := range bundleFiles {
		if f.role == roleDoc {
			continue
		}
		t.Run(f.name, func(t *testing.T) {
			fg, ok := forge[f.role]
			if !ok {
				t.Fatalf("no forge for bundle file %s: add one", f.name)
			}
			h := synthHeader()
			h.Host, h.Go = host.HostVersion(), runtime.Version()
			dir, _ := synthBundle(t, h, body, []byte("PK zone database"))
			if _, err := loadBundle(dir, host.TraceForView); err != nil {
				t.Fatalf("control: the bundle does not load: %v", err)
			}
			fg(t, dir)
			_, err := loadBundle(dir, host.TraceForView)
			want := "bundle file " + f.name + " is damaged or was edited (the trace header's " + f.key + " is "
			what := "; the file's sha256 is "
			if f.role == roleTrace {
				want = "bundle file " + f.name + ": trace body does not match its header (edited or truncated): "
				what = fmt.Sprintf("body sha256 %x, header trace_sha256 \"%x\"", sha256.Sum256(append(bytes.Clone(body), forged...)), sha256.Sum256(body))
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("loadBundle error %v, want %q", err, want)
			}
			if !strings.Contains(err.Error(), what) {
				t.Errorf("loadBundle error %v, want %q", err, what)
			}
			if f.role != roleWasm {
				return
			}
			var so, se bytes.Buffer
			rc, _ := reproduceBundle(dir, &so, &se)
			if rc != 2 || strings.Contains(se.String(), "install the recording toolchain") || strings.Contains(se.String(), "build mangosim at") {
				t.Errorf("replay: exit %d, want 2 with no toolchain hint\nstdout %q\nstderr %q", rc, so.String(), se.String())
			}
		})
	}
}

// TestBundleFilesTable (A3): every row has a cap; key and sum are set exactly
// for the rows other than the document and trace.txt (whose tie to the
// header is host.ReadTraceFile's); and each key is where the header keeps
// the value sum returns.
func TestBundleFilesTable(t *testing.T) {
	h := synthHeader()
	h.Exec = mapCopy(h.Exec)
	h.Exec["zoneinfo_sha256"] = "z-value"
	rawb := h.Marshal(nil) // sets trace_sha256 to the empty body's
	h, _, err := host.ReadTraceFile(rawb, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawb)
	for _, f := range bundleFiles {
		if f.max <= 0 {
			t.Errorf("%s: max %d, want > 0", f.name, f.max)
		}
		noTie := f.role == roleDoc || f.role == roleTrace
		if noTie != (f.key == "") || noTie != (f.sum == nil) {
			t.Errorf("%s: key %q, sum set %v; want both set exactly for the rows other than the document and trace.txt", f.name, f.key, f.sum != nil)
			continue
		}
		if noTie {
			continue
		}
		v := f.sum(h)
		if v == "" || !strings.Contains(raw, fmt.Sprintf("%q:%q", f.key, v)) {
			t.Errorf("%s: the header holds no %q:%q (header %s)", f.name, f.key, v, raw)
		}
	}
}

// watchLoad runs loadBundle(dir, host.TraceForView) and fails the test if it has not returned
// within 5 s; unblock (nil = none) is then called so the reader can return.
func watchLoad(t *testing.T, dir string, unblock func()) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { _, err := loadBundle(dir, host.TraceForView); done <- err }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Errorf("loadBundle still blocked after 5s")
		if unblock != nil {
			unblock()
			return <-done
		}
		return nil
	}
}

// TestLoadBundleNotRegular (BH4): for each bundle file, a symlink to a
// regular file with the same bytes and a directory; for run.json also a
// symlink to /dev/zero. Each is refused as not a regular file, unread (the
// FIFO rows are in bundle_harden_unix_test.go).
func TestLoadBundleNotRegular(t *testing.T) {
	type row struct {
		name   string
		file   string
		break_ func(t *testing.T, p string)
	}
	var rows []row
	for _, f := range bundleFiles {
		rows = append(rows,
			row{"same-bytes symlink", f.name, func(t *testing.T, p string) {
				real := p + ".real"
				if err := os.Rename(p, real); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, p); err != nil {
					t.Fatal(err)
				}
			}},
			row{"directory", f.name, func(t *testing.T, p string) {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(p, 0o755); err != nil {
					t.Fatal(err)
				}
			}})
	}
	rows = append(rows, row{"symlink to /dev/zero", bundleName(roleDoc), func(t *testing.T, p string) {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/dev/zero", p); err != nil {
			t.Fatal(err)
		}
	}})
	for _, r := range rows {
		t.Run(r.file+" "+r.name, func(t *testing.T) {
			dir, _ := synthBundle(t, synthHeader(), []byte("a\n"), []byte("PK zone database"))
			r.break_(t, filepath.Join(dir, r.file))
			err := watchLoad(t, dir, nil)
			if want := "bundle file " + r.file + " is not a regular file"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("loadBundle error %v, want %q", err, want)
			}
		})
	}
}

// TestBundleFits: each row's cap at max-1, max and max+1 bytes.
func TestBundleFits(t *testing.T) {
	for _, f := range bundleFiles {
		for _, c := range []struct {
			n  int64
			ok bool
		}{{f.max - 1, true}, {f.max, true}, {f.max + 1, false}} {
			err := bundleFits(f, c.n)
			want := fmt.Sprintf("bundle file %s is %d bytes; a bundle's %s holds at most %d", f.name, c.n, f.name, f.max)
			if (err == nil) != c.ok || (err != nil && err.Error() != want) {
				t.Errorf("bundleFits(%s, %d) = %v, want ok %v (%q)", f.name, c.n, err, c.ok, want)
			}
		}
	}
}

// countReader serves n bytes of 'x', counting what was read.
type countReader struct {
	left int64 // bytes still to serve
	read int64 // bytes served so far
}

func (r *countReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	for i := range p {
		p[i] = 'x'
	}
	r.left -= int64(len(p))
	r.read += int64(len(p))
	return len(p), nil
}

// TestReadCapped: a row of max 8 at 7, 8 and 9 bytes, and a reader of 1 MiB,
// of which no more than max+1 bytes are read.
func TestReadCapped(t *testing.T) {
	f := bundleFile{name: "x", role: roleDoc, max: 8}
	for _, c := range []struct {
		n  int64
		ok bool
	}{{7, true}, {8, true}, {9, false}, {1 << 20, false}} {
		r := &countReader{left: c.n}
		b, err := readCapped(r, f)
		if c.ok && (err != nil || int64(len(b)) != c.n) {
			t.Errorf("%d bytes: %d read, error %v; want all, no error", c.n, len(b), err)
		}
		if !c.ok && (err == nil || !strings.Contains(err.Error(), "holds at most 8")) {
			t.Errorf("%d bytes: error %v, want the size refusal", c.n, err)
		}
		if r.read > f.max+1 {
			t.Errorf("%d bytes: %d read, want at most max+1 = %d", c.n, r.read, f.max+1)
		}
	}
}

// TestLoadBundleOverCap (BH4): for each row a sparse file of max+1 bytes is
// refused with the size text at its stat, unread (the heap grows by less
// than half the cap); run.json at max-1 and max is not (it is then refused
// as not JSON).
func TestLoadBundleOverCap(t *testing.T) {
	type row struct {
		f    bundleFile
		size int64
		over bool
	}
	var rows []row
	for _, f := range bundleFiles {
		rows = append(rows, row{f, f.max + 1, true})
		if f.role == roleDoc {
			rows = append(rows, row{f, f.max, false}, row{f, f.max - 1, false})
		}
	}
	for _, r := range rows {
		t.Run(fmt.Sprintf("%s at %d", r.f.name, r.size), func(t *testing.T) {
			dir, _ := synthBundle(t, synthHeader(), []byte("a\n"), []byte("PK zone database"))
			if err := os.Truncate(filepath.Join(dir, r.f.name), r.size); err != nil {
				t.Fatal(err)
			}
			var m0, m1 runtime.MemStats
			runtime.ReadMemStats(&m0)
			_, err := loadBundle(dir, host.TraceForView)
			runtime.ReadMemStats(&m1)
			want := fmt.Sprintf("bundle file %s is %d bytes; a bundle's %s holds at most %d", r.f.name, r.size, r.f.name, r.f.max)
			if r.over {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("loadBundle error %v, want %q", err, want)
				}
				if grew := m1.TotalAlloc - m0.TotalAlloc; grew > uint64(r.f.max/2) {
					t.Errorf("loadBundle allocated %d bytes refusing a file over the cap; want it refused at the stat, unread", grew)
				}
				return
			}
			if err == nil || strings.Contains(err.Error(), "holds at most") {
				t.Errorf("loadBundle error %v, want a refusal other than the size", err)
			}
		})
	}
}

// TestWriteBundleCap (BH4, R22): with one row's cap one byte under what the
// writer holds for it, writeBundle refuses with the size text before it
// writes any file (the directory stays empty); for run.json also with the
// real cap, through a document over 16 MiB.
func TestWriteBundleCap(t *testing.T) {
	data := map[bundleRole][]byte{roleTrace: []byte("trace bytes"), roleWasm: []byte("wasm bytes"), roleZone: []byte("zone bytes")}
	doc := &viewer.Report{Format: viewer.ReportFormat}
	enc, err := encodeDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	empty := func(t *testing.T, dir string) {
		t.Helper()
		if es, _ := os.ReadDir(dir); len(es) != 0 {
			t.Errorf("the directory holds %d files after the refusal, want none", len(es))
		}
	}
	for i, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			n := int64(len(data[f.role]))
			if f.role == roleDoc {
				n = int64(len(enc))
			}
			saved := bundleFiles[i].max
			t.Cleanup(func() { bundleFiles[i].max = saved })
			for _, c := range []struct {
				max int64
				ok  bool
			}{{n + 1, true}, {n, true}, {n - 1, false}} {
				bundleFiles[i].max = c.max
				dir := t.TempDir()
				err := writeBundle(dir, doc, data)
				want := fmt.Sprintf("the bundle's %s would be %d bytes; a bundle's %s holds at most %d", f.name, n, f.name, c.max)
				if c.ok != (err == nil) || (err != nil && err.Error() != want) {
					t.Errorf("cap %d: writeBundle error %v, want ok %v (%q)", c.max, err, c.ok, want)
				}
				if !c.ok {
					empty(t, dir)
				}
			}
		})
	}
	t.Run("writes exactly the rows given, the document encoded", func(t *testing.T) {
		dir := t.TempDir()
		in := map[bundleRole][]byte{roleDoc: []byte("not the document"), roleTrace: data[roleTrace], roleWasm: data[roleWasm]}
		if err := writeBundle(dir, doc, in); err != nil {
			t.Fatal(err)
		}
		es, _ := os.ReadDir(dir)
		var names []string
		for _, e := range es {
			names = append(names, e.Name())
		}
		if got, want := strings.Join(names, " "), "run.json test.wasm trace.txt"; got != want {
			t.Errorf("wrote %q, want %q", got, want)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, bundleName(roleDoc))); !bytes.Equal(b, enc) {
			t.Errorf("run.json is %q, want the encoded document", b)
		}
	})
	t.Run("run.json over 16 MiB", func(t *testing.T) {
		big := &viewer.Report{Format: viewer.ReportFormat, Reason: strings.Repeat("a", 16<<20)}
		dir := t.TempDir()
		err := writeBundle(dir, big, data)
		if err == nil || !strings.Contains(err.Error(), "the bundle's run.json would be ") {
			t.Errorf("writeBundle error %v, want the size refusal", err)
		}
		empty(t, dir)
	})
}

// bundleReadProblems lists, in the Go source src, every reference to an os
// identifier outside readBundleFile that is not in bundleOSAllowed, every
// reference to an fs identifier outside readBundleFile, and the count of
// readBundleFile call sites when it is not one.
func bundleReadProblems(t *testing.T, src string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "bundle.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var probs []string
	calls := 0
	for _, d := range f.Decls {
		fd, isFunc := d.(*ast.FuncDecl)
		inHelper := isFunc && fd.Recv == nil && fd.Name.Name == "readBundleFile"
		ast.Inspect(d, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok && !inHelper {
					if x.Name == "os" && !bundleOSAllowed[n.Sel.Name] {
						probs = append(probs, "os."+n.Sel.Name+" outside readBundleFile")
					}
					if x.Name == "fs" {
						probs = append(probs, "fs."+n.Sel.Name+" outside readBundleFile")
					}
				}
			case *ast.Ident:
				if n.Name == "readBundleFile" && !(isFunc && n == fd.Name) {
					calls++
				}
			}
			return true
		})
	}
	if calls != 1 {
		probs = append(probs, fmt.Sprintf("%d references to readBundleFile, want 1", calls))
	}
	return probs
}

// bundleOSAllowed is every os identifier bundle.go may name outside
// readBundleFile: the writer's, the reader's DirFS root, and the not-a-bundle
// sentinel.
var bundleOSAllowed = map[string]bool{"WriteFile": true, "DirFS": true, "ErrNotExist": true}

// TestBundleReadsThroughHelper (BH4): bundle.go reads a bundle file only in
// readBundleFile, called from one place; planted sources show each check
// fires.
func TestBundleReadsThroughHelper(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(testWd, "bundle.go"))
	if err != nil {
		t.Fatal(err)
	}
	if p := bundleReadProblems(t, string(b)); len(p) != 0 {
		t.Errorf("bundle.go: %q", p)
	}
	const helper = "func readBundleFile(fsys fs.FS, f bundleFile, wantSize int64) ([]byte, error) { fs.Lstat(fsys, f.name); return fs.ReadFile(fsys, f.name) }\n"
	for _, c := range []struct {
		name, src string
		want      int
	}{
		{"clean", helper + "func a() { readBundleFile(os.DirFS(\"d\"), bundleFile{}, -1) }\n", 0},
		{"a second call site", helper + "func a() { readBundleFile(nil, bundleFile{}, -1) }\nfunc b() { readBundleFile(nil, bundleFile{}, -1) }\n", 1},
		{"no call site", helper, 1},
		{"a method value", helper + "func a() { g := readBundleFile; g(nil, bundleFile{}, -1) }\nfunc b() { readBundleFile(nil, bundleFile{}, -1) }\n", 1},
		{"a stray os.ReadFile", helper + "func a() { readBundleFile(nil, bundleFile{}, -1); os.ReadFile(\"x\") }\n", 1},
		{"os.Open", helper + "func a() { readBundleFile(nil, bundleFile{}, -1); os.Open(\"x\") }\n", 1},
		{"os.OpenFile as a value", helper + "var o = os.OpenFile\nfunc a() { readBundleFile(nil, bundleFile{}, -1) }\n", 1},
		{"os.Lstat outside", helper + "func a() { readBundleFile(nil, bundleFile{}, -1); os.Lstat(\"x\") }\n", 1},
		{"fs.ReadFile outside", helper + "func a() { readBundleFile(nil, bundleFile{}, -1); fs.ReadFile(nil, \"x\") }\n", 1},
		{"fs.Stat outside", helper + "func a() { readBundleFile(nil, bundleFile{}, -1); fs.Stat(nil, \"x\") }\n", 1},
		{"a method named readBundleFile reads", helper + "func (b *bundle) readBundleFile() { os.ReadFile(\"x\") }\nfunc a() { readBundleFile(nil, bundleFile{}, -1) }\n", 1},
	} {
		if got := bundleReadProblems(t, "package p\n"+c.src); len(got) != c.want {
			t.Errorf("%s: %q, want %d problems", c.name, got, c.want)
		}
	}
}
