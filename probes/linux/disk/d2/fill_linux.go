//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// fillMaxWrites bounds fill's write loop (512 MiB of 4 KiB writes): a filesystem that is not
// full by then is not the filesystem run.sh made.
const fillMaxWrites = 1 << 17

// fill fills the filesystem of dir until a write fails with ENOSPC (trunc_up_full): it first
// fallocates dir/fill in chunks from 64 MiB down to 4 KiB, each size until it fails with
// ENOSPC (cheap: only extent metadata reaches the device log), then appends 4 KiB writes to
// dir/fill2 (created before the fallocates) until one fails with ENOSPC, and fsyncs fill2.
// It returns the bytes fallocated, the writes that succeeded and the fsync's result.
func fill(dir string) (fallocated int64, writes int, syncErr string, err error) {
	f, err := os.OpenFile(filepath.Join(dir, "fill"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, 0, "", err
	}
	defer f.Close()
	// fill2 is created first: on a full XFS a create fails too (no space for an inode chunk).
	g, err := os.OpenFile(filepath.Join(dir, "fill2"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, 0, "", err
	}
	defer g.Close()
	for chunk := int64(64 << 20); chunk >= 4096; chunk /= 4 {
		for {
			e := syscall.Fallocate(int(f.Fd()), 0, fallocated, chunk)
			if e == syscall.ENOSPC {
				break
			}
			if e != nil {
				return fallocated, 0, "", fmt.Errorf("fallocate at %d: %w", fallocated, e)
			}
			fallocated += chunk
		}
	}
	blk := bytes.Repeat([]byte{'F'}, 4096)
	for {
		_, e := g.Write(blk)
		if errors.Is(e, syscall.ENOSPC) {
			break
		}
		if e != nil {
			return fallocated, writes, "", fmt.Errorf("write %d: %w", writes, e)
		}
		if writes++; writes >= fillMaxWrites {
			return fallocated, writes, "", fmt.Errorf("not full after %d writes", writes)
		}
	}
	return fallocated, writes, errName(g.Sync()), nil
}
