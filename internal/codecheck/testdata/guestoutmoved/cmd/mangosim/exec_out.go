package main

// guestOut declared outside exec_classify.go: the check must call itself stale.
type guestOut struct{ get func() []string }
