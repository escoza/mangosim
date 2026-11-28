package main

import (
	"testing"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"

	"go.escoza.com/mangosim/raftguest/store"
)

func ent(idx, term uint64, data string) *pb.Entry {
	return &pb.Entry{Index: &idx, Term: &term, Data: []byte(data)}
}

func newServer(t *testing.T, dir string) *server {
	st, err := store.Open(dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return &server{st: st, ms: raft.NewMemoryStorage(), fsm: fsm{KV: map[string]string{}}}
}

// A node with a stale uncommitted suffix (indexes 6-10, term 1) installs a
// snapshot at index 5 (term 2) and crashes before any new entry arrives. After a
// restart the log must be just the snapshot, not the stale suffix behind it.
func TestRestartAfterSnapshotInstall(t *testing.T) {
	dir := t.TempDir()
	s := newServer(t, dir)
	var old []*pb.Entry
	for i := uint64(1); i <= 10; i++ {
		old = append(old, ent(i, 1, "P\x00k\x00v"))
	}
	s.persist(raft.Ready{Entries: old, HardState: &pb.HardState{Term: new(uint64(1)), Commit: new(uint64(5))}})

	idx, term := uint64(5), uint64(2)
	sn := &pb.Snapshot{Data: []byte(`{"KV":{"k":"v"},"Height":5}`),
		Metadata: &pb.SnapshotMetadata{Index: &idx, Term: &term, ConfState: &pb.ConfState{Voters: []uint64{1, 2, 3}}}}
	s.persist(raft.Ready{Snapshot: sn, HardState: &pb.HardState{Term: new(uint64(2)), Commit: new(uint64(5))}})

	r := newServer(t, dir) // restart: fresh process state, same disk
	if !r.recoverState() {
		t.Fatal("no prior state recovered")
	}
	if last, _ := r.ms.LastIndex(); last != 5 {
		t.Fatalf("last index %d after restart, want 5: stale entries reloaded behind the snapshot", last)
	}
	if r.snapIdx != 5 || r.fsm.KV["k"] != "v" {
		t.Fatalf("snapshot not restored: snap=%d fsm=%v", r.snapIdx, r.fsm.KV)
	}
}
