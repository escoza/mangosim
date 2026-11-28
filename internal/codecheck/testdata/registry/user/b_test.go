package user

import "go.escoza.com/mangosim/targets"

func B(x int) { // writes: direct, element, append, non-first LHS, field, paren, IncDec, deref, slice, index-list, =-range, address-of
	targets.All = nil
	targets.All[0] = x
	targets.All = append(targets.All, x)
	_, targets.All = 0, nil
	targets.All[0].Name = "x"
	(targets.All)[0] = x
	targets.All[0].N++
	*targets.All = x
	targets.All[0:1] = nil
	targets.All[int, int] = x
	for targets.All, targets.All[0] = range x {
	}
	_, _ = &targets.All, &targets.All[0]
	y, n := targets.All[0].Name, len(targets.All) // clean reads
	for _, t := range targets.All {
		_, _, _ = y, n, t
	}
}

// B2 op-assigns the registry: += writes through AssignStmt like = does.
func B2(x int) {
	targets.All[0] += x
}
