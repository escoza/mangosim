//go:build unix

package oshelper

type term struct{}

// Fd is a method, not a package-level name: "undefined: Fd" is not this file.
func (term) Fd() int { return 1 }

func isTerminal(fd int) bool { return fd == term{}.Fd() }
