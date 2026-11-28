// Package arch uses two names declared only for listed processor types, in
// the two forms the compiler reports: an array length and a plain use.
package arch

var buf *[maxAlloc]byte

// Slots is a plain use of a name declared for !wasm only.
func Slots() int { return maxSlots + len(buf) }
