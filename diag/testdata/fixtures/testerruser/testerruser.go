// Package testerruser has one wasip1 error, syscall.Flock, and imports
// testonly, whose test files alone fail for wasip1. Its own test imports a
// package that does not load for wasip1.
package testerruser

import (
	"syscall"

	"go.escoza.com/mangosim/diag/testdata/fixtures/testonly"
)

// Lock is the first use.
var Lock = syscall.Flock

// One is the second.
var One = testonly.One
