package user

import other "go.escoza.com/mangosim/other"

// C writes non-registry names: a local All outside package targets, and
// another package's All field. Neither is reported.
func C(x int) {
	var All []int
	All = nil
	other.All = x
}
