//go:build !wasip1

// mangosim build overlay (compat): upstream's rtutil.s is empty; it only
// lets rtutil.go declare its go:linkname functions without bodies. On wasip1
// this copy builds nothing, so the package has no assembly file: the go
// command runs asm in the package directory, which a guest build's
// VirtualRoot layout does not have on disk. The compiler accepts the bodyless
// declarations without one, since they are all linknamed.
