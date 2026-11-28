// mangosim build overlay (compat, X7): logrus has no terminal check for
// wasip1, and its terminal_check_notappengine.go (retagged "&& !wasip1" by
// the overlay) needs isTerminal, which only the OS files define. This file
// is upstream's terminal_check_no_terminal.go (its fallback for js, nacl and
// plan9, MIT like the package) for wasip1: a guest has no terminal, so
// output is never coloured as for one.

//go:build wasip1

package logrus

import (
	"io"
)

func checkIfTerminal(w io.Writer) bool {
	return false
}
