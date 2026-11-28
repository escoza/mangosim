// Package cgomixed has one cgo file and one plain file that needs it. With cgo
// off, the cgo file is dropped and the plain file fails to compile.
package cgomixed

func Quad(a int) int { return twice(twice(a)) }
