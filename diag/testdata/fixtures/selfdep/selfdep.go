// Package selfdep imports a dependency that does not build for wasip1; its
// test imports a package that does not load for wasip1.
package selfdep

import "go.escoza.com/mangosim/diag/testdata/fixtures/flockdep"

// Lock is the only use.
var Lock = flockdep.Lock
