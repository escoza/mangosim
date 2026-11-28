package main

import (
	"fmt"

	"go.escoza.com/mangosim/host"
)

// checkSchedMode validates an explicit -schedmode and refuses it for a guest
// without the sched set, where it would silently do nothing. "" and "random"
// are the default and always fine.
func checkSchedMode(v string, wasm []byte) error {
	if _, _, err := host.ParseSched(v); err != nil {
		return fmt.Errorf("-schedmode: %w", err)
	}
	if v != "" && v != host.SchedRandom && host.SchedMode(wasm) == "" {
		return fmt.Errorf("-schedmode %s: the guest has no sched set (build it with the stdoverlay sched set), so the flag would do nothing", v)
	}
	return nil
}
