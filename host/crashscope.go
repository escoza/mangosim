package host

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path"
	"strings"

	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// The crash scope (SPEC.md "Crash scope"): a guest's crash/recover test
// helper opens a scope on a directory (mangosim.crash_arm), keeps running,
// and closes it (mangosim.crash_end). While the scope is open every disk
// call of the node that changes the model and returns 0 is a candidate
// (crashCandidate). The run seed picks one candidate uniformly by
// reservoir sampling and keeps a clone of the disk taken right after it;
// at crash_end the clone loses power (disk.FS.Crash) and the directory on
// the live disk is replaced, durably, by what survived in the clone. The
// guest is never interrupted, and only the scope's directory changes.

// CrashMode is Config.Crash: what the host does when a guest opens a crash
// scope. The zero value, CrashUnset, is not a mode: a guest that imports
// mangosim.crash_arm is refused under it (checkCrashImport), so a caller
// that forgot the field fails at once instead of running without a crash.
type CrashMode uint8

const (
	// CrashUnset is the zero value: no mode chosen. Refused for a guest
	// that imports mangosim.crash_arm; changes nothing for any other guest.
	CrashUnset CrashMode = iota
	// CrashOff runs the helper with no crash: crash_arm opens no scope and
	// counts nothing, crash_mark returns 0, crash_end returns -1. It draws
	// nothing and traces nothing.
	CrashOff
	// CrashSeeded crashes at a candidate the run seed picks uniformly
	// (crashPickStream), the image's own draws on crashImageAt(k).
	CrashSeeded
	// CrashPlan crashes only at the plan's crash-point event (Config.Arm.Ops,
	// kind FCrashPoint, matched by op and node), and not at all when the
	// plan has none.
	CrashPlan
)

// crashModeNames is the one table of CrashMode's names (String); CrashUnset
// has none. No parser: no flag or file names a mode yet (codecheck B3).
var crashModeNames = []struct {
	mode CrashMode // the mode
	name string    // its name: String's output
}{
	{CrashOff, "off"},
	{CrashSeeded, "seeded"},
	{CrashPlan, "plan"},
}

// String is the mode's name ("off", "seeded", "plan"; "unset" for the zero
// value).
func (m CrashMode) String() string {
	for _, r := range crashModeNames {
		if r.mode == m {
			return r.name
		}
	}
	if m == CrashUnset {
		return "unset"
	}
	return fmt.Sprintf("CrashMode(%d)", uint8(m))
}

// crashArmImport is the import whose presence makes Config.Crash required.
const crashArmImport = "crash_arm"

// checkCrashImport refuses CrashUnset (R22) for a guest that imports
// mangosim.crash_arm, before anything is set up; any other guest runs
// whatever the mode. A mode outside the table is refused for every guest.
func checkCrashImport(wasm []byte, m CrashMode) error {
	if m > CrashPlan {
		return fmt.Errorf("host: Config.Crash: %v is not a crash mode", m)
	}
	if m != CrashUnset {
		return nil
	}
	var err error
	eachImport(wasm, func(mod, name string, _ byte) bool {
		if mod == ImportModule && name == crashArmImport {
			err = fmt.Errorf("host: Config.Crash is unset and the guest imports %s.%s (the crash/recover helper): set it to CrashOff, CrashSeeded or CrashPlan", mod, name)
			return false
		}
		return true
	})
	return err
}

// simCrash is a run's crash-scope state, nil until the first crash_arm
// under CrashSeeded or CrashPlan (so a run that never opens a scope builds
// no stream and draws nothing). The scheduler goroutine owns it, as the
// rest of the Sim.
type simCrash struct {
	open bool  // a scope is open: candidates count, a second crash_arm gets EBUSY
	node *node // the process that armed the open (or last) scope
	// fs is the open scope's disk: the arming node's, which its child
	// processes share, so their calls count too (crashCandidate).
	fs *disk.FS
	// dir is the scope root, cleaned and relative to the disk root (never
	// "" or "."): the one tree crash_end replaces.
	dir string
	// ops is the number of candidates counted in the run so far, over all
	// scopes: candidate numbers (crash_mark, crash_end's k, a crash-point's
	// Op) are 1-based in this count and never restart.
	ops int
	// first is ops when the open scope was armed: its candidates are
	// first+1..ops, and the reservoir draws over ops-first of them.
	first int
	// img is the held image: a clone of fs taken right after candidate k;
	// nil = none taken in the open scope.
	img *disk.FS
	// k is the candidate img follows (1-based run count); 0 with img nil.
	k int
	// clones counts the clones taken in the run (the reservoir's cost).
	clones int
	// pick is the reservoir's stream (crashPickStream): one IntN per
	// candidate under CrashSeeded, nothing else. Each image has a stream
	// of its own, crashImageAt(k), built at its clone (crashCandidate);
	// the live disk's own stream is never drawn by the scope.
	pick *rand.Rand
	// injected holds the crash-point events of a run without Config.Arm
	// (with Arm they join armState.injected); Result.OpFaults. nil = none.
	injected []FaultEvent
}

// errnoBUSY is WASI EBUSY: crash_arm's answer while a scope is open.
const errnoBUSY = 10

// errnoName is e for a trace line ("errno 44").
func errnoName(e disk.Errno) string { return fmt.Sprintf("errno %d", e) }

// noCrash is crash_end's -1 ("no crash") as the bits of its i64 result.
const noCrash = ^uint64(0)

// noCrashEmpty is crash_end's -2: no crash because the run is CrashSeeded
// and the scope counted no candidate, so the guest's write changed nothing
// on the disk. It is apart from noCrash, which CrashOff answers too, so a
// guest tells a write that gave the crash nothing to follow from a run that
// cannot crash (crashtest's RunKV fails the first as a vacuous run).
const noCrashEmpty = ^uint64(1)

// noCrashPlan is crash_end's 0: no crash because the run is CrashPlan and
// the plan has no crash-point for this scope (which had candidates).
// Candidate numbers are 1-based, so 0 is never a crash point.
const noCrashPlan = 0

// crashErr is crash_end's return for a graft that failed with WASI errno
// e (never OK: crashEnd calls it after e != disk.OK): -3 or below, so it is
// neither a candidate number, noCrash (-1) nor noCrashEmpty (-2).
func crashErr(e uint64) int64 { return -int64(e) - 2 }

// crashArm is mangosim.crash_arm(dirPtr, dirLen) -> errno: it opens a crash
// scope on the directory dir of the calling node's disk and makes dir's
// entry durable (one directory fsync: it commits the whole journal), so no
// crash can lose the scope root. Under CrashOff it returns 0 and does
// nothing. Errors: EBUSY while a scope is open (scopes do not overlap),
// EINVAL for a dir that is not absolute or is the root, ENOENT/ENOTDIR
// for one that is not a directory, ENOTSUP on a disk with disk picks (a
// pick names an op by its number since boot, which the scope's own disk
// calls would move), or the directory fsync's error.
func (s *Sim) crashArm(ctx context.Context, m api.Module, st []uint64) {
	if s.cfg.Crash == CrashOff {
		st[0] = 0
		return
	}
	n := s.node(m)
	raw := readStr(m, st[0], st[1])
	c := s.crash
	if c != nil && c.open {
		s.tracef(n.name, trace.FmtCrashScopeRefused, guestStr(raw), "a scope is open (EBUSY)")
		st[0] = errnoBUSY
		return
	}
	dir := strings.TrimPrefix(path.Clean(raw), "/")
	if !strings.HasPrefix(raw, "/") || dir == "" || dir == "." {
		s.tracef(n.name, trace.FmtCrashScopeRefused, guestStr(raw), "not an absolute directory below the root (EINVAL)")
		st[0] = errnoINVAL
		return
	}
	if !belowTmp(dir, s.nodeTmpdir(n)) { // the graft deletes only under the node's TMPDIR, never the package directory
		s.tracef(n.name, trace.FmtCrashScopeRefused, guestStr(raw), "not below the node's TMPDIR "+guestStr(s.nodeTmpdir(n))+" (EACCES)")
		st[0] = errnoACCES
		return
	}
	in, de := n.fs.Lookup(n.fs.Root(), dir)
	if de == disk.OK && !in.Dir {
		de = disk.ENOTDIR
	}
	if de != disk.OK {
		s.tracef(n.name, trace.FmtCrashScopeRefused, guestStr(raw), errnoName(de))
		st[0] = uint64(de)
		return
	}
	if picks, _ := s.cfg.diskPicks(); picks != nil && len(picks[n.root().id]) > 0 {
		s.tracef(n.name, trace.FmtCrashScopeRefused, guestStr(raw), "the disk has disk picks (ENOTSUP)")
		st[0] = errnoNOTSUP
		return
	}
	var se disk.Errno
	quietly(n.fs, func() { se = scopeSync(n.fs, in) })
	if se != disk.OK {
		s.tracef(n.name, trace.FmtCrashScopeRefused, guestStr(raw), "fsync: "+errnoName(se))
		st[0] = uint64(se)
		return
	}
	if c == nil {
		c = &simCrash{pick: s.newRand(s.cfg.Seed, crashPickStream)}
		s.crash = c
	}
	c.open, c.node, c.fs, c.dir, c.first, c.img, c.k = true, n, n.fs, dir, c.ops, nil, 0
	s.tracef(n.name, trace.FmtCrashScopeArmed, guestStr("/"+dir), s.cfg.Crash)
	st[0] = 0
}

// nodeTmpdir is the TMPDIR n's guest sees: the last TMPDIR of its
// environment as moduleConfig sets it (nodeEnv: a child's own, else
// Config.Env), "/tmp" when it is unset or empty, as Go's os.TempDir.
func (s *Sim) nodeTmpdir(n *node) string {
	t := ""
	for _, kv := range s.nodeEnv(n) {
		if kv[0] == "TMPDIR" {
			t = kv[1]
		}
	}
	if t == "" {
		return "/tmp"
	}
	return t
}

// belowTmp reports whether dir (cleaned, relative to the disk root) is
// strictly below tmp. A tmp that is not absolute admits nothing (fails
// closed); tmp "/" admits every directory below the root.
func belowTmp(dir, tmp string) bool {
	if !strings.HasPrefix(tmp, "/") {
		return false
	}
	t := strings.TrimPrefix(path.Clean(tmp), "/")
	return t == "" || strings.HasPrefix(dir, t+"/")
}

// crashMark is mangosim.crash_mark() -> i64: the candidates counted in the
// run so far (the number the next crash_end's k is compared with). It
// traces nothing, draws nothing and is not a candidate. 0 under CrashOff.
func (s *Sim) crashMark(ctx context.Context, m api.Module, st []uint64) {
	if c := s.crash; c != nil {
		st[0] = uint64(int64(c.ops))
		return
	}
	st[0] = 0
}

// crashFaulted is mangosim.crash_faulted() -> i32: faultCapable's answer,
// 1 when a fault that can make a disk or network call return an error has
// been injected so far in this run or could still be injected by the run's
// configuration, 0 when none can. It draws nothing, counts nothing, reads
// no clock and traces nothing, so a guest may ask it anywhere.
func (s *Sim) crashFaulted(ctx context.Context, m api.Module, st []uint64) {
	if s.faultCapable() {
		st[0] = 1
		return
	}
	st[0] = 0
}

// faultCapable answers the crash kit's question (crashtest's storeErr): is
// a store call's error maybe a fault's, not the store's own? It answers yes
// when any fault that can make a disk or network call return an error has
// been injected so far (a disk's Stats.EIOs, ENOSPCs, StateErrs and
// WritebackErrs, which the disk model counts wherever it injected one; the
// fault window's recorded op faults, whatever their kind), and when the
// run's configuration holds one that could still fire (faultCapableConfig).
// It answers no only when nothing was injected and nothing is configured,
// and only then is a store call's error the store's own: a wrong no would
// fail a run whose error a fault really caused, so every doubtful case
// lands on yes. Latency-only knobs (SlowDisks, SlowIOs, the disk's and the
// net's latency fields) and the crash scope's own power loss (which changes
// the image, never a live call's outcome) cannot fail a call and count for
// nothing here.
func (s *Sim) faultCapable() bool {
	for _, d := range s.disks {
		t := d.Stats
		if t.EIOs > 0 || t.ENOSPCs > 0 || t.StateErrs > 0 || t.WritebackErrs > 0 {
			return true
		}
	}
	if s.arm != nil && len(s.arm.injected) > 0 {
		return true
	}
	return s.cfg.faultCapableConfig()
}

// faultCapableConfig reports whether cfg holds a fault that can make a disk
// or network call return an error, whether or not the run ever injects it:
// every fault source the host has is configured here before the run, so a
// configuration without one cannot have an injected error to answer for
// (faultCapable). A fault window (Arm) or plan (Plan) counts only when it
// holds such a fault (armFaults, planFaults): a window whose rates are all
// zero and whose op faults are crash-points alone — a recorded run's plan
// replays through Arm exactly so (planArm) — cannot fail a call, and the
// crash kit's part 4 stays armed on one. Kills and random faults count
// although a kill ends the process rather than failing a call: a killed
// node's disk crash and its restart can, and the answer errs toward yes.
// The net's plain drop rate (Net.DropProb) does not: a dropped segment is
// retransmitted and no call returns an error.
func (cfg Config) faultCapableConfig() bool {
	if armFaults(cfg.Arm) || planFaults(cfg.Plan) || len(cfg.DiskFaults) > 0 || len(cfg.DiskPicks) > 0 ||
		cfg.RandFaults > 0 || cfg.RandKills > 0 || len(cfg.Kills) > 0 {
		return true
	}
	d := cfg.Disk
	if d.EIOProb > 0 || d.ENOSPCProb > 0 || d.LostFsyncProb > 0 {
		return true
	}
	n := &cfg.Net
	if n.ResetProb > 0 || n.LossProb > 0 || n.PartitionDrops ||
		len(n.Partitions) > 0 || n.RandPartitions > 0 {
		return true
	}
	return false
}

// armFaults reports whether the fault window a holds a fault that can make
// a disk or network call return an error (faultCapableConfig): an error
// rate on the window's disk or net, a forced first fault (MinDisk, MinNet),
// a half-open cut (a call it stalls can run into its caller's deadline), or
// an op fault whose kind can fail a call (kindFaults). A silent prober
// (ProbeProb) fails no call and counts for nothing.
func armFaults(a *Arm) bool {
	if a == nil {
		return false
	}
	if a.Disk.EIOProb > 0 || a.Disk.ENOSPCProb > 0 || a.Disk.LostFsyncProb > 0 {
		return true
	}
	n := &a.Net
	if n.ResetProb > 0 || n.LossProb > 0 || n.PartitionDrops ||
		len(n.Partitions) > 0 || n.RandPartitions > 0 {
		return true
	}
	if a.MinDisk || a.MinNet || a.HalfOpenProb > 0 {
		return true
	}
	for _, e := range a.Ops {
		if kindFaults(e.Kind) {
			return true
		}
	}
	return false
}

// planFaults is armFaults for the time-based plan p: it counts when any of
// its events can fail a call (kindFaults). A plan draws nothing from Gen
// (plan.go): it is provenance, so it counts for nothing here.
func planFaults(p *Plan) bool {
	if p == nil {
		return false
	}
	for _, e := range p.Faults {
		if kindFaults(e.Kind) {
			return true
		}
	}
	return false
}

// kindFaults reports whether one fault of kind can make a disk or network
// call return an error. It answers yes for every kind but crash-point: a
// dropped, lost or half-open segment retransmits, resets or stalls a call,
// a UDP kind can surface as a caller's timeout, a disk-pick can force an
// error outcome, and a doubtful yes cannot make a false alarm while a wrong
// no does (faultCapable) — so an unknown kind answers yes too. A crash-point
// is the one exception: its power loss changes the crash image, never a
// live call's outcome (crashCandidate), so a plan or window whose faults
// are crash-points alone answers no.
func kindFaults(kind string) bool { return kind != FCrashPoint }

// crashCandidate counts one candidate of node n: a disk call that changed
// the model and returned 0 (the call sites are crashCalls' true rows). It
// is one branch when no scope is open (H2, B2). Under CrashSeeded the
// reservoir keeps a clone taken now with probability 1/i at the scope's
// i'th candidate, so the image held when the scope ends follows a
// candidate chosen uniformly from all of them; under CrashPlan the clone
// is taken at the plan's crash-point op only. The image of candidate k is
// the same in both modes given the same live disk at k: its stream is
// crashImageAt(k) and the mapped stores go into the image alone
// (pullInto), so a candidate the run takes no image at, or takes one the
// reservoir later drops, changes nothing. The live disk itself can differ
// when an earlier scope crashed in one run and not in the other.
// The image's crash draws over every unsynced sector of the disk, so that
// scope's leftovers change this image's outcome (host/SPEC.md "Crash scope").
func (s *Sim) crashCandidate(n *node) {
	c := s.crash
	if c == nil || !c.open || n.fs != c.fs {
		return
	}
	c.ops++
	if s.cfg.Crash == CrashPlan {
		if !s.crashPlanned(c.ops, c.node.root().id) {
			return
		}
	} else if c.pick.IntN(c.ops-c.first) != 0 {
		return
	}
	// The image's clock stops now, so its crash is judged at the time of
	// the power loss it stands for; a cross-file pick stays the live disk's
	// (disk.FS.CrashImage).
	k := uint64(c.ops) // candidate number, crashImageAt's k
	img, cp := c.fs.CrashImage(s.newRand(s.cfg.Seed, crashImageAt(k)), s.virtNow())
	pullInto(img, cp, c.node.root()) // mapped stores are in the page cache the crash tears (as kill's pullAll)
	c.img = img
	c.k = c.ops
	c.clones++
}

// crashCandidateIf is crashCandidate for a call that returned WASI errno e:
// only a call that returned 0 is a candidate.
func (s *Sim) crashCandidateIf(n *node, e uint64) {
	if e == 0 {
		s.crashCandidate(n)
	}
}

// crashPlanned reports whether the plan (Config.Arm.Ops) holds a
// crash-point at candidate op on node id.
func (s *Sim) crashPlanned(op, id int) bool {
	if s.cfg.Arm == nil {
		return false
	}
	for _, e := range s.cfg.Arm.Ops {
		if e.Kind == FCrashPoint && e.Op == op && len(e.Nodes) == 1 && e.Nodes[0] == id {
			return true
		}
	}
	return false
}

// crashEnd is mangosim.crash_end() -> i64: it closes the open scope. With an
// image held it crashes the image (disk.FS.Crash), traces the power loss
// (crashReport, the lines a node's power loss prints), records the
// crash-point, replaces the scope's directory on the live disk with the
// image's (graft) and returns k (from 1), the candidate the image followed.
// It returns 0 (noCrashPlan) when the run is CrashPlan and the plan has no
// crash-point for a scope that had candidates, -2 (noCrashEmpty) when the
// run is CrashSeeded and the scope counted no candidate, -1 (noCrash) for
// no crash otherwise (CrashOff, no scope open, a caller on another disk,
// whose call leaves the scope open, or a CrashPlan scope with no
// candidates), and crashErr(errno) when the graft failed.
func (s *Sim) crashEnd(ctx context.Context, m api.Module, st []uint64) {
	c := s.crash
	if c == nil || !c.open {
		st[0] = noCrash
		return
	}
	if caller := s.node(m); caller.fs != c.fs {
		// The scope is its disk's: another node's crash_end leaves it open.
		s.tracef(caller.name, trace.FmtCrashScopeEndRefused, c.node.name)
		st[0] = noCrash
		return
	}
	c.open = false
	n, img, k := c.node, c.img, c.k
	c.img, c.k = nil, 0
	if img == nil {
		s.tracef(n.name, trace.FmtCrashScopeNoCrash, c.ops-c.first)
		switch {
		case s.cfg.Crash == CrashPlan && c.ops > c.first:
			st[0] = noCrashPlan
		case s.cfg.Crash == CrashSeeded && c.ops == c.first:
			st[0] = noCrashEmpty // the guest's write gave the crash nothing to follow
		default:
			st[0] = noCrash
		}
		return
	}
	id := n.root().id
	s.tracef(n.name, trace.FmtCrashScopePowerLoss, k, c.ops)
	s.crashReport(id, img, nil)
	c.fs.Stats.Crashes++ // Result.DiskCrashes: one per "disk crash:" line, and the image is not in Sim.disks
	ev := FaultEvent{At: Dur(s.now), Kind: FCrashPoint, Nodes: []int{id}, Op: k}
	if s.arm != nil {
		ev.ID = len(s.arm.injected)
		s.arm.injected = append(s.arm.injected, ev)
	} else {
		ev.ID = len(c.injected)
		c.injected = append(c.injected, ev)
	}
	files, bytes, e := graft(c.fs, img, c.dir)
	if e != disk.OK {
		s.tracef(n.name, trace.FmtCrashScopeGraftFailed, guestStr("/"+c.dir), errnoName(e))
		st[0] = uint64(crashErr(uint64(e)))
		return
	}
	s.tracef(n.name, trace.FmtCrashScopeSurvive, files, bytes, guestStr("/"+c.dir))
	st[0] = uint64(int64(k))
}

// crashClose closes an open scope on node id's disk with no crash and no
// graft, for why ("kill", "power loss"): the process that opened it is
// gone, so the next incarnation starts with no scope, its own crash_arm is
// not EBUSY, and an image taken before a power loss is never grafted over
// what recovery wrote. A scope on another disk, or none, is left as it is.
func (s *Sim) crashClose(id int, why string) {
	if c := s.crash; c != nil && c.open && c.fs == s.disks[id] {
		s.crashShut(why)
	}
}

// crashCloseOwner closes the open scope with no crash and no graft when
// process n armed it and has ended, for why: "exit" (n exited by itself,
// without crash_end: exited) or "kill" (a signal killed n, a child:
// procTerminate). With no supervisor no restart follows, so without it
// every later crash_arm of the run would get EBUSY. Another process's end,
// one sharing the disk included, leaves the scope open.
func (s *Sim) crashCloseOwner(n *node, why string) {
	if c := s.crash; c != nil && c.open && c.node == n {
		s.crashShut(why)
	}
}

// crashShut closes the open scope (crashClose, crashCloseOwner): no
// crash, no graft, the held image dropped.
func (s *Sim) crashShut(why string) {
	c := s.crash
	c.open, c.img, c.k = false, nil, 0
	s.tracef(c.node.name, trace.FmtCrashScopeClosed, guestStr("/"+c.dir), why)
}

// scopeSync is the crash scope's own fsync (crash_arm's, the graft's): the
// host's, not a guest's, so it takes no fsync cost and no wait. With
// syncDone it is the one caller of disk.FS.Sync in host
// (TestSyncOnlyThroughSyncBegin).
func scopeSync(fs *disk.FS, in *disk.Inode) disk.Errno {
	_, e := fs.Sync(in)
	return e
}

// quietly runs f on fs with no injected fault: the fault probabilities are
// zero (no EIO, no ENOSPC, no lost fsync, so nothing is drawn from the
// disk's stream) and the arm hook is detached (the calls are not op faults'
// ops), then both are restored. The scope's own calls (crash_arm's fsync,
// the graft) are the host's, not the guest's: they take no fault. A
// persistent fault state (full, read-only, shut down) still refuses them.
func quietly(fs *disk.FS, f func()) {
	m0, h := fs.Mode(), fs.Hook
	q := m0
	q.EIOProb, q.ENOSPCProb, q.LostFsyncProb = 0, 0, 0
	fs.SetMode(q)
	fs.Hook = nil
	defer func() {
		fs.Hook = h
		fs.SetMode(m0)
	}()
	f()
}

// graft replaces the directory dir of live with img's directory dir, durably,
// through the disk model's own calls (unlink, rmdir, mkdir, create, write,
// fsync), quietly: every live entry under dir is removed, every directory
// and file of the image under dir is created with the image's bytes, each
// file is fsynced, then dir is fsynced, which commits the journal (the
// removals and the creates). dir itself stays the same inode, so a
// descriptor of it stays valid; descriptors of files under it point at
// unlinked inodes afterwards. An image without dir grafts an empty
// directory. It returns the files and bytes grafted, or the first error
// (the directory may then be part-grafted; crash_end reports it).
func graft(live, img *disk.FS, dir string) (files int, bytes int64, e disk.Errno) {
	ld, e := live.Lookup(live.Root(), dir)
	if e == disk.OK && !ld.Dir {
		e = disk.ENOTDIR
	}
	if e != disk.OK {
		return 0, 0, e
	}
	quietly(live, func() {
		if e = clearDir(live, ld); e != disk.OK {
			return
		}
		if id, ie := img.Lookup(img.Root(), dir); ie == disk.OK && id.Dir {
			if files, bytes, e = copyDir(img, id, live, ld); e != disk.OK {
				return
			}
		}
		e = scopeSync(live, ld)
	})
	return files, bytes, e
}

// clearDir removes every entry under d, depth first.
func clearDir(fs *disk.FS, d *disk.Inode) disk.Errno {
	for _, ent := range fs.List(d) {
		in, e := fs.Lookup(d, ent.Name)
		if e != disk.OK {
			return e
		}
		if in.Dir {
			if e := clearDir(fs, in); e != disk.OK {
				return e
			}
			e = fs.Rmdir(d, ent.Name)
		} else {
			e = fs.Unlink(d, ent.Name)
		}
		if e != disk.OK {
			return e
		}
	}
	return disk.OK
}

// copyDir creates src's entries under dst on fs, each file with src's bytes
// and fsynced, each directory recursively.
func copyDir(src *disk.FS, sd *disk.Inode, fs *disk.FS, dd *disk.Inode) (files int, bytes int64, e disk.Errno) {
	for _, ent := range src.List(sd) {
		si, e := src.Lookup(sd, ent.Name)
		if e != disk.OK {
			return files, bytes, e
		}
		if si.Dir {
			if e := fs.Mkdir(dd, ent.Name); e != disk.OK {
				return files, bytes, e
			}
			di, e := fs.Lookup(dd, ent.Name)
			if e != disk.OK {
				return files, bytes, e
			}
			f, b, e := copyDir(src, si, fs, di)
			files, bytes = files+f, bytes+b
			if e != disk.OK {
				return files, bytes, e
			}
			continue
		}
		di, e := fs.Open(dd, ent.Name, disk.OpenFlags{Create: true, Excl: true, Write: true})
		if e != disk.OK {
			return files, bytes, e
		}
		data := src.Peek(si)
		if len(data) > 0 {
			if _, e := fs.WriteAt(di, data, 0); e != disk.OK {
				return files, bytes, e
			}
		}
		if e := scopeSync(fs, di); e != disk.OK {
			return files, bytes, e
		}
		files, bytes = files+1, bytes+int64(len(data))
	}
	return files, bytes, disk.OK
}

// crashSnapshotErr refuses a snapshot once the run has opened a crash scope:
// the clone does not copy the scope's streams, held image or counters.
func (s *Sim) crashSnapshotErr() error {
	if s.crash != nil {
		return fmt.Errorf("snapshot: %s opened a crash scope (mangosim.crash_arm)", s.crash.node.root().name)
	}
	return nil
}

// crashCalls is every disk call's row for the crash scope: true when a
// successful call changes the disk model and so is a candidate
// (crashCandidate is called at its success), false when it reads, fails
// by design (path_link: no hard links), or changes nothing the model
// keeps. Every name in diskCalls has a row (TestCrashCandidateOps), and
// fd_write, path_symlink, the mmap calls and the time setters too. fd_write
// is a candidate only on a file (a pipe or stdout write is not a disk
// call); path_open only when it creates or truncates; munmap only of a
// writable mapping.
var crashCalls = map[string]bool{
	"path_open": true, "path_create_directory": true, "path_remove_directory": true, "path_unlink_file": true,
	"path_rename": true, "path_symlink": true, "fd_write": true, "fd_pwrite": true, "fd_sync": true, "fd_datasync": true,
	"fd_filestat_set_size": true, "fd_allocate": true, "msync": true, "munmap": true,

	"path_filestat_get": false, "fd_readdir": false, "fd_seek": false, "fd_tell": false, "fd_pread": false,
	"fd_read": false, "path_link": false, "path_filestat_set_times": false, "fd_filestat_set_times": false,
	"mmap": false, "flock": false, "fcntl_lock": false,
}
