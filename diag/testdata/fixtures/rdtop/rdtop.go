// Package rdtop does not load for wasip1 (it imports plan9only), so it is
// not built; it is the only importer of depuser and erruser.
package rdtop

import (
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/depuser"
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/erruser"
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/plan9only"
)
