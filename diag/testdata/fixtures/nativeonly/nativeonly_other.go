//go:build !wasip1

package nativeonly

// F returns a string as an int: a compile error outside wasip1.
func F() int { return "x" }
