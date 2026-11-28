package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/hashicorp/raft"

	"go.escoza.com/mangosim/raftguest/store"
)

// openFault opens an in-repo store with entries 1..n at term 1, wrapped
// for mode.
func openFault(t *testing.T, mode string, n uint64) (*faultStore, *store.Store, *bytes.Buffer) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "raft"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for i := uint64(1); i <= n; i++ {
		if err := st.StoreLog(&raft.Log{Index: i, Term: 1}); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	logs, _ := withStoreFault(mode, st, st, &out)
	return logs.(*faultStore), st, &out
}

func TestStoreFaultOnce(t *testing.T) {
	f, st, out := openFault(t, storeFaultOnce, 10)
	// A prefix delete (compaction) does not arm.
	if err := f.DeleteRange(1, 3); err != nil {
		t.Fatal(err)
	}
	if err := f.StoreLogs([]*raft.Log{{Index: 11, Term: 1}}); err != nil {
		t.Fatalf("store after prefix delete: %v", err)
	}
	// A suffix delete arms exactly one failure.
	if err := f.DeleteRange(8, 11); err != nil {
		t.Fatal(err)
	}
	err := f.StoreLogs([]*raft.Log{{Index: 8, Term: 2}})
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("first store after suffix delete: err %v, want EIO", err)
	}
	if last, _ := st.LastIndex(); last != 7 {
		t.Fatalf("last %d after the failed store, want 7", last)
	}
	if err := f.StoreLogs([]*raft.Log{{Index: 8, Term: 2}}); err != nil {
		t.Fatalf("second store: %v", err)
	}
	if err := f.SetUint64([]byte("k"), 1); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "STOREFAULT once storelogs 8..8 after delete 8..11") {
		t.Fatalf("trace %q", got)
	}
}

func TestStoreFaultFailStop(t *testing.T) {
	f, _, _ := openFault(t, storeFaultFailStop, 5)
	if err := f.DeleteRange(4, 5); err != nil {
		t.Fatal(err)
	}
	if err := f.StoreLogs([]*raft.Log{{Index: 4, Term: 2}}); err == nil {
		t.Fatal("first store after suffix delete succeeded")
	}
	if err := f.StoreLogs([]*raft.Log{{Index: 4, Term: 2}}); err == nil {
		t.Fatal("failstop: second store succeeded")
	}
	if err := f.DeleteRange(3, 3); err == nil {
		t.Fatal("failstop: delete succeeded")
	}
	if err := f.SetUint64([]byte("k"), 1); err == nil {
		t.Fatal("failstop: stable set succeeded")
	}
}

func TestStoreFaultHoleTraced(t *testing.T) {
	f, _, out := openFault(t, storeFaultOnce, 4)
	if err := f.StoreLogs([]*raft.Log{{Index: 7, Term: 1}}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "STOREFAULT hole 5..6 storelogs 7..7") {
		t.Fatalf("trace %q", got)
	}
}

func TestCheckStoreFault(t *testing.T) {
	for _, m := range []string{storeFaultOff, storeFaultOnce, storeFaultFailStop, storeFaultObserve} {
		if err := checkStoreFault(m); err != nil {
			t.Errorf("%q: %v", m, err)
		}
	}
	if err := checkStoreFault("always"); err == nil {
		t.Error("unknown mode accepted")
	}
}

func TestStoreFaultObserve(t *testing.T) {
	f, st, out := openFault(t, storeFaultObserve, 5)
	if err := f.DeleteRange(4, 5); err != nil {
		t.Fatal(err)
	}
	if err := f.StoreLogs([]*raft.Log{{Index: 4, Term: 2}}); err != nil {
		t.Fatalf("observe: store failed: %v", err)
	}
	if last, _ := st.LastIndex(); last != 4 {
		t.Fatalf("last %d, want 4", last)
	}
	if got := out.String(); !strings.Contains(got, "STOREFAULT observe storelogs 4..4 after delete 4..5") {
		t.Fatalf("trace %q", got)
	}
}

// TestStoreFaultArming pins the arming predicate of DeleteRange: only a
// successful delete that removes a suffix and leaves a non-empty prefix
// (min > first && max >= last) arms the fault. Dropping `min > first` arms
// on a snapshot install (the whole log goes); dropping `max >= last` arms
// on compaction or a middle range.
func TestStoreFaultArming(t *testing.T) {
	cases := []struct {
		name     string
		min, max uint64
		arms     bool
	}{
		{"suffix", 8, 10, true},
		{"suffix beyond last", 8, 15, true},
		{"single tail entry", 10, 10, true},
		{"prefix (compaction)", 1, 3, false},
		{"middle (min>first, max<last)", 4, 6, false},
		{"whole log (min==first, max==last)", 1, 10, false},
		{"whole log beyond last (min==first, max>last)", 1, 15, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, _, out := openFault(t, storeFaultOnce, 10)
			if err := f.DeleteRange(c.min, c.max); err != nil {
				t.Fatal(err)
			}
			err := f.StoreLogs([]*raft.Log{{Index: 11, Term: 2}})
			if c.arms {
				if !errors.Is(err, syscall.EIO) {
					t.Fatalf("delete %d..%d then store: err %v, want EIO", c.min, c.max, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("delete %d..%d armed the fault: %v", c.min, c.max, err)
			}
			if strings.Contains(out.String(), "after delete") {
				t.Fatalf("delete %d..%d armed the fault: trace %q", c.min, c.max, out.String())
			}
		})
	}
}
