// Package deptop imports a dependency whose own test fails for wasip1, and a
// package that does not load for wasip1.
package deptop

import (
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/deptest"
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/plan9only"
)
