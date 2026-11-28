// mangosim build overlay (compat, X7): logrus v1.4.0 has no terminal
// check for wasip1, and its terminal_check_notappengine.go (retagged
// "&& !wasip1" by the overlay) calls x/crypto/ssh/terminal.IsTerminal, which
// has no wasip1 file. This file is upstream's terminal_check_js.go (its
// fallback for js, MIT like the package) for wasip1: a guest has no
// terminal, so output is never coloured as for one.

//go:build wasip1

package logrus

import (
	"io"
)

func checkIfTerminal(w io.Writer) bool {
	return false
}
