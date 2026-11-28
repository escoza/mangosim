package a

import "go.escoza.com/mangosim/b"

// T holds a concrete type with methods (counted), a plain data struct and an
// interface (not counted).
type T struct {
	S *b.Svc
	D b.Data
	I b.Iface
}

// F takes the concrete type again: the edge is reported once.
func F(x []b.Svc) b.Data { return b.Data{} }

// G uses a concrete type only in its body, which does not count.
func G() {
	var o b.Other
	_ = o
}
