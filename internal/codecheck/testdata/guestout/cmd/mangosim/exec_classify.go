package main

type guestOut struct{ get func() []string }

func (g guestOut) asWritten() []string { return g.get() }

func (g guestOut) framed() []string { return g.asWritten() }

func classify(g guestOut) int { return len(g.asWritten()) }

type outcome struct{ Out guestOut }

// hold is a listed read of the Out field (once).
func hold(g guestOut) (o outcome) {
	o.Out = g
	return o
}
