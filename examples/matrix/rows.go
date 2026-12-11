package matrix

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"
)

// rows is the matrix. The real rows re-declare the scenario of the example
// whose test already asserts the on and fixed arms (examples/wal and
// examples/cachemutex), because those scenarios live in
// _test files; SPEC.md names the drift risk and TestMatrix is the check. A gap
// row has no arms: it names the feature keys it accounts for and the milestone
// of the plan document that adds the example.
var rows = []Row{
	{
		ID: "D-torn", Feature: "Disk.Torn", Features: []string{"disk.Torn"}, Example: "wal",
		Path: PathSweep, Seeds: [2]uint64{1, 40}, MinOn: 16, Seed: 1,
		Scenario: walScenario,
		Off:      func(c *host.Config) { c.Disk.Torn = false },
	},
	{
		ID: "S-yield", Feature: "-yield 10 with the yield overlay", Features: []string{"cfg.Yield"}, Example: "cachemutex",
		Path: PathCLI, Seeds: [2]uint64{1, 200}, MinOn: 54, Seed: 1,
		CLI: &CLISpec{
			Guest: "./examples/cachemutex/guest", Std: "fastpath,net,exec,syscall,yield", OffStd: "fastpath,net,exec,syscall",
			Flags: []string{"-yield", "10"}, Nodes: 2, Stop: "3s", FixedArg: "-fixed",
		},
	},

	gap("D-tornprofile", "Disk.TornProfile", "M2: rerun D-torn per D7 profile", "disk.TornProfile"),
	gap("D-eio", "Disk.EIOProb", "M1 readerr", "disk.EIOProb"),
	gap("D-enospc", "Disk.ENOSPCProb", "M1 enospcq", "disk.ENOSPCProb"),
	gap("D-lostfsync", "Disk.LostFsyncProb", "M1 enospcq: no application fix exists, decision pending", "disk.LostFsyncProb"),
	gap("D-fsyncerr", "Disk.FsyncErr", "M1 fsyncretry", "disk.FsyncErr"),
	gap("D-ext4", "Disk.FileSyncCommitsJournal", "M1 dirsync", "disk.FileSyncCommitsJournal"),
	gap("D-fs", "Disk.FS (ext4/xfs periodic commit, grounding D1 D2 P2)", "M1 dirsync: needs an example whose bug shows only past the measured commit delay", "disk.FS"),
	gap("D-crash-kill", "FKill without power loss", "M1 bufack", "plan.kill", "mix.Kill"),
	gap("D-crash-power", "FPowerLoss kind", "M1 bufack: examples/wal exercises Kill{PowerLoss} only together with Torn, so the kind has no arm of its own", "plan.power-loss", "mix.PowerLoss"),
	gap("D-powerall", "FPowerLossAll", "M2 replack", "plan.power-loss-all", "mix.PowerLossAll"),
	gap("D-diskfull", "FDiskFull", "M1 enospcq", "plan.disk-full", "mix.DiskFull"),
	gap("D-fsro", "FFSReadonly", "M1 ackcache", "plan.fs-readonly", "mix.FSReadonly"),
	gap("D-fsshutdown", "FFSShutdown", "M1 readerr", "plan.fs-shutdown", "mix.FSShutdown"),
	gap("D-badrange", "FBadRange", "M1 readerr", "plan.bad-range", "mix.BadRange"),
	gap("D-slowdisk", "FSlowDisk", "M2 leaselapse", "plan.slow-disk", "mix.SlowDisk"),
	gap("D-slowio", "FSlowIO", "M2 leaselapse", "plan.slow-io", "mix.SlowIO"),
	gap("D-crossfile", "FCrossFile", "M1 bufack: needs an example whose bug shows only when a later file's op survives an earlier file's lost append", "plan.cross-file", "mix.CrossFile"),
	gap("N-partition", "held partitions (Scenario.Partitions, Net.RandPartitions)", "M2 failover. examples/lockclient was measured as a row and refused: its off arm (Net.RandPartitions = 0) still violated on 11 of 40 seeds (5 7 10 14 19 23 25 26 31 37 39), because the lease race needs no partition; it grounds nothing", "net.RandPartitions"),
	gap("N-partition-plan", "explicit and planned partitions", "M2: N-partition covers the seeded RandPartitions draw only", "net.Partitions", "plan.partition", "mix.Partition"),
	gap("N-oneway", "FOneWay", "M2 failover", "plan.oneway", "mix.OneWay"),
	gap("N-isolate-leader", "FIsolate", "M2 failover: no example plants a bug a leader cut-off finds", "plan.isolate-leader", "mix.IsolateLeader"),
	gap("N-partdrop", "Net.PartitionDrops", "M2 fireforget", "net.PartitionDrops"),
	gap("N-partdrop-giveup", "Net.PartDropGiveUp (TCP_USER_TIMEOUT budget)", "M2 fireforget: needs an example whose bug shows only once a sender gives up inside a cut shorter than tcp_retries2", "net.PartDropGiveUp"),
	gap("N-drop", "Net.DropProb", "M2: measure examples/httpretry with DropProb only", "net.DropProb"),
	gap("N-netclose", "Net.Close", "M2 earlyclose, gated on E", "net.Close"),
	gap("N-synreturn", "Net.SYNReturn (-synreturn)", "M2 failover: needs an example whose bug shows only when a connect waits out a one-way cut", "net.SYNReturn"),
	gap("N-netpower", "Net.PowerLoss and Net.KeepAlive", "M2 readhang", "net.PowerLoss", "net.KeepAlive"),
	gap("T-clockstep", "FClockStep", "M2 leaselapse", "plan.clock-step", "mix.ClockStep"),
	gap("P-pause", "FPause", "M2 leaselapse", "plan.pause", "mix.Pause"),
	gap("S-sched", "Config.Sched (-sched)", "M3: wmrepro with a fixed twin", "cfg.Sched"),
	gap("S-liveness", "Config.Liveness (-liveness)", "M3 electstall", "cfg.Liveness"),
	gap("S-supervisor", "Config.Supervisor (-restart-on-exit)", "M3: a fail-stop example whose bug shows only after the restart reads the store back", "cfg.Supervisor"),
	gap("S-swarm", "-swarm", "M3: swarm draw on enospcq", "search.swarm"),
	gap("S-shrink", "mangosim shrink", "M3: shrink on examples/wal", "search.shrink"),
	gap("S-exec", "go test -exec \"mangosim exec\"", "M3 execdisk: the exec path arrives with its first row", "search.exec"),
	gap("S-exec-faults", "MANGOSIM_FAULTS profiles", "M3 execdisk", "exec.disk", "exec.net", "exec.all", "exec.disk-linux", "exec.all-linux"),
	gap("S-exec-probe", "MANGOSIM_FAULTS=probe", "needs an example of a server that hangs on a connection that sends nothing (a close/handshake hang), not execdisk", "exec.probe"),
}

// gap is a row with no arms: the keys are accounted for and the reason says
// when an example replaces it.
func gap(id, feature, why string, keys ...string) Row {
	return Row{ID: id, Feature: feature, Features: keys, Gap: why}
}

func walScenario(fixed bool) sim.Scenario {
	name := "wal-buggy"
	if fixed {
		name = "wal-fixed"
	}
	return sim.Scenario{
		Name:  name,
		Guest: "../wal/guest",
		Nodes: 2, // node 1 is the logger; node 0 is never faulted
		Args: func(id int) []string {
			a := []string{"-id", fmt.Sprint(id)}
			if fixed {
				a = append(a, "-fixed")
			}
			return a
		},
		Stop: 3 * time.Second,
		Tune: func(c *host.Config) {
			c.Disk.Torn = true
			for _, at := range []time.Duration{400, 900, 1400, 1900} {
				c.Kills = append(c.Kills, host.Kill{Node: 1, At: at * time.Millisecond, RestartAt: at*time.Millisecond + 50*time.Millisecond, PowerLoss: true})
			}
		},
		// Every record acknowledged before a power loss must be recovered.
		Check: []sim.Check{func(r *sim.Result) []string {
			var v []string
			acked := 0
			for _, l := range r.Lines("") {
				if l.Node != 1 {
					continue
				}
				switch {
				case strings.HasPrefix(l.Text, "ACKED "):
					acked, _ = strconv.Atoi(strings.TrimPrefix(l.Text, "ACKED "))
				case strings.HasPrefix(l.Text, "RECOVERED "):
					if n, _ := strconv.Atoi(strings.TrimPrefix(l.Text, "RECOVERED ")); n < acked {
						v = append(v, fmt.Sprintf("n1@%v: recovered %d records, but %d were acknowledged", l.At, n, acked))
					}
				}
			}
			if fixed && acked < 100 {
				v = append(v, fmt.Sprintf("fixed log acknowledged only %d records", acked))
			}
			return v
		}},
	}
}
