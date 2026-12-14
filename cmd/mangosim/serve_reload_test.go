package main

// The reload rows any platform answers: a bundle file whose recorded size
// changed (grew or shrank) after the load is refused for its size, before it
// is read; run.json, whose size the document does not record, is left to its
// content check; and one replaced by a directory is 500 as it always was
// (control). The FIFO, the symlink and the -export rows are unix-only, in
// serve_reload_unix_test.go.

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// reloadFixture is a loaded bundle (with a time zone database), its directory,
// the handler over that directory and the -export plan serveParse parsed.
type reloadFixture struct {
	dir string       // the bundle directory
	b   *bundle      // the bundle loadBundle read from dir
	h   http.Handler // reportHandler over os.DirFS(dir)
	p   *servePlan   // the -export plan
}

// newReloadFixture is the fixture of the reload tests.
func newReloadFixture(t *testing.T) reloadFixture {
	t.Helper()
	dir, b := serveFixture(t, true)
	p, err := serveParse([]string{"-export", filepath.Join(t.TempDir(), "site"), dir}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return reloadFixture{dir: dir, b: b, h: reportHandler(os.DirFS(dir), b, testHost), p: p}
}

// checkServeSizeChange edits bundle file name with mutate (changing its
// length) and checks the handler's answer to GET and HEAD. A file whose size
// the document records is refused for its size, before it is read. run.json,
// whose size the document does not record, is left to bundleBody's content
// check: a longer file fails to decode, while a shorter one still decodes to
// the loaded document and is served.
func checkServeSizeChange(t *testing.T, name, label string, mutate func([]byte) []byte) {
	t.Helper()
	fx := newReloadFixture(t)
	path := filepath.Join(fx.dir, name)
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	next := mutate(old)
	if len(next) == len(old) {
		t.Skipf("%s is %d bytes; the edit keeps that length, so there is no size change to test", name, len(old))
	}
	if err := os.WriteFile(path, next, 0o644); err != nil {
		t.Fatal(err)
	}
	if recorded, ok := docRowSize(fx.b, name); ok {
		want := fmt.Sprintf("bundle file %s is %d bytes; the document records %d", name, len(next), recorded)
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			rec := serveReq(fx.h, m, "/"+name, testHost)
			if rec.Code != 500 || !strings.Contains(rec.Body.String(), want) || strings.Contains(rec.Body.String(), "changed since the bundle was loaded") {
				t.Errorf("%s /%s (%s): %d %q; want 500 holding %q", m, name, label, rec.Code, rec.Body.String(), want)
			}
		}
		return
	}
	// run.json: no size is recorded, so the answer is bundleBody's content
	// check. The fixture's document ends with the encoder's newline: growing
	// it fails to decode (the content refusal), shrinking it off still decodes
	// to the loaded document (200, the file itself).
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		rec := serveReq(fx.h, m, "/"+name, testHost)
		if len(next) > len(old) {
			want := fmt.Sprintf("bundle file %s changed since the bundle was loaded", name)
			if rec.Code != 500 || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%s /%s (%s): %d %q; want 500 holding %q", m, name, label, rec.Code, rec.Body.String(), want)
			}
			continue
		}
		if rec.Code != 200 {
			t.Errorf("%s /%s (%s): %d %q; want 200", m, name, label, rec.Code, rec.Body.String())
		}
		if m == http.MethodGet && !bytes.Equal(rec.Body.Bytes(), next) {
			t.Errorf("GET /%s (%s): body %q; want the edited file", name, label, rec.Body.Bytes())
		}
	}
}

// TestServeFileGrewAfterLoad: every bundle file grown by one byte after the
// load. The document's files (trace.txt, test.wasm, zoneinfo) are refused for
// their recorded size, before they are read: the answer names the recorded
// size, not the hash refusal a read-then-compare would give. run.json, whose
// size the document does not record, is refused by its content check.
func TestServeFileGrewAfterLoad(t *testing.T) {
	if m := emptyTable("bundleFiles", len(bundleFiles)); m != "" {
		t.Fatal(m)
	}
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			checkServeSizeChange(t, f.name, "grew by one byte", func(b []byte) []byte { return append(b, 'x') })
		})
	}
}

// TestServeFileShrunkAfterLoad: every bundle file truncated by one byte after
// the load, pinning the size refusal for the files the document lists and the
// content-check answer for run.json (whose trailing newline the edit removes).
func TestServeFileShrunkAfterLoad(t *testing.T) {
	if m := emptyTable("bundleFiles", len(bundleFiles)); m != "" {
		t.Fatal(m)
	}
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			checkServeSizeChange(t, f.name, "shrunk by one byte", func(b []byte) []byte {
				if len(b) == 0 {
					return b
				}
				return b[:len(b)-1]
			})
		})
	}
}

// TestServeFileDirAfterLoad: a bundle file replaced by a directory after the
// load is 500, as it was before the request-time re-check: control. The
// refusal's text is not pinned: on os.DirFS it is the read's error, after the
// re-check the not-a-regular-file refusal.
func TestServeFileDirAfterLoad(t *testing.T) {
	fx := newReloadFixture(t)
	name := bundleName(roleWasm)
	path := filepath.Join(fx.dir, name)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if rec := serveReq(fx.h, m, "/"+name, testHost); rec.Code != 500 {
			t.Errorf("%s /%s (a directory): %d, want 500", m, name, rec.Code)
		}
	}
}
