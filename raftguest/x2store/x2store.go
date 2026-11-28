//go:build mangosim_x2

// Package x2store opens the real hashicorp/raft stores, raft-boltdb/v2
// (bbolt) and raft-wal (v0.5.0 in targets/raft/modfiles/raft-x2.mod; v0.4.0, a pre-fix commit and
// v0.4.1 in the raft-wal*.mod pins of the research notes), for the raft
// guest. It only builds with -tags mangosim_x2, the targets/raft/modfiles/
// modfile and the wasip1 overlay from compat (bbolt and etcd fileutil
// on the mangosim mapping registry and flock table):
//
//	flags=$(go run ./compat/mkoverlay -guest -modfile targets/raft/modfiles/raft-x2.mod -o /tmp/x2ov)   # -modfile=... -overlay=...
//	GOOS=wasip1 GOARCH=wasm go build $flags -trimpath -buildvcs=false -tags mangosim_x2 -o raft-x2.wasm ./raftguest
//
// The guest then takes -store file|bolt|wal (file, the in-repo store, is
// the default). The default build (no tag) does not link this package.
package x2store

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/raft"
	raftboltdb "github.com/hashicorp/raft-boltdb/v2"
	wal "github.com/hashicorp/raft-wal"
	walfs "github.com/hashicorp/raft-wal/fs"
	"github.com/hashicorp/raft-wal/segment"
	"github.com/hashicorp/raft-wal/types"
)

// Store is what the raft guest needs from a store.
type Store interface {
	raft.LogStore
	raft.StableStore
	// Entries is every stored entry in index order (the end-of-run dump).
	Entries() []*raft.Log
}

type Options struct {
	// NoSync is the planted "ack before fsync" bug: bbolt's NoSync for
	// bolt; for wal, segment files never fsync (the metadb still does).
	NoSync bool
	// OnAppend is called for every entry stored, after the store returns
	// OK (the APPEND lines the checker's log matching reads).
	OnAppend func(*raft.Log)
	// OnAppendErr is called when StoreLogs fails, with the batch and the
	// error (the STOREERR lines the checker's store rules read).
	OnAppendErr func(ls []*raft.Log, err error)
	Logger      hclog.Logger // logger for raft-wal; nil = discard
	// SegmentSize for raft-wal (default 256 KiB: segments are preallocated,
	// and every fsync copies the file into the simulated durable state).
	SegmentSize int
}

// Open opens the store kind ("bolt" or "wal") under dir. The string
// summarises what was recovered, for the guest's STORE line.
func Open(kind, dir string, o Options) (Store, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	var st inner
	switch kind {
	case "bolt":
		b, err := raftboltdb.New(raftboltdb.Options{Path: filepath.Join(dir, "raft.db"), NoSync: o.NoSync})
		if err != nil {
			return nil, "", err
		}
		st = b
	case "wal":
		vfs := types.VFS(walfs.New())
		if o.NoSync {
			vfs = noSyncVFS{vfs}
		}
		size := o.SegmentSize
		if size == 0 {
			size = 256 << 10
		}
		lg := o.Logger
		if lg == nil {
			lg = hclog.NewNullLogger()
		}
		w, err := wal.Open(dir, wal.WithSegmentFiler(segment.NewFiler(dir, vfs)), wal.WithSegmentSize(size), wal.WithLogger(lg.Named("wal")))
		if err != nil {
			return nil, "", err
		}
		st = w
	default:
		return nil, "", fmt.Errorf("unknown -store %q (file, bolt or wal)", kind)
	}
	s := &traced{inner: st, onAppend: o.OnAppend, onErr: o.OnAppendErr}
	first, _ := st.FirstIndex()
	last, _ := st.LastIndex()
	return s, fmt.Sprintf("kind=%s first=%d last=%d", kind, first, last), nil
}

type inner interface {
	raft.LogStore
	raft.StableStore
}

// traced reports stored entries and implements Entries.
type traced struct {
	inner
	onAppend func(*raft.Log)          // called for every entry stored; nil = none
	onErr    func([]*raft.Log, error) // called when StoreLogs fails; nil = none
}

var _ raft.MonotonicLogStore = (*traced)(nil)

// IsMonotonic forwards raft.MonotonicLogStore (raft-wal is monotonic,
// raft-boltdb is not). Without it the wrapper hid raft-wal's IsMonotonic, so
// after installing a snapshot raft kept a log suffix below the snapshot
// (compactLogs instead of removeOldLogs, raft.go installSnapshot) and then
// appended past a gap, which raft-wal refuses as "non-monotonic log entries"
// (a harness bug, not raft-wal's).
func (t *traced) IsMonotonic() bool {
	m, ok := t.inner.(raft.MonotonicLogStore)
	return ok && m.IsMonotonic()
}

func (t *traced) StoreLog(l *raft.Log) error { return t.StoreLogs([]*raft.Log{l}) }

func (t *traced) StoreLogs(ls []*raft.Log) error {
	err := t.inner.StoreLogs(ls)
	if err == nil && t.onAppend != nil {
		for _, l := range ls {
			t.onAppend(l)
		}
	}
	if err != nil && t.onErr != nil && len(ls) > 0 {
		t.onErr(ls, err)
	}
	return err
}

func (t *traced) Entries() []*raft.Log {
	first, err1 := t.FirstIndex()
	last, err2 := t.LastIndex()
	if err1 != nil || err2 != nil || first == 0 {
		return nil
	}
	var out []*raft.Log
	for i := first; i <= last; i++ {
		l := new(raft.Log)
		if t.GetLog(i, l) == nil {
			out = append(out, l)
		}
	}
	return out
}

// noSyncVFS makes segment files skip fsync (the planted bug for wal).
type noSyncVFS struct{ types.VFS }

func (v noSyncVFS) Create(dir, name string, size uint64) (types.WritableFile, error) {
	f, err := v.VFS.Create(dir, name, size)
	if err != nil {
		return nil, err
	}
	return noSyncFile{f}, nil
}

func (v noSyncVFS) OpenWriter(dir, name string) (types.WritableFile, error) {
	f, err := v.VFS.OpenWriter(dir, name)
	if err != nil {
		return nil, err
	}
	return noSyncFile{f}, nil
}

type noSyncFile struct{ types.WritableFile }

func (noSyncFile) Sync() error { return nil }
