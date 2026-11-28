// Package taintuser imports a dependency that does not build for wasip1 and
// a package that does not load for wasip1.
package taintuser

import (
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/mmap"
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/plan9only"
)
