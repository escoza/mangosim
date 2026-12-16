// Copyright 2013 @atotto. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build wasip1

// Added to package clipboard by mangosim's compat overlay
// (github.com/atotto/clipboard); not part of the upstream distribution.

package clipboard

import "errors"

// readAll and writeAll are the platform functions clipboard.go's ReadAll and
// WriteAll call, one file per platform and none for wasip1 upstream. A
// simulated node has no clipboard: no xsel, xclip, wl-clipboard or
// termux-clipboard-set exists on its disk, and clipboard_unix.go answers
// missingCommands when a Linux machine has none of the tools, so both return
// that error, the library's own unsupported answer. Nothing is read, nothing
// is written, and no command is run.
var missingCommands = errors.New("No clipboard utilities available. Please install xsel, xclip, wl-clipboard or Termux:API add-on for termux-clipboard-get/set.")

// init is the part of clipboard_unix.go's init that runs last on a Linux
// machine with none of the tools, the machine a simulated node is: it sets
// Unsupported, which callers read to decide whether to offer the clipboard.
// Upstream sets it from the platform init functions, and wasip1 has none, so
// the overlay's own init says what such a machine's says.
func init() {
	Unsupported = true
}

func readAll() (string, error) {
	return "", missingCommands
}

func writeAll(text string) error {
	return missingCommands
}
