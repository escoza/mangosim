// Package vetwasip1 compiles on every target; go vet has a finding in a test
// file only the wasip1 build reads.
package vetwasip1

// V returns 1.
func V() int { return 1 }
