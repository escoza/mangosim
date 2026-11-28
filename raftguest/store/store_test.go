package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hashicorp/raft"
)

func TestReopenTornTailCompaction(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{CompactAt: 4096})
	if err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 200; i++ {
		if err := s.StoreLogs([]*raft.Log{{Index: i, Term: i / 50, Data: []byte(fmt.Sprint("d", i))}}); err != nil {
			t.Fatal(err)
		}
		if i%60 == 0 {
			s.DeleteRange(s.first, i-30) // compaction after "snapshot"
		}
	}
	s.SetUint64([]byte("CurrentTerm"), 7)
	s.DeleteRange(190, 200) // conflict truncation
	s.StoreLogs([]*raft.Log{{Index: 190, Term: 9, Data: []byte("new")}})
	first, last := s.first, s.last
	s.Close()
	// a torn tail must be ignored
	f, _ := os.OpenFile(filepath.Join(dir, "wal"), os.O_RDWR|os.O_APPEND, 0)
	f.Write([]byte{50, 0, 0, 0, 1, 2, 3, 4, 1, 1})
	f.Close()

	s2, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s2.first != first || s2.last != last || s2.last != 190 {
		t.Fatalf("first/last %d/%d want %d/%d (%s)", s2.first, s2.last, first, last, s2.Recovered)
	}
	var l raft.Log
	if err := s2.GetLog(190, &l); err != nil || string(l.Data) != "new" || l.Term != 9 {
		t.Fatalf("log 190: %v %+v", err, l)
	}
	if err := s2.GetLog(170, &l); err != nil || string(l.Data) != "d170" {
		t.Fatalf("log 170: %v %+v", err, l)
	}
	if v, _ := s2.GetUint64([]byte("CurrentTerm")); v != 7 {
		t.Fatalf("term %d", v)
	}
	if _, err := s2.Get([]byte("missing")); err == nil || err.Error() != "not found" {
		t.Fatal(err)
	}
	t.Log(s2.Recovered)
}
