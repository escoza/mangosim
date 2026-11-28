// mangosim build overlay (compat): pebble/v2 v2.1.7's vfs has no
// GetDiskUsage for wasip1, and the mangosim host has no statfs (unix.Statfs is a
// host stub). This answers vfs.ErrUnsupported, the value MemFS returns when
// no usage is set (mem_fs.go), which DB.calculateDiskAvailableBytes
// (compaction.go) treats as "keep the last value": Pebble's low-disk-space
// paths are not exercised.

//go:build wasip1

package vfs

func (defaultFS) GetDiskUsage(path string) (DiskUsage, error) {
	return DiskUsage{}, ErrUnsupported
}
