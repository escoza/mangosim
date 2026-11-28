package main

// Unit tests of the dedup's sync (native, no host): a retried /put is acked
// only after every nutsdb data file was fsynced, a failed fsync answers 500
// with no ok, and -bug nosync skips the sync.

import (
	"bytes"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nutsdb/nutsdb"
)

// dedupOps is how many puts segServer applies: with 1 KiB segments they fill
// 3 to 10 data files (segServer checks it).
const dedupOps = 40

// opID names the i-th op. Fixed width, so "w/c0-001" never matches inside
// "w/c0-010" when midID looks for a journal key in a file's bytes.
func opID(i int) string { return fmt.Sprintf("c0-%03d", i) }

func putOnce(t *testing.T, s *server, id string, rec *httptest.ResponseRecorder) (int, string, string) {
	t.Helper()
	return serveOnce(t, s.put, "/put?key=k&val="+id, rec)
}

// segServer returns an open server with 1 KiB segments, ops 0..dedupOps-1
// applied, one non-data file in its dir, and the names of its data files.
func segServer(t *testing.T, sync bool) (*server, []string) {
	t.Helper()
	s := &server{sync: sync, seg: 1 << 10, dir: t.TempDir()}
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	for i := range dedupOps {
		if code, body, out := putOnce(t, s, opID(i), httptest.NewRecorder()); code != 200 || body != "ok" || out != "" {
			t.Fatalf("first put of %s: code %d body %q stdout %q, want 200 ok and no dedup", opID(i), code, body, out)
		}
	}
	if err := os.WriteFile(filepath.Join(s.dir, "note.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	es, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	var dats []string
	for _, e := range es {
		if strings.HasSuffix(e.Name(), nutsdb.DataSuffix) {
			dats = append(dats, e.Name())
		}
	}
	// At most 10 files: 0.dat..9.dat sort the same by name and by number, so
	// "neither first nor last" below holds in both orders.
	if len(dats) < 3 || len(dats) > 10 {
		t.Fatalf("%d data files %v, want 3 to 10", len(dats), dats)
	}
	return s, dats
}

// midID returns an op whose journal entry is in a data file that is neither
// the first nor the last.
func midID(t *testing.T, s *server, dats []string) string {
	t.Helper()
	for _, name := range dats[1 : len(dats)-1] {
		b, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		for i := range dedupOps {
			if bytes.Contains(b, []byte("w/"+opID(i))) {
				return opID(i)
			}
		}
	}
	t.Fatalf("no journal entry in the middle files of %v", dats)
	return ""
}

// The retry of an op whose entry sits in a middle segment syncs every data
// file (and no other file) before the handler writes anything.
func TestDedupSyncsEveryDataFileBeforeAck(t *testing.T) {
	s, dats := segServer(t, true)
	id := midID(t, s, dats)
	rec := httptest.NewRecorder()
	var synced []string
	s.fault = func(stage string) error {
		if rec.Body.Len() != 0 || rec.Flushed {
			t.Errorf("%q ran after the handler wrote %q: the ack must wait for the sync", stage, rec.Body.String())
		}
		synced = append(synced, strings.TrimPrefix(stage, "sync "))
		return nil
	}
	code, body, out := putOnce(t, s, id, rec)
	if want := "SERVER dedup " + id + "\nSERVER dedup " + id + " synced\n"; code != 200 || body != "ok" || out != want {
		t.Fatalf("retry of %s: code %d body %q stdout %q, want 200 ok and %q", id, code, body, out, want)
	}
	slices.Sort(synced)
	if !slices.Equal(synced, dats) {
		t.Fatalf("synced %v, want every data file %v and nothing else", synced, dats)
	}
}

// A failed fsync of any data file answers 500 with the wrapped error, never ok.
func TestDedupSyncErrorAnswersNoAck(t *testing.T) {
	s, dats := segServer(t, true)
	id := midID(t, s, dats)
	s.fault = func(stage string) error {
		if stage == "sync "+dats[1] {
			return errors.New("fault at sync")
		}
		return nil
	}
	code, body, out := putOnce(t, s, id, httptest.NewRecorder())
	if want := "dedup sync " + dats[1] + ": fault at sync"; code != 500 || body != want || out != "SERVER dedup "+id+"\n" {
		t.Fatalf("retry of %s with a failed sync: code %d body %q stdout %q, want 500 %q and no synced line", id, code, body, out, want)
	}
}

// Under -bug nosync the dedup acks without a sync, as the planted bug's
// commits do, so the sync cannot hide that bug.
func TestDedupSkipsSyncUnderNosync(t *testing.T) {
	s, dats := segServer(t, false)
	id := midID(t, s, dats)
	s.fault = func(stage string) error {
		t.Errorf("%q ran under nosync", stage)
		return nil
	}
	if code, body, out := putOnce(t, s, id, httptest.NewRecorder()); code != 200 || body != "ok" || out != "SERVER dedup "+id+"\n" {
		t.Fatalf("retry of %s under nosync: code %d body %q stdout %q, want 200 ok and one dedup line", id, code, body, out)
	}
}
