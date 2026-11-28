package sweep

import (
	"go.escoza.com/mangosim/raftguest/scenario"
	sc "go.escoza.com/mangosim/raftguest/scenario"
)

var F = scenario.RelaxCheck()

func Direct()  { scenario.RelaxCheck() }
func Aliased() { sc.RelaxCheck() }
func Value()   { f := scenario.RelaxCheck; _ = f }
