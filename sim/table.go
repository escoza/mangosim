// The run options table: one row per RaftOptions field. Register, Args,
// RunID and HostConfig (writers.go) walk it; the table tests
// (table_test.go) and the goldens (golden_test.go, testdata/) check it.

package sim

import (
	"fmt"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// Option is one row of Table: one RaftOptions field, the flag that sets it,
// the words Args writes for it, its run-id key and the host.Config field it
// sets.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
type Option struct {
	Flag   string                          // flag name without "-"; "" = not a flag (Why says what sets it)
	Doc    string                          // the flag's -h text, verbatim; "" only when Flag is ""
	Ptr    func(*RaftOptions) any          // the field's address; Register binds it, the tests map rows to fields by it; never nil
	Raw    bool                            // true = the flag fills a local string that Register's closure resolves (-mix, -args, -swarm-modes)
	Always bool                            // true = the generic Args rule writes the flag at any value, the default included
	Pos    bool                            // true = the generic Args rule writes a number only when > 0; false = when non-zero
	Arg    func(RaftOptions) []string      // the flag's words in Args; nil = the generic rule (Always, Pos, non-zero; a bool is the bare flag)
	RunID  string                          // run-id JSON key; "" = not run identity (Why says why)
	RunPos int                             // index of the key in the run-id object (today's key order, dense from 0); 0 when RunID is ""
	RunVal func(RaftOptions) any           // the run-id value; nil = the field's value
	Omit   bool                            // true = omitempty: the key is left out when its value is json-empty
	Host   func(RaftOptions, *host.Config) // sets the row's host.Config field; nil = none (a guest arg, or read by another row's setter)
	scope  scope                           // scopeGeneric or the target family the option belongs to; metadata, filters nothing yet (PR c reads it)
	Probe  func(*RaftOptions)              // sets a non-default value (and what it needs to parse); probeSet draws from it; never nil
	Why    string                          // for a row with no Flag or no RunID: the reason; "" otherwise
}

// scope is the target family a run option belongs to.
type scope uint8

const (
	scopeGeneric scope = iota // any target: the disk, network-loss and run-length options
	scopeRaft                 // the raft guest's own options (-servers, -read, -bug, -swarm, ...)
	scopeNATS                 // the nats guest's own options (none yet)
)

// Table is every RaftOptions field, the flag rows in Args order, then the
// fields that are not flags. Append-only for the run id: RunPos, not the
// row order, orders its keys.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
var Table = []Option{
	{Flag: "servers", Doc: "raft servers (3 or 5)", Ptr: func(o *RaftOptions) any { return &o.Servers },
		Arg:   func(o RaftOptions) []string { return []string{"-servers", fmt.Sprint(servers(o))} },
		RunID: "servers", RunPos: 0, RunVal: func(o RaftOptions) any { return servers(o) },
		Host:  func(o RaftOptions, c *host.Config) { c.Nodes, c.Servers = servers(o)+1, servers(o) },
		scope: scopeRaft, Probe: func(o *RaftOptions) { o.Servers = 5 }},
	{Flag: "faults", Doc: "random faults per run", Ptr: func(o *RaftOptions) any { return &o.Faults }, Always: true,
		RunID: "faults", RunPos: 1, Host: func(o RaftOptions, c *host.Config) { c.RandFaults = o.Faults },
		Probe: func(o *RaftOptions) { o.Faults = 2 }},
	{Flag: "bug", Doc: "planted guest bugs: nosync,nostablesync,nodirsync,leaseread", Ptr: func(o *RaftOptions) any { return &o.Bugs },
		RunID: "bugs", RunPos: 3, scope: scopeRaft, Probe: func(o *RaftOptions) { o.Bugs = "nosync" }},
	{Flag: "torn", Doc: "torn writes on power loss", Ptr: func(o *RaftOptions) any { return &o.Torn },
		Arg:   func(o RaftOptions) []string { return when(!o.Torn, "-torn=false") },
		RunID: "torn", RunPos: 4, Host: func(o RaftOptions, c *host.Config) { c.Disk.Torn = o.Torn },
		Probe: func(o *RaftOptions) { o.Torn = false }},
	{Flag: "lostfsync", Doc: "probability an fsync is silently lost", Ptr: func(o *RaftOptions) any { return &o.LostFsync }, Pos: true,
		RunID: "lostfsync", RunPos: 5, Host: func(o RaftOptions, c *host.Config) { c.Disk.LostFsyncProb = o.LostFsync },
		Probe: func(o *RaftOptions) { o.LostFsync = 0.1 }},
	{Flag: "eio", Doc: "per-op probability of an injected disk EIO", Ptr: func(o *RaftOptions) any { return &o.EIO }, Pos: true,
		RunID: "eio", RunPos: 12, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Disk.EIOProb = o.EIO },
		Probe: func(o *RaftOptions) { o.EIO = 0.01 }},
	{Flag: "enospc", Doc: "per-op probability of an injected disk ENOSPC (a write or fallocate that needs a new block, a mkdir, and a create or rename as the -fs profile lets a full disk fail them)", Ptr: func(o *RaftOptions) any { return &o.ENOSPC }, Pos: true,
		RunID: "enospc", RunPos: 13, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Disk.ENOSPCProb = o.ENOSPC },
		Probe: func(o *RaftOptions) { o.ENOSPC = 0.01 }},
	{Flag: "fsynclat", Doc: "mean fsync latency in virtual time, e.g. 2ms", Ptr: func(o *RaftOptions) any { return &o.FsyncLat }, Pos: true,
		RunID: "fsynclat", RunPos: 14, Omit: true, RunVal: func(o RaftOptions) any { return posString(o.FsyncLat) },
		Host:  func(o RaftOptions, c *host.Config) { c.Disk.FsyncLat = o.FsyncLat },
		Probe: func(o *RaftOptions) { o.FsyncLat = time.Millisecond }},
	{Flag: "fsyncerr", Doc: "failed-fsync model: posix (a retry can persist), linux (fsyncgate: the failed writeback is dropped, a retry returns OK and persists the size with zeros over it); btrfs is an alias of linux",
		Ptr: func(o *RaftOptions) any { return &o.FsyncErr }, Always: true,
		RunID: "fsyncerr", RunPos: 18, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Disk.FsyncErr = o.FsyncErr },
		Probe: func(o *RaftOptions) { o.FsyncErr = disk.FsyncErrPosix + disk.FsyncErrLinux - o.FsyncErr }},
	{Flag: "tornprofile", Doc: "torn-crash rule (needs -torn): posix (every dirty sector and the size on their own coins; lost sectors read as zeros), ordered (ext4 data=ordered, XFS, btrfs: appends persist as an in-order prefix, a replacing rename carries its data, an overwrite tears per 4 KiB page under -fs ext4 and -fs xfs, per sector under -fs posix), writeback (ext4 data=writeback: posix, lost appended sectors hold garbage), ordered512 (ordered on a disk whose 512-byte sectors are atomic but not its 4 KiB pages: an overwrite tears per sector)",
		Ptr: func(o *RaftOptions) any { return &o.TornProfile }, RunID: "tornprofile", RunPos: 19, Omit: true,
		Host:  func(o RaftOptions, c *host.Config) { c.Disk.TornProfile = o.TornProfile },
		Probe: func(o *RaftOptions) { o.Torn, o.TornProfile = true, disk.TornOrdered }},
	{Flag: "drop", Doc: "per-segment probability of a hard network drop (the connection resets after the RTO)", Ptr: func(o *RaftOptions) any { return &o.Drop }, Pos: true,
		RunID: "drop", RunPos: 15, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Net.LossProb = o.Drop },
		Probe: func(o *RaftOptions) { o.Drop = 0.01 }},
	{Flag: "partdrop", Doc: "partitions drop segments (resent on Linux's RTO backoff) instead of holding them", Ptr: func(o *RaftOptions) any { return &o.PartDrops },
		RunID: "partdrop", RunPos: 16, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Net.PartitionDrops = o.PartDrops },
		Probe: func(o *RaftOptions) { o.PartDrops = true }},
	{Flag: "synreturn", Doc: "handshakes need the return path: a SYN whose SYN-ACK (or a closed port's RST) would cross a cut is lost and retried on Linux's SYN schedule, so a one-way cut delays the connect to the first retransmit after the heal (off by default: only the SYN's own direction is checked)", Ptr: func(o *RaftOptions) any { return &o.SYNReturn },
		RunID: "synreturn", RunPos: 37, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Net.SYNReturn = o.SYNReturn },
		Probe: func(o *RaftOptions) { o.SYNReturn = true }},
	{Flag: "netclose", Doc: "socket close model: posix (a kill or exit resets every connection, close() sends FIN), linux (a kill or exit closes as close(2): FIN, or RST with unread data; close() with unread data sends RST; data for a closed socket is answered with RST; a power loss still resets)",
		Ptr: func(o *RaftOptions) any { return &o.NetClose }, RunID: "netclose", RunPos: 20, Omit: true,
		Host: func(o RaftOptions, c *host.Config) { c.Net.Close = o.NetClose }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.NetClose = host.CloseLinux }},
	{Flag: "netpower", Doc: "what a power loss does to the network: reset (the default: peers see the connections reset or closed at once), silent (the host sends nothing: reads block until their deadline or the keepalive, writes succeed and fail after 924.6 s, dials fail after 131 s; needs -stop past those timers)",
		Ptr: func(o *RaftOptions) any { return &o.PowerLoss }, RunID: "netpower", RunPos: 21, Omit: true,
		Host: func(o RaftOptions, c *host.Config) { c.Net.PowerLoss = o.PowerLoss }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.PowerLoss = host.PowerLossSilent }},
	{Flag: "keepalive", Doc: "with -netpower silent: the TCP keepalive that notices a dead peer, e.g. 40s (0 = Go's default, 150 s; -1 = never)",
		Ptr: func(o *RaftOptions) any { return &o.KeepAlive }, RunID: "keepalive", RunPos: 22, Omit: true,
		Host: func(o RaftOptions, c *host.Config) { c.Net.KeepAlive = o.KeepAlive }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.PowerLoss, o.KeepAlive = host.PowerLossSilent, 40*time.Second }},
	{Flag: "clockcharge", Doc: "mean virtual time charged to a node per clock read, e.g. 1us (guest time moves during compute; 0 = off)",
		Ptr: func(o *RaftOptions) any { return &o.ClockCharge }, Pos: true,
		RunID: "clockcharge", RunPos: 26, Omit: true, RunVal: func(o RaftOptions) any { return posString(o.ClockCharge) },
		Host: func(o RaftOptions, c *host.Config) { c.ClockCharge = o.ClockCharge }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.ClockCharge = time.Microsecond }},
	{Flag: "clockphase", Doc: "realtime clock start: none (2026-01-01T00:00:00Z in every run) or seed (plus a per-seed phase in [0, 180 days); the monotonic clock is unchanged",
		Ptr: func(o *RaftOptions) any { return &o.ClockPhase }, RunID: "clockphase", RunPos: 33, Omit: true,
		Host: func(o RaftOptions, c *host.Config) { c.ClockPhase = o.ClockPhase }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.ClockPhase = host.ClockPhaseSeed }},
	{Flag: "readlat", Doc: "mean disk-read latency in virtual time, e.g. 2ms (fd_read, fd_pread; 0 = off)", Ptr: func(o *RaftOptions) any { return &o.ReadLat }, Pos: true,
		RunID: "readlat", RunPos: 34, Omit: true, RunVal: func(o RaftOptions) any { return posString(o.ReadLat) },
		Host:  func(o RaftOptions, c *host.Config) { c.Disk.ReadLat = o.ReadLat },
		Probe: func(o *RaftOptions) { o.ReadLat = time.Millisecond }},
	{Flag: "writelat", Doc: "mean disk-write latency in virtual time, e.g. 2ms (fd_write, fd_pwrite; 0 = off)", Ptr: func(o *RaftOptions) any { return &o.WriteLat }, Pos: true,
		RunID: "writelat", RunPos: 35, Omit: true, RunVal: func(o RaftOptions) any { return posString(o.WriteLat) },
		Host:  func(o RaftOptions, c *host.Config) { c.Disk.WriteLat = o.WriteLat },
		Probe: func(o *RaftOptions) { o.WriteLat = time.Millisecond }},
	{Flag: "oplat", Doc: "mean metadata-call latency in virtual time, e.g. 2ms (open, stat, readdir, truncate, rename, unlink, mkdir; 0 = off)", Ptr: func(o *RaftOptions) any { return &o.OpLat }, Pos: true,
		RunID: "oplat", RunPos: 36, Omit: true, RunVal: func(o RaftOptions) any { return posString(o.OpLat) },
		Host:  func(o RaftOptions, c *host.Config) { c.Disk.OpLat = o.OpLat },
		Probe: func(o *RaftOptions) { o.OpLat = time.Millisecond }},
	{Flag: "spinyield", Doc: "virtual time a node blocks after every 1024 host calls without a real block, e.g. 50ms (a syscall spin cannot freeze time; 0 = off, max 1s)",
		Ptr: func(o *RaftOptions) any { return &o.SpinYield }, Pos: true,
		RunID: "spinyield", RunPos: 32, Omit: true, RunVal: func(o RaftOptions) any { return posString(o.SpinYield) },
		Host: func(o RaftOptions, c *host.Config) { c.SpinYield = o.SpinYield }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.SpinYield = 50 * time.Millisecond }},
	{Flag: "schedmode", Doc: "run-queue order of a guest built with the stdoverlay sched set: random (default), fifo (Go's own order), pct:<d> (PCT with d change points, 0..16) or pct:<d>/<h> (the same, change points spread over the first h picks, 1 <= h < 1048576); -sched is the trace-steps flag",
		Ptr:   func(o *RaftOptions) any { return &o.Sched },
		Arg:   func(o RaftOptions) []string { return when(schedNonDefault(o.Sched), "-schedmode", o.Sched) },
		RunID: "schedmode", RunPos: 23, Omit: true, RunVal: func(o RaftOptions) any { return schedOpt(o.Sched) },
		Host: func(o RaftOptions, c *host.Config) { c.Sched = o.Sched }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.Sched = "fifo" }},
	{Flag: "yield", Doc: "EXPERIMENTAL: percent chance, 0-100, that a guest built with the stdoverlay yield set calls runtime.Gosched at each channel op, select, sync.Mutex/RWMutex lock or unlock and time.Now (0 = off; mangosim and mangosim sweep also read MANGOSIM_YIELD)",
		Ptr: func(o *RaftOptions) any { return &o.Yield }, RunID: "yield", RunPos: 27, Omit: true,
		Host: func(o RaftOptions, c *host.Config) { c.Yield = o.Yield }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.Yield = 10 }},
	{Flag: "getput", Doc: "client sends puts as GET: net/http retries a GET after a connection reset, which gives false linearizability violations under -drop/-partdrop",
		Ptr: func(o *RaftOptions) any { return &o.GetPut }, RunID: "getput", RunPos: 17, Omit: true, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.GetPut = true }},
	{Flag: "ext4", Doc: "file fsync also commits directory ops", Ptr: func(o *RaftOptions) any { return &o.Ext4 },
		RunID: "ext4", RunPos: 6, Host: func(o RaftOptions, c *host.Config) { c.Disk.FileSyncCommitsJournal = o.Ext4 },
		Probe: func(o *RaftOptions) { o.Ext4 = true }},
	{Flag: "fs", Doc: "filesystem crash profile: " + disk.FSPosix.String() + " (" + disk.FSPosix.Doc() + "), " + disk.FSExt4.String() + " (" + disk.FSExt4.Doc() + "), " + disk.FSXFS.String() + " (" + disk.FSXFS.Doc() + ")",
		Ptr: func(o *RaftOptions) any { return &o.FS }, Always: true,
		RunID: "fs", RunPos: 31, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.Disk.FS = o.FS },
		Probe: func(o *RaftOptions) { o.FS = disk.FSXFS }},
	{Flag: "read", Doc: "log | barrier | mix", Ptr: func(o *RaftOptions) any { return &o.ReadMode },
		Arg: func(o RaftOptions) []string {
			return when(o.ReadMode != "mix" && o.ReadMode != "", "-read", o.ReadMode)
		},
		RunID: "read", RunPos: 7, scope: scopeRaft, Probe: func(o *RaftOptions) { o.ReadMode = "log" }},
	{Flag: "mix", Doc: "fault weights, e.g. partition=3,oneway=2,leader=3,kill=2,power=3,powerall=1,pause=2,clock=2; also slowdisk, diskfull, badrange, fsro, fsshutdown, slowio, crossfile (default all but those)",
		Ptr: func(o *RaftOptions) any { return &o.MixSpec }, Raw: true,
		Why:   "the run id carries Mix (the weights the spec parsed to), not the spelling",
		Probe: func(o *RaftOptions) { o.MixSpec = "partition=1"; _ = host.ParseMix(o.MixSpec, &o.Mix) }},
	{Flag: "args", Doc: "extra guest args", Ptr: func(o *RaftOptions) any { return &o.ExtraArgs }, Raw: true,
		Arg: func(o RaftOptions) []string {
			return when(len(o.ExtraArgs) > 0, "-args", strings.Join(o.ExtraArgs, " "))
		},
		RunID: "args", RunPos: 9, Probe: func(o *RaftOptions) { o.ExtraArgs = []string{"-x"} }},
	{Flag: "stop", Doc: "virtual run length", Ptr: func(o *RaftOptions) any { return &o.StopAt },
		Arg: func(o RaftOptions) []string {
			return when(o.StopAt != 0 && o.StopAt != defaultStop, "-stop", fmt.Sprint(o.StopAt))
		},
		RunID: "stop", RunPos: 8, RunVal: func(o RaftOptions) any { return stopAt(o).String() },
		Host:  func(o RaftOptions, c *host.Config) { c.StopAt = stopAt(o) },
		Probe: func(o *RaftOptions) { o.StopAt = 30 * time.Second }},
	{Flag: "gogc", Doc: "guest GOGC: 100, 400, 800, off (default: none set, an empty guest environ; any non-empty environ, even 100, can change raft traces)",
		Ptr: func(o *RaftOptions) any { return &o.GOGC }, RunID: "gogc", RunPos: 10, Omit: true,
		Host: func(o RaftOptions, c *host.Config) { c.Env = host.GOGCEnv(o.GOGC) }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.GOGC = "400" }},
	{Flag: "mem", Doc: "cap each guest's linear memory, MiB (0 = wazero default 4 GiB)", Ptr: func(o *RaftOptions) any { return &o.MemMiB }, Pos: true,
		RunID: "mem_mib", RunPos: 11, Omit: true, Host: func(o RaftOptions, c *host.Config) { c.MemPages = host.MiBToPages(o.MemMiB) },
		Probe: func(o *RaftOptions) { o.MemMiB = 64 }},
	{Flag: "liveness", Doc: "liveness phase: at -liveness-at heal a quorum core (plus the client), make every non-core fault permanent, and require the core to make progress within -liveness-bound",
		Ptr: func(o *RaftOptions) any { return &o.Liveness }, RunID: "liveness", RunPos: 28, Omit: true,
		RunVal: func(o RaftOptions) any { return livenessSpec(o) }, Host: setLiveness, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.Liveness = true }},
	{Flag: "liveness-at", Doc: "with -liveness, virtual time of the phase (0 = 14s)", Ptr: func(o *RaftOptions) any { return &o.LivenessAt },
		Arg: func(o RaftOptions) []string {
			return when(o.Liveness && o.LivenessAt > 0, "-liveness-at", fmt.Sprint(o.LivenessAt))
		},
		scope: scopeRaft, Why: "in the liveness key and host.Config.Liveness (the spec with the defaults applied)",
		Probe: func(o *RaftOptions) { o.Liveness, o.LivenessAt = true, 15*time.Second }},
	{Flag: "liveness-bound", Doc: "with -liveness, virtual time the core has to make progress (0 = 6s)", Ptr: func(o *RaftOptions) any { return &o.LivenessBound },
		Arg: func(o RaftOptions) []string {
			return when(o.Liveness && o.LivenessBound > 0, "-liveness-bound", fmt.Sprint(o.LivenessBound))
		},
		scope: scopeRaft, Why: "in the liveness key and host.Config.Liveness (the spec with the defaults applied)",
		Probe: func(o *RaftOptions) { o.Liveness, o.LivenessBound = true, 8*time.Second }},
	{Flag: "restart-on-exit", Doc: "supervisor restart: a server whose guest exits by itself with a failure code (not 0, not 137) restarts -restart-delay later, at most -restart-max times per server, as systemd Restart=on-failure would",
		Ptr: func(o *RaftOptions) any { return &o.RestartOnExit }, RunID: "supervisor", RunPos: 29, Omit: true,
		RunVal: func(o RaftOptions) any { return supervisorSpec(o) },
		Host:   func(o RaftOptions, c *host.Config) { c.Supervisor = supervisorSpec(o) }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.RestartOnExit = true }},
	{Flag: "restart-delay", Doc: "with -restart-on-exit, virtual time from the exit to the restart (0 = 500ms)", Ptr: func(o *RaftOptions) any { return &o.RestartDelay },
		Arg: func(o RaftOptions) []string {
			return when(o.RestartOnExit && o.RestartDelay > 0, "-restart-delay", fmt.Sprint(o.RestartDelay))
		},
		scope: scopeRaft, Why: "in the supervisor key and host.Config.Supervisor (the policy with the defaults applied)",
		Probe: func(o *RaftOptions) { o.RestartOnExit, o.RestartDelay = true, time.Second }},
	{Flag: "restart-max", Doc: "with -restart-on-exit, restarts per server over the run, or per -restart-interval window when it is set (0 = 1)", Ptr: func(o *RaftOptions) any { return &o.RestartMax },
		Arg: func(o RaftOptions) []string {
			return when(o.RestartOnExit && o.RestartMax > 0, "-restart-max", fmt.Sprint(o.RestartMax))
		},
		scope: scopeRaft, Why: "in the supervisor key and host.Config.Supervisor (the policy with the defaults applied)",
		Probe: func(o *RaftOptions) { o.RestartOnExit, o.RestartMax = true, 2 }},
	{Flag: "restart-interval", Doc: "with -restart-on-exit, the fixed window of virtual time -restart-max restarts are counted in; an exit strictly after begin+interval opens a new window, an exit exactly at it still inside the old one, systemd's ratelimit_below boundary (0 = the whole run). Not fully systemd's StartLimitIntervalSec/StartLimitBurst: the first window opens at the first counted exit, not the unit's first start, and -restart-max counts restarts, while StartLimitBurst counts starts including the first", Ptr: func(o *RaftOptions) any { return &o.RestartInterval },
		Arg: func(o RaftOptions) []string {
			return when(o.RestartOnExit && o.RestartInterval > 0, "-restart-interval", fmt.Sprint(o.RestartInterval))
		},
		scope: scopeRaft, Why: "in the supervisor key and host.Config.Supervisor (the policy with the defaults applied)",
		Probe: func(o *RaftOptions) { o.RestartOnExit, o.RestartInterval = true, 2*time.Second }},
	{Flag: "swarm", Doc: "draw this seed's configuration (fault rates, mix, fault count, servers, clients) from the seed; the drawn flags are written to the trace header and the plan, so a replay needs no -swarm",
		Ptr: func(o *RaftOptions) any { return &o.Swarm }, RunID: "swarm", RunPos: 24, Omit: true, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.Swarm = true }},
	{Flag: "swarm-modes", Doc: "with -swarm, also draw these opt-in modes: fsyncerr, tornprofile, persistent, sched (comma-separated)",
		Ptr: func(o *RaftOptions) any { return &o.SwarmModes }, Raw: true,
		Arg: func(o RaftOptions) []string {
			return when(o.Swarm && len(o.SwarmModes) > 0, "-swarm-modes", strings.Join(o.SwarmModes, ","))
		},
		RunID: "swarm_modes", RunPos: 25, Omit: true, RunVal: func(o RaftOptions) any { return swarmModes(o) }, scope: scopeRaft,
		Probe: func(o *RaftOptions) { o.Swarm, o.SwarmModes = true, []string{host.SwarmModeFsyncErr} }},
	{Flag: "faultpick", Doc: host.PickFlagUsage, Ptr: func(o *RaftOptions) any { return &o.Picks },
		Arg:   func(o RaftOptions) []string { return host.PickArgs(o.Picks) },
		RunID: "faultpick", RunPos: 30, Omit: true, RunVal: func(o RaftOptions) any { return pickOpts(o.Picks) },
		Host:  func(o RaftOptions, c *host.Config) { c.DiskPicks = o.Picks },
		Probe: func(o *RaftOptions) { o.Picks = []host.DiskPick{{Node: 1, Op: 3}} }},

	// Not flags.
	{Ptr: func(o *RaftOptions) any { return &o.Mix }, RunID: "mix", RunPos: 2, RunVal: func(o RaftOptions) any { return o.Mix.Effective() },
		Host: func(o RaftOptions, c *host.Config) { c.FaultMix = o.Mix }, Why: "set by -mix (MixSpec, whose spelling Args writes)",
		Probe: func(o *RaftOptions) { _ = host.ParseMix("kill=1", &o.Mix) }},
	{Ptr: func(o *RaftOptions) any { return &o.TraceSched }, Host: func(o RaftOptions, c *host.Config) { c.TraceSched = o.TraceSched },
		Why: "raftsim's -sched trace-verbosity flag, not a scenario flag; it adds trace lines, not run identity", Probe: func(o *RaftOptions) { o.TraceSched = true }},
	{Ptr: func(o *RaftOptions) any { return &o.NoNetFault }, Host: setNoNetFault,
		Why: "no CLI flag (tests only)", Probe: func(o *RaftOptions) { o.NoNetFault = true }},
	{Ptr: func(o *RaftOptions) any { return &o.Prof }, Host: func(o RaftOptions, c *host.Config) { c.Prof = o.Prof },
		Why: "observation only", Probe: func(o *RaftOptions) { o.Prof = new(host.Prof) }},
	{Ptr: func(o *RaftOptions) any { return &o.Fast }, Host: func(o RaftOptions, c *host.Config) { c.Fast = o.Fast },
		Why: "a host speed path; traces are equal with and without", Probe: func(o *RaftOptions) { o.Fast = !o.Fast }},
	{Ptr: func(o *RaftOptions) any { return &o.Compiler }, Host: func(o RaftOptions, c *host.Config) { c.Compiler = o.Compiler },
		Why: "compile cache; not a CLI flag", Probe: func(o *RaftOptions) { o.Compiler = new(host.Compiler) }},
	{Ptr: func(o *RaftOptions) any { return &o.DiskTap }, Host: func(o RaftOptions, c *host.Config) { c.DiskTap = o.DiskTap },
		Why: "observation only: a tap reads the disks and changes no trace; no CLI flag", Probe: func(o *RaftOptions) { o.DiskTap = host.TapFor(probeSink{}) }},
	{Ptr: func(o *RaftOptions) any { return &o.GuestProf }, Host: func(o RaftOptions, c *host.Config) { c.GuestProf = o.GuestProf },
		Why: "observation only", Probe: func(o *RaftOptions) { o.GuestProf = new(host.GuestProf) }},
	{Ptr: func(o *RaftOptions) any { return &o.Ctx }, Host: func(o RaftOptions, c *host.Config) { c.Ctx = o.Ctx },
		Why: "cancellation; never changes a finished trace", Probe: func(o *RaftOptions) { o.Ctx = probeCtx }},
	{Ptr: func(o *RaftOptions) any { return &o.Watchdog }, Host: func(o RaftOptions, c *host.Config) { c.Watchdog = o.Watchdog },
		Why: "a harness-side bound (nightly's watchdog key), like Ctx; a stopped run is quarantined, never replayed", Probe: func(o *RaftOptions) { o.Watchdog = time.Second }},
	{Ptr: func(o *RaftOptions) any { return &o.WallLimit }, Host: func(o RaftOptions, c *host.Config) { c.WallLimit = o.WallLimit },
		Why: "a harness-side bound (mangosim sweep -seed-timeout), like Ctx; it never changes a finished trace", Probe: func(o *RaftOptions) { o.WallLimit = time.Second }},
	{Ptr: func(o *RaftOptions) any { return &o.Wakes }, Host: func(o RaftOptions, c *host.Config) { c.Wakes = o.Wakes },
		Why: "observation only", Probe: func(o *RaftOptions) { o.Wakes = new(host.WakeStats) }},
	{Ptr: func(o *RaftOptions) any { return &o.Branch }, Why: "-branch, written by ReplayCommand; the host config does not carry it",
		Probe: func(o *RaftOptions) { o.Branch = &host.Branch{At: time.Second, Seed: 2} }},
	{Ptr: func(o *RaftOptions) any { return &o.BaseSeed }, Why: "-branch, written by ReplayCommand; the host config does not carry it",
		Probe: func(o *RaftOptions) { o.BaseSeed = 7 }},
	{Ptr: func(o *RaftOptions) any { return &o.Plan }, Host: func(o RaftOptions, c *host.Config) { c.Plan = o.Plan },
		Why: "the plan file is its own replay input", Probe: func(o *RaftOptions) { o.Plan = probePlan() }},
}
