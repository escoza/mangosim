package pub

// StableOK is a stable declaration that would pass rule S.
type StableOK struct{ X int }

func (StableOK) M() {}

// StableBad is a stable declaration that fails rule S.
type StableBad struct{ x int }

func (StableBad) M() {}

// ExpOK would pass rule S.
//
// Experimental: not in the stable set.
type ExpOK struct{ X int }

func (ExpOK) M() {}

type (
	// ExpBad fails rule S.
	//
	// Experimental: not in the stable set.
	ExpBad struct{ C chan int }
)

func (ExpBad) M() {}
