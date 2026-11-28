// Package oshelper uses a helper declared only for unix systems, which
// wasip1 is not.
package oshelper

// Terminal is a plain use of the unix-only helper.
func Terminal() bool { return isTerminal(1) }
