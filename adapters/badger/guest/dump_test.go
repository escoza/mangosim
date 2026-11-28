package main

// Unit test of the dump reopen (native, no host): every failed try prints one
// DUMPERR line, and the retry after a failed open reaches the open again
// (badger's second Close of a closed database returns nil).

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dgraph-io/badger/v4"

	"go.escoza.com/mangosim/mangosim"
)

// dumpOnce serves one /dump request and returns the code, the body without
// its trailing newline and what the server wrote to stdout meanwhile.
func dumpOnce(t *testing.T, s *server) (int, string, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	rec := httptest.NewRecorder()
	s.dumpH(rec, httptest.NewRequest("GET", "/dump", nil))
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	r.Close()
	return rec.Code, strings.TrimSuffix(rec.Body.String(), "\n"), string(out)
}

func TestDumpRetryAfterFailedOpenReopens(t *testing.T) {
	dir := t.TempDir()
	s := &server{sync: true, mem: 1 << 20, dir: dir}
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Update(func(tx *badger.Txn) error { return tx.Set([]byte("w/c0-0"), []byte("c0-0")) }); err != nil {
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
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
}
