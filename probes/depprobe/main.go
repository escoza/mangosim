// depprobe checks which raft storage backends compile for wasip1.
// Result (raft v1.8.0): raft itself compiles; raft-boltdb (boltdb/bbolt: mmap,
// flock) and raft-wal (bbolt metadb + etcd fileutil flock) do not.
package main

import (
	_ "github.com/hashicorp/raft"
)

func main() {}
