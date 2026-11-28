package d

import (
	"go.escoza.com/mangosim/b"
	"go.escoza.com/mangosim/pub"
)

// U names one target of each cell of the state matrix in
// concretedeps_class_test.go: {stable, experimental, not public} x
// {passes S, fails S}.
type U struct {
	A pub.StableOK
	B pub.StableBad
	C pub.ExpOK
	D pub.ExpBad
	E b.RecOK
	F b.RecBad
}
