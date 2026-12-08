//go:build !linux

package main

import (
	"errors"
	"os/exec"
)

// execSupervised is false off Linux: no parent-death signal here, so a
// worker could outlive a supervisor go test killed. newExecSup returns nil
// and every run is checked in one process, as before the worker existed.
const execSupervised = false

// execSupAttr, execSupFifo and execSupEnded are never reached (newExecSup refuses first);
// they keep the supervisor's one file (exec_super.go) building here.
func execSupAttr(*exec.Cmd) {}

func execSupFifo() (string, func(), error) {
	return "", nil, errors.New("no worker off Linux")
}

func execSupEnded(int) bool { return false }
