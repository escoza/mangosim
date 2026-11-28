// Package deadlib is the library of the deadcode fixture: one function nothing
// reaches, one only its test reaches, one main reaches.
package deadlib

// dead is reached by nothing: both runs of the tool report it.
func dead() {}

// testOnly is reached by deadlib_test.go alone: only the run without -test
// reports it.
func testOnly() int { return 1 }

// Live is reached by main: no run reports it.
func Live() int { return 2 }
