// The probes Table rows set that need a value built once (Ctx, Plan); the
// probe sets the golden tests run on are in probeset_test.go.

package sim

import (
	"context"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// probeCtx is the Ctx probe: any non-nil context.
var probeCtx = context.Background()

// probePlan is the Plan probe: a plan whose liveness phase and restart
// policy win over the flags'.
func probePlan() *host.Plan {
	return &host.Plan{Seed: 9,
		Liveness:   &host.LivenessSpec{At: host.Dur(3 * time.Second), Bound: host.Dur(time.Second), Core: []int{1, 2}},
		Supervisor: &host.SupervisorSpec{Delay: host.Dur(2 * time.Second), Max: 3}}
}

// probeSink is the DiskTap probe's sink: it reads nothing.
type probeSink struct{}

func (probeSink) PowerLoss(int, string, int64, disk.Tree) {}
func (probeSink) End([]string, int64, []disk.Tree)        {}
