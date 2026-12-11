package host

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// The fixed fsync cost under ext4 and xfs (disk fsProfile.syncCost, docs/grounding.md
// D22): the disk-full retry, the four entry points and the fork row of
// the state matrix. testdata/enospcretry is the guest.

var (
	ecOnce sync.Once
	ecWasm []byte
)

func enospcretryWasm(t *testing.T) []byte {
	t.Helper()
	ecOnce.Do(func() { ecWasm = buildWasm(t, "./testdata/enospcretry") })
	if ecWasm == nil {
		t.Fatal("testdata/enospcretry did not build")
	}
	return ecWasm
}

// ecCost is the profiles' fixed fsync cost the tests expect (posix: 0).
func ecCost(fs disk.FSProfile) time.Duration {
	if fs == disk.FSPosix {
		return 0
	}
	return time.Millisecond
}

// ecRun runs the guest on one node under fs with args and disk faults,
// until stop, with a 30 s wall deadline (a livelock fails fast).
func ecRun(t *testing.T, fs disk.FSProfile, stop time.Duration, faults []DiskFault, args ...string) *Result {
	t.Helper()
	enospcretryWasm(t) // build before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := Run(enospcretryWasm(t), Config{
		RunSpec: RunSpec{
			Seed:       1,
			Nodes:      1,
			StopAt:     stop,
			Net:        DefaultNet(),
			Disk:       disk.Mode{FS: fs},
			DiskFaults: faults,
			Args:       func(int) []string { return args },
		},
		Harness: Harness{Ctx: ctx},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var reECResult = regexp.MustCompile(`(?m)\| RESULT (.*)$`)

func ecResults(r *Result) []string {
	var out []string
	for _, m := range reECResult.FindAllSubmatch(r.Trace, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

// TestSyncCostEndsDiskFullRetry is T1-T3: a guest that retries create,
// write, fsync, unlink until an append lands, inside a 2 s disk-full window
// (from 1 s; the loop starts at 1.1 s), ends its loop under ext4 and xfs:
// each try's one fsync waits syncCost, so the window closes after about
// 1.9 s / syncCost tries (plus or minus 1: whether the window's end or the
// try at its instant goes first) and the append lands by the window's end
// plus 2 tries. Under posix (cost 0) virtual time never moves and the guest
// stops at its own try cap with the clock where it started: posix stays at
// 0 (one-way door 3). Load-independent (R25): the old code fails on the
// guest's try cap, not on wall time.
func TestSyncCostEndsDiskFullRetry(t *testing.T) {
	const at, dur, start, tries = time.Second, 2 * time.Second, 1100 * time.Millisecond, 10000
	faults := []DiskFault{{Node: 0, Kind: FDiskFull, At: at, Dur: dur}}
	for _, fs := range []disk.FSProfile{disk.FSExt4, disk.FSXFS, disk.FSPosix} {
		t.Run(fs.String(), func(t *testing.T) {
			r := ecRun(t, fs, 5*time.Second, faults, "-mode", "retry", "-at", start.String(), "-cap", strconv.Itoa(tries))
			res := ecResults(r)
			if len(res) != 1 {
				t.Fatalf("results %q, want 1\n%s", res, tail(r.Trace, 10))
			}
			var verdict string
			var iters int
			var s, e int64
			if _, err := fmt.Sscanf(res[0], "%s iters=%d start=%d end=%d", &verdict, &iters, &s, &e); err != nil {
				t.Fatalf("result %q: %v", res[0], err)
			}
			if time.Duration(s) != start {
				t.Fatalf("loop started at %v, want %v", time.Duration(s), start)
			}
			cost := ecCost(fs)
			if cost == 0 {
				if verdict != "stuck" || iters != tries || e != s {
					t.Fatalf("posix: %q, want stuck at the cap with the clock frozen at %v", res[0], start)
				}
				return
			}
			want := int((at + dur - start + cost - 1) / cost) // ceil
			if verdict != "ok" || iters < want-1 || iters > want+1 {
				t.Fatalf("%v: %q, want ok after %d±1 tries", fs, res[0], want)
			}
			if end := time.Duration(e); end < at+dur || end > at+dur+2*cost {
				t.Fatalf("%v: append landed at %v, want in [%v, %v]", fs, end, at+dur, at+dur+2*cost)
			}
		})
	}
}

// TestSyncCostEntryPoints is T5: each of the four fsync entry points (fd_sync,
// fd_datasync, mangosim.msync, a write to an O_SYNC file) and a directory's
// fd_sync advance the guest's clock by exactly the profile's cost: 1 ms
// under ext4 and xfs, 0 under posix. No entry point skips SyncBegin.
func TestSyncCostEntryPoints(t *testing.T) {
	calls := []string{"fsync", "fdatasync", "msync", "osync", "dirsync"}
	for _, fs := range []disk.FSProfile{disk.FSExt4, disk.FSXFS, disk.FSPosix} {
		t.Run(fs.String(), func(t *testing.T) {
			r := ecRun(t, fs, time.Second, nil, "-mode", "entry")
			res := ecResults(r)
			if len(res) != len(calls) {
				t.Fatalf("results %q, want one per call %v\n%s", res, calls, tail(r.Trace, 10))
			}
			for i, c := range calls {
				if want := fmt.Sprintf("%s %d", c, ecCost(fs).Nanoseconds()); res[i] != want {
					t.Errorf("%v: %q, want %q", fs, res[i], want)
				}
			}
		})
	}
}

// TestSyncCostShortOSyncWrite is T5's short-write case: an O_SYNC pwrite
// of 16 KiB at offset 1000 of a 1000-byte file inside a full-disk window
// lands a short prefix and fails, and the host syncs that prefix first
// (fdWrite, grounding D10), so the call waits the profile's cost: 1 ms
// under ext4 and xfs, 0 under posix. A write that lands nothing makes no
// sync, so the wait alone shows the short-write path ran (Go's wasip1
// pwrite reports 0 bytes with the error, so the landed count is not read).
func TestSyncCostShortOSyncWrite(t *testing.T) {
	faults := []DiskFault{{Node: 0, Kind: FDiskFull, At: time.Second, Dur: 2 * time.Second}}
	for _, fs := range []disk.FSProfile{disk.FSExt4, disk.FSXFS, disk.FSPosix} {
		t.Run(fs.String(), func(t *testing.T) {
			r := ecRun(t, fs, 4*time.Second, faults, "-mode", "short", "-at", "1500ms")
			res := ecResults(r)
			if len(res) != 1 {
				t.Fatalf("results %q, want 1\n%s", res, tail(r.Trace, 10))
			}
			var dt, n int64
			var failed bool
			if _, err := fmt.Sscanf(res[0], "short %d %d %t", &dt, &n, &failed); err != nil {
				t.Fatalf("result %q: %v", res[0], err)
			}
			if fs == disk.FSPosix {
				if dt != 0 {
					t.Fatalf("posix: %q, want no wait", res[0])
				}
				return
			}
			if time.Duration(dt) != ecCost(fs) || !failed {
				t.Fatalf("%v: %q, want a write that failed after waiting %v", fs, res[0], ecCost(fs))
			}
		})
	}
}

// TestSyncCostForkWaitsToEnd is the state matrix's fork row: a -branch
// point asked for inside a default fsync wait (ext4 and xfs, FsyncLat 0:
// spinwrite fsyncs back to back, so the node is in a 1 ms wait at every
// scheduler point) waits for a point with no node in a host wait, as a
// branch inside an -fsynclat or slow-disk wait does. None comes before the
// stop time, so TakeSnapshot returns ErrNoBranchPoint as a *HostWaitError
// naming the wait; it never forks a guest parked inside fd_sync.
func TestSyncCostForkWaitsToEnd(t *testing.T) {
	for _, fs := range []disk.FSProfile{disk.FSExt4, disk.FSXFS} {
		c := swCfg(t, 0, time.Second, "-mode", "fsync", "-every", "1")
		c.Disk = disk.Mode{FS: fs}
		at := 50*time.Millisecond + 500*time.Microsecond
		c.Branch = &Branch{At: at, Seed: 2}
		c.Ctx = wallCtx(t, 30*time.Second)
		_, err := TakeSnapshot(spinwriteWasm(t), c)
		var hw *HostWaitError
		if !errors.Is(err, ErrNoBranchPoint) || !errors.As(err, &hw) || hw.Node != "n0.0" || hw.Tag != subDisk || hw.From < at || hw.End != time.Second {
			t.Fatalf("%v: branch inside a default fsync wait: %v", fs, err)
		}
	}
}

// TestSyncOnlyThroughSyncBegin is T6, an allowlist over host's non-test
// sources: the disk calls that end an fsync (FS.Sync, and FS.Fsync, which
// syncs with no wait) and the one that starts its wait (FS.SyncBegin) are
// each referenced from exactly the functions listed, once each, in file
// order: SyncBegin from syncInode, Sync from scopeSync (crashscope.go: the
// crash scope's own fsync, the host's, which takes no cost) and syncDone,
// Fsync from none; scopeSync itself only from crash_arm and the graft
// (crashArm, graft, copyDir), never from a guest fsync path; and syncInode
// calls SyncBegin before syncDone. A reference is any use of the name, not
// only a call: a method value (n.fs.Sync) or a function passed as a value
// (scopeSync) reaches the sync as surely, and a use at package level (a
// var initialiser) is outside every listed function. So a new fsync path
// cannot reach the disk's sync without the cost.
func TestSyncOnlyThroughSyncBegin(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string][]string{"SyncBegin": {"syncInode"}, "Sync": {"scopeSync", "syncDone"}, "Fsync": nil,
		"scopeSync": {"crashArm", "graft", "copyDir"}}
	seen := map[string][]string{}
	var order []string // calls inside syncInode, in source order
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			// Every identifier is a use (a call, a method value, a value,
			// a selector's name) except a function's own declared name;
			// one outside a function's body is the package level's ("").
			owner, nodes := "", []ast.Node{d}
			if fn, ok := d.(*ast.FuncDecl); ok {
				owner, nodes = fn.Name.Name, []ast.Node{fn.Type}
				if fn.Recv != nil {
					nodes = append(nodes, fn.Recv)
				}
				if fn.Body != nil {
					nodes = append(nodes, fn.Body)
				}
			}
			for _, root := range nodes {
				ast.Inspect(root, func(n ast.Node) bool {
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					if owner == "syncInode" && (id.Name == "SyncBegin" || id.Name == "syncDone") {
						order = append(order, id.Name)
					}
					if _, ok := allowed[id.Name]; ok {
						seen[id.Name] = append(seen[id.Name], fmt.Sprintf("%s (%s)", owner, fset.Position(id.Pos())))
					}
					return true
				})
			}
		}
	}
	for name, fns := range allowed {
		got := seen[name]
		if len(fns) == 0 {
			if len(got) != 0 {
				t.Errorf("%s referenced in host at %v: an fsync must go through syncInode", name, got)
			}
			continue
		}
		ok := len(got) == len(fns)
		for i := 0; ok && i < len(fns); i++ {
			ok = strings.HasPrefix(got[i], fns[i]+" ")
		}
		if !ok {
			t.Errorf("%s referenced at %v, want once from each of %v", name, got, fns)
		}
	}
	if strings.Join(order, ",") != "SyncBegin,syncDone" {
		t.Errorf("syncInode calls %v, want SyncBegin then syncDone", order)
	}
}

// smCalls are the state matrix's four columns (plan
// mangosim-020-fsync-cost.md, "State matrix"): the killfsync guest's -sync
// modes, each through its own host entry point into syncInode (fd_sync of
// the log, a write to the log opened O_SYNC, mangosim.msync of a mapping,
// fd_sync of the directory /data whose new name r<i> is the record).
var smCalls = []string{"fsync", "osync", "msync", "dirsync"}

// smConfig is kfRun's two-node config under fs with FsyncLat 0 (the
// profile's fixed cost) and the server's -sync call.
func smConfig(fs disk.FSProfile, call string) Config {
	return Config{RunSpec: RunSpec{
		Seed:   1,
		Nodes:  2,
		StopAt: 400 * time.Millisecond,
		Net:    DefaultNet(),
		Disk:   disk.Mode{FS: fs},
		Args: func(i int) []string {
			if i == 0 {
				return []string{"-role", "server", "-sync", call}
			}
			return []string{"-role", "client"}
		},
	}}
}

// smRun runs smConfig after tune, with a 30 s wall deadline.
func smRun(t *testing.T, fs disk.FSProfile, call string, tune func(*Config)) *Result {
	t.Helper()
	killfsyncWasm(t) // build before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := smConfig(fs, call)
	c.Harness.Ctx = ctx
	if tune != nil {
		tune(&c)
	}
	r, err := Run(killfsyncWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// smAck is the time of n0.0's "ACK i" in r, failing unless exactly one.
func smAck(t *testing.T, r *Result, i int) time.Duration {
	t.Helper()
	return kfOne(t, kfLines(r.Trace), r.Trace, "n0.0", fmt.Sprintf("| ACK %d", i)).at
}

// smNext is n0.0's first guest line ("| ...") after from.
func smNext(t *testing.T, r *Result, from time.Duration) kfLine {
	t.Helper()
	for _, l := range kfLines(r.Trace) {
		if l.who == "n0.0" && l.at > from && strings.HasPrefix(l.msg, "| ") {
			return l
		}
	}
	t.Fatalf("no n0.0 guest line after %v\n%s", from, r.Trace)
	return kfLine{}
}

// TestSyncCostStateMatrix is the plan's state matrix, crash and faults
// during the default cost wait (FsyncLat 0: 1 ms under ext4 and xfs): each
// column (file fsync, O_SYNC write, msync, directory fsync) under each of
// ext4 and xfs, one subtest per event row. The wait is record kfRecord's,
// [w, ack) with w = ack - 1 ms, and every event lands at k = w + 500 µs,
// inside it. The fault-free run first shows the wait is the cost: ACK
// kfRecord comes 1 ms after the 10 ms sleep that follows ACK kfRecord-1
// (cost 0 makes that gap 10 ms and fails every column).
//
// Rows not here, with the test that covers them: the child-process kill
// (TestKillFsyncChildAndMapping drives syncInode's one wait, fs.go:607-622,
// which the default cost shares: only d's source differs) and the mark it
// leaves (TestInFlightKillMidFsyncWriteback's default-cost pass); a
// writeback or commit timer landing in the wait
// (TestInFlightKillMidFsyncWriteback, default-cost pass); an injected EIO
// decided at Sync (TestSyncCostDecidedAtSync).
func TestSyncCostStateMatrix(t *testing.T) {
	for _, fs := range []disk.FSProfile{disk.FSExt4, disk.FSXFS} {
		for _, call := range smCalls {
			t.Run(fs.String()+"/"+call, func(t *testing.T) {
				free := smRun(t, fs, call, nil)
				ack := smAck(t, free, kfRecord)
				if prev := smAck(t, free, kfRecord-1); ack-prev != 11*time.Millisecond {
					t.Fatalf("ACK %d at %v, %v after ACK %d: want the 10 ms sleep plus the 1 ms cost", kfRecord, ack, ack-prev, kfRecord-1)
				}
				w := ack - time.Millisecond
				k := w + 500*time.Microsecond
				for _, torn := range []bool{false, true} {
					// power loss, torn and not torn: the sync is unapplied,
					// so the record (a log line or the name r<kfRecord>) is
					// lost; a torn crash inside a file's own fsync may also
					// land the appended page whole (tearSynced: old or full
					// size, disk/crash.go:455), so torn allows kfRecord+1.
					// Earlier records are never lost.
					t.Run(fmt.Sprintf("power/torn=%v", torn), func(t *testing.T) {
						r := smRun(t, fs, call, func(c *Config) {
							c.Disk.Torn = torn
							c.Kills = []Kill{{Node: 0, At: k, PowerLoss: true, RestartAt: k + 100*time.Millisecond}}
						})
						ls := kfLines(r.Trace)
						if p := kfOne(t, ls, r.Trace, "n0.0", "KILL (power loss)"); p.at != k {
							t.Fatalf("power loss at %v, want %v", p.at, k)
						}
						if got := kfRecovered(t, ls); got != kfRecord && !(torn && got == kfRecord+1) {
							t.Fatalf("RECOVER %d, want %d (the sync in its wait never completed; torn: or %d)\n%s", got, kfRecord, kfRecord+1, r.Trace)
						}
					})
				}
				t.Run("kill", func(t *testing.T) {
					// deferred to the wait's end, then death before the result.
					r := smRun(t, fs, call, func(c *Config) {
						c.Kills = []Kill{{Node: 0, At: k}, {Node: 0, At: k + 60*time.Millisecond, PowerLoss: true, RestartAt: k + 100*time.Millisecond}}
					})
					ls := kfLines(r.Trace)
					if d := kfOne(t, ls, r.Trace, "n0.0", "KILL (deferred: fsync in progress)"); d.at != k {
						t.Fatalf("deferred kill at %v, want %v", d.at, k)
					}
					if death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at; death != ack {
						t.Fatalf("death at %v, want the wait's end %v", death, ack)
					}
					if n := len(kfFind(ls, "n0.0", fmt.Sprintf("| ACK %d", kfRecord))); n != 0 {
						t.Fatalf("the killed guest saw its sync return (%d ACK %d lines)", n, kfRecord)
					}
					if got := kfRecovered(t, ls); got != kfRecord+1 {
						t.Fatalf("RECOVER %d, want %d (the deferred sync completed)\n%s", got, kfRecord+1, r.Trace)
					}
				})
				t.Run("runend", func(t *testing.T) {
					// the run ends inside the wait: no panic, no result.
					r := smRun(t, fs, call, func(c *Config) { c.StopAt = k })
					if n := len(kfFind(kfLines(r.Trace), "n0.0", fmt.Sprintf("| ACK %d", kfRecord))); n != 0 {
						t.Fatalf("a run stopped at %v inside the wait printed ACK %d", k, kfRecord)
					}
				})
				t.Run("fork", func(t *testing.T) {
					// the branch point waits for the wait's end, as for
					// an -fsynclat wait (TestBranchPointSkipsHostWait).
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					c := smConfig(fs, call)
					c.Harness.Ctx, c.Harness.Fast = ctx, true // a snapshot needs Fast
					c.Branch = &Branch{At: k, Seed: 2}
					sn, err := TakeSnapshot(killfsyncWasm(t), c)
					if call == "msync" {
						// The guest's writable mapping refuses any snapshot
						// first (snapshot.go): refused, fail-closed, as the
						// row asks, by the earlier check.
						if err == nil || !strings.Contains(err.Error(), "writable memory mapping") {
							t.Fatalf("branch at %v inside an msync wait: %v", k, err)
						}
						return
					}
					if err != nil {
						t.Fatalf("branch at %v inside the wait: %v", k, err)
					}
					if w := sn.Waited; w == nil || w.Node != "n0.0" || w.Tag != subDisk || sn.At < ack {
						t.Fatalf("branch at %v inside the wait: point %v, Waited %+v; want at or after %v", k, sn.At, w, ack)
					}
				})
				// The wait is not cut by a fault window opening or closing
				// in it: n0.0's next guest line (ACK, or the call's error)
				// comes at its end. A full-disk window cannot change the
				// sync's result (FS.Sync's faultDrawn(false, false) drops
				// ENOSPC, disk/fault.go:96), and a slow-disk window's scale
				// is read once, at SyncBegin.
				for _, c := range []struct {
					name string
					set  func(*Config)
					lo   time.Duration // the next line at or after w+lo
					hi   time.Duration // and before w+hi
				}{
					{"diskfull-opens", func(c *Config) {
						c.DiskFaults = []DiskFault{{Node: 0, Kind: FDiskFull, At: k, Dur: time.Second}}
					}, time.Millisecond, time.Millisecond + 1},
					{"slowdisk-opens", func(c *Config) {
						c.SlowDisks = []SlowDisk{{Node: 0, At: k, Dur: time.Second, Factor: 5}}
					}, time.Millisecond, time.Millisecond + 1},
					// open from just before w, closing at k: the scale 5 read
					// at SyncBegin holds, a wait in [2.5, 7.5) ms.
					{"slowdisk-closes", func(c *Config) {
						c.SlowDisks = []SlowDisk{{Node: 0, At: w - 100*time.Microsecond, Dur: 600 * time.Microsecond, Factor: 5}}
					}, 2500 * time.Microsecond, 7500 * time.Microsecond},
					{"clockstep", func(c *Config) {
						c.ClockSteps = []ClockStep{{Node: 0, At: k, Mono: time.Second, Real: -time.Hour}}
					}, time.Millisecond, time.Millisecond + 1},
				} {
					t.Run(c.name, func(t *testing.T) {
						r := smRun(t, fs, call, c.set)
						if l := smNext(t, r, w); l.at < w+c.lo || l.at >= w+c.hi || l.msg != fmt.Sprintf("| ACK %d", kfRecord) {
							t.Fatalf("next guest line %q at %v, want ACK %d in [%v, %v)\n%s", l.msg, l.at, kfRecord, w+c.lo, w+c.hi, tail(r.Trace, 30))
						}
					})
				}
				t.Run("lost", func(t *testing.T) {
					// a lost fsync is decided at Sync: traced at the wait's
					// end, never at its start.
					r := smRun(t, fs, call, func(c *Config) { c.Disk.LostFsyncProb = 1 })
					var at []time.Duration
					for _, l := range kfLines(r.Trace) {
						if l.who == "n0.0" && strings.HasPrefix(l.msg, "disk: fsync ino=") && strings.Contains(l.msg, " LOST path=") && l.at >= w && l.at <= ack {
							at = append(at, l.at)
						}
					}
					if len(at) != 1 || at[0] != ack || smAck(t, r, kfRecord) != ack {
						t.Fatalf("LOST lines in [%v, %v] at %v, want one at the wait's end %v\n%s", w, ack, at, ack, tail(r.Trace, 30))
					}
				})
			})
		}
	}
}
