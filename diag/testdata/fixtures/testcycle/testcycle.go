// Package testcycle loads; its test variant does not: the internal test
// imports a package that imports testcycle.
package testcycle

// One is all the package has.
func One() int { return 1 }
