package raft

import "go.escoza.com/mangosim/raftguest/scenario"

func RelaxBounded() { scenario.RelaxCheck(); scenario.RelaxCheck() }

// Other is a finding: an allowed file, the wrong function.
func Other() { scenario.RelaxCheck() }

var P = scenario.RelaxCheck()
