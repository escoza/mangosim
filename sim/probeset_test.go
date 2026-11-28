// The option sets the golden tests run every writer on.

package sim

import (
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// probeSet is the option sets the writers' guards compare on: every row's
// Probe over Defaults() and over the zero RaftOptions, all probes at once
// (with and without -swarm), the edge values in probeEdits over Defaults(),
// and every pair of probes and edits. Its order is fixed.
func probeSet() []RaftOptions {
	set := probeSingles()
	ed := probeEditList()
	for i := range ed {
		for j := i + 1; j < len(ed); j++ {
			o := Defaults()
			ed[i](&o)
			ed[j](&o)
			set = append(set, o)
		}
	}
	return set
}

// probeSingles are probeSet's sets before the pairs.
func probeSingles() []RaftOptions {
	var set []RaftOptions
	all := Defaults()
	for _, r := range Table {
		d, z := Defaults(), RaftOptions{}
		r.Probe(&d)
		r.Probe(&z)
		r.Probe(&all)
		set = append(set, d, z)
	}
	noSwarm := all
	noSwarm.Swarm, noSwarm.SwarmModes = false, nil
	set = append(set, all, noSwarm)
	for _, e := range probeEdits {
		o := Defaults()
		e(&o)
		set = append(set, o)
	}
	return set
}

// probeEditList is every row's Probe, then probeEdits.
func probeEditList() []func(*RaftOptions) {
	var ed []func(*RaftOptions)
	for _, r := range Table {
		ed = append(ed, r.Probe)
	}
	return append(ed, probeEdits...)
}

// probeEdits are the edge values and the interacting combinations the
// writers have rules for: the 0/20s stop, the > 0 numbers (0, tiny, 1,
// negative), the defaults spelled two ways, the -swarm, -liveness and
// -restart-on-exit sub-flags with and without their parent, the torn
// profile with -torn=false, picks out of order, every disk model and a
// -mix spec.
var probeEdits = []func(*RaftOptions){
	func(o *RaftOptions) { o.StopAt = 0 },
	func(o *RaftOptions) { o.StopAt = 20 * time.Second },
	func(o *RaftOptions) { o.StopAt = time.Minute },
	func(o *RaftOptions) { o.StopAt = 1500 * time.Millisecond },
	func(o *RaftOptions) { o.Servers = 0 },
	func(o *RaftOptions) { o.Servers = -1 },
	func(o *RaftOptions) { o.Faults = 0 },
	func(o *RaftOptions) { o.Faults = -1 },
	func(o *RaftOptions) { o.LostFsync, o.EIO, o.ENOSPC, o.Drop = 1e-05, 0.000123, 1, 0.1 },
	func(o *RaftOptions) { o.LostFsync, o.EIO, o.ENOSPC, o.Drop = -0.1, -1e-05, -1, -0.5 },
	func(o *RaftOptions) {
		o.FsyncLat, o.ClockCharge, o.SpinYield, o.MemMiB = -time.Millisecond, -time.Microsecond, -1, -1
	},
	func(o *RaftOptions) { o.FsyncLat, o.ClockCharge, o.SpinYield = 1500*time.Microsecond, 1, time.Second },
	func(o *RaftOptions) { o.PowerLoss, o.KeepAlive = host.PowerLossSilent, -1 },
	func(o *RaftOptions) { o.KeepAlive = 40 * time.Second },
	func(o *RaftOptions) { o.ReadMode = "" },
	func(o *RaftOptions) { o.ReadMode = "barrier" },
	func(o *RaftOptions) { o.Sched = host.SchedRandom },
	func(o *RaftOptions) { o.Sched = "pct:3" },
	func(o *RaftOptions) { o.Yield = 100 },
	func(o *RaftOptions) { o.Bugs, o.GOGC = "nosync,leaseread", "off" },
	func(o *RaftOptions) {
		o.Swarm, o.SwarmModes = true, []string{host.SwarmModeTornProfile, host.SwarmModeFsyncErr}
	},
	func(o *RaftOptions) { o.SwarmModes = []string{host.SwarmModeSched} },
	func(o *RaftOptions) { o.Liveness, o.LivenessAt, o.LivenessBound = true, 15*time.Second, 8*time.Second },
	func(o *RaftOptions) { o.LivenessAt, o.LivenessBound = 15*time.Second, 8*time.Second },
	func(o *RaftOptions) { o.Liveness, o.LivenessAt, o.StopAt = true, 40*time.Second, 30*time.Second },
	func(o *RaftOptions) { o.Liveness, o.LivenessAt = true, -time.Second },
	func(o *RaftOptions) { o.RestartOnExit, o.RestartDelay, o.RestartMax = true, 2*time.Second, 3 },
	func(o *RaftOptions) { o.RestartDelay, o.RestartMax = time.Second, 2 },
	func(o *RaftOptions) { o.RestartOnExit, o.RestartMax = true, -1 },
	func(o *RaftOptions) { o.Torn, o.TornProfile = false, disk.TornOrdered },
	func(o *RaftOptions) { o.TornProfile = disk.TornWriteback },
	func(o *RaftOptions) {
		o.Picks = []host.DiskPick{{Node: 3, Op: 9, Errno: disk.EIO}, {Node: 1, Op: 12}, {Node: 1, Op: 2, Errno: disk.ENOSPC}}
	},
	func(o *RaftOptions) { o.FS, o.FsyncErr = disk.FSPosix, disk.FsyncErrLinux },
	func(o *RaftOptions) { o.FS, o.FsyncErr = disk.FSExt4, disk.FsyncErrLinux },
	func(o *RaftOptions) { o.FS, o.FsyncErr = disk.FSXFS, disk.FsyncErrLinux },
	func(o *RaftOptions) { o.FS, o.FsyncErr = disk.FSPosix, disk.FsyncErrPosix },
	func(o *RaftOptions) { o.FS, o.FsyncErr = disk.FSXFS, disk.FsyncErrPosix },
	func(o *RaftOptions) { o.ExtraArgs = []string{"-clients", "2", "-note=a b"} },
	func(o *RaftOptions) { o.ExtraArgs = []string{} },
	func(o *RaftOptions) {
		o.MixSpec = "partition=3,kill=1,slowdisk=2"
		_ = host.ParseMix(o.MixSpec, &o.Mix)
	},
	func(o *RaftOptions) { o.Ext4, o.PartDrops, o.GetPut = true, true, true },
	func(o *RaftOptions) { o.ClockPhase, o.NetClose = host.ClockPhaseSeed, host.CloseLinux },
	func(o *RaftOptions) { o.Plan = &host.Plan{Seed: 4} },
}
