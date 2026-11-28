// Package realerror has a compile error on every target.
package realerror

// F calls a function that does not exist.
func F() int { return nope() }
