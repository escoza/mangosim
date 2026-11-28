// Package depuser builds for wasip1 itself and imports a dependency that
// does not.
package depuser

import "go.escoza.com/mangosim/diag/testdata/fixtures/flockdep"

// Lock is the only use.
var Lock = flockdep.Lock
