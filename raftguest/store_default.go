//go:build !mangosim_x2

package main

import "github.com/hashicorp/go-hclog"

// openStore of the default build: the in-repo file store, the only store.
// The mangosim_x2 build's openStore (store_x2.go) adds -store bolt|wal. The pair
// is a seam (buildtags_test.go): x2store's modules are only in
// targets/raft/modfiles/raft-x2.mod, so only that build can import them.
func openStore(o opts, _ hclog.Logger) (raftStore, string, error) {
	return openFileStore(o)
}
