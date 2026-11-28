// Package nativeonly builds for wasip1 and fails on every other target: its
// compile error is in a file the wasip1 build leaves out.
package nativeonly

// G returns 1.
func G() int { return 1 }
