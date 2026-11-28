//go:build mangosim_x2

package main

import (
	"flag"
	"fmt"
	"path/filepath"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/raft"

	"go.escoza.com/mangosim/raftguest/x2store"
)

// The mangosim_x2 build (targets/raft/modfiles/raft-x2.mod plus the compat overlay; see
// x2store) chooses the store with -store. file is the in-repo store, as in
// the default build.
var storeKind = flag.String("store", "file", "log/stable store: file (in-repo) | bolt (raft-boltdb/v2 on bbolt) | wal (raft-wal)")

func openStore(o opts, logger hclog.Logger) (raftStore, string, error) {
	out := o.out
	if *storeKind == "file" {
		return openFileStore(o)
	}
	if err := checkStoreBugs(*storeKind, o); err != nil {
		return nil, "", err
	}
	return x2store.Open(*storeKind, filepath.Join(o.dir, "raft"), x2store.Options{
		NoSync: hasBug(o, "nosync"), OnAppend: func(l *raft.Log) { appendLine(out, l) }, Logger: logger,
		OnAppendErr: func(ls []*raft.Log, err error) {
			fmt.Fprintf(out, "STOREERR %d %d %s %v\n", ls[0].Index, ls[len(ls)-1].Index, errClass(err), err)
		},
	})
}

// errClass (storeerrclass.go, no build tag so its tests run in the default
// build too) classifies a StoreLogs error for the STOREERR lines above.
