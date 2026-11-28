// Package vetdep compiles on every target; go vet has a finding in this
// non-test file.
package vetdep

import "fmt"

// Say has go vet's printf finding.
func Say() { fmt.Printf("%d\n", "s") }
