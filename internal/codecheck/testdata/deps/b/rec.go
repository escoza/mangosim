package b

// RecOK is a record of a package outside the stable set: it passes rule S.
type RecOK struct {
	X int
	Y []string
}

func (RecOK) String() string { return "" }

// RecBad has a method and an unexported field: it fails rule S.
type RecBad struct{ X, y int }

func (RecBad) String() string { return "" }
