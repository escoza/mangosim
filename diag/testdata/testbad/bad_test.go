package testbad

import (
	"testing"

	"go.escoza.com/mangosim/sim"
)

// TestBadGuest fails at the guest build; `mangosim test` must explain why.
func TestBadGuest(t *testing.T) {
	sim.Run(t, sim.Scenario{Guest: "./guest", Nodes: 1})
}
