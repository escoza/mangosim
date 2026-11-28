// Package notestbad has no _test.go file and a compile error on every
// target.
package notestbad

// F returns a string as an int.
func F() int { return "x" }
