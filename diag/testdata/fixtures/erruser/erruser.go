// Package erruser builds for wasip1 itself and imports a dependency that
// does not build on any target.
package erruser

import "go.escoza.com/mangosim/diag/testdata/fixtures/realerror"

// F is the only use.
var F = realerror.F
