// mangosim build overlay (compat, X8 blocker 3): go-kit/log's term
// package defines IsTerminal only for some OSes, so term.go does not build
// for wasip1. This file is upstream's terminal_stub.go (its fallback for
// appengine and js; MIT like the package) for wasip1: a guest has no
// terminal, so output is never coloured as for one, as the x/sys overlay's
// terminal ioctls (ENOTTY) and golang.org/x/term on wasip1 also answer.

//go:build wasip1

package term

import "io"

// IsTerminal always returns false: a simulated node has no terminal.
func IsTerminal(w io.Writer) bool {
	return false
}
