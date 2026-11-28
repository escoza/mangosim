// Package ignfile reads a name declared only in a //go:build ignore file,
// which no build reads: a compile error on every target, not a limit.
package ignfile

// Get is the use.
func Get() int { return ignName }
