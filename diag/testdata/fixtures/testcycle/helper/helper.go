// Package helper imports testcycle.
package helper

import "go.escoza.com/mangosim/diag/testdata/fixtures/testcycle"

// Two is twice testcycle.One.
func Two() int { return 2 * testcycle.One() }
