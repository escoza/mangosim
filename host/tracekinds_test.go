package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// tkDir holds one golden file per tracekinds family
// (the plan document layer 2).
// The files end in .golden, not .trace: each is several runs joined under
// "== family config" headers, not one recorded trace, and the adapters'
// differential tests read every testdata *.trace as a recorded trace.
const tkDir = "testdata/tracekinds"

// tkRun is one deterministic run of a tracekinds family: an existing host
// test's guest and Config, unchanged but for TraceSched (off, except in the
// sched family: the scheduler lines would outnumber the rest) and a wall
// clock Ctx. A run with sim set instead drives a guestless Sim through the
// host's event code, as the unit test named in its comment does, for a kind
// no short guest run reaches; its golden text is that Sim's trace.
type tkRun struct {
	name string                    // the run's name, its "== " header line in the golden
	wasm func(t *testing.T) []byte // the guest, built once by its test's helper
	cfg  func(t *testing.T) Config // the Config, from its test's helper
	sim  func(t *testing.T) []byte // a guestless Sim's trace, when wasm and cfg are nil
}

// tkFamily is one golden file: its runs, in order.
type tkFamily struct {
	name string  // the file is tkDir/<name>.golden
	runs []tkRun // the runs whose lines the file holds
}

// tkQuiet is c with the scheduler trace off.
func tkQuiet(c Config) Config {
	c.TraceSched = false
	return c
}

func tkGuest(*testing.T) []byte { return guestWasm }

func tkWithNet(t *testing.T) []byte {
	w, _ := loopbackWasm(t)
	return w
}

func tkSpin(t *testing.T) []byte { return spinwriteWasm(t) }

// tkScript is TestProcNonWasm's Config: the guest execs a shell script,
// under StrictUnsupported when strict.
func tkScript(strict bool) Config {
	c := procCfg(7, "nonwasm")
	c.Files = []File{{Path: "testdata", Dir: true}, {Path: "testdata/hello.sh", Data: []byte("#!/bin/sh\necho hello\n")}}
	c.StrictUnsupported = strict
	return c
}

// tkFamilies are the runs TestTraceKindsGolden pins. Each run's Config is
// the one an existing host test runs (named in its comment), so the
// files hold the kinds the host tests reach; kinds no run reaches are in
// trace/testdata/kinds-uncovered.txt.
func tkFamilies() []tkFamily {
	var pd []tkRun
	for i, c := range pdCells() {
		pd = append(pd, tkRun{fmt.Sprintf("partdrop cell %d", i), partdropWasm, func(*testing.T) Config {
			// pdRunCell's Config, under CloseLinux, seed 1.
			stop := c.stop
			if stop == 0 {
				stop = 3500 * time.Millisecond
			}
			cf := pdCfg(1, CloseLinux, c.heal, stop, c.args...)
			cf.Kills = c.kills
			if c.linux {
				cf.Net.PartDropGiveUp = 0
			}
			if c.recut {
				cf.Net.Partitions = append(cf.Net.Partitions, Partition{From: 790 * time.Millisecond, To: 2 * time.Second, Side: []int{1}})
			}
			if c.silent {
				cf.Net.PowerLoss = PowerLossSilent
			}
			return cf
		}, nil})
	}
	var closes []tkRun
	for _, c := range nrOffCases() {
		closes = append(closes,
			tkRun{"close " + c.name + " default", netrealismWasm, func(*testing.T) Config { return nrCfg(1, c.scen, DefaultNet(), c.kills...) }, nil},
			tkRun{"close " + c.name + " linux", netrealismWasm, func(*testing.T) Config { return nrCfg(1, c.scen, nrNet(CloseLinux), c.kills...) }, nil})
	}
	ds := func(name string, fs disk.FSProfile, evs ...FaultEvent) tkRun {
		return tkRun{name, diskStateGuest, func(*testing.T) Config { return diskStateCfg(disk.Mode{FS: fs}, onePlan(evs...)) }, nil}
	}
	kf := func(name string, kills []Kill) tkRun {
		return tkRun{name, killfsyncWasm, func(*testing.T) Config {
			// kfRun's Config.
			return Config{
				RunSpec: RunSpec{
					Seed:   1,
					Nodes:  2,
					StopAt: 700 * time.Millisecond,
					Net:    DefaultNet(),
					Disk:   disk.Mode{FsyncLat: kfLat},
					Kills:  kills,
					Args:   func(i int) []string { return []string{"-role", map[int]string{0: "server", 1: "client"}[i]} },
				},
			}
		}, nil}
	}
	k := 200 * time.Millisecond
	return []tkFamily{
		{"sched", []tkRun{{"sched", tkGuest, func(*testing.T) Config {
			c := cfg(1, false, false) // TestSameSeedSameTrace, cut short
			c.StopAt = 300 * time.Millisecond
			return c
		}, nil}}},
		{"faults", []tkRun{
			{"faults 42", tkGuest, func(*testing.T) Config { return tkQuiet(cfg(42, false, true)) }, nil},                              // TestSameSeedSameTrace
			{"inflight 1", tkGuest, func(*testing.T) Config { return tkQuiet(inflightCfg(1)) }, nil},                                   // partition_inflight_test.go
			{"pctcp 1", tkGuest, func(*testing.T) Config { c := tkQuiet(cfg(1, true, false)); c.NetSched = "pctcp:2"; return c }, nil}, // netsched_pctcp_test.go's mode
			{"loss reset 5", tkGuest, func(*testing.T) Config { // TestNetHardDrops's loss, plus TestLoopbackReset's reset fault
				c := tkQuiet(cfg(5, true, false))
				c.StopAt = 3 * time.Second
				c.Net.LossProb, c.Net.ResetProb = 0.02, 0.02
				return c
			}, nil},
			{"branch 800ms seed 1", tkGuest, func(*testing.T) Config { // TestForkReseedEqualsFresh's fresh run, cut short, without Fast (same trace, no second compile)
				c := tkQuiet(cfg(0, false, true))
				c.StopAt = 1500 * time.Millisecond
				c.Branch = &Branch{At: 800 * time.Millisecond, Seed: 1}
				return c
			}, nil},
		}},
		{"hostsim", tkSims()},
		{"plan", []tkRun{
			{"plan 1", tkGuest, func(*testing.T) Config { return tkQuiet(planCfg(1)) }, nil}, // TestPlanEqualsSeed
			{"plan 2", tkGuest, func(*testing.T) Config { return tkQuiet(planCfg(2)) }, nil},
			{"plan 3", tkGuest, func(*testing.T) Config { return tkQuiet(planCfg(3)) }, nil},
			{"plan 4", tkGuest, func(*testing.T) Config { return tkQuiet(planCfg(4)) }, nil}, // layout 2: the lowest planCfg seed with a oneway fault
		}},
		{"liveness", []tkRun{
			{"liveness 42", tkGuest, func(*testing.T) Config { return tkQuiet(liveCfg(42, true, nil)) }, nil}, // TestLivenessHashStable
			{"liveness 7", tkGuest, func(*testing.T) Config { return tkQuiet(liveCfg(7, false, nil)) }, nil},
			{"supervisor liveness", supervisorWasm, func(*testing.T) Config { return supLive("2", "1800ms") }, nil}, // TestSupervisorLiveness
			{name: "phase on hand-set faults", sim: tkLivePhase},
		}},
		{"partdrop", pd},
		{"close", closes},
		{"crashscope", []tkRun{ // crashscope_test.go's and crashscope_cells_test.go's Configs, seed 1
			{"crash scope lose", crashscopeWasm, func(*testing.T) Config { return csCfg("lose", 1, CrashSeeded, nil, nil) }, nil},
			{"crash scope refused", crashscopeWasm, func(*testing.T) Config {
				return csCfg("armdir", 1, CrashSeeded, nil, func(c *Config) { c.Args = func(int) []string { return []string{"-mode", "armdir", "-dir", "/d/s"} } })
			}, nil},
			{"crash scope no crash", crashscopeWasm, func(*testing.T) Config { return csCfg("uniform", 1, CrashPlan, nil, nil) }, nil},
			{"crash scope graft failed", crashscopeWasm, func(*testing.T) Config { return csCfg("gone", 1, CrashSeeded, nil, nil) }, nil},
			{"crash scope kill", crashscopeWasm, func(*testing.T) Config {
				return csCfg("again", 1, CrashSeeded, nil, func(c *Config) { c.Kills = []Kill{{Node: 0, At: time.Second, RestartAt: 2 * time.Second}} })
			}, nil},
			{"crash scope two nodes", crashscopeWasm, func(*testing.T) Config {
				return csCfg("multi", 1, CrashSeeded, nil, func(c *Config) {
					c.Nodes = 2
					c.Args = func(i int) []string { return []string{"-mode", "multi", "-node", fmt.Sprint(i)} }
				})
			}, nil},
		}},
		{"netpower", []tkRun{
			{"power silent", netrealismWasm, func(*testing.T) Config { // netpower_test.go
				return npCfg(1, "rd", npNet(PowerLossSilent, 0), 100*time.Second, nil, npPower...)
			}, nil},
			{"power reset", netrealismWasm, func(*testing.T) Config {
				return npCfg(1, "rd", npNet(PowerLossReset, 0), 5*time.Second, nil, npPower...)
			}, nil},
			{"write to powered-off", netrealismWasm, func(*testing.T) Config {
				return npCfg(1, "wr", npNet(PowerLossSilent, 0), 1000*time.Second, []string{"-at", "2s"}, npPower...)
			}, nil},
			{"dial powered-off", netrealismWasm, func(*testing.T) Config { // TestDialPoweredOffTimesOut
				return npCfg(1, "dial", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, npPower...)
			}, nil},
			{"dial-write SYN give-up", netrealismWasm, func(*testing.T) Config { // TestDialWriteSYNGiveUp
				return npCfg(1, "dialw", npNet(PowerLossSilent, 0), 400*time.Second, []string{"-at", "2s", "-linger", "30s"}, npPower...)
			}, nil},
			{"dial not listening yet", netrealismWasm, func(*testing.T) Config { // TestDialDuringPowerOffRestart, seed 1
				kill := Kill{Node: 0, At: time.Second, RestartAt: 3 * time.Second, PowerLoss: true}
				return npCfg(1, "dial", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s", "-ldelay", "500ms"}, kill)
			}, nil},
			{"SYN stops with client close", netrealismWasm, func(*testing.T) Config { // TestSYNStopsWithClient, case close
				return npCfg(1, "dialc", npNet(PowerLossSilent, 0), 20*time.Second, []string{"-at", "2s", "-linger", "10s"}, npRestart3)
			}, nil},
			{"SYN retransmit partitioned", netrealismWasm, func(*testing.T) Config { // TestSYNRetransmitPartitioned, drops=false
				nc := npNet(PowerLossSilent, 0)
				nc.Partitions = []Partition{{From: 2500 * time.Millisecond, To: 4500 * time.Millisecond, Side: []int{0}}}
				return npCfg(1, "dial", nc, 200*time.Second, []string{"-at", "2s"}, npRestart3)
			}, nil},
			{"SYN-ACK lost to a return cut", netrealismWasm, func(*testing.T) Config { // TestSYNReturnCutCells, 2.5 s, drops=false
				nc := npNet(PowerLossSilent, 0)
				nc.SYNReturn = true
				nc.Partitions = []Partition{retCut(time.Second, 4500*time.Millisecond)}
				return npCfg(1, "dial", nc, 60*time.Second, []string{"-at", "2s"})
			}, nil},
		}},
		{"disk", []tkRun{
			ds("disk full", disk.FSPosix, FaultEvent{At: ms(350), Kind: FDiskFull, Nodes: []int{0}, Dur: ms(300)}), // TestDiskStates
			ds("fs readonly", disk.FSPosix, FaultEvent{At: ms(350), Kind: FFSReadonly, Nodes: []int{0}, Dur: ms(300)}),
			ds("fs shutdown", disk.FSPosix, FaultEvent{At: ms(350), Kind: FFSShutdown, Nodes: []int{0}, Dur: ms(300)}),
			ds("bad range", disk.FSPosix, FaultEvent{At: ms(150), Kind: FPowerLoss, Nodes: []int{0}, Dur: ms(50)}, // TestDiskStatesBadRange
				FaultEvent{At: ms(220), Kind: FBadRange, Nodes: []int{0}, Path: "data", Dur: ms(350)},
				FaultEvent{At: ms(230), Kind: FBadRange, Nodes: []int{0}, Path: "missing", Dur: ms(10)}),
			{"crossfile", walMarkerWasm, func(*testing.T) Config { // TestCrossFileFireResolves
				power := FaultEvent{At: Dur(1500 * time.Millisecond), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(300 * time.Millisecond)}
				xf := FaultEvent{At: Dur(1200 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}}
				c, _ := wmConfig(context.Background(), 3, "", wmPlan(xf, power))
				return c
			}, nil},
			kf("killfsync", []Kill{{Node: 0, At: k}, {Node: 0, At: k + 60*time.Millisecond, PowerLoss: true, RestartAt: k + 100*time.Millisecond}}),        // killfsync_test.go
			{"fsync errseq", fsyncRetryGuest, func(*testing.T) Config { return fsyncFaultCfg(1, "errseq", disk.Mode{FsyncErr: disk.FsyncErrLinux}) }, nil}, // TestErrseqNewFDSeesPendingError
			{"fsync retry", fsyncRetryGuest, func(*testing.T) Config { return fsyncFaultCfg(1, "retry", disk.Mode{FsyncErr: disk.FsyncErrPosix}) }, nil},
			{"write-wait kill", killfsyncWasm, func(t *testing.T) Config { // TestKillWriteWaitDefers, its middle instant
				return Config{
					RunSpec: RunSpec{
						Seed:   1,
						Nodes:  2,
						StopAt: 700 * time.Millisecond,
						Net:    DefaultNet(),
						Disk:   disk.Mode{WriteLat: wlLat},
						Kills:  []Kill{{Node: 0, At: wlAck(t) - 4*time.Millisecond}},
						Args:   func(i int) []string { return []string{"-role", map[int]string{0: "server", 1: "client"}[i]} },
					},
				}
			}, nil},
			ds("slow io, power-loss all", disk.FSPosix, FaultEvent{At: ms(300), Kind: FSlowIO, Nodes: []int{0}, Dur: ms(300), Factor: 5}, // faultrows_test.go's kinds
				FaultEvent{At: ms(900), Kind: FPowerLossAll, Nodes: []int{0}, Durs: []Dur{ms(100)}}),
			{"lost fsync", killfsyncWasm, func(*testing.T) Config { // kfRun's Config, no kill, with mmap_test.go's LostFsyncProb 1
				return Config{
					RunSpec: RunSpec{
						Seed:   1,
						Nodes:  2,
						StopAt: 700 * time.Millisecond,
						Net:    DefaultNet(),
						Disk:   disk.Mode{FsyncLat: kfLat, LostFsyncProb: 1},
						Args:   func(i int) []string { return []string{"-role", map[int]string{0: "server", 1: "client"}[i]} },
					},
				}
			}, nil},
		}},
		{"udp", []tkRun{
			{"udp echo", udpGuest, func(*testing.T) Config { return udpCfg(1, "echo") }, nil}, // udp_test.go
			{"udp semantics", udpGuest, func(*testing.T) Config { return udpCfg(1, "semantics") }, nil},
			{"udp order", udpGuest, func(*testing.T) Config { return udpCfg(1, "order") }, nil},
			{"udp order mix", udpGuest, func(*testing.T) Config { // orderRun, seed 5, all three faults
				c := udpCfg(5, "order")
				c.StopAt = 8 * time.Second
				c.Net.MinLat, c.Net.MaxLat = time.Millisecond, 30*time.Millisecond
				c.Net.UDPReorderProb, c.Net.UDPDupProb, c.Net.DropProb = 0.3, 0.3, 0.1
				return c
			}, nil},
			{"udp partition", udpGuest, func(*testing.T) Config { // TestUDPPartitionDrops, a holding partition
				c := udpCfg(1, "echo")
				c.Net.Partitions = []Partition{{From: 0, To: 700 * time.Millisecond, Side: []int{2}}}
				return c
			}, nil},
			{"udp arm window", udpGuest, func(*testing.T) Config { // udpArmCfg's window, closed on a client's line
				c := udpCfg(1, "echo")
				c.Arm = &Arm{On: "SERVER", Off: "CLIENT", Net: c.Net}
				return c
			}, nil},
		}},
		{"proc", []tkRun{
			{"selfexec", execWasm, func(*testing.T) Config { return procCfg(1, "selfexec") }, nil}, // proc_test.go
			{"pipes", execWasm, func(*testing.T) Config { return procCfg(2, "pipes") }, nil},
			{"kill", execWasm, func(*testing.T) Config { return procCfg(5, "kill") }, nil},
			{"nonwasm", execWasm, func(*testing.T) Config { return procCfg(7, "nonwasm") }, nil},
			{"syscall stubs", syscallWasm, func(*testing.T) Config { return sysCfg(1, "stubs") }, nil}, // syscall_test.go
			{"syscall link", syscallWasm, func(*testing.T) Config { return sysCfg(1, "link") }, nil},
			{"syscall statfs strict", syscallWasm, func(*testing.T) Config { c := sysCfg(1, "statfs"); c.StrictUnsupported = true; return c }, nil},
			{"spinwrite", tkSpin, func(t *testing.T) Config { return swCfg(t, 0, time.Second, "-n", "5000") }, nil}, // spinyield_test.go
			{"spinyield", tkSpin, func(t *testing.T) Config { return swCfg(t, 10*time.Millisecond, time.Second) }, nil},
			{"loopback", tkWithNet, func(*testing.T) Config { return loopCfg(1, DefaultNet()) }, nil}, // loopback_test.go
			{"bad pointer", func(*testing.T) []byte { return callWasm("sha256_block", 65536-16, 0, 64) }, func(*testing.T) Config { // TestFastpathBadPointer
				return Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: time.Minute, Net: DefaultNet()}}
			}, nil},
			{"nonwasm script", execWasm, func(*testing.T) Config { return tkScript(false) }, nil}, // TestProcNonWasm
			{"nonwasm script strict", execWasm, func(*testing.T) Config { return tkScript(true) }, nil},
			{"loopback unreachable", tkWithNet, func(*testing.T) Config { return loopCfg(1, DefaultNet(), "-mode", "unreach") }, nil}, // TestLoopbackUnreachable
			{"loopback unreachable strict", tkWithNet, func(*testing.T) Config {
				c := loopCfg(1, DefaultNet(), "-mode", "unreach")
				c.StrictUnsupported = true
				return c
			}, nil},
		}},
		{"probe", []tkRun{
			{"probe write and off", probesrvWasm, func(*testing.T) Config {
				return probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-writes", "2", "-off", "100")
			}, nil},
		}},
		{"halfopen", []tkRun{
			{"halfopen cut and writes", halfopensrvWasm, func(*testing.T) Config {
				return halfCfg(1, 300*time.Millisecond, halfPlan(halfCut()), []string{"-echo"}, "-w2", "50")
			}, nil},
		}},
	}
}

// tkSims are the hostsim family: guestless Sims (most on pfSim's two
// nodes, 1 ms latency, 200 ms RTO) driven through the host's event code or
// host function, as the unit test named in each comment does, for kinds no
// short guest run reaches. Each builds a state the simulator reaches; four
// ("held maxHeld times", "udp arrival drops", "process limit", "xsys
// calls") are new sequences, not a unit test's own. A kind only a
// hand-built state reaches stays in kinds-uncovered.txt with a "# why:"
// line instead.
func tkSims() []tkRun {
	vms := func(n float64) int64 { return int64(n * float64(time.Millisecond)) }
	trace := func(s *Sim) []byte { return append([]byte(nil), s.trace.Bytes()...) }
	return []tkRun{
		{name: "held maxHeld times", sim: func(*testing.T) []byte {
			// TestInFlightHeldAtPartitionStart's in-flight hold, re-held by one
			// partition after another: each cut opens 0.5 ms after the last
			// heals, inside the segment's 1 ms re-queue (heal + MinLat), so
			// the cuts never merge and each re-hold counts (maxHeld).
			var ps []Partition
			for i := 0; i <= maxHeld; i++ {
				from := time.Duration(vms(10 + 10*float64(i)))
				ps = append(ps, Partition{From: from, To: from + 9500*time.Microsecond, Side: []int{1}})
			}
			s, a, _ := pfSim(ps...)
			s.now = vms(9.5)
			s.send(a, []byte("A"))
			pfLoop(s, vms(1000))
			return trace(s)
		}},
		{name: "resend of a gone socket", sim: func(*testing.T) []byte {
			// TestInFlightPartitionDropsResendGone, case reset: A, dropped
			// in flight, waits for its resend; B lands after the heal and
			// waits behind it (heldTo), then is dropped behind the purge.
			s, a, b := pfSim(Partition{From: 10 * time.Millisecond, To: 100 * time.Millisecond, Side: []int{1}})
			s.cfg.Net.PartitionDrops = true
			s.now = vms(9.5)
			s.send(a, []byte("A"))
			s.push(vms(100.5), &event{kind: evDeliver, a: a, b: b, buf: []byte("B")})
			pfLoop(s, vms(150))
			s.deliverRST(a)
			pfLoop(s, vms(400))
			return trace(s)
		}},
		{name: "resend chain", sim: func(*testing.T) []byte {
			// TestPartDropLinuxSchedule, cut short at 2 s: B joins A's chain.
			s, a, _ := pfSim(Partition{From: 10 * time.Millisecond, To: 2000 * time.Second, Side: []int{1}})
			s.cfg.Net.PartitionDrops = true
			s.now = vms(20)
			s.send(a, []byte("A"))
			pfLoop(s, vms(1000))
			s.send(a, []byte("B"))
			pfLoop(s, vms(2000))
			return trace(s)
		}},
		{name: "isolate-leader", sim: func(*testing.T) []byte {
			// TestLivenessLeaderIsolation without the liveness phase: no host
			// test guest prints "LEADER <term>", so s.leader is set as there.
			s, _, _ := pfSim()
			s.parts = []Partition{{From: time.Second, To: 2 * time.Second, Leader: true, OneWay: true}}
			s.now, s.leader = vms(1000), 1
			s.fireIsolate(&s.parts[0])
			return trace(s)
		}},
		{name: "udp arrival drops", sim: func(*testing.T) []byte {
			// udpArrive's three drop arms: a datagram to a port nobody
			// binds, one across a cut opened while it flew, and one to a
			// socket whose queue holds udpQueueCap unread datagrams.
			s, _, _ := pfSim(Partition{From: 0, To: time.Second, Side: []int{1}})
			u := &udpSock{key: keyFor(0, 9000), owner: s.nodes[0], port: 9000, q: make([][]byte, udpQueueCap)}
			s.udps = map[string]*udpSock{u.key: u}
			fr := make([]byte, udpHdr+3)
			s.now = vms(5)
			s.udpArrive(&event{kind: evUDP, idx: 0, cid: 0, addr: keyFor(0, 9001), buf: fr})
			s.udpArrive(&event{kind: evUDP, idx: 1, cid: 0, addr: u.key, buf: fr})
			s.udpArrive(&event{kind: evUDP, idx: 0, cid: 0, addr: u.key, buf: fr})
			return trace(s)
		}},
		{name: "udp nomatch", sim: func(*testing.T) []byte {
			// udpNomatch's dedup (mangosim.udp_nomatch, udpnomatch.go): the
			// net set's fake reports a guest's UDP send that found no socket.
			// No tracekinds guest reaches it (the net set's guests live under
			// cmd/mangosim's udpnomatch fixture), so the run drives the host
			// function by hand: the first datagram to an address traces its
			// line, the second to the same address traces none, a second
			// address traces its own.
			n := &node{name: "n0.0"}
			s := &Sim{byName: map[string]*node{n.name: n}}
			m := stubMod{name: n.name, mem: stubMem{b: []byte("127.0.0.1:9")}}
			ctx := context.Background()
			st := []uint64{9, 0, uint64(len("127.0.0.1:9"))}
			s.udpNomatch(ctx, m, st)
			s.udpNomatch(ctx, m, st)
			m = stubMod{name: n.name, mem: stubMem{b: []byte("[::1]:9")}}
			s.udpNomatch(ctx, m, []uint64{9, 0, uint64(len("[::1]:9"))})
			return trace(s)
		}},
		{name: "pctcp change point", sim: func(t *testing.T) []byte {
			// TestNetSchedChangePointDemotes, seed 1: the first data segment
			// sent at the one change time demotes its chain.
			s := nsSim(t, 1, "pctcp:2", time.Second, quietNet())
			segLat(s, 0, 2, 1, "seg")
			segLat(s, s.netSched.changes[0], 0, 1, "seg")
			return trace(s)
		}},
		{name: "process limit", sim: func(*testing.T) []byte {
			// spawnProc with maxKids live children, as a guest that keeps
			// that many children running has (no exectest mode does).
			n := &node{name: "n0.0", kids: make([]*proc, maxKids)}
			for i := range n.kids {
				n.kids[i] = &proc{}
			}
			s := &Sim{}
			s.spawnProc(n, spawnReq{argv0: "/bin/tool.wasm"})
			return trace(s)
		}},
		{name: "xsys calls", sim: func(*testing.T) []byte {
			// Each emulated x/sys/unix call, as the overlay makes it (no
			// host test guest imports x/sys/unix; cmd/mangosim's exec_xsys_test.go
			// runs them on the user path): its success and its EINVAL or
			// EBADF line.
			n := &node{name: "n0.0"}
			s := &Sim{byName: map[string]*node{n.name: n}}
			m := stubMod{name: n.name, mem: stubMem{b: make([]byte, 6*65)}}
			ctx := context.Background()
			lim := make([]byte, 16)
			binary.LittleEndian.PutUint64(lim, 1024)
			binary.LittleEndian.PutUint64(lim[8:], 1<<20)
			m.mem.Write(0, lim)
			s.xsysSetrlimit(ctx, m, []uint64{7, 0})
			s.xsysSetrlimit(ctx, m, []uint64{rlimNlimits, 0})
			s.xsysGetrlimit(ctx, m, []uint64{7, 0})
			s.xsysGetrlimit(ctx, m, []uint64{rlimNlimits, 0})
			s.xsysUname(ctx, m, []uint64{0})
			s.xsysIoctl(ctx, m, []uint64{1, 0x5401})
			s.xsysIoctl(ctx, m, []uint64{9, 0x5413})
			return trace(s)
		}},
	}
}

// tkLivePhase is the liveness family's guestless run: the phase starts on a
// Sim with each fault the phase rewrites open or pending, as the liveness
// unit tests set them (TestLivenessHealsCorePartitions' partitions 0-3,
// TestLivenessPermanentNonCore's pauses, slow disks and disk-full window,
// TestLivenessRestartsDeadCore's dead core node, TestLivenessClearHold's
// held segment), plus a slow-io window on n0 and on n2 (no unit test opens
// one before the phase). Core {n0, n1}, the client n3, phase at 5s.
func tkLivePhase(t *testing.T) []byte {
	sec := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	s.parts = []Partition{
		{From: sec(2), To: sec(8), Side: []int{0}},    // core alone: healed
		{From: sec(3), To: sec(6), Side: []int{2}},    // non-core: held
		{From: sec(4), To: sec(8), Side: []int{0, 2}}, // mixed: healed, n2 held
		{From: sec(7), To: sec(8), Side: []int{1}},    // future core: dropped
	}
	s.cfg.Net = NetConfig{MinLat: 2 * time.Millisecond, MaxLat: 2 * time.Millisecond}
	s.cfg.SlowDisks = []SlowDisk{{Node: 0, At: sec(4), Dur: sec(3), Factor: 10}, {Node: 2, At: sec(4), Dur: sec(3), Factor: 10}}
	s.cfg.SlowIOs = []SlowIO{{Node: 0, At: sec(4), Dur: sec(3), Factor: 10}, {Node: 2, At: sec(4), Dur: sec(3), Factor: 10}}
	s.cfg.DiskFaults = []DiskFault{{Node: 0, Kind: FDiskFull, At: sec(4), Dur: sec(3)}}
	s.nodes[1].state = stDead
	s.nodes[0].paused, s.nodes[2].paused = int64(sec(5.5)), int64(sec(5.5))
	s.now = int64(sec(4))
	s.fireSlow(0)
	s.fireSlow(1)
	s.fireSlowIO(0)
	s.fireSlowIO(1)
	s.fireDisk(0, true)
	s.send(connPair(s, 3, 0), []byte("x")) // held to the heal of partitions 0 and 2
	s.push(int64(sec(7)), &event{kind: evKill, idx: 0})
	liveFire(t, s)
	return append([]byte(nil), s.trace.Bytes()...)
}

// tkLines is the golden text of one run's trace: every line but the guest
// lines after the run's first, verbatim.
func tkLines(tr []byte) string {
	var b strings.Builder
	guest := false
	for _, l := range strings.SplitAfter(string(tr), "\n") {
		if l == "" {
			continue
		}
		if trace.Parse(strings.TrimSuffix(l, "\n")).Kind == trace.Guest {
			if guest {
				continue
			}
			guest = true
		}
		b.WriteString(l)
	}
	return b.String()
}

// tkModeErr is nil when r names one mode only, and otherwise an error that
// names r. A guest is wasm and cfg; a Sim is sim. Any other shape is wrong
// in tkFamilyText: a run that names both gets the Sim branch, so its guest
// never runs and its golden text is the Sim's; one that names neither, or
// half a guest, is a nil call.
func tkModeErr(r tkRun) error {
	w, c, s := r.wasm != nil, r.cfg != nil, r.sim != nil
	switch {
	case s && (w || c):
		return fmt.Errorf("tracekinds run %q names both a guest and a Sim: keep one", r.name)
	case !s && !(w && c):
		return fmt.Errorf("tracekinds run %q names neither a whole guest (wasm and cfg) nor a Sim", r.name)
	}
	return nil
}

// tkFamilyText runs f's runs and returns its golden file's text: per run,
// a "== <name>" line, then tkLines of its trace. A run tkModeErr refuses
// ends the test by name, before any of the family's runs goes.
func tkFamilyText(t *testing.T, f tkFamily) string {
	t.Helper()
	for _, r := range f.runs {
		if err := tkModeErr(r); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	for _, r := range f.runs {
		if r.sim != nil {
			fmt.Fprintf(&b, "== %s\n%s", r.name, tkLines(r.sim(t)))
			continue
		}
		wasm := r.wasm(t) // build before the deadline starts (a once-only build)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		c := r.cfg(t)
		c.Ctx = ctx
		res, err := Run(wasm, c)
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		fmt.Fprintf(&b, "== %s\n%s", r.name, tkLines(res.Trace))
	}
	return b.String()
}

// TestTraceKindsGolden re-runs every tracekinds family and compares its
// host lines, and its runs' first guest lines, with the golden file as text,
// so a moved byte prints its line; the set of files is the set of families,
// so trace's TestTraceKindsCovered reads no stale file.
// MANGOSIM_UPDATE_TRACEKINDS_GOLDEN=1 rewrites the files (on the baseline
// tree; a Go bump moves the guests' bytes).
func TestTraceKindsGolden(t *testing.T) {
	update := os.Getenv("MANGOSIM_UPDATE_TRACEKINDS_GOLDEN") == "1"
	fams := tkFamilies()
	stale := tkStale(tkDir, fams)
	if len(stale) > 0 && !update {
		t.Errorf("%s holds files no family writes: %q", tkDir, stale)
	}
	for _, f := range fams {
		t.Run(f.name, func(t *testing.T) {
			got := tkFamilyText(t, f)
			p := filepath.Join(tkDir, f.name+".golden")
			if update {
				if err := os.MkdirAll(tkDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Logf("%s: %d lines", p, strings.Count(got, "\n"))
				return
			}
			w, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(w) {
				t.Errorf("%s moved (MANGOSIM_UPDATE_TRACEKINDS_GOLDEN=1 re-records): %s", p, tkFirstDiff(got, string(w)))
			}
		})
	}
	if update {
		for _, s := range stale {
			if err := os.Remove(filepath.Join(tkDir, s)); err != nil {
				t.Error(err)
			}
		}
	}
}

// tkStale lists, sorted, the names in dir that no family writes.
func tkStale(dir string, fams []tkFamily) []string {
	want := map[string]bool{}
	for _, f := range fams {
		want[f.name+".golden"] = true
	}
	have, _ := filepath.Glob(filepath.Join(dir, "*"))
	var stale []string
	for _, p := range have {
		if !want[filepath.Base(p)] {
			stale = append(stale, filepath.Base(p))
		}
	}
	sort.Strings(stale)
	return stale
}

// TestTkStale: a family's file is not stale; any other name, first or last
// in order, a subdirectory or a near-miss name, is.
func TestTkStale(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.golden", "b.golden", "b.golden.bak", "z.golden"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "0sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := tkStale(dir, []tkFamily{{name: "b"}}); fmt.Sprint(got) != "[0sub a.golden b.golden.bak z.golden]" {
		t.Errorf("tkStale = %v, want [0sub a.golden b.golden.bak z.golden]", got)
	}
	if got := tkStale(dir, []tkFamily{{name: "a"}, {name: "b"}, {name: "z"}}); fmt.Sprint(got) != "[0sub b.golden.bak]" {
		t.Errorf("tkStale with every family = %v, want [0sub b.golden.bak]", got)
	}
}

// tkFirstDiff names the first line where got and want differ.
func tkFirstDiff(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl || i >= len(g) || i >= len(w) {
			return fmt.Sprintf("line %d: got %q, want %q", i+1, gl, wl)
		}
	}
	return "equal"
}

// TestTkLines pins tkLines: host, untimed and refused lines are kept, only
// the first guest line is, a missing final newline is kept as is.
func TestTkLines(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"0.000000000 sim   stop\n", "0.000000000 sim   stop\n"},
		{"0.000000000 n0.0  | a\n0.000000000 n0.0  | b\n0.000000000 sim   stop\n", "0.000000000 n0.0  | a\n0.000000000 sim   stop\n"},
		{"untimed\n0.000000000 n0.0  | a\n", "untimed\n0.000000000 n0.0  | a\n"},
		{"0.000000000 n0.0  x | a\n", "0.000000000 n0.0  x | a\n"},
		{"0.000000000 sim   stop", "0.000000000 sim   stop"},
	} {
		if got := tkLines([]byte(c.in)); got != c.want {
			t.Errorf("tkLines(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if d := tkFirstDiff("a\nb\n", "a\nb\n"); d != "equal" {
		t.Errorf("tkFirstDiff equal = %q", d)
	}
	if d := tkFirstDiff("a\nc\n", "a\nb\n"); d != `line 2: got "c", want "b"` {
		t.Errorf("tkFirstDiff changed = %q", d)
	}
	if d := tkFirstDiff("a\n", "a\nb\n"); d != `line 2: got "", want "b"` {
		t.Errorf("tkFirstDiff shorter = %q", d)
	}
	if d := tkFirstDiff("a\n", "a\n\n"); d != `line 3: got "", want ""` {
		t.Errorf("tkFirstDiff extra empty line = %q", d)
	}
}

// TestTraceKindsModes pins tkModeErr over every shape of tkRun's three
// funcs: a guest (wasm and cfg) and a Sim alone are taken; a run that names
// both, half a guest or nothing is refused, by name.
func TestTraceKindsModes(t *testing.T) {
	bytesOf := func(*testing.T) []byte { return nil }
	cfgOf := func(*testing.T) Config { return Config{} }
	for _, c := range []struct {
		wasm, cfg, sim bool
		refused        string // "" taken; else a word of the refusal
	}{
		{wasm: true, cfg: true},
		{sim: true},
		{wasm: true, cfg: true, sim: true, refused: "both"},
		{wasm: true, sim: true, refused: "both"},
		{cfg: true, sim: true, refused: "both"},
		{wasm: true, refused: "neither"},
		{cfg: true, refused: "neither"},
		{refused: "neither"},
	} {
		r := tkRun{name: fmt.Sprintf("wasm=%t cfg=%t sim=%t", c.wasm, c.cfg, c.sim)}
		if c.wasm {
			r.wasm = bytesOf
		}
		if c.cfg {
			r.cfg = cfgOf
		}
		if c.sim {
			r.sim = bytesOf
		}
		err := tkModeErr(r)
		switch {
		case c.refused == "" && err != nil:
			t.Errorf("%s: tkModeErr = %v, want nil", r.name, err)
		case c.refused != "" && err == nil:
			t.Errorf("%s: tkModeErr = nil, want a refusal naming the run", r.name)
		case err != nil && (!strings.Contains(err.Error(), r.name) || !strings.Contains(err.Error(), c.refused)):
			t.Errorf("%s: tkModeErr = %v, want it to name the run and say %q", r.name, err, c.refused)
		}
	}
}

// tkWent starts the line a run of a tkBothFamilies family prints when it goes.
const tkWent = "went: "

// tkBothFamilies is one family per place of a run that names both a guest
// and a Sim, in a family of three: first, middle and last, so a check that
// reads the first or the last run only lets one through. The other two runs
// are Sims. No run builds or runs anything: one that goes prints a tkWent
// line.
func tkBothFamilies() []tkFamily {
	var fs []tkFamily
	for i, pos := range []string{"first", "middle", "last"} {
		var runs []tkRun
		for j := 0; j < 3; j++ {
			if j == i {
				runs = append(runs, tkRun{
					name: "both " + pos,
					wasm: func(*testing.T) []byte { fmt.Println(tkWent + "both " + pos + " wasm"); return nil },
					cfg:  func(*testing.T) Config { fmt.Println(tkWent + "both " + pos + " cfg"); return Config{} },
					sim:  func(*testing.T) []byte { fmt.Println(tkWent + "both " + pos + " sim"); return nil },
				})
				continue
			}
			runs = append(runs, tkRun{name: "valid", sim: func(*testing.T) []byte { fmt.Println(tkWent + "valid"); return nil }})
		}
		fs = append(fs, tkFamily{name: pos, runs: runs})
	}
	return fs
}

// TestTraceKindsBothRejected starts this test binary again with
// MANGOSIM_TK_BOTH_CHILD=1: the child gives tkFamilyText each tkBothFamilies
// family. Each must fail the child naming its run, and no run may go first:
// the check reads every run, before the loop.
func TestTraceKindsBothRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTraceKindsBothChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "MANGOSIM_TK_BOTH_CHILD=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the child did not finish within 2m (killed):\n%s", out)
	}
	if err == nil {
		t.Errorf("tkFamilyText took a family with a run that names both a guest and a Sim:\n%s", out)
	}
	for _, n := range []string{"both first", "both middle", "both last"} {
		if !strings.Contains(string(out), `tracekinds run "`+n+`"`) {
			t.Errorf("the child does not refuse %s by name:\n%s", n, out)
		}
	}
	if strings.Contains(string(out), tkWent) {
		t.Errorf("a run went before or despite the refusal:\n%s", out)
	}
}

// TestTraceKindsBothChild is the body TestTraceKindsBothRejected runs; on
// its own it skips.
func TestTraceKindsBothChild(t *testing.T) {
	if os.Getenv("MANGOSIM_TK_BOTH_CHILD") != "1" {
		t.Skip("run by TestTraceKindsBothRejected")
	}
	for _, f := range tkBothFamilies() {
		t.Run(f.name, func(t *testing.T) { tkFamilyText(t, f) })
	}
}
