//go:build unix

package main

// The reload rows a FIFO or a device answers (unix): a request, or an export,
// still blocked after 5 s fails the test and is unblocked by opening the FIFO
// for writing, the load-time pattern (watchLoad).

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// reloadAnswer is one request's answer under the watchdog.
type reloadAnswer struct {
	code int    // the status
	body string // the body
}

// watchServeReq is h's answer to GET /name with a 5 s deadline: one that has
// not returned within 5 s fails the test, and unblock (a FIFO path) is opened
// for writing so the blocked reader returns; its answer is then returned and
// the row fails on it.
func watchServeReq(t *testing.T, h http.Handler, name, unblock string) reloadAnswer {
	t.Helper()
	done := make(chan reloadAnswer, 1)
	go func() {
		rec := serveReq(h, http.MethodGet, "/"+name, testHost)
		done <- reloadAnswer{code: rec.Code, body: rec.Body.String()}
	}()
	select {
	case a := <-done:
		return a
	case <-time.After(5 * time.Second):
		t.Errorf("GET /%s still blocked after 5s", name)
		if unblock == "" {
			return reloadAnswer{code: 0, body: "GET /" + name + " still blocked after 5s"}
		}
		if w, err := os.OpenFile(unblock, os.O_WRONLY, 0); err == nil {
			w.Close()
		}
		return <-done
	}
}

// wantReloadRefusal is a refusal row: 500 holding want (the refusal names the
// file) and none of the file's bytes.
func wantReloadRefusal(t *testing.T, a reloadAnswer, name, want string, fileBytes []byte) {
	t.Helper()
	hasFile := len(fileBytes) > 0 && bytes.Contains([]byte(a.body), fileBytes)
	if a.code != 500 || !strings.Contains(a.body, want) || hasFile {
		t.Fatalf("GET /%s: %d %q; want 500 holding %q without the file's bytes", name, a.code, a.body, want)
	}
}

// replaceWithFifo removes path and makes it a FIFO.
func replaceWithFifo(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestServeFileReplacedAfterLoad: a bundle file replaced after the load is
// refused at answer time, unread. Every bundleFiles row made a FIFO is 500
// naming it not a regular file, with none of the file's bytes; run.json
// symlinked to a FIFO (unblockable by the watchdog under a regression) is
// refused unread; and -export exits 2 naming the file, leaving no OUT and no
// temporary sibling.
func TestServeFileReplacedAfterLoad(t *testing.T) {
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			fx := newReloadFixture(t)
			p := filepath.Join(fx.dir, f.name)
			old, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			replaceWithFifo(t, p)
			wantReloadRefusal(t, watchServeReq(t, fx.h, f.name, p), f.name, "bundle file "+f.name+" is not a regular file", old)
		})
	}
	t.Run("fifo_symlink", func(t *testing.T) {
		fx := newReloadFixture(t)
		name := bundleName(roleDoc)
		fifo := filepath.Join(t.TempDir(), "pipe")
		if err := syscall.Mkfifo(fifo, 0o644); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(fx.dir, name)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(fifo, p); err != nil {
			t.Fatal(err)
		}
		wantReloadRefusal(t, watchServeReq(t, fx.h, name, fifo), name, "bundle file "+name+" is not a regular file", nil)
	})
	t.Run("export_fifo", func(t *testing.T) {
		fx := newReloadFixture(t)
		name := bundleName(roleTrace)
		p := filepath.Join(fx.dir, name)
		replaceWithFifo(t, p)
		parent := filepath.Dir(fx.p.export)
		before := snapshot(t, parent)
		stopped, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan int, 1)
		var se bytes.Buffer
		go func() {
			var so bytes.Buffer
			done <- serveExec(stopped, fx.p, &so, &se)
		}()
		var rc int
		select {
		case rc = <-done:
		case <-time.After(5 * time.Second):
			t.Error("-export still blocked after 5s")
			if w, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
				w.Close()
			}
			rc = <-done
		}
		if rc != 2 || !strings.Contains(se.String(), name+" is not a regular file") {
			t.Errorf("-export: exit %d, stderr %q; want 2 naming %s not a regular file", rc, se.String(), name)
		}
		if after := snapshot(t, parent); after != before {
			t.Errorf("-export left: before %q, after %q", before, after)
		}
	})
}

// TestServeFileSymlinkAfterLoad: every bundleFiles row swapped after the load
// for a symlink to a regular file outside the bundle holding the exact same
// bytes is refused by both the handler (500 naming the file, without its
// bytes) and -export (exit 2 naming the file on stderr, leaving no OUT and no
// temporary sibling).
func TestServeFileSymlinkAfterLoad(t *testing.T) {
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for _, f := range bundleFiles {
		t.Run(f.name, func(t *testing.T) {
			fx := newReloadFixture(t)
			p := filepath.Join(fx.dir, f.name)
			old, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			ext := filepath.Join(t.TempDir(), f.name)
			if err := os.WriteFile(ext, old, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(ext, p); err != nil {
				t.Fatal(err)
			}
			want := "bundle file " + f.name + " is not a regular file"
			for _, m := range []string{http.MethodGet, http.MethodHead} {
				rec := serveReq(fx.h, m, "/"+f.name, testHost)
				hasFile := len(old) > 0 && bytes.Contains(rec.Body.Bytes(), old)
				if rec.Code != 500 || !strings.Contains(rec.Body.String(), want) || hasFile {
					t.Errorf("%s /%s (same-bytes symlink): %d %q; want 500 holding %q without the file's bytes", m, f.name, rec.Code, rec.Body.String(), want)
				}
			}
			parent := filepath.Dir(fx.p.export)
			before := snapshot(t, parent)
			var so, se bytes.Buffer
			if rc := serveExec(stopped, fx.p, &so, &se); rc != 2 || so.Len() != 0 || !strings.Contains(se.String(), want) {
				t.Errorf("-export (same-bytes symlink %s): exit %d, stdout %q, stderr %q; want 2 naming %q", f.name, rc, so.String(), se.String(), want)
			}
			if after := snapshot(t, parent); after != before {
				t.Errorf("-export left: before %q, after %q", before, after)
			}
		})
	}
}
