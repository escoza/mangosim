// Package vettest compiles on every target; go vet, which go test runs, has
// a finding in its test file.
package vettest

// V returns 1.
func V() int { return 1 }
