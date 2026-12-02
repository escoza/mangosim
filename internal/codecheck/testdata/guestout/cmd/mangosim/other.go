package main

// leak reads the lines field outside classification, as a func value
// (line 8) and by a call (line 9), and calls framed() outside the
// allowlist (lines 10 and 11).

func leak(g guestOut) {
	_ = g.get
	_ = g.get()
	_ = g.framed()
	f := g.framed
	_ = f
}

// leak2 prints an outcome's Out where no allowlist entry says so.
func leak2(o outcome) {
	println(o.Out)
}

// leak3 reads the lines as written, by the method, outside classification.
func leak3(g guestOut) []string {
	return g.asWritten()
}
