package main

// Unit test of the dump reopen (native, no host): a reopen whose open fails
// leaves the database closed, the next /dump retries the open instead of
// failing on Close, and every failed try prints one DUMPERR line.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nutsdb/nutsdb"

	"go.escoza.com/mangosim/mangosim"
)

// dumpOnce serves one /dump request and returns the code, the body without
// its trailing newline and what the server wrote to stdout meanwhile.
func dumpOnce(t *testing.T, s *server) (int, string, string) {
	t.Helper()
	return serveOnce(t, s.dumpH, "/dump", httptest.NewRecorder())
}

// serveOnce serves one GET of target with h into rec and returns the code, the
// body without its trailing newline and what h wrote to stdout meanwhile.
func serveOnce(t *testing.T, h http.HandlerFunc, target string, rec *httptest.ResponseRecorder) (int, string, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	h(rec, httptest.NewRequest("GET", target, nil))
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	r.Close()
	return rec.Code, strings.TrimSuffix(rec.Body.String(), "\n"), string(out)
}

func TestDumpRetryAfterFailedOpenReopens(t *testing.T) {
	dir := t.TempDir()
	s := &server{sync: true, seg: 64 << 10, dir: dir}
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Update(func(tx *nutsdb.Tx) error { return tx.Put(jBucket, []byte("w/c0-0"), []byte("c0-0"), 0) }); err != nil {
		t.Fatal(err)
	}
	// A directory under a regular file cannot be created: the open fails.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s.dir = filepath.Join(blocker, "db")
	for try := 0; try < 2; try++ {
		code, body, out := dumpOnce(t, s)
		if code != 500 || !strings.HasPrefix(body, "open "+s.dir) || out != "DUMPERR "+body+"\n" || s.dumped {
			t.Fatalf("try %d: code %d body %q stdout %q dumped %v, want 500, the open error and one DUMPERR line", try, code, body, out, s.dumped)
		}
	}
	s.dir = dir
	effect := mangosim.Format("effect", "scope", scope, "id", "c0-0") + "\n"
	code, body, out := dumpOnce(t, s)
	if code != 200 || body != "journal=1" || out != effect || !s.dumped {
		t.Fatalf("retry with the open fixed: code %d body %q stdout %q, want 200 journal=1 and only the effect", code, body, out)
	}
	if code, body, out = dumpOnce(t, s); code != 200 || body != "journal=1" || out != "" {
		t.Fatalf("repeated dump: code %d body %q stdout %q, want the first answer replayed silently", code, body, out)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// newDumpServer returns an open server on a temp dir with one journal entry
// "w/c0-0", so a dump that succeeds reports journal=1 and one effect.
func newDumpServer(t *testing.T) *server {
	t.Helper()
	s := &server{sync: true, seg: 64 << 10, dir: t.TempDir()}
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Update(func(tx *nutsdb.Tx) error { return tx.Put(jBucket, []byte("w/c0-0"), []byte("c0-0"), 0) }); err != nil {
		t.Fatal(err)
	}
	return s
}

// A reopen that fails AFTER its nutsdb.Open succeeded (here: the "buckets"
// stage, ensureBuckets' result) leaves a live db that isOpen must still name,
// so the retried /dump closes it before opening again instead of leaking it.
func TestDumpRetryAfterBucketsFailClosesFirst(t *testing.T) {
	s := newDumpServer(t)
	s.fault = func(stage string) error {
		if stage == "buckets" {
			return errors.New("fault at buckets")
		}
		return nil
	}
	code, body, out := dumpOnce(t, s)
	if code != 500 || body != "open "+s.dir+": fault at buckets" || out != "DUMPERR "+body+"\n" || s.dumped {
		t.Fatalf("failed try: code %d body %q stdout %q dumped %v, want 500, the open-prefixed fault error and one DUMPERR line", code, body, out, s.dumped)
	}
	old := s.db // the db the failed try opened; still live
	s.fault = nil
	effect := mangosim.Format("effect", "scope", scope, "id", "c0-0") + "\n"
	code, body, out = dumpOnce(t, s)
	if code != 200 || body != "journal=1" || out != effect || !s.dumped {
		t.Fatalf("retry with the fault removed: code %d body %q stdout %q dumped %v, want 200 journal=1 and the effect", code, body, out, s.dumped)
	}
	if err := old.Close(); !errors.Is(err, nutsdb.ErrDBClosed) {
		t.Fatalf("old db Close: %v, want ErrDBClosed: the retry must close the db the failed try opened", err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// The journal-read failure cell: the reopen's Open and ensureBuckets succeed
// and the "journal" stage (the db.View) fails. Same invariant: the db the
// failed try opened is closed by the next /dump before it opens again.
func TestDumpRetryAfterJournalFailClosesFirst(t *testing.T) {
	s := newDumpServer(t)
	s.fault = func(stage string) error {
		if stage == "journal" {
			return errors.New("fault at journal")
		}
		return nil
	}
	code, body, out := dumpOnce(t, s)
	if code != 500 || body != "read journal: fault at journal" || out != "DUMPERR "+body+"\n" || s.dumped {
		t.Fatalf("failed try: code %d body %q stdout %q dumped %v, want 500, the wrapped fault error and one DUMPERR line", code, body, out, s.dumped)
	}
	old := s.db // the db the failed try reopened; still live
	s.fault = nil
	effect := mangosim.Format("effect", "scope", scope, "id", "c0-0") + "\n"
	code, body, out = dumpOnce(t, s)
	if code != 200 || body != "journal=1" || out != effect || !s.dumped {
		t.Fatalf("retry with the fault removed: code %d body %q stdout %q dumped %v, want 200 journal=1 and the effect", code, body, out, s.dumped)
	}
	if err := old.Close(); !errors.Is(err, nutsdb.ErrDBClosed) {
		t.Fatalf("old db Close: %v, want ErrDBClosed: the retry must close the db the failed try opened", err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestDumpReopenDoesNotSleepOnEIO pins Bug 1: /dump reopen calls openOnce once
// per HTTP request instead of sleeping inside retryEIO (500ms x 3 under
// s.mu.Lock()), so the client's 250ms retry loop inside dumpWindow handles
// transient EIOs.
func TestDumpReopenDoesNotSleepOnEIO(t *testing.T) {
	s := newDumpServer(t)
	calls := 0
	s.fault = func(stage string) error {
		if stage == "buckets" {
			calls++
			return syscall.EIO
		}
		return nil
	}
	code, body, out := dumpOnce(t, s)
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (reopenAndDump must not sleep/retry via retryEIO)", calls)
	}
	if code != 500 || !strings.HasPrefix(body, "open "+s.dir+": ") || strings.Contains(out, "RETRY ") || out != "DUMPERR "+body+"\n" || s.dumped {
		t.Fatalf("EIO try: code=%d body=%q stdout=%q dumped=%v, want 500, open-prefixed EIO, single DUMPERR, no RETRY", code, body, out, s.dumped)
	}
	s.fault = nil
	effect := mangosim.Format("effect", "scope", scope, "id", "c0-0") + "\n"
	code, body, out = dumpOnce(t, s)
	if code != 200 || body != "journal=1" || out != effect || !s.dumped {
		t.Fatalf("next /dump after EIO cleared: code=%d body=%q stdout=%q dumped=%v", code, body, out, s.dumped)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestDumpCanceledContextEmitsNoEffects pins that when the client cancels a
// /dump request (e.g. dumpWindow expired while open/view ran), reopenAndDump
// does not emit detached post-failure EV effect events or mark s.dumped = true.
func TestDumpCanceledContextEmitsNoEffects(t *testing.T) {
	s := newDumpServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	s.fault = func(stage string) error {
		if stage == "journal" {
			cancel() // simulate client timeout expiring during reopen/view
		}
		return nil
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/dump", nil).WithContext(ctx)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	s.dumpH(rec, req)
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	r.Close()
	if rec.Code != 500 || s.dumped || strings.Contains(string(out), "EV effect") {
		t.Fatalf("canceled /dump: code=%d dumped=%v stdout=%q, want 500, dumped=false, no EV effect", rec.Code, s.dumped, string(out))
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}
