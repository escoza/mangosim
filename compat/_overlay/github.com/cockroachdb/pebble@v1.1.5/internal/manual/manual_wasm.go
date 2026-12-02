// Copyright 2020 The LevelDB-Go and Pebble Authors. All rights reserved. Use
// of this source code is governed by a BSD-style license that can be found in
// the LICENSE file.

// mangosim build overlay (compat): manual_64bit.go's arch list lacks wasm
// (manual_32bit.go and manual_mips.go name other arches), so internal/cache
// had no MaxArrayLen on wasip1. wasm's linear memory is at most 4 GiB; the
// bound is 2 GiB, as in the rawalloc overlay's maxArrayLen.

//go:build wasm

package manual

const (
	// MaxArrayLen is a safe maximum length for slices on this architecture.
	MaxArrayLen = 1<<31 - 1
)
