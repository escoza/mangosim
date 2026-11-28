package testudp

import (
	"testing"
	"time"

	"go.escoza.com/mangosim/sim"
)

func TestUDPGuest(t *testing.T) {
	sim.Run(t, sim.Scenario{Guest: "./guest", Nodes: 1, Stop: time.Second})
}
