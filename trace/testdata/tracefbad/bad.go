// Package bad is TestScanTracefRefuses's fixture: one tracef shape per
// scanTracef guard, each on the line after a "// bad: <row>" comment, and
// the two sites it accepts. It sits under testdata, so it is parsed by the
// test and never built.
package bad

type sim struct{}

func (s *sim) tracef(who, format string, args ...any) {
	fmt.Fprintf(s.w, "%d HDR %-5s ", s.now, who)
	fmt.Fprintf(s.w, format, args...)
	fmt.Fprintf(s.w, "\n")
}

const local = "LOCAL %d"

// bad: outside
const outside = s.tracef("sim", "OUTSIDE")

func (s *sim) good() {
	s.tracef("sim", "GOOD %d", 1)
	s.tracef("n0", disk.Known, s.args...)
}

func (s *sim) bad() {
	// bad: method value
	f := s.tracef
	// bad: paren
	(s.tracef)("sim", "PAREN")
	// bad: func literal
	s.tracef("sim", "FUNC %s", func() string { return "" }())
	// bad: composite literal
	s.tracef("sim", "COMP %v", []int{1})
	// bad: who func literal
	s.tracef(func() string { return "w" }(), "WHO")
	// bad: concat
	s.tracef("sim", "CONCAT "+"%s", "x")
	// bad: local const
	s.tracef("sim", local, 1)
	// bad: one arg
	s.tracef("sim")
	// bad: int literal
	s.tracef("sim", 5)
	// bad: unknown package
	s.tracef("sim", other.Name)
	// bad: unknown constant
	s.tracef("sim", disk.Missing)
	// bad: call format
	s.tracef("sim", f(), 1)
	// bad: deep selector
	s.tracef("sim", a.b.Name, 1)
	_ = f
}
