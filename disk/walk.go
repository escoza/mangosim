package disk

// Walk calls fn for every directory and regular file under the root, a
// directory before its entries, entries in sorted name order. path is the
// components from the root (never empty); data is the file's current
// (page cache) bytes, nil for a directory. data aliases the page cache: fn
// must not modify or keep it. Walk draws nothing, applies no periodic
// commit and marks nothing cached, so it never changes a run. It stops at
// fn's first error and returns it.
func (fs *FS) Walk(fn func(path []string, dir bool, data []byte) error) error {
	var rec func(prefix []string, d *Inode) error
	rec = func(prefix []string, d *Inode) error {
		for _, e := range fs.List(d) {
			in := fs.inodes[e.Ino]
			// A fresh slice per call (the cap stops append into prefix), so
			// fn may keep the path.
			path := append(prefix[:len(prefix):len(prefix)], e.Name)
			if err := fn(path, in.Dir, fs.walkData(in)); err != nil {
				return err
			}
			if in.Dir {
				if err := rec(path, in); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return rec(nil, fs.Root())
}

// walkData is what Walk hands fn for in: the page cache of a regular file
// as it is (a read of the model, not of the device: no draw, nothing marked
// cached), nil for a directory.
func (fs *FS) walkData(in *Inode) []byte {
	if in.Dir {
		return nil
	}
	return in.data
}
