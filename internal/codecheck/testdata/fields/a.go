package fields

// Commented is the all-good case.
type Commented struct {
	// Doc says what it holds.
	A    int
	B    int // trailing comment, ns; 0 = off
	C, D int // two names share one comment
}

type Bare struct {
	X      int
	Y      int // y
	Z      int // Z: zero means unset
	_      int
	GA, GB int // ga gb

	OA, OAX int // oa oax
	Max_n   int // max_n
	Up      int // UP
	N       int // count n
	ID2     int // id2
	Valid   int // a valid count
	Val     int // val
	Pu      int // _
	Pv      int // pv_
	Pq      int // __pq__
	Pr      int // _ note
	Pw_2    int // pw_2
	Ta_     int // ta_
	Tb_     int // tb
	Tg_     int // tg holds the count
	_Tc     int // _tc
	_Td     int // td
	__Te__  int // __te__
	__Tf__  int // tf
}

type Embedded struct {
	Commented
	*Bare
	Own string
}

type Outer struct {
	In struct {
		P int
		Q int // q holds a count
	} // inner anonymous struct
	Slice []struct {
		R int
	} // anonymous element type
}

var global struct {
	G int
}

func (b *Bare) method() {
	var local struct{ L int }
	_ = local
	type localType struct{ M int }
}
