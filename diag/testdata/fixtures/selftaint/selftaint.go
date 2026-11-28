// Package selftaint has one wasip1 error, syscall.Flock. Its internal test
// imports a package that does not load for wasip1; its external test does
// not, and comes after it among the test binary's packages.
package selftaint

import "syscall"

// Lock is the only use.
var Lock = syscall.Flock
