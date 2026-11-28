// Package multi pulls in three failing packages at once.
package multi

import (
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/cgoonly"
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/flock"
	_ "go.escoza.com/mangosim/diag/testdata/fixtures/mmap"
)
