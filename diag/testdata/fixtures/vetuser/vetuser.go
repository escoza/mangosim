// Package vetuser has one wasip1 error, syscall.Flock, and imports vetdep,
// which compiles and has a go vet finding. Its own test imports a package
// that does not load for wasip1.
package vetuser

import (
	"syscall"

	"go.escoza.com/mangosim/diag/testdata/fixtures/vetdep"
)

// Lock is the wasip1 error.
var Lock = syscall.Flock

// Say is vetdep's.
var Say = vetdep.Say
