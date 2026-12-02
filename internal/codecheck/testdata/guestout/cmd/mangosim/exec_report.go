package main

func report(g guestOut) []string {
	_ = g.framed()
	return g.framed()
}

func other(g guestOut) []string {
	return g.framed()
}

type rec struct{ rawOut *guestOut }

// show reads rawOut twice where the allowlist says once: a print of the raw
// stream next to the sink.
func show(r rec) {
	_ = r.rawOut
	println(r.rawOut)
}
