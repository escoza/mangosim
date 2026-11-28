package prod

import tgts "go.escoza.com/mangosim/targets"

// D writes the registry through an import alias (case d); R only reads it.
func D() { tgts.All = nil }

func R() {
	for _, t := range tgts.All {
		_ = t
	}
}
