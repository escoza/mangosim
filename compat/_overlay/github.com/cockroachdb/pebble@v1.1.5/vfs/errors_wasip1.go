// Copyright 2020 The LevelDB-Go and Pebble Authors. All rights reserved. Use
// of this source code is governed by a BSD-style license that can be found in
// the LICENSE file.

// mangosim build overlay (compat): upstream's errors_unix.go for
// wasip1, with the errnos from syscall (the x/sys overlay's unix.ENOTEMPTY
// and unix.ENOSPC are the same values).

//go:build wasip1

package vfs

import (
	"syscall"

	"github.com/cockroachdb/errors"
)

var errNotEmpty = syscall.ENOTEMPTY

// IsNoSpaceError returns true if the given error indicates that the disk is
// out of space.
func IsNoSpaceError(err error) bool {
	return errors.Is(err, syscall.ENOSPC)
}
