package sim

import (
	"testing"

	"go.escoza.com/mangosim/host"
)

// checkTorn looks at every swarm mode, not only the first or the last
// (harness checklist item 16): tornprofile sorts last among parsed modes, so
// these hand-built lists also put it first and in the middle.
func TestCheckTornSwarmModesAnyPosition(t *testing.T) {
	for _, m := range [][]string{
		{host.SwarmModeTornProfile, host.SwarmModeSched},
		{host.SwarmModeFsyncErr, host.SwarmModeTornProfile, host.SwarmModeSched},
		{host.SwarmModeFsyncErr, host.SwarmModeSched, host.SwarmModeTornProfile},
	} {
		if checkTorn(RaftOptions{SwarmModes: m}) == nil {
			t.Errorf("modes %v with torn off: accepted", m)
		}
		if err := checkTorn(RaftOptions{Torn: true, SwarmModes: m}); err != nil {
			t.Errorf("modes %v with torn on: %v", m, err)
		}
	}
	if err := checkTorn(RaftOptions{SwarmModes: []string{host.SwarmModeFsyncErr, host.SwarmModePersistent, host.SwarmModeSched}}); err != nil {
		t.Errorf("no tornprofile mode: %v", err)
	}
}
