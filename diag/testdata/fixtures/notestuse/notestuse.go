// Package notestuse has no _test.go file and imports a dependency that does
// not build for wasip1.
package notestuse

import "go.escoza.com/mangosim/diag/testdata/fixtures/flockdep"

// Lock is the only use.
var Lock = flockdep.Lock
