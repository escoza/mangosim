package host

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/fastpath"
)

// simCloneShared names every Sim field (and, through cfg, every Config
// field) that `*c = *s` copies by reference rather than by value, with the
// one-line reason the copy is safe. Every other field must be a value kind
// (cloneValueSafe), so a new pointer, slice, map, chan, func or interface
// field added without a matching fix in Sim.clone fails the test naming it.
var simCloneShared = map[string]string{
	// Fields Sim.clone re-copies or rebuilds (host/snapshot.go).
	"evq":             "rebuilt by cloner: each event re-created, endpoints and listener re-pointed",
	"nodes":           "rebuilt by cloner (k.node)",
	"byName":          "rebuilt by cloner (k.node)",
	"lis":             "rebuilt by cloner (k.listener)",
	"udps":            "rebuilt by cloner (k.udp)",
	"udpLast":         "rebuilt by cloner",
	"trace":           "re-copied in clone (bytesBufferCopy)",
	"schedRng":        "rebuilt by cloner (k.rng over a copied PCG)",
	"netRng":          "rebuilt by cloner (k.rng)",
	"planRng":         "rebuilt by cloner (k.rng)",
	"legacyPlanRng":   "rebuilt by cloner (k.rng)",
	"netDropRng":      "rebuilt by cloner (k.rng)",
	"netLossRng":      "rebuilt by cloner (k.rng)",
	"netResetRng":     "rebuilt by cloner (k.rng)",
	"udpLossRng":      "rebuilt by cloner (k.rng)",
	"udpReorderRng":   "rebuilt by cloner (k.rng)",
	"udpDupRng":       "rebuilt by cloner (k.rng)",
	"schedChaosRng":   "rebuilt by cloner (k.rng)",
	"yieldRng":        "rebuilt by cloner (k.rng)",
	"clk.clockRng":    "rebuilt by cloner (k.rng)",
	"parts":           "re-copied in clone, each p.Side re-copied",
	"disks":           "rebuilt by cloner (k.disk: deep disk.FS clone)",
	"diskFaults":      "re-copied in clone",
	"clk.monoOff":     "re-copied in clone",
	"clk.realOff":     "re-copied in clone",
	"clk.compSkew":    "re-copied in clone",
	"dfw.slowEnd":     "re-copied in clone",
	"dfw.slowIOEnd":   "re-copied in clone",
	"dfw.dfOpen":      "re-copied in clone",
	"dfw.dfIno":       "re-copied in clone",
	"dfw.dfPath":      "re-copied in clone",
	"pcg":             "rebuilt by cloner (k.rng registers every copied PCG)",
	"br.capture":      "nilled in clone: only TakeSnapshot's own run arms it",
	"wch.wd":          "nilled in clone: a fork arms its own (Config.Watchdog)",
	"wch.sw":          "re-copied in clone, each sample's node re-pointed (k.node): a fork reporting the inherited window names its own nodes",
	"rt":              "nilled in clone: run re-arms it from the runtime pool",
	"mod":             "nilled in clone: run re-arms it from the runtime pool",
	"procs.childMods": "nilled in clone: each run compiles its own children",
	"sup.supervised":  "re-copied in clone: a fork's restarts count only in it",
	"sup.supBegin":    "re-copied in clone: a fork's supervisor window opens only in it",
	"mem.memCapHit":   "re-copied in clone",
	"setupHolds":      "re-copied in clone: a release edits the open holds in place",
	"cleanupHolds":    "re-copied in clone: a release edits the open holds in place",

	// Fields clone leaves shared on purpose, or that cannot be set at a
	// branch point. Keep the reason true or fix clone instead.
	"info":        "shared on purpose: immutable compiled-module facts; run re-sets it from the pool entry",
	"comp":        "shared on purpose: the compile cache; run re-sets it from Config.compiler()",
	"ctx":         "re-set by run (preempt, watchdog) from Config.Ctx; bgCtx, an immutable global, otherwise",
	"done":        "re-set by run (preempt) from Config.Ctx.Done(); nil when the run cannot be stopped",
	"unsup":       "shared on purpose: immutable record of the source run's one unsupported call",
	"arm":         "nil by construction: armInit refuses Config.Arm with a Branch",
	"crash":       "nil by construction: crashSnapshotErr refuses a snapshot once the run opened a crash scope",
	"live":        "nil by construction: checkLiveness refuses the liveness phase with a Branch",
	"netSched":    "nil by construction: checkNetSched refuses Config.NetSched with a Branch",
	"procs.procs": "empty by construction: procSnapshotErr refuses a snapshot with children or pipes",
	"wk":          "rebuilt by run when Config.Wakes is set; the detached source keeps its own",
	"fp.sha":      "reset in clone: forks hash concurrently, so each gets a fresh lazily allocated digest",
	"sup.sup":     "shared on purpose: immutable resolved policy (Delay, Max, Interval)",

	// Config fields reached through cfg; clone re-copies the six fault
	// lists and Net.Partitions because applyFaults and applyBranch append
	// to them, and forkSim replaces Prof before the fork runs.
	"cfg.RunSpec.Args":           "shared on purpose: read-only argv builder, read when a node spawns",
	"cfg.RunSpec.Net.Partitions": "re-copied in clone",
	"cfg.RunSpec.Kills":          "re-copied in clone",
	"cfg.RunSpec.Pauses":         "re-copied in clone",
	"cfg.RunSpec.ClockSteps":     "re-copied in clone",
	"cfg.RunSpec.SlowDisks":      "re-copied in clone",
	"cfg.RunSpec.SlowIOs":        "re-copied in clone",
	"cfg.RunSpec.DiskFaults":     "re-copied in clone",
	"cfg.RunSpec.DiskPicks":      "shared on purpose: read-only picks, applied to disks on fresh runs only",
	"cfg.RunSpec.Plan":           "shared on purpose: read-only plan; a run appends only to its own fault lists",
	"cfg.RunSpec.Liveness":       "nil by construction: checkLiveness refuses it with a Branch",
	"cfg.RunSpec.Supervisor":     "shared on purpose: immutable spec",
	"cfg.Harness.Prof":           "replaced by forkSim before the fork runs",
	"cfg.Harness.GuestProf":      "shared on purpose: never wired on the fork path (snapshot runs are Fast)",
	"cfg.Harness.Wakes":          "shared on purpose: mutex-protected aggregate over many runs",
	"cfg.Harness.Ctx":            "shared on purpose: read-only context; run re-derives ctx and done from it",
	"cfg.RunSpec.Branch":         "shared on purpose: read-only branch point (At, Seed, Keep)",
	"cfg.RunSpec.Env":            "shared on purpose: read-only guest environment, read at instantiate",
	"cfg.RunSpec.Files":          "shared on purpose: read-only preload list, read by fresh runs only",
	"cfg.RunSpec.Arm":            "nil by construction: armInit refuses Config.Arm with a Branch",
	"cfg.Harness.Compiler":       "shared on purpose: the compile cache and pool; run re-derives comp from it",
	"cfg.Harness.watchdogCPU":    "shared on purpose: injected clock, read-only",
	"cfg.Harness.leakHook":       "shared on purpose: in-package test hook, read-only",
	"cfg.Harness.DiskTap":        "nil by construction: checkForkAdjust refuses Config.DiskTap with a Branch, so a snapshot's source run holds none",
}

// cloneValueSafe reports whether copying a value of t by assignment shares no
// mutable state: no pointer, slice, map, chan, func or interface anywhere in
// it, structs and arrays checked recursively. time.Time is safe: its only
// pointer, loc, is nil or an immutable global Location.
func cloneValueSafe(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Ptr, reflect.Slice, reflect.Map, reflect.Chan, reflect.Func,
		reflect.Interface, reflect.UnsafePointer:
		return false
	case reflect.Array:
		return cloneValueSafe(t.Elem())
	case reflect.Struct:
		if t == timeType {
			return true
		}
		for i := 0; i < t.NumField(); i++ {
			if !cloneValueSafe(t.Field(i).Type) {
				return false
			}
		}
	}
	return true
}

var timeType = reflect.TypeOf(time.Time{})

// TestSimCloneFieldCoverage walks every field of Sim (descending into value
// structs, Config included, so the cfg.* entries below cover it too) and
// fails naming any field that the struct copy in Sim.clone would alias.
func TestSimCloneFieldCoverage(t *testing.T) {
	used := map[string]bool{}
	var walk func(typ reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := f.Name
			if path != "" {
				name = path + "." + f.Name
			}
			if _, ok := simCloneShared[name]; ok {
				used[name] = true
				continue
			}
			if cloneValueSafe(f.Type) {
				continue
			}
			if f.Type.Kind() == reflect.Struct {
				walk(f.Type, name) // value struct: check its fields instead
				continue
			}
			t.Errorf("Sim.%s (%s) is copied by reference by the `*c = *s` in Sim.clone: "+
				"fix it in clone, or name it in simCloneShared with a reason", name, f.Type)
		}
	}
	walk(reflect.TypeOf(Sim{}), "")
	for name := range simCloneShared {
		if !used[name] {
			t.Errorf("simCloneShared lists %q, which is not a field of Sim or of a value struct in it; remove the stale entry", name)
		}
	}
}

// TestSimCloneResetsSHA pins the clone fix behind the "sha" entry above: the
// struct copy would share fastpath.SHA256's lazily allocated digest (equal
// structs mean the same digest object), and RunFork runs forks of one
// snapshot from concurrent goroutines, so two forks hashing at once race.
func TestSimCloneResetsSHA(t *testing.T) {
	s := &Sim{}
	var h [8]uint32
	ones := make([]byte, 64)
	for i := range ones {
		ones[i] = 1
	}
	s.fp.sha.Block(&h, ones) // allocate the digest: s.fp.sha must not be the zero value now
	if s.fp.sha == (fastpath.SHA256{}) {
		t.Fatal("precondition: one Block call must have allocated the digest")
	}
	c := s.clone()
	if c.fp.sha == s.fp.sha {
		t.Fatalf("Sim.clone copies the source's sha256 digest by reference: forks of one snapshot hash concurrently (RunFork), so concurrent Block calls race inside one digest")
	}
	before := s.fp.sha
	var hc [8]uint32
	c.fp.sha.Block(&hc, ones)
	if s.fp.sha != before {
		t.Fatalf("hashing in the fork rewrote the source's sha256 state")
	}
	var h2 [8]uint32
	s.fp.sha.Block(&h2, ones)
	if h2 != h {
		t.Fatalf("the source hashes differently after the fork hashed: got %v want %v", h2, h)
	}
}

// ---- the claims executed ----

// cloneClaim is the check a simCloneShared reason implies for a real clone,
// read off the reason's own words. Every entry of the map must carry one of
// these; one that does not fails TestSimCloneDeepCopiesClaimedFields, so a
// reason that claims nothing cannot sneak into the map.
type cloneClaim int

const (
	claimRecopied   cloneClaim = iota + 1 // "re-copied in clone" / "rebuilt by cloner"
	claimNilled                           // "nilled in clone" / "reset in clone"
	claimNilByBuild                       // "nil by construction"
	// claimShared passes trivially when both sides are nil: nothing is
	// shared, which is what the claim promises. Fine for "shared".
	claimShared       // "shared on purpose" / "re-set by run" / "replaced by forkSim" / "rebuilt by run"
	claimEmptyByBuild // "empty by construction"
)

// claimOf maps a reason to its check. The prefixes are the map's own
// vocabulary; a new reason word that names no check maps to 0 and the test
// fails on it.
func claimOf(reason string) cloneClaim {
	switch {
	case strings.HasPrefix(reason, "re-copied in clone"),
		strings.HasPrefix(reason, "rebuilt by cloner"):
		return claimRecopied
	case strings.HasPrefix(reason, "nilled in clone"),
		strings.HasPrefix(reason, "reset in clone"):
		return claimNilled
	case strings.HasPrefix(reason, "nil by construction"):
		return claimNilByBuild
	case strings.HasPrefix(reason, "shared on purpose"),
		strings.HasPrefix(reason, "re-set by run"),
		strings.HasPrefix(reason, "replaced by forkSim"),
		strings.HasPrefix(reason, "rebuilt by run"):
		return claimShared
	case strings.HasPrefix(reason, "empty by construction"):
		return claimEmptyByBuild
	}
	return 0
}

// TestSimCloneClaimOfTable pins the classifier fail-closed: one row per
// prefix it matches, with and without the trailing text the map's reasons
// carry, plus the reasons that must map to 0 — no prefix at all, an empty
// reason, a word of the vocabulary alone, a prefix of a valid phrase, a
// leading space. 0 sends every caller to t.Errorf, so the unknown row is
// what kills a fail-open edit of claimOf (returning a claim instead of 0):
// every reason in today's map matches a prefix, so only this row can see the
// branch the map never reaches.
func TestSimCloneClaimOfTable(t *testing.T) {
	rows := []struct {
		reason string
		want   cloneClaim
	}{
		// one row per prefix, bare and with trailing text
		{"re-copied in clone", claimRecopied},
		{"re-copied in clone (bytesBufferCopy)", claimRecopied},
		{"rebuilt by cloner", claimRecopied},
		{"rebuilt by cloner (k.node)", claimRecopied},
		{"nilled in clone", claimNilled},
		{"nilled in clone: only TakeSnapshot's own run arms it", claimNilled},
		{"reset in clone", claimNilled},
		{"reset in clone: forks hash concurrently, so each gets a fresh lazily allocated digest", claimNilled},
		{"nil by construction", claimNilByBuild},
		{"nil by construction: armInit refuses Config.Arm with a Branch", claimNilByBuild},
		{"shared on purpose", claimShared},
		{"shared on purpose: immutable compiled-module facts", claimShared},
		{"re-set by run", claimShared},
		{"re-set by run (preempt, watchdog) from Config.Ctx", claimShared},
		{"replaced by forkSim", claimShared},
		{"replaced by forkSim before the fork runs", claimShared},
		{"rebuilt by run", claimShared},
		{"rebuilt by run when Config.Wakes is set; the detached source keeps its own", claimShared},
		{"empty by construction", claimEmptyByBuild},
		{"empty by construction: procSnapshotErr refuses a snapshot with children or pipes", claimEmptyByBuild},
		// fail closed
		{"", 0},                     // empty reason
		{"deep-fried in clone", 0},  // unknown reason
		{"re-copied", 0},            // a vocabulary word alone matches no prefix
		{"nilled", 0},               //
		{"reset", 0},                //
		{"shared", 0},               //
		{"rebuilt", 0},              //
		{"re-copied-in-clone", 0},   // the words fused: a different string
		{" re-copied in clone", 0},  // a leading space is not the prefix
		{"re-copied in clo", 0},     // a prefix of a valid phrase is not the phrase
		{"nilled in clon", 0},       //
		{"nil by constructio", 0},   //
		{"empty by constructio", 0}, //
		{"rebuilt by clone", 0},     //
		{"re-set by ru", 0},         //
		{"replaced by forkSi", 0},   //
		{"RE-COPIED IN CLONE", 0},   // the prefixes are case-sensitive
	}
	for _, r := range rows {
		if got := claimOf(r.reason); got != r.want {
			t.Errorf("claimOf(%q) = %d, want %d", r.reason, got, r.want)
		}
	}
	// and every reason the map actually carries must classify: a new reason
	// word forces both a claimOf prefix and a row here
	for key, reason := range simCloneShared {
		if claimOf(reason) == 0 {
			t.Errorf("simCloneShared[%q]: reason %q matches no claimOf prefix; add the prefix and a row to TestSimCloneClaimOfTable", key, reason)
		}
	}
}

// claimField resolves a simCloneShared key ("dfw.slowEnd", "cfg.RunSpec.Net.Partitions")
// against v, a Sim struct value, descending the value structs the dotted
// path names. Every key resolves: TestSimCloneFieldCoverage walks the same
// paths against the declaration.
func claimField(t *testing.T, v reflect.Value, key string) reflect.Value {
	t.Helper()
	cur := v
	for _, name := range strings.Split(key, ".") {
		f := cur.FieldByName(name)
		if !f.IsValid() {
			t.Fatalf("simCloneShared key %q names no field of %s", key, cur.Type())
		}
		cur = f
	}
	return cur
}

// claimEmpty is the emptiness a claim names: a nil or zero-length reference
// kind, or the zero value of anything else.
func claimEmpty(v reflect.Value) bool {
	if v.Kind() == reflect.Slice || v.Kind() == reflect.Map {
		return v.Len() == 0
	}
	return v.IsZero()
}

// claimAliased reports whether a and b are the one object: the same pointer,
// map, channel, function code, slice backing store or interface value. It
// reads through unexported fields, so it never calls Interface().
func claimAliased(a, b reflect.Value) bool {
	if a.Kind() == reflect.Interface {
		if a.IsNil() || b.IsNil() {
			return a.IsNil() && b.IsNil()
		}
		ae, be := a.Elem(), b.Elem()
		if ae.Type() != be.Type() {
			return false
		}
		switch ae.Kind() {
		case reflect.Ptr, reflect.Chan, reflect.Func, reflect.Map,
			reflect.Slice, reflect.UnsafePointer:
			return ae.Pointer() == be.Pointer()
		}
		if !ae.Type().Comparable() {
			return false
		}
		return ae.Equal(be)
	}
	switch a.Kind() {
	case reflect.Ptr, reflect.Chan, reflect.Func, reflect.Map,
		reflect.Slice, reflect.UnsafePointer:
		return a.Pointer() == b.Pointer()
	}
	return false // value kinds share nothing an assignment copies
}

// TestSimCloneDeepCopiesClaimedFields executes the claims of simCloneShared
// on a real clone: it runs guests to a branch point with the same setup
// TakeSnapshot uses, keeps the source Sim the capture hook runs on, and
// checks every claim against the clone the snapshot's clone() built of that
// source:
//
//   - "re-copied in clone" / "rebuilt by cloner": the clone's field must not
//     alias the source's, some leg's source must hold the field non-empty
//     (a copy never exercised guards nothing), and the deep walk
//     (checkDisjoint) must find no object — pointer, slice backing array,
//     map, channel or interface value, at any depth — reachable from both
//     the source's field and the clone's, except at the positions
//     cloneSharedOK allows, each with its reason. A position is a field
//     path of the key's type graph (refGraph): "nodes[*].fds[*].ep.rbuf"
//     is the rbuf of every endpoint the nodes key reaches, whatever route
//     the walk took to it. The walk itself fails closed: a chan, func,
//     unsafe pointer or uintptr it meets needs a walkAllow entry with its
//     reason (a func entry names the check that pins its binding), and
//     every other unhandled kind fails outright (TestSimCloneWalkFailsClosed).
//     And the coverage holds at depth, position by position: every
//     pointer, map or slice position of the key's type graph whose
//     container some leg's walk reached must have been seen non-empty in
//     some leg's source, or be listed in deepUnseen (by path) with its
//     reason; an entry that is
//     seen, names no position, or is never needed fails as stale;
//   - "nilled in clone" / "reset in clone": the clone's field is the zero
//     value of its type, and some leg's source must hold the field
//     non-zero, so the zero check is not vacuous (nilledExempt names the
//     keys pinned elsewhere instead);
//   - "nil by construction": the source run's field is nil;
//   - the shared word group: the clone's field IS the source's;
//   - "empty by construction": the source run's field is empty;
//   - pcg, beyond the walk: every *rand.Rand the clone draws from must be a
//     key of the clone's pcg (checkPCGRegistered);
//   - identity, across every re-copied key at once (checkIdentity): one
//     source object is one clone object and two are two, so a dropped memo
//     (byName and nodes holding two copies of one node, two fds of one open
//     file holding two offsets) fails; the disk leg dups an fd for it.
//
// The checks run inside the capture hook, before the run's teardown frees
// the source's listeners; a leg's snapshot failure fails the leg, and the
// claims its branch point never checked surface as coverage errors below.
// Five guests are needed because no one guest leaves every list non-empty:
// the kv guest the package builds in TestMain opens neither UDP sockets nor
// files, so udpprobe covers the UDP maps and a listener, probeguest's disk
// log makes the injected-fault list real, memhog's past-the-cap allocation
// is the memory-cap hit list, exectest's diskwasm child (compiled from the
// disk, then reaped) is what childMods holds at a branch point, and
// netrealism's closeunread leaves unread TCP bytes after a partial read.
func TestSimCloneDeepCopiesClaimedFields(t *testing.T) {
	skipNoThreadClock(t)
	var netOnce, diskOnce sync.Once
	var netW, diskW []byte
	netProbe := func(t *testing.T) []byte {
		netOnce.Do(func() { netW = buildWasm(t, "../simnet/udpprobe") })
		return netW
	}
	diskProbe := func(t *testing.T) []byte {
		diskOnce.Do(func() { diskW = buildWasm(t, "../disk/probeguest") })
		return diskW
	}
	legs := []struct {
		name     string
		at       time.Duration // the branch point, mid-workload for that guest
		wasm     func(*testing.T) []byte
		tune     func(*Config, []byte)  // the guest's bytes, for a config that embeds them
		atBranch func(*testing.T, *Sim) // runs on the source at the branch point, before the snapshot; nil = none
	}{
		{"net", 500 * time.Millisecond, netProbe, func(c *Config, _ []byte) {
			c.Args = func(id int) []string {
				return []string{"-id", fmt.Sprint(id), "-case", "semantics"}
			}
		}, nil},
		// netsyn: the same guest on a uniform 200ms link. The client sleeps
		// 100ms, then writes two datagrams and dials TCP, so at the 200ms
		// branch point its two queued datagram events and its SYN event are
		// still in flight: the SYN is an event with its endpoints (a, b) and
		// its listener (l) set, which no other leg's branch point holds (on
		// the default 1-10ms link the whole exchange is over by ~110ms, so
		// the walk never saw a *endpoint or *listener under evq). The draw
		// jitter (SlowProb, DropProb) is off: a dropped SYN would retransmit
		// after the RTO and a slowed one would arrive late — both would keep
		// the event in flight, but the fixture stays deterministic without
		// them.
		{"netsyn", 200 * time.Millisecond, netProbe, func(c *Config, _ []byte) {
			c.Args = func(id int) []string {
				return []string{"-id", fmt.Sprint(id), "-case", "semantics"}
			}
			c.Net.MinLat, c.Net.MaxLat = 200*time.Millisecond, 200*time.Millisecond
			c.Net.SlowProb, c.Net.DropProb = 0, 0
		}, nil},
		{"disk", time.Second, diskProbe, func(c *Config, _ []byte) {
			// node 0's first fault-eligible disk op returns EIO: the guest
			// dies on it, and the injected fault is listed before it goes.
			c.DiskPicks = []DiskPick{{Node: 0, Op: 0, Errno: disk.EIO}}
		}, dupFileAtBranch},
		{"memcap", time.Second, memhogWasm, func(c *Config, _ []byte) {
			c.MemPages = MiBToPages(48)
			c.Args = func(id int) []string {
				touch := "8" // with the runtime floor: under the cap, stays
				if id == 0 {
					touch = "64" // past the cap: dies out of memory (memCapHit)
				}
				return []string{"-id", fmt.Sprint(id), "-touch", touch, "-code", "-1"}
			}
		}, nil},
		// diskwasm: a child compiled from the node's disk and reaped before
		// the branch point, so the source's childMods holds the child
		// module while procs is empty (procSnapshotErr refuses a snapshot
		// with a live child) — the exact shape the nilled-in-clone claim on
		// childMods is about.
		{"exec", 3 * time.Second, execWasm, func(c *Config, wasm []byte) {
			c.Argv0 = SelfExe
			c.Env = []string{"PATH=/bin"}
			c.Files = []File{{Path: "bin", Dir: true}, {Path: "bin/tool.wasm", Data: wasm}}
			c.Args = func(int) []string { return []string{"diskwasm"} }
		}, openHoldAtBranch},
		// tcpunread: netrealism's closeunread on two nodes (the config
		// TestCloseLinuxDeterministic forks at 350ms). n0 writes "A", then "B"
		// 100ms later; n1 reads one byte and sleeps 300ms. At the 350ms
		// branch point n1's endpoint holds "B" unread in the array "A" was
		// delivered into (wasi.go re-slices rbuf past the byte read, so the
		// slice has spare capacity and a delivery appends in place: a fork
		// sharing it would write into the source's unread bytes).
		// tcpUnreadAtBranch pins that shape and buffers a partial stdout
		// line on n1 (outBuf).
		{"tcpunread", 350 * time.Millisecond, netrealismWasm, func(c *Config, _ []byte) {
			b, wd := c.Branch, c.Watchdog
			*c = nrCfg(1, "closeunread", nrNet(CloseLinux))
			c.Fast, c.Branch, c.Watchdog = true, b, wd
		}, tcpUnreadAtBranch},
	}
	cov := newCloneCov(t)
	for _, leg := range legs {
		t.Run(leg.name, func(t *testing.T) {
			runCloneClaimLeg(t, leg.name, leg.at, leg.wasm(t), cloneCoverCfg(leg.at), leg.tune, leg.atBranch, cov)
		})
	}
	for _, key := range sortedKeys(simCloneShared) {
		reason := simCloneShared[key]
		switch claimOf(reason) {
		case claimRecopied:
			if !cov.covered[key] {
				t.Errorf("simCloneShared[%q] (%s): the field is empty in the source of every run of TestSimCloneDeepCopiesClaimedFields, so no run exercises the copy the reason claims; cover it in a leg's config", key, reason)
			}
		case claimNilled:
			if cov.held[key] || nilledExempt[key] != "" {
				continue
			}
			t.Errorf("simCloneShared[%q] (%s): the field is the zero value in the source of every run of TestSimCloneDeepCopiesClaimedFields, so the nilled-in-clone check passes vacuously; cover it in a leg's config, or exempt it in nilledExempt naming the check that pins the reset", key, reason)
		}
	}
	cov.checkDepth(t)
	cov.checkSharedOKUsed(t)
	// and every walkAllow entry must have been reached: an entry the walk
	// never matches guards nothing and hides its kind for nothing
	for _, key := range sortedKeys(walkAllow) {
		if !cov.walkUsed[key] {
			t.Errorf("walkAllow[%q] (%s): no leg's walk reached that field, so the entry guards nothing; remove the stale entry or cover it in a leg's config", key, walkAllow[key])
		}
	}
	checkRuntimeHeld(t, cov.runtimeHeld)
	if cov.dupFD == "" {
		t.Errorf("no leg's source holds two fds on one open file at its branch point, so the identity check on cloner.node's files memo passes vacuously; the disk leg's dupFileAtBranch must make one")
	}
	checkIdSplitUsed(t, cov.idSplitUsed)
}

// checkIdSplitUsed fails on an idSplitOK entry no leg's identity walk
// matched: an allowance that matches nothing guards nothing.
func checkIdSplitUsed(t testing.TB, used map[string]bool) {
	t.Helper()
	for _, key := range sortedKeys(idSplitOK) {
		if !used[key] {
			t.Errorf("idSplitOK[%q] (%s): no leg's clone splits a source object there, so the allowance guards nothing; remove it", key, idSplitOK[key])
		}
	}
}

// tcpUnreadAtBranch is the tcpunread leg's branch-point hook. It fails the
// leg unless some endpoint holds unread bytes with spare capacity (the
// partial-read shape the leg is for), and then writes a partial stdout line
// on n1 through the guest's own fd_write handler (Sim.write, fd 1): no
// in-repo guest parks in poll_oneoff with a line half written, and outBuf is
// where writeOut keeps the bytes until the newline.
func tcpUnreadAtBranch(t *testing.T, s *Sim) {
	t.Helper()
	spare := false
	for _, n := range s.nodes {
		if n == nil {
			continue
		}
		for _, e := range n.fds {
			if e.ep != nil && len(e.ep.rbuf) > 0 && cap(e.ep.rbuf) > len(e.ep.rbuf) {
				spare = true
			}
		}
	}
	if !spare {
		t.Errorf("tcpunread leg: precondition: no endpoint holds unread bytes with spare capacity at the branch point; retune the fixture")
	}
	if len(s.nodes) < 2 || s.nodes[1] == nil || len(s.nodes[1].outBuf) != 0 {
		t.Errorf("tcpunread leg: precondition: n1 must be live with an empty outBuf at the branch point")
		return
	}
	if _, errno := s.write(s.nodes[1], 1, [][]byte{[]byte("partial line, no newline yet")}); errno != 0 || len(s.nodes[1].outBuf) == 0 {
		t.Errorf("tcpunread leg: the partial stdout write left outBuf empty (errno %d)", errno)
	}
}

// openHoldAtBranch is the exec leg's branch-point hook: it opens a
// crashtest.Setup hold and a TempDir-cleanup hold through the guests' own
// host calls (Sim.setupHold, Sim.cleanupHold), so the source holds a
// non-empty setupHolds and cleanupHolds and the clone must re-copy both. No
// in-repo guest of these legs calls Setup or t.TempDir.
func openHoldAtBranch(t *testing.T, s *Sim) {
	t.Helper()
	s.setupHold(context.Background(), nil, []uint64{0})
	if len(s.setupHolds) != 1 {
		t.Errorf("exec leg: precondition: %d open setup holds at the branch point, want 1", len(s.setupHolds))
	}
	s.cleanupHold(context.Background(), nil, []uint64{0})
	if len(s.cleanupHolds) != 1 {
		t.Errorf("exec leg: precondition: %d open cleanup holds at the branch point, want 1", len(s.cleanupHolds))
	}
}

// dupFileAtBranch is the disk leg's branch-point hook: it gives the first
// live node a second fd on one of its open file descriptions, so the clone
// must keep the two fds on one copy (cloner.node's files memo). No host
// call makes such a pair today (there is no fd dup; a spawn shares fd
// entries only with a live child, which procSnapshotErr refuses), so the
// pair is put there by hand through the node's own allocator.
func dupFileAtBranch(t *testing.T, s *Sim) {
	t.Helper()
	for _, n := range s.nodes {
		if n == nil || len(n.fds) == 0 {
			continue
		}
		fds := make([]int32, 0, len(n.fds))
		for fd, e := range n.fds {
			if e.f != nil {
				fds = append(fds, fd)
			}
		}
		if len(fds) == 0 {
			continue
		}
		sort.Slice(fds, func(a, b int) bool { return fds[a] < fds[b] })
		f := n.fds[fds[0]].f
		if d := n.alloc(&fdEntry{f: f}); n.fds[d].f != f {
			t.Errorf("disk leg: precondition: the dup'd fd %d does not hold fd %d's open file", d, fds[0])
		}
		return
	}
	t.Errorf("disk leg: precondition: no node holds an open file at the branch point; retune the fixture")
}

// sortedKeys is m's keys in order, for deterministic error output.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// cloneCoverCfg is the config every leg starts from: the knobs that make
// the lists Sim.clone re-copies non-empty at a branch point. The config
// fault lists are set outright (the clone's cfg re-copies read them);
// SlowDisks, SlowIOs and DiskFaults fire before any leg's branch point
// (slowEnd, slowIOEnd, dfOpen, dfIno, dfPath); ClockCharge arms clockRng;
// a Supervisor with an Interval allocates supervised and supBegin;
// Net.Partitions lands in parts; and the kills, pauses and clock steps
// past the branch point keep evq pending without disturbing the guests
// before the snapshot. The seeded draws are kept off the kill and
// power kinds (the FaultMix below), so no drawn fault can take down the
// one node a leg's claim depends on; RandKills draws node ids 1..Servers-1,
// never 0, where the net leg's listener and UDP sockets live. Watchdog is
// armed (with the Ctx the leg runner sets) at a window no healthy step
// trips, so wd is non-nil in the source without a load-dependent verdict.
func cloneCoverCfg(branchAt time.Duration) Config {
	c := Config{
		RunSpec: RunSpec{
			Seed:        7,
			Nodes:       3,
			Servers:     3,
			StopAt:      10 * time.Second,
			Net:         DefaultNet(),
			TraceSched:  true,
			Branch:      &Branch{At: branchAt, Keep: true},
			Kills:       []Kill{{Node: 2, At: branchAt + 2*time.Second, RestartAt: branchAt + 3*time.Second}},
			Pauses:      []Pause{{Node: 2, At: branchAt + 2*time.Second, Dur: 100 * time.Millisecond}},
			ClockSteps:  []ClockStep{{Node: 2, At: branchAt + 2*time.Second, Mono: time.Millisecond, Real: time.Millisecond}},
			SlowDisks:   []SlowDisk{{Node: 0, At: 100 * time.Millisecond, Dur: 30 * time.Second, Factor: 2}},
			SlowIOs:     []SlowIO{{Node: 0, At: 120 * time.Millisecond, Dur: 30 * time.Second, Factor: 2}},
			DiskFaults:  []DiskFault{{Node: 0, Kind: FFSReadonly, At: 150 * time.Millisecond, Dur: 30 * time.Second}},
			ClockCharge: 100 * time.Microsecond,
			Supervisor:  &SupervisorSpec{Delay: Dur(5 * time.Second), Max: 4, Interval: Dur(time.Second)},
			RandKills:   1,
			RandFaults:  2,
			FaultMix:    FaultMix{Partition: 1, SlowDisk: 1},
		},
		Harness: Harness{
			Fast:     true,
			Watchdog: 30 * time.Second,
		},
	}
	c.Net.Partitions = []Partition{{From: 100 * time.Millisecond, To: 300 * time.Millisecond, Side: []int{2}}}
	return c
}

// cloneCov is what the legs of TestSimCloneDeepCopiesClaimedFields gather
// for the coverage rules checked after the last leg.
type cloneCov struct {
	graph       *refGraph         // the re-copied keys' type graph by field path
	covered     map[string]bool   // the recopied keys one leg held non-empty
	held        map[string]bool   // the nilled keys one leg's source held non-zero
	seen        map[string]string // the positions one leg's source walk found non-empty, and the first leg that did
	entered     map[string]string // the canonical struct paths one leg's source walk entered, and the first leg that did
	walkUsed    map[string]bool   // the walkAllow entries one leg's walk reached
	sharedUsed  map[string]bool   // the cloneSharedOK positions one leg's clone shared an object at
	runtimeHeld map[string]bool   // the legs whose source held a compiled module
	idSplitUsed map[string]bool   // the idSplitOK entries one leg's identity walk matched
	dupFD       string            // a leg whose source held two fds on one open file
}

func newCloneCov(t *testing.T) *cloneCov {
	t.Helper()
	var keys []string
	for _, key := range sortedKeys(simCloneShared) {
		if claimOf(simCloneShared[key]) == claimRecopied {
			keys = append(keys, key)
		}
	}
	return &cloneCov{graph: buildRefGraph(t, keys), covered: map[string]bool{}, held: map[string]bool{},
		seen: map[string]string{}, entered: map[string]string{},
		walkUsed: map[string]bool{}, sharedUsed: map[string]bool{}, runtimeHeld: map[string]bool{}, idSplitUsed: map[string]bool{}}
}

// gateOpen reports whether some leg's source walk reached what a position
// hangs off: the enclosing position, held non-empty, or the
// enclosing struct, entered. A position whose gate stays closed cannot be
// held by any leg until its container is, so the depth rule reports the
// container instead.
func (cov *cloneCov) gateOpen(gate string) bool {
	if gate == "" {
		return true
	}
	if s, ok := strings.CutPrefix(gate, "struct:"); ok {
		return cov.entered[s] != ""
	}
	return cov.seen[gate] != ""
}

// checkDepth is the depth rule, by field path: every position of the
// re-copied keys' type graph whose gate is open must have been seen
// non-empty in some leg's source, or be listed in deepUnseen with its
// reason. A listed position that some leg saw, an entry naming no position,
// and an entry no open-gated unseen position needed all fail as stale.
func (cov *cloneCov) checkDepth(t *testing.T) {
	t.Helper()
	pathExists, pathUsed, pathSeen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	g := cov.graph
	for _, path := range sortedKeys(g.pos) {
		p := g.pos[path]
		pathExists[path] = true
		pr, pl := deepUnseen[path]
		if leg := cov.seen[path]; leg != "" {
			if pl {
				pathSeen[path] = true
				t.Errorf("deepUnseen[%q] is seen non-empty in the %s leg's source; remove the stale entry (%s)", path, leg, pr)
			}
			continue
		}
		if p.gate == "" || !cov.gateOpen(p.gate) {
			continue // a key itself (the covered rule reports it), or a container never reached (reported at the container)
		}
		if pl {
			pathUsed[path] = true
			continue
		}
		t.Errorf("no leg's source holds %s (%s, field %s) non-empty though %s is reached, so no leg exercises the copy at that position; cover it in a leg's config, or list it in deepUnseen with the reason it cannot be held at a branch point", path, p.typ, p.fid, gateName(p.gate))
	}
	for _, path := range sortedKeys(deepUnseen) {
		switch {
		case !pathExists[path]:
			t.Errorf("deepUnseen[%q] names no position of any re-copied key's type graph; remove the stale entry (%s)", path, deepUnseen[path])
		case !pathUsed[path] && !pathSeen[path]:
			t.Errorf("deepUnseen[%q]: no leg reaches its container, so the entry guards nothing; remove it (%s)", path, deepUnseen[path])
		}
	}
}

// checkSharedOKUsed fails on a cloneSharedOK entry that names no position of
// any re-copied key's type graph, or that no leg's clone shared an object
// at: an allowance that matches nothing guards nothing.
func (cov *cloneCov) checkSharedOKUsed(t *testing.T) {
	t.Helper()
	for _, path := range sortedKeys(cloneSharedOK) {
		_, exists := cov.graph.pos[path]
		switch {
		case !exists:
			t.Errorf("cloneSharedOK[%q] names no position of any re-copied key's type graph; remove the stale entry (%s)", path, cloneSharedOK[path])
		case !cov.sharedUsed[path]:
			t.Errorf("cloneSharedOK[%q]: no leg's clone shares an object with its source there, so the allowance guards nothing; remove it (%s)", path, cloneSharedOK[path])
		}
	}
}

func gateName(gate string) string {
	if s, ok := strings.CutPrefix(gate, "struct:"); ok {
		return "its struct at " + s
	}
	if gate == "" {
		return "the key"
	}
	return gate
}

// runCloneClaimLeg runs one guest to a branch point exactly as TakeSnapshot
// does (the fresh Sim, its streams, the capture hook) and checks every
// simCloneShared claim on the clone the snapshot takes there. The source is
// the Sim the run hands the hook, not the local fresh value: the fast path
// resets a pooled Sim from it, and the host functions bind to that one.
func runCloneClaimLeg(t *testing.T, name string, branchAt time.Duration, wasm []byte, cfg Config, tune func(*Config, []byte), atBranch func(*testing.T, *Sim), cov *cloneCov) {
	t.Helper()
	if tune != nil {
		tune(&cfg, wasm)
	}
	// A wall deadline, so a livelocked leg fails fast instead of the package
	// timeout; it also arms the watchdog (the claim on wd needs it).
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg.Harness.Ctx = ctx
	if cfg.Nodes == 0 {
		cfg.Nodes = 3
	}
	if err := cfg.check(); err != nil {
		t.Fatalf("%s leg: fixture config: %v", name, err)
	}
	var snap *Snapshot
	var cerr error
	fresh := Sim{cfg: cfg, byName: map[string]*node{}, lis: map[string]*listener{}, udps: map[string]*udpSock{}, udpLast: map[[2]int]int64{}, ctx: bgCtx, wall0: time.Now(), prof: simProf{plast: time.Now()}, pcg: map[*rand.Rand]*rand.PCG{}}
	fresh.initStreams()
	fresh.initClockCharge()
	fresh.initClockPhase()
	fresh.br.capture = func(s *Sim) bool {
		if atBranch != nil {
			atBranch(t, s)
		}
		snap, cerr = s.snapshot()
		if cerr == nil {
			// now, before the run's teardown frees the source's listeners
			checkCloneClaims(t, name, s, snap.sim, cov)
		}
		return true
	}
	if _, err := fresh.run(loadModule(wasm), nil); err != nil {
		t.Fatalf("%s leg: run: %v", name, err)
	}
	if cerr != nil {
		t.Fatalf("%s leg: snapshot at %v: %v", name, branchAt, cerr)
	}
	if snap == nil {
		t.Fatalf("%s leg: %v: the guest never reaches the branch point at %v; retune the fixture", name, ErrNoBranchPoint, branchAt)
	}
}

// objKey is one object's identity in the deep walk: its type and its
// pointer (the element storage for a slice, the header for a map, chan or
// pointer).
type objKey struct {
	typ reflect.Type
	ptr uintptr
}

// cloneSharedOK lists the positions (refGraph field paths) at which an
// object may stay shared between the source's field and the clone's, each
// with the reason the sharing is safe. An object the deep walk finds on
// both sides fails the test unless every position either walk reached it at
// is listed here; an entry no leg's clone shares at fails as stale.
var cloneSharedOK = map[string]string{
	// cloner.udp copies the outer slice only ("datagrams are never
	// modified", udp.go): the queued payload bytes stay the source's.
	"nodes[*].fds[*].u.q[*]": "a queued datagram's bytes are read-only; cloner.udp copies only the outer slice",
	// The cloner copies the event struct (`ne := *e`), so ev.buf keeps the
	// queued segment's bytes. Nothing writes them in place once queued:
	// delivery appends them into the peer's rbuf (event.go).
	"evq[*].buf": "a queued segment's payload bytes are read-only; the cloner shares them with the event struct copy",
	// Sim.clone re-copies the Partition structs of cfg.RunSpec.Net.Partitions but
	// not their Side arrays. Only reads touch those Side arrays: the fork's
	// live partition state is c.parts, whose Side the cloner re-copies, and
	// a fork appends whole new Partitions to its own cfg.RunSpec.Net.Partitions.
	"cfg.RunSpec.Net.Partitions[*].Side": "the Side arrays of the config's partition list are read-only after applyFaults; the live list is parts, whose Side the cloner re-copies",
	// A reaped child's proc record is the one thing `*c = *n` copies by
	// reference that the cloner's remappings never touch (node.proc); its
	// fields are frozen once done is set, its compiled module is the compile
	// cache's object (shared on purpose, like comp), and a fork never runs
	// it — its nodes' mod is nil and it recompiles its own children
	// (childMods is nil). The walk records the record but does not descend
	// into it: proc.n points back into the source's own node graph. Only
	// byName holds a reaped child's node (the nodes table holds roots); the
	// position is the node type's canonical path.
	"nodes[*].proc": "a reaped child's proc record: `*c = *n` copies node.proc by reference; frozen once done, its module belongs to the shared compile cache",
}

// nilledExempt names the nilled/reset keys no leg's source can hold non-zero
// at its branch point, each with the named check that pins the reset on a
// live value instead. The coverage rule below fails on any other key that
// every leg's source holds zero: a nilled check on a source that never set
// the field guards nothing.
var nilledExempt = map[string]string{
	"fp.sha": "TestSimCloneResetsSHA allocates the digest in its source and pins the reset; no leg's guest calls mangosim.sha256_block before its branch point",
}

// walkAllow names the struct fields whose chan, func, unsafe-pointer,
// uintptr or interface value the walk may pass without descending, keyed by
// the name of the type that declares the field and the field's own name
// ("host.node.resume"), so an entry covers the field under every re-copied
// key and at every depth the walk reaches it. Each entry carries the reason
// the value cannot alias live source state through the clone; a func entry
// must name the check that pins its binding. An interface entry covers the
// field and everything reachable only through it. A chan, func, unsafe
// pointer or uintptr reachable from a re-copied key with no entry here
// fails the walk, naming the kind and the path — a closure that captures
// the source Sim must not be invisible to the walk.
var walkAllow = map[string]string{
	"disk.FS.Clock":    "k.disk re-binds the copy's clock to the clone (snapshot.go, c.Clock = k.dst.virtNow); checkDiskClock pins the binding by reading it at two different sim times",
	"disk.FS.Hook":     "nil at a branch point: only mangosim exec's Arm sets it, and armInit refuses Config.Arm with a Branch; checkDiskClock pins the nil",
	"host.node.resume": "cloner.node makes the copy its own resume channel (make(chan bool)); the walk still records the channel object, so a shared one fails checkDisjoint",
	"host.node.yield":  "cloner.node makes the copy its own yield channel (make(chan struct{})); ditto",
	"host.node.mod":    "cloner.node leaves the copy's mod nil: the compiled module belongs to the source's runtime, which closes it at the run's end; checkNodeRuntime pins the nil",
	"host.node.mmem":   "cloner.node leaves the copy's mmem nil: the instance memory belongs to the source's runtime; checkNodeRuntime pins the nil",
}

// objWalk is one deep walk of a field: everything reachable from it —
// pointers, slice elements, maps, the values interfaces hold, struct fields
// and array elements — with every object recorded at every position it was
// reached at. Positions are refGraph field paths: through a pointer to a
// struct the walk's path becomes that struct type's canonical path
// (canon), so an object's position does not depend on the key or route
// the walk took to it; a struct held by value keeps its container's path.
// Strings are immutable data, so not objects here; a chan, func, unsafe
// pointer or uintptr passes only through a walkAllow entry and fails the
// walk otherwise, and every other kind that is not an immutable scalar or
// a string fails too. *Sim and *proc are recorded but not descended into:
// the shared-on-purpose fields reachable from the other Sim (cfg.Harness.Ctx, comp,
// info) would bleed into every set, and proc.n points back into the
// source's own node graph.
type objWalk struct {
	t       testing.TB
	objs    map[objKey]map[string]bool // every object, with every position it was reached at
	seen    map[string]bool            // the positions the walk found non-empty (non-nil pointer, non-empty slice or map)
	entered map[string]bool            // the canonical struct paths the walk entered
	canon   map[reflect.Type]string    // struct type -> canonical path (the key's refGraph.canon); a type only an interface reaches is added at first sight
	used    map[string]bool            // the walkAllow entries the walk matched
}

func newObjWalk(t testing.TB, canon map[reflect.Type]string, used map[string]bool) *objWalk {
	return &objWalk{t: t, objs: map[objKey]map[string]bool{}, seen: map[string]bool{}, entered: map[string]bool{}, canon: canon, used: used}
}

// at records object k at path and reports whether the walk met k for the
// first time; it descends only then (the cycle guard).
func (w *objWalk) at(k objKey, path string) bool {
	ps, ok := w.objs[k]
	if !ok {
		ps = map[string]bool{}
		w.objs[k] = ps
	}
	ps[path] = true
	return !ok
}

func (w *objWalk) walk(v reflect.Value, path string) {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			w.walk(v.Elem(), path)
		}
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		w.seen[path] = true
		if !w.at(objKey{v.Type(), v.Pointer()}, path) {
			return
		}
		if v.Type() == simPtrType || v.Type() == procPtrType {
			return
		}
		if et := v.Type().Elem(); et.Kind() == reflect.Struct {
			c, ok := w.canon[et]
			if !ok {
				c = path
				w.canon[et] = c
			}
			w.walk(v.Elem(), c)
		} else {
			w.walk(v.Elem(), path+".*")
		}
	case reflect.Slice:
		// A zero-capacity slice's pointer may be the shared zerobase, and so
		// may a slice of zero-size elements. An empty slice with spare
		// capacity is an object all the same: after a full read rbuf[len:]
		// is empty, and a source and fork sharing its array both append in
		// place. It is recorded, but only a non-empty slice is "seen" (the
		// depth rule's witness).
		if v.Cap() == 0 || v.Type().Elem().Size() == 0 {
			return
		}
		if v.Len() > 0 {
			w.seen[path] = true
		}
		if !w.at(objKey{v.Type(), v.Pointer()}, path) {
			return
		}
		for i := 0; i < v.Len(); i++ {
			w.walk(v.Index(i), path+"[*]")
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		if v.Len() > 0 {
			w.seen[path] = true
		}
		if !w.at(objKey{v.Type(), v.Pointer()}, path) {
			return
		}
		for _, mk := range v.MapKeys() {
			w.walk(mk, path+"[key]")
			w.walk(v.MapIndex(mk), path+"[*]")
		}
	case reflect.Struct:
		w.entered[path] = true
		typ := v.Type().String()
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if reason, ok := walkAllow[typ+"."+f.Name]; ok {
				switch f.Type.Kind() {
				case reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Uintptr, reflect.Interface:
					w.used[typ+"."+f.Name] = true
					if f.Type.Kind() == reflect.Chan && !v.Field(i).IsNil() {
						w.at(objKey{f.Type, v.Field(i).Pointer()}, path+"."+f.Name)
					}
				default:
					w.t.Errorf("walkObjs: walkAllow[%q] allows a %s field, which the walk handles without an entry; an entry here can hide an unhandled kind behind it — remove it (reason %q)",
						typ+"."+f.Name, f.Type.Kind(), reason)
				}
				continue
			}
			w.walk(v.Field(i), path+"."+f.Name)
		}
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			w.walk(v.Index(i), path+"[*]")
		}
	default:
		switch v.Kind() {
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
			reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
			return // immutable scalars and string data
		}
		w.t.Errorf("walkObjs: unhandled kind %s at %s: a chan, func, unsafe pointer or uintptr reachable from a re-copied key needs a walkAllow entry naming the reason it cannot alias source state", v.Kind(), path)
	}
}

var simPtrType = reflect.TypeOf(&Sim{})

var procPtrType = reflect.TypeOf(&proc{})

// checkDisjoint holds the reachability property the "re-copied in clone" and
// "rebuilt by cloner" reasons promise: nothing reachable from the clone's
// field may also be reachable from the source's, except at the positions
// cloneSharedOK allows. The top-level aliasing check alone passes a cloner
// that keeps the source's elements inside a fresh container; the walk
// reaches them. An object shared at an allowed position and at another one
// fails at the other one. The source walk's positions and structs feed the
// depth rule (cloneCov.checkDepth).
func checkDisjoint(t *testing.T, name, key string, s, c reflect.Value, cov *cloneCov) {
	t.Helper()
	canon := cov.graph.canon
	src := newObjWalk(t, canon, cov.walkUsed)
	src.walk(s, key)
	cl := newObjWalk(t, canon, cov.walkUsed)
	cl.walk(c, key)
	for p := range src.seen {
		if cov.seen[p] == "" {
			cov.seen[p] = name
		}
	}
	for p := range src.entered {
		if cov.entered[p] == "" {
			cov.entered[p] = name
		}
	}
	bad := map[string]string{} // position -> the shared object's type
	for k, cpaths := range cl.objs {
		spaths, ok := src.objs[k]
		if !ok {
			continue
		}
		for _, paths := range []map[string]bool{spaths, cpaths} {
			for p := range paths {
				if cloneSharedOK[p] != "" {
					cov.sharedUsed[p] = true
					continue
				}
				bad[p] = k.typ.String()
			}
		}
	}
	for _, p := range sortedKeys(bad) {
		t.Errorf("%s leg: Sim.%s shares a %s with the source after clone at %s: the deep copy the reason claims is missing; if the sharing is safe, list the position under cloneSharedOK with the reason", name, key, bad[p], p)
	}
}

// idKey is one object's identity for the identity oracle: objKey plus, for
// a slice, its capacity (a slice is its backing array from its first
// element to its capacity).
type idKey struct {
	objKey
	cap int
}

// idHit is the object an idKey maps to, with the path it was first paired at.
type idHit struct {
	k    idKey
	path string
}

// idWalk is the identity oracle: a parallel walk of a source value and its
// clone that builds one source-object to clone-object map across every
// re-copied key of a leg. The disjointness walk cannot see a cloner that
// copies one object twice (two disjoint copies are still disjoint), and the
// depth rule folds every pointed-to struct of a type to one path on the
// premise that the cloner keeps identity (refGraph); this walk pins that
// premise. It fails when one source object maps to two clone objects (a
// dropped memo: byName and nodes holding two copies of one node, two fds of
// one open file description holding two offsets) and when two source
// objects map to one clone object. Pointers, maps, chans and slice backing
// arrays (by address and capacity) all count; an object the clone shares
// with the source maps to itself and is not descended (its insides are
// the source's, and the disjointness walk judges the sharing). Like
// objWalk it stops at *Sim and *proc (paired, not descended) and skips the
// walkAllow fields other than chans. A map keyed by a pointer pairs its
// entries through the map itself, once every key is walked (later).
type idWalk struct {
	t     testing.TB
	leg   string
	fwd   map[idKey]idHit // source object -> its clone
	rev   map[idKey]idHit // clone object -> its source
	later []idMap         // pointer-keyed maps, paired by finish
	flats map[reflect.Type]bool
	split map[idKey]idHit    // source object -> its second clone object, under idSplitOK
	more  map[idKey][]string // clone object -> the positions it was met at after its first
	used  map[string]bool    // the idSplitOK entries a split matched
	errs  int
}

// idSplitOK lists the position pairs (paths with every index and map key
// as [*], the two sorted and joined by " | ") at which one source object
// may become two clone objects, each with the reason the split is safe:
// the object is read-only, so no side can tell two copies from one. An
// allowed split is one object the clone shares with the source and one
// copy, never two copies, and every position of the one against every
// position of the other must match the entry (checkSplits). An entry no
// leg's split matches fails as stale. A merge (two source objects, one
// clone object) has no allowance: pair runs the merge check first, on
// every meeting.
var idSplitOK = map[string]string{
	// sim.go and plan.go append the config's Partition structs to parts by
	// value, so the source's parts[i].Side is cfg.RunSpec.Net.Partitions[i].Side.
	// The cloner shares the config's (cloneSharedOK) and re-copies the
	// live list's. No code writes a Side array in place: every change
	// replaces the slice (faults.go p.Side = []int{s.leader}, liveness.go
	// p.Side = side), so the two copies hold the same values for good.
	"cfg.RunSpec.Net.Partitions[*].Side | parts[*].Side": "a partition's Side array is read-only (every change replaces the slice); the live list's copy and the config's hold the same values",
}

var idIndexRE = regexp.MustCompile(`\[[^\]]*\]`)

// idSplitKey is the idSplitOK key of a split seen at paths a and b.
func idSplitKey(a, b string) string {
	a, b = idIndexRE.ReplaceAllString(a, "[*]"), idIndexRE.ReplaceAllString(b, "[*]")
	if b < a {
		a, b = b, a
	}
	return a + " | " + b
}

// idMap is a pointer-keyed map pair waiting for its keys' identities.
type idMap struct {
	s, c reflect.Value
	path string
}

func newIdWalk(t testing.TB, leg string, used map[string]bool) *idWalk {
	return &idWalk{t: t, leg: leg, fwd: map[idKey]idHit{}, rev: map[idKey]idHit{}, split: map[idKey]idHit{}, more: map[idKey][]string{}, flats: map[reflect.Type]bool{}, used: used}
}

const idMaxErrs = 10

func (w *idWalk) fail(format string, args ...any) {
	w.errs++
	if w.errs <= idMaxErrs {
		w.t.Errorf("%s leg: identity: "+format, append([]any{w.leg}, args...)...)
	}
}

// flat reports whether t holds no reference at all (scalars, strings, and
// arrays and structs of them), so the walk has nothing to pair inside it.
func (w *idWalk) flat(t reflect.Type) bool {
	if f, ok := w.flats[t]; ok {
		return f
	}
	w.flats[t] = false // a recursive type is not flat
	f := false
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
		f = true
	case reflect.Array:
		f = w.flat(t.Elem())
	case reflect.Struct:
		f = true
		for i := 0; i < t.NumField() && f; i++ {
			f = w.flat(t.Field(i).Type)
		}
	}
	w.flats[t] = f
	return f
}

// pair maps source object sk to clone object ck, met at path, and reports
// whether the walk should descend: only on the first meeting, and not into
// an object the clone shares with the source. The merge check comes first
// and every clone object is registered in rev at its first meeting, an
// allowed split's copy too, so neither the allowance nor the key order can
// hide a merge. A split idSplitOK allows at its first two positions is
// recorded in split, and checkSplits judges it at every position once the
// walk is done.
func (w *idWalk) pair(sk, ck idKey, path string) bool {
	if prev, ok := w.rev[ck]; ok {
		if prev.k != sk {
			w.fail("two source %s objects are one object %#x in the clone: %#x at %s and %#x at %s", ck.typ, ck.ptr, prev.k.ptr, prev.path, sk.ptr, path)
		} else {
			w.more[ck] = append(w.more[ck], path)
		}
		return false
	}
	w.rev[ck] = idHit{sk, path}
	prev, ok := w.fwd[sk]
	if !ok {
		w.fwd[sk] = idHit{ck, path}
		return sk != ck
	}
	// ck is new, so sk now has a second (or third) clone object
	if two, third := w.split[sk]; idSplitOK[idSplitKey(prev.path, path)] == "" {
		w.fail("one source %s is two objects in the clone: %#x at %s and %#x at %s; the cloner must copy it once (a dropped memo)", sk.typ, prev.k.ptr, prev.path, ck.ptr, path)
	} else if third || (prev.k != sk && ck != sk) {
		if !third {
			two = prev
		}
		w.fail("one source %s is two copies in the clone: %#x at %s and %#x at %s; idSplitOK allows one shared object and one copy, never two copies", sk.typ, two.k.ptr, two.path, ck.ptr, path)
	} else {
		w.split[sk] = idHit{ck, path}
	}
	return false
}

// checkSplits judges each split that pair let through at its first two
// positions at every position its two clone objects were met: each
// position of one against each of the other must be an idSplitOK pair, so
// a third reference to the shared object is caught whichever key reaches
// it first.
func (w *idWalk) checkSplits() {
	var sks []idKey
	for sk := range w.split {
		sks = append(sks, sk)
	}
	sort.Slice(sks, func(i, j int) bool { return w.split[sks[i]].path < w.split[sks[j]].path })
	for _, sk := range sks {
		a, b := w.fwd[sk], w.split[sk]
	pairs:
		for _, p := range append([]string{a.path}, w.more[a.k]...) {
			for _, q := range append([]string{b.path}, w.more[b.k]...) {
				sp := idSplitKey(p, q)
				if idSplitOK[sp] == "" {
					w.fail("one source %s is two objects in the clone: %#x at %s and %#x at %s; the cloner must copy it once (a dropped memo)", sk.typ, a.k.ptr, p, b.k.ptr, q)
					break pairs
				}
				w.used[sp] = true
			}
		}
	}
}

func refKey(v reflect.Value) idKey {
	k := idKey{objKey: objKey{v.Type(), v.Pointer()}}
	if v.Kind() == reflect.Slice {
		k.cap = v.Cap()
	}
	return k
}

func (w *idWalk) walk(s, c reflect.Value, path string) {
	if s.Type() != c.Type() {
		w.fail("the source holds a %s at %s and the clone a %s", s.Type(), path, c.Type())
		return
	}
	if w.flat(s.Type()) {
		return
	}
	switch s.Kind() {
	case reflect.Interface:
		if !s.IsNil() && !c.IsNil() {
			w.walk(s.Elem(), c.Elem(), path)
		}
	case reflect.Ptr:
		if s.IsNil() || c.IsNil() || s.Type().Elem().Size() == 0 { // a zero-size object's address may be the shared zerobase
			return
		}
		if !w.pair(refKey(s), refKey(c), path) || s.Type() == simPtrType || s.Type() == procPtrType {
			return
		}
		w.walk(s.Elem(), c.Elem(), path)
	case reflect.Chan:
		if !s.IsNil() && !c.IsNil() {
			w.pair(refKey(s), refKey(c), path)
		}
	case reflect.Slice:
		if s.Cap() == 0 || c.Cap() == 0 || s.Type().Elem().Size() == 0 { // nothing to own, or the zerobase
			return
		}
		if !w.pair(refKey(s), refKey(c), path) || w.flat(s.Type().Elem()) {
			return
		}
		for i := 0; i < s.Len() && i < c.Len(); i++ {
			w.walk(s.Index(i), c.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	case reflect.Map:
		if s.IsNil() || c.IsNil() || !w.pair(refKey(s), refKey(c), path) {
			return
		}
		if !w.flat(s.Type().Key()) {
			w.later = append(w.later, idMap{s, c, path})
			return
		}
		if w.flat(s.Type().Elem()) {
			return
		}
		for _, mk := range s.MapKeys() {
			if cv := c.MapIndex(mk); cv.IsValid() {
				w.walk(s.MapIndex(mk), cv, fmt.Sprintf("%s[%v]", path, mk))
			}
		}
	case reflect.Struct:
		typ := s.Type().String()
		for i := 0; i < s.NumField(); i++ {
			f := s.Type().Field(i)
			if _, ok := walkAllow[typ+"."+f.Name]; ok && f.Type.Kind() != reflect.Chan {
				continue // objWalk judges the entry; a chan is still an object
			}
			w.walk(s.Field(i), c.Field(i), path+"."+f.Name)
		}
	case reflect.Array:
		for i := 0; i < s.Len(); i++ {
			w.walk(s.Index(i), c.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	}
	// func, unsafe pointer and uintptr: objWalk fails closed on them
}

// finish pairs the pointer-keyed maps' entries, now that every key's
// identity is known: a source key the walk mapped must be a key of the
// clone's map as its clone; a source key no walk reached is skipped (the
// cloner never met it either).
func (w *idWalk) finish() {
	for len(w.later) > 0 {
		m := w.later[0]
		w.later = w.later[1:]
		kt := m.s.Type().Key()
		if kt.Kind() != reflect.Ptr && kt.Kind() != reflect.Chan {
			w.fail("the map at %s is keyed by %s, which the oracle cannot pair; teach finish the key kind", m.path, kt)
			continue
		}
		byKey := map[idKey]reflect.Value{}
		for _, ck := range m.c.MapKeys() {
			if !ck.IsNil() {
				byKey[refKey(ck)] = ck
			}
		}
		for _, sk := range m.s.MapKeys() {
			if sk.IsNil() {
				continue
			}
			hit, ok := w.fwd[refKey(sk)]
			if !ok {
				continue
			}
			ck, ok := byKey[hit.k]
			if !ok {
				w.fail("the clone's map at %s has no entry for the copy (%s) of the source key %#x", m.path, hit.path, sk.Pointer())
				continue
			}
			w.walk(m.s.MapIndex(sk), m.c.MapIndex(ck), fmt.Sprintf("%s[%s]", m.path, hit.path))
		}
	}
	w.checkSplits()
	if w.errs > idMaxErrs {
		w.t.Errorf("%s leg: identity: %d more errors not shown", w.leg, w.errs-idMaxErrs)
	}
}

// checkIdentity runs the identity oracle over every re-copied key of one
// source/clone pair, with one map across all keys: an object two keys reach
// (a node through byName and nodes, an endpoint through a node's fds, a
// listener's queue and evq) must be one object in the clone too.
func checkIdentity(t testing.TB, name string, src, clone *Sim, used map[string]bool) {
	t.Helper()
	sv, cv := reflect.ValueOf(*src), reflect.ValueOf(*clone)
	w := newIdWalk(t, name, used)
	w.pair(refKey(reflect.ValueOf(src)), refKey(reflect.ValueOf(clone)), "the Sim")
	for _, key := range sortedKeys(simCloneShared) {
		if claimOf(simCloneShared[key]) != claimRecopied {
			continue
		}
		s, c := sv, cv
		for _, f := range strings.Split(key, ".") {
			s, c = s.FieldByName(f), c.FieldByName(f)
		}
		w.walk(s, c, key)
	}
	w.finish()
}

// namedVal is a rng with the path it was read at, for the error message.
type namedVal struct {
	path string
	v    reflect.Value
}

// checkPCGRegistered holds the pcg entry's "registers every copied PCG":
// every *rand.Rand the clone draws from — the k.rng call sites of Sim.clone:
// the five sim-level streams, each node's and each disk's — must be a key of
// the clone's pcg, which is what a fork reads its seed back from. The deep
// walk cannot see this: a missing registration leaves the clone's pcg
// holding only correctly disjoint objects.
func checkPCGRegistered(t *testing.T, name string, clone *Sim) {
	t.Helper()
	cv := reflect.ValueOf(*clone)
	var rngs []namedVal
	for _, f := range []string{"schedRng", "netRng", "planRng", "legacyPlanRng", "netDropRng", "netLossRng", "netResetRng", "udpLossRng", "udpReorderRng", "udpDupRng", "schedChaosRng", "yieldRng", "clk.clockRng"} {
		if r := claimField(t, cv, f); !r.IsNil() {
			rngs = append(rngs, namedVal{f, r})
		}
	}
	nodes := cv.FieldByName("nodes")
	for i := 0; i < nodes.Len(); i++ {
		if n := nodes.Index(i); !n.IsNil() {
			if r := n.Elem().FieldByName("rng"); !r.IsNil() {
				rngs = append(rngs, namedVal{fmt.Sprintf("nodes[%d].rng", i), r})
			}
		}
	}
	disks := cv.FieldByName("disks")
	for i := 0; i < disks.Len(); i++ {
		if d := disks.Index(i); !d.IsNil() {
			if r := d.Elem().FieldByName("rng"); !r.IsNil() {
				rngs = append(rngs, namedVal{fmt.Sprintf("disks[%d].rng", i), r})
			}
		}
	}
	pcg := cv.FieldByName("pcg")
	for _, r := range rngs {
		if !pcg.MapIndex(r.v).IsValid() {
			t.Errorf("%s leg: the clone's %s is not a key of the clone's pcg: k.rng must register every copied PCG (the reason simCloneShared gives for pcg)", name, r.path)
		}
	}
}

// checkCloneClaims holds every simCloneShared claim against one real
// source/clone pair, at the branch point the snapshot was taken at.
func checkCloneClaims(t *testing.T, name string, src, clone *Sim, cov *cloneCov) {
	t.Helper()
	sv, cv := reflect.ValueOf(*src), reflect.ValueOf(*clone)
	for _, key := range sortedKeys(simCloneShared) {
		reason := simCloneShared[key]
		claim := claimOf(reason)
		if claim == 0 {
			t.Errorf("simCloneShared[%q]: reason %q matches no claim TestSimCloneDeepCopiesClaimedFields checks; write the check the words promise", key, reason)
			continue
		}
		if key == "trace" && claim != claimRecopied { // bytes.Buffer: a value struct, so only the walk can see its backing array
			t.Errorf("simCloneShared[%q]: the trace entry must claim a re-copy, not %q", key, reason)
			continue
		}
		s, c := claimField(t, sv, key), claimField(t, cv, key)
		switch claim {
		case claimRecopied:
			if claimEmpty(s) {
				continue // this leg does not exercise it; another leg or the coverage check below does
			}
			cov.covered[key] = true
			if claimAliased(s, c) {
				t.Errorf("%s leg: Sim.%s still aliases the source's %s after clone (%s): the re-copy the reason claims is missing", name, key, s.Type(), reason)
			}
			checkDisjoint(t, name, key, s, c, cov)
		case claimNilled:
			if !s.IsZero() {
				cov.held[key] = true // some leg's source held it: the zero check below is not vacuous
			}
			if !c.IsZero() {
				t.Errorf("%s leg: Sim.%s must be the zero value in the clone (%s); clone leaves it set", name, key, reason)
			}
		case claimNilByBuild:
			if !s.IsZero() {
				t.Errorf("%s leg: Sim.%s is nil by construction (%s) but the source run set it", name, key, reason)
			}
		case claimShared:
			if !claimAliased(s, c) {
				t.Errorf("%s leg: Sim.%s is claimed to stay the source's (%s) but the clone holds a different object", name, key, reason)
			}
		case claimEmptyByBuild:
			if !claimEmpty(s) {
				t.Errorf("%s leg: Sim.%s is empty by construction (%s) but the source run holds %d entries", name, key, reason, s.Len())
			}
		}
	}
	checkPCGRegistered(t, name, clone)
	checkDiskClock(t, name, src, clone)
	checkNodeRuntime(t, name, src, clone, cov.runtimeHeld)
	checkIdentity(t, name, src, clone, cov.idSplitUsed)
	for _, n := range src.nodes {
		if n == nil {
			continue
		}
		files := map[*fileFD]bool{}
		for _, e := range n.fds {
			if e.f != nil && files[e.f] {
				cov.dupFD = name // two fds on one open file: the files memo of cloner.node is exercised
			} else if e.f != nil {
				files[e.f] = true
			}
		}
	}
}

// checkDiskClock pins the walkAllow entries on disk.FS.Clock and
// disk.FS.Hook. k.disk re-binds the copy's clock to the clone (c.Clock =
// k.dst.virtNow), so a clock read on a clone's disk returns the clone's
// virtual time, never the source's, and the source's disks still read the
// source's: set the clone's virtual time apart and read both sides. A
// cloner that keeps the source's closure (c.Clock = d.Clock) leaves every
// forked disk's periodic FS commit running on the source's frozen clock,
// and concurrent forks of one snapshot reading one clock — invisible to the
// object walk (a func is a code pointer), so the binding is pinned here.
func checkDiskClock(t *testing.T, name string, src, clone *Sim) {
	t.Helper()
	if len(src.disks) == 0 || len(clone.disks) != len(src.disks) {
		t.Fatalf("%s leg: precondition: the clone holds %d disks against the source's %d", name, len(clone.disks), len(src.disks))
	}
	saved := clone.now
	clone.now = src.now + 12345 // apart from the source's, so the bindings tell
	defer func() { clone.now = saved }()
	for i, d := range clone.disks {
		if d.Clock == nil {
			t.Errorf("%s leg: the clone's disks[%d] has no Clock, but sim.go sets one on every disk (d.Clock = s.virtNow)", name, i)
		} else if got := d.Clock(); got != clone.now {
			t.Errorf("%s leg: the clone's disks[%d].Clock() = %d, want the clone's virtual time %d: the cloner kept the source's clock binding, so a fork's periodic FS commits would run on the source's clock and concurrent forks would share one", name, i, got, clone.now)
		}
		if d.Hook != nil {
			t.Errorf("%s leg: the clone's disks[%d] carries a Hook at a branch point, but the walkAllow reason says nil (only mangosim exec's Arm sets one, and armInit refuses Config.Arm with a Branch)", name, i)
		}
	}
	for i, d := range src.disks {
		if d.Clock != nil {
			if got := d.Clock(); got != src.now {
				t.Errorf("%s leg: the source's disks[%d].Clock() = %d, want the source's virtual time %d: the check must read each side at its own sim time", name, i, got, src.now)
			}
		}
		if d.Hook != nil {
			t.Errorf("%s leg: the source's disks[%d] carries a Hook at a branch point, but the walkAllow reason says nil", name, i)
		}
	}
}

// checkNodeRuntime pins the walkAllow entries on node.mod and node.mmem:
// cloner.node leaves the copy's compiled module and instance memory nil
// (they belong to the source's runtime, which closes them at the run's
// end), so no node of the clone may hold either while the source's running
// nodes hold their own.
func checkNodeRuntime(t *testing.T, name string, src, clone *Sim, runtimeHeld map[string]bool) {
	t.Helper()
	for _, n := range src.nodes {
		if n != nil && n.mod != nil {
			runtimeHeld[name] = true
		}
	}
	for i, n := range clone.nodes {
		if n == nil {
			continue
		}
		if n.mod != nil {
			t.Errorf("%s leg: the clone's nodes[%d] holds a compiled module (mod): cloner.node must leave it nil, the module belongs to the source's runtime", name, i)
		}
		if n.mmem != nil {
			t.Errorf("%s leg: the clone's nodes[%d] holds instance memory (mmem): cloner.node must leave it nil, the memory belongs to the source's runtime", name, i)
		}
	}
}

// checkRuntimeHeld fails when no leg's source held a compiled module at its
// branch point, so the mod/mmem nil check in checkNodeRuntime would pass
// vacuously.
func checkRuntimeHeld(t *testing.T, runtimeHeld map[string]bool) {
	t.Helper()
	if len(runtimeHeld) == 0 {
		t.Errorf("no leg's source held a non-nil node.mod at its branch point, so checkNodeRuntime's mod/mmem nil check passes vacuously; retune a leg's fixture")
	}
}

// refPos is one pointer, map or slice position of a re-copied key's type
// graph (refGraph).
type refPos struct {
	typ  reflect.Type
	fid  string // the declared field it sits in, with its container suffix ("host.endpoint.rbuf", "host.udpSock.q[*]"); the key itself at the root
	gate string // what must be reached for the position to be: the enclosing position ("nodes[*].fds"), "struct:" + the enclosing struct's canonical path, or "" at the root
}

// refGraph is the re-copied keys' type graph by field path, walked over
// reflect.Type from every key at once. Each struct type a pointer reaches
// sits at one canonical path: the first the walk reaches it at, the keys
// taken one at a time, nodes first and then in order, each breadth first
// (endpoint: "nodes[*].fds[*].ep"). objWalk maps every pointed-to struct
// of that type to the same path whatever key and route reached it, so
// "nodes[*].fds[*].ep.rbuf" is the rbuf of every endpoint any key reaches:
// the cloner copies each node, endpoint, listener, socket and disk once,
// memoized, whichever route reaches it, so the position is one copy site;
// checkIdentity pins that premise on every leg (idWalk).
// A struct held by value (a slice element, a field) is part of its
// container and keeps the container's path, so the same value type under
// two keys is two positions with two copy sites (cfg.RunSpec.Net.Partitions[*].Side
// and parts[*].Side). Slices and arrays add "[*]", map keys "[key]" and
// values "[*]", a pointer to a non-struct ".*". The walk stops where objWalk does: at *Sim and *proc (positions,
// not descended), at interfaces (the concrete type is not in the
// declaration), and at chans, funcs and scalars.
type refGraph struct {
	pos   map[string]refPos       // position path -> position
	canon map[reflect.Type]string // struct type -> its canonical path
}

// buildRefGraph is the refGraph of the simCloneShared keys given, nodes
// first.
func buildRefGraph(t *testing.T, keys []string) *refGraph {
	t.Helper()
	var roots []refRoot
	for _, key := range keys {
		r := refRoot{key, typeOfKey(t, key)}
		if key == "nodes" {
			roots = append([]refRoot{r}, roots...)
		} else {
			roots = append(roots, r)
		}
	}
	return buildRefGraphOf(t, roots)
}

// refRoot is one key the graph starts from.
type refRoot struct {
	path string
	typ  reflect.Type
}

func buildRefGraphOf(t *testing.T, roots []refRoot) *refGraph {
	t.Helper()
	g := &refGraph{pos: map[string]refPos{}, canon: map[reflect.Type]string{}}
	type pending struct {
		typ  reflect.Type
		path string
	}
	var queue []pending
	var visit func(typ reflect.Type, path, fid, gate string, depth int)
	visit = func(typ reflect.Type, path, fid, gate string, depth int) {
		if depth > 16 {
			t.Fatalf("refGraph: containers nest deeper than 16 at %s (%s): a recursive non-struct type the graph cannot fold", path, typ)
		}
		if isRefKind(typ.Kind()) {
			if prev, dup := g.pos[path]; dup {
				t.Fatalf("refGraph: two positions at %s (%s and %s)", path, prev.typ, typ)
			}
			g.pos[path] = refPos{typ, fid, gate}
			gate = path
		}
		switch typ.Kind() {
		case reflect.Ptr:
			switch {
			case typ == simPtrType || typ == procPtrType:
			case typ.Elem().Kind() == reflect.Struct:
				if _, ok := g.canon[typ.Elem()]; !ok {
					g.canon[typ.Elem()] = path
					queue = append(queue, pending{typ.Elem(), path})
				}
			default:
				visit(typ.Elem(), path+".*", fid+".*", gate, depth+1)
			}
		case reflect.Slice, reflect.Array:
			visit(typ.Elem(), path+"[*]", fid+"[*]", gate, depth+1)
		case reflect.Map:
			visit(typ.Key(), path+"[key]", fid+"[key]", gate, depth+1)
			visit(typ.Elem(), path+"[*]", fid+"[*]", gate, depth+1)
		case reflect.Struct:
			if strings.Count(path, ".") > 48 {
				t.Fatalf("refGraph: value structs nest deeper than 48 fields at %s (%s): a struct holding itself by value through a slice or map, which the graph cannot fold", path, typ)
			}
			queue = append(queue, pending{typ, path})
		}
	}
	for _, r := range roots {
		visit(r.typ, r.path, r.path, "", 0)
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			for i := 0; i < p.typ.NumField(); i++ {
				f := p.typ.Field(i)
				visit(f.Type, p.path+"."+f.Name, p.typ.String()+"."+f.Name, "struct:"+p.path, 0)
			}
		}
	}
	return g
}

// isRefKind reports whether k is one of the reference kinds the
// depth-coverage rule must see non-empty: pointer, map or slice.
func isRefKind(k reflect.Kind) bool {
	return k == reflect.Ptr || k == reflect.Slice || k == reflect.Map
}

// typeOfKey resolves a simCloneShared key ("dfw.slowEnd", "cfg.RunSpec.Net.Partitions")
// to the type the dotted path names in Sim's declaration, descending the
// value structs exactly as claimField does on values.
func typeOfKey(t *testing.T, key string) reflect.Type {
	t.Helper()
	cur := reflect.TypeOf(Sim{})
	for _, name := range strings.Split(key, ".") {
		f, ok := cur.FieldByName(name)
		if !ok {
			t.Fatalf("simCloneShared key %q names no field of %s", key, cur)
		}
		cur = f.Type
	}
	return cur
}

// deepUnseen lists, by position path (refGraph), the positions no leg's
// source can hold non-empty at its branch point, each with the reason. An
// entry covers that one position and nothing else: a new field needs its
// own entry or a leg that holds it. The depth rule fails on an entry some
// leg sees, on one that names no position, and on one whose container no
// leg reaches.
var deepUnseen = map[string]string{
	// disk.FS internals a branch point cannot hold (disk.FS.Clone copies
	// the whole FS whatever each field holds):
	"nodes[*].fs.cross":            "set only by SetCrashPick, and no leg's guest arms a crash pick before its branch point",
	"nodes[*].fs.sizePend":         "a size change pending the next commit; no leg's guest leaves one pending at its branch point",
	"nodes[*].fs.timesPend":        "a stored file time pending the next commit; no guest can set one before the host wires the setter (the symlink-and-times disk PR)",
	"nodes[*].fs.bad":              "set by AddBadRange (a fault plan's bad ranges); the legs' DiskFault windows use readonly and injected EIO, not bad ranges",
	"nodes[*].fs.journal":          "directory ops pending a directory fsync; no leg's guest has an un-fsynced rename at its branch point",
	"nodes[*].fs.lost":             "fsyncs lost under the FsyncErr models; no leg's fault window turns one on before its branch point",
	"nodes[*].fs.pend":             "fsync strictness events pending a crash; no leg's guest crashes at its branch point (the kills land at branchAt+2s)",
	"nodes[*].fs.Strict":           "one count per crash that raised a strictness tag; no leg's guest crashes at its branch point",
	"nodes[*].fs.inodes[*].holes":  "unallocated byte ranges a growing truncate made; no leg's guest truncates a file past its written data",
	"nodes[*].fs.inodes[*].wbSnap": "the file's data at an early writeback timer's flusher wakeup, held only from that wakeup to the commit after it on a file whose data ran past its durable page (wbMap, writeback.go); no leg's guest has a mapped writeback pending at its branch point",
	// node state a branch point cannot hold:
	"nodes[*].locks":          "the flock table, populated only by flock calls; no leg's guest calls flock",
	"nodes[*].recLocks":       "the fcntl locks, populated only by fcntl_lock; no leg's guest calls it, and TestCloneRecLocks checks the copy",
	"nodes[*].maps":           "the node's memory mappings (mmap.go); no leg's guest mmaps before its branch point",
	"nodes[*].kids":           "only unreaped children; the exec leg's child is reaped before its branch point, and procSnapshotErr refuses a snapshot with a live child",
	"nodes[*].fds[*].p":       "a pipe end or the null device; procSnapshotErr refuses a snapshot with children or pipes, and no leg's guest opens the null device",
	"nodes[*].fds[*].l.queue": "the accept queue holds a connection only between a SYN's arrival and the listening guest's Accept; the netsyn leg's branch point holds its SYN still in flight, and the other legs' guests have accepted by theirs",
	// the fake's no-socket send report (udpnomatch.go): the legs' guests use
	// simnet, whose datagrams never reach the fake's miss report, so no leg's
	// branch point holds one; the cloner copies the set beside the node's
	// other state (a branch traces the misses it takes).
	"nodes[*].udpMissSeen": "set only by a stock-net UDP send that found no socket (mangosim.udp_nomatch); the legs' guests send none",
}

// recTB is a testing.TB that records Errorf calls instead of failing, so a
// test can require that a check reports what it must.
type recTB struct {
	testing.TB
	errs []string
}

func (r *recTB) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recTB) Helper() {}

// idWantNamed reports whether e, the oracle's one error, names one of the
// wants: an alternative matches when every one of its substrings is in e,
// so a want can pin the text on both sides of an address the error cites.
// An empty alternative matches nothing: a want row with no substrings
// pins nothing, so it must not match every error.
func idWantNamed(e string, want [][]string) bool {
	for _, alt := range want {
		if len(alt) == 0 {
			continue
		}
		in := true
		for _, s := range alt {
			in = in && strings.Contains(e, s)
		}
		if in {
			return true
		}
	}
	return false
}

// TestIdWantNamed pins idWantNamed's alternative logic directly: an
// alternative matches only when every one of its substrings is in the
// error, so a mutant that accepts any one substring, and one that treats
// an empty alternative as matching everything, both fail.
func TestIdWantNamed(t *testing.T) {
	rows := []struct {
		name string
		e    string
		want [][]string
		ok   bool
	}{
		{"all substrings of the first alternative", "one source []int is two objects in the clone", [][]string{{"one source", "two objects"}}, true},
		{"all substrings of a later alternative", "is two copies in the clone", [][]string{{"no such text"}, {"two copies in"}}, true},
		{"all substrings of an earlier alternative, not the last", "is two objects in the clone", [][]string{{"two objects in"}, {"no such text"}}, true},
		{"only some substrings of every alternative", "one source []int is two copies in the clone", [][]string{{"one source", "two objects"}, {"no such text", "two copies in"}}, false},
		{"no substring of any alternative", "an unrelated error", [][]string{{"one source"}, {"two copies"}}, false},
		{"an empty alternative matches nothing", "any error text at all", [][]string{{}}, false},
		{"an empty alternative among real ones matches nothing", "one source []int is two objects in the clone", [][]string{{}, {"one source", "two objects"}}, true},
	}
	for _, r := range rows {
		if got := idWantNamed(r.e, r.want); got != r.ok {
			t.Errorf("%s: idWantNamed(%q, %q) = %v, want %v", r.name, r.e, r.want, got, r.ok)
		}
	}
}

// TestSimCloneWalkFailsClosed pins objWalk's default: a func, chan, unsafe
// pointer or uintptr field with no walkAllow entry is an error naming the
// kind, nil or not, while pointers, slices, maps, arrays, interfaces and
// scalars walk clean. Without the error a closure that captures the source
// Sim would be invisible to the walk.
func TestSimCloneWalkFailsClosed(t *testing.T) {
	ch := make(chan int)
	x := 1
	rows := []struct {
		name string
		v    any
		n    int    // errors the walk must record
		want string // a substring of each
	}{
		{"func", struct{ F func() }{func() {}}, 1, "unhandled kind func"},
		{"nil func", struct{ F func() }{}, 1, "unhandled kind func"},
		{"chan", struct{ C chan int }{ch}, 1, "unhandled kind chan"},
		{"func and chan", struct {
			F func()
			C chan int
		}{func() {}, ch}, 2, "unhandled kind"},
		{"unsafe pointer", struct{ U unsafe.Pointer }{unsafe.Pointer(&x)}, 1, "unhandled kind unsafe.Pointer"},
		{"uintptr", struct{ P uintptr }{1}, 1, "unhandled kind uintptr"},
		{"func in a slice", struct{ S []func() }{[]func(){func() {}}}, 1, "unhandled kind func"},
		{"clean", struct {
			P *int
			S []string
			M map[string]int
			A [2]int
			I any
		}{&x, []string{"a"}, map[string]int{"a": 1}, [2]int{}, 3}, 0, ""},
	}
	for _, r := range rows {
		rec := &recTB{TB: t}
		newObjWalk(rec, map[reflect.Type]string{}, map[string]bool{}).walk(reflect.ValueOf(r.v), "probe")
		if len(rec.errs) != r.n {
			t.Errorf("%s: the walk recorded %d errors, want %d: %q", r.name, len(rec.errs), r.n, rec.errs)
		}
		for _, e := range rec.errs {
			if !strings.Contains(e, r.want) {
				t.Errorf("%s: error %q does not name %q", r.name, e, r.want)
			}
		}
	}
}

// rgProbe is a small cyclic type for TestSimCloneRefGraphPaths.
type rgProbe struct {
	name string
	buf  []byte
	next *rgProbe
	kids map[string]*rgProbe
	q    [][]byte
	val  rgVal
	vals []rgVal
}

// rgVal is held by value in rgProbe, under two fields.
type rgVal struct{ b []byte }

// TestSimCloneRefGraphPaths pins that buildRefGraphOf and objWalk name
// positions alike: a cyclic value walked from its root marks exactly the
// graph's positions seen when every one is non-empty, an object reached by
// two routes is recorded at both (so a shared object cannot hide behind
// an allowed first position), the struct reached through next folds to
// its canonical path instead of growing p.next.next..., and a struct held
// by value keeps its own path under each field that holds it.
func TestSimCloneRefGraphPaths(t *testing.T) {
	g := buildRefGraphOf(t, []refRoot{{"p", reflect.TypeOf(&rgProbe{})}})
	want := []string{"p", "p.buf", "p.kids", "p.kids[*]", "p.next", "p.q", "p.q[*]", "p.val.b", "p.vals", "p.vals[*].b"}
	if got := sortedKeys(g.pos); !reflect.DeepEqual(got, want) {
		t.Fatalf("graph positions %q, want %q", got, want)
	}
	if fid := g.pos["p.q[*]"].fid; fid != "host.rgProbe.q[*]" {
		t.Errorf("p.q[*] fid %q, want host.rgProbe.q[*]", fid)
	}
	if gate := g.pos["p.q[*]"].gate; gate != "p.q" {
		t.Errorf("p.q[*] gate %q, want p.q", gate)
	}
	if gate := g.pos["p.buf"].gate; gate != "struct:p" {
		t.Errorf("p.buf gate %q, want struct:p", gate)
	}
	a := &rgProbe{name: "a", buf: []byte("x"), val: rgVal{[]byte("v")}, vals: []rgVal{{[]byte("w")}}}
	b := &rgProbe{name: "b", q: [][]byte{[]byte("y")}, next: a}
	a.next, a.kids = b, map[string]*rgProbe{"b": b}
	w := newObjWalk(t, g.canon, map[string]bool{})
	w.walk(reflect.ValueOf(a), "p")
	if got := sortedKeys(w.seen); !reflect.DeepEqual(got, want) {
		t.Errorf("seen positions %q, want every graph position %q", got, want)
	}
	if got := sortedKeys(w.objs[objKey{reflect.TypeOf(b), reflect.ValueOf(b).Pointer()}]); !reflect.DeepEqual(got, []string{"p.kids[*]", "p.next"}) {
		t.Errorf("b recorded at %q, want both routes [p.kids[*] p.next]", got)
	}
	// and an empty field stays unseen: the depth rule's witness is real
	a.buf = nil
	w = newObjWalk(t, g.canon, map[string]bool{})
	w.walk(reflect.ValueOf(a), "p")
	if w.seen["p.buf"] {
		t.Errorf("p.buf seen with both buf fields empty")
	}
}

// idProbe is a small type for TestSimCloneIdentityOracle: two of each
// reference kind, so a row can alias or split them.
type idProbe struct {
	a, b   *int
	s1, s2 []int
	m1, m2 map[string]int
	k, k2  map[*int]int
	n      *idProbe        // the walk descends through a pointer
	ps     []*int          // ... a slice's elements
	mp     map[string]*int // ... a map's values
	i      any             // ... an interface
	arr    [2]*int         // ... an array
	c1, c2 chan int
}

// TestSimCloneIdentityOracle pins idWalk on both failure directions and
// every reference kind it pairs: a clone that keeps the source's aliasing
// walks clean; one that splits one source object into two copies (a
// pointer, a slice backing array, also one with only spare capacity, a
// map), or merges two source objects into one, is an error naming the
// direction; and a pointer-keyed map must hold the key's own copy.
func TestSimCloneIdentityOracle(t *testing.T) {
	x, y, z, u := 1, 2, 3, 4
	arr, arr2, arr3 := make([]int, 2, 4), make([]int, 2, 4), make([]int, 2, 4)
	m, m2, m3 := map[string]int{"a": 1}, map[string]int{"a": 1}, map[string]int{"a": 1}
	ch, ch2, ch3 := make(chan int), make(chan int), make(chan int)
	rows := []struct {
		name   string
		src, c idProbe
		want   string // a substring of the one error; "" = clean
	}{
		{"pointer kept", idProbe{a: &x, b: &x}, idProbe{a: &y, b: &y}, ""},
		{"pointer split", idProbe{a: &x, b: &x}, idProbe{a: &y, b: &z}, "is two objects in the clone"},
		{"pointer merged", idProbe{a: &x, b: &u}, idProbe{a: &y, b: &y}, "are one object"},
		{"slice kept", idProbe{s1: arr, s2: arr}, idProbe{s1: arr2, s2: arr2}, ""},
		{"slice split", idProbe{s1: arr, s2: arr}, idProbe{s1: arr2, s2: arr3}, "is two objects in the clone"},
		{"spare-capacity slice split", idProbe{s1: arr[:0], s2: arr[:0]}, idProbe{s1: arr2[:0], s2: arr3[:0]}, "is two objects in the clone"},
		{"slice merged", idProbe{s1: arr, s2: arr3}, idProbe{s1: arr2, s2: arr2}, "are one object"},
		{"map split", idProbe{m1: m, m2: m}, idProbe{m1: m2, m2: m3}, "is two objects in the clone"},
		{"map merged", idProbe{m1: m, m2: m3}, idProbe{m1: m2, m2: m2}, "are one object"},
		{"pointer-keyed map kept", idProbe{a: &x, k: map[*int]int{&x: 1}}, idProbe{a: &y, k: map[*int]int{&y: 1}}, ""},
		{"pointer-keyed map holds the source's key", idProbe{a: &x, k: map[*int]int{&x: 1}}, idProbe{a: &y, k: map[*int]int{&x: 1}}, "has no entry for the copy"},
		// both queued maps are paired, the first and the last
		{"second pointer-keyed map holds the source's key", idProbe{a: &x, k: map[*int]int{&x: 1}, k2: map[*int]int{&x: 1}}, idProbe{a: &y, k: map[*int]int{&y: 1}, k2: map[*int]int{&x: 1}}, "has no entry for the copy"},
		{"first pointer-keyed map holds the source's key", idProbe{a: &x, k: map[*int]int{&x: 1}, k2: map[*int]int{&x: 1}}, idProbe{a: &y, k: map[*int]int{&x: 1}, k2: map[*int]int{&y: 1}}, "has no entry for the copy"},
		// a slice is its address and its capacity: a capped view of an
		// array is its own object
		{"capped view copied apart", idProbe{s1: arr[:1:1], s2: arr}, idProbe{s1: arr2[:1:1], s2: arr3}, ""},
		{"split under a pointer", idProbe{n: &idProbe{a: &x, b: &x}}, idProbe{n: &idProbe{a: &y, b: &z}}, "is two objects in the clone"},
		{"split in a slice's elements", idProbe{ps: []*int{&x, &x}}, idProbe{ps: []*int{&y, &z}}, "is two objects in the clone"},
		{"split in a map's values", idProbe{mp: map[string]*int{"a": &x, "b": &x}}, idProbe{mp: map[string]*int{"a": &y, "b": &z}}, "is two objects in the clone"},
		{"split through an interface", idProbe{a: &x, i: &x}, idProbe{a: &y, i: &z}, "is two objects in the clone"},
		{"split in an array", idProbe{arr: [2]*int{&x, &x}}, idProbe{arr: [2]*int{&y, &z}}, "is two objects in the clone"},
		{"chan split", idProbe{c1: ch, c2: ch}, idProbe{c1: ch2, c2: ch3}, "is two objects in the clone"},
		{"chan kept", idProbe{c1: ch, c2: ch}, idProbe{c1: ch2, c2: ch2}, ""},
	}
	for _, r := range rows {
		rec := &recTB{TB: t}
		w := newIdWalk(rec, r.name, map[string]bool{})
		w.walk(reflect.ValueOf(r.src), reflect.ValueOf(r.c), "probe")
		w.finish()
		switch {
		case r.want == "" && len(rec.errs) != 0:
			t.Errorf("%s: the oracle reported %q, want none", r.name, rec.errs)
		case r.want != "" && (len(rec.errs) != 1 || !strings.Contains(rec.errs[0], r.want)):
			t.Errorf("%s: the oracle reported %q, want one error naming %q", r.name, rec.errs, r.want)
		}
	}
	// under the allowance, in every key order: the shared config Side and
	// the live list's copy walk clean; two source Sides merged into one
	// copy, one source Side copied twice, or the shared Side or the copy
	// also met at a position the allowance does not name, are one error each
	s0, s1, cp, cp2 := []int{2}, []int{0}, []int{2}, []int{2}
	type idStep struct {
		path string
		s, c []int
	}
	cfg0, cfg1 := idStep{"cfg.RunSpec.Net.Partitions[0].Side", s0, s0}, idStep{"cfg.RunSpec.Net.Partitions[1].Side", s1, s1}
	for _, r := range []struct {
		name  string
		steps []idStep
		// want is the alternatives the one error may name: the row passes
		// when every substring of one alternative is in the error. A
		// single-text row names one alternative of one substring.
		want [][]string
	}{
		{"allowed split", []idStep{cfg0, cfg1, {"parts[0].Side", s0, cp}, {"parts[1].Side", s1, cp2}}, nil},
		{"merge under the allowance", []idStep{cfg0, cfg1, {"parts[0].Side", s0, cp}, {"parts[1].Side", s1, cp}}, [][]string{{"are one object"}}},
		// the oracle names this row's split by key order: with the shared
		// config Side walked first the second copy is the allowance's third
		// position ("is two copies in the clone"), with a copy walked first
		// the pair is not the allowance's ("is two objects in the clone"),
		// so the want carries both full texts, each as the text around the
		// copies' addresses it cites (which vary with the heap), and either
		// copy can be the one reported first
		{"two copies under the allowance", []idStep{cfg0, {"parts[0].Side", s0, cp}, {"parts[1].Side", s0, cp2}},
			[][]string{
				{"one source []int is two objects in the clone", "; the cloner must copy it once (a dropped memo)"},
				{"one source []int is two copies in the clone", "; idSplitOK allows one shared object and one copy, never two copies"},
			}},
		// the allowed pair of positions, but the config's Side copied too
		{"two copies at the allowed positions", []idStep{{"cfg.RunSpec.Net.Partitions[0].Side", s0, cp2}, {"parts[0].Side", s0, cp}}, [][]string{{"is two copies in the clone"}}},
		// the shared Side met at a third position, and again at the config
		{"a shared Side also met elsewhere", []idStep{cfg0, {"parts[0].Side", s0, cp}, {"nodes[0].x", s0, s0}, {"cfg.RunSpec.Net.Partitions[5].Side", s0, s0}}, [][]string{{"is two objects in the clone"}}},
		// the copy met at a third position the allowance does not name
		{"the copy also met elsewhere", []idStep{cfg0, {"parts[0].Side", s0, cp}, {"nodes[0].x", s0, cp}}, [][]string{{"is two objects in the clone"}}},
	} {
		for _, order := range idPermutations(len(r.steps)) {
			rec := &recTB{TB: t}
			used := map[string]bool{}
			w := newIdWalk(rec, r.name, used)
			var paths []string
			for _, i := range order {
				st := r.steps[i]
				paths = append(paths, st.path)
				w.walk(reflect.ValueOf(st.s), reflect.ValueOf(st.c), st.path)
			}
			w.finish()
			switch {
			case len(r.want) == 0 && (len(rec.errs) != 0 || !used["cfg.RunSpec.Net.Partitions[*].Side | parts[*].Side"]):
				t.Errorf("%s, walked %v: the oracle reported %q and used %v, want no error and the allowance used", r.name, paths, rec.errs, used)
			case len(r.want) != 0 && (len(rec.errs) != 1 || !idWantNamed(rec.errs[0], r.want)):
				t.Errorf("%s, walked %v: the oracle reported %q, want one error naming one of %q", r.name, paths, rec.errs, r.want)
			}
		}
	}
	// the split allowance matches its own pair at any index, in either
	// order, and nothing else
	if k := idSplitKey("parts[2].Side", "cfg.RunSpec.Net.Partitions[0].Side"); idSplitOK[k] == "" {
		t.Errorf("idSplitKey(parts[2].Side, cfg.RunSpec.Net.Partitions[0].Side) = %q, not an idSplitOK key", k)
	}
	for _, pr := range [][2]string{{"parts[2].Side", "nodes[0].fds[3].f"}, {"parts[0].Side", "parts[1].Side"}, {"byName[n0]", "nodes[0]"}} {
		if k := idSplitKey(pr[0], pr[1]); idSplitOK[k] != "" {
			t.Errorf("idSplitKey(%s, %s) = %q matches idSplitOK: the allowance must name its one pair", pr[0], pr[1], k)
		}
	}
	// and an entry no split matched is stale, one error per entry
	rec := &recTB{TB: t}
	checkIdSplitUsed(rec, map[string]bool{})
	if len(rec.errs) != len(idSplitOK) {
		t.Errorf("checkIdSplitUsed with nothing used reported %q, want one stale error per idSplitOK entry (%d)", rec.errs, len(idSplitOK))
	}
	rec = &recTB{TB: t}
	all := map[string]bool{}
	for k := range idSplitOK {
		all[k] = true
	}
	if checkIdSplitUsed(rec, all); len(rec.errs) != 0 {
		t.Errorf("checkIdSplitUsed with every entry used reported %q", rec.errs)
	}
}

// idPermutations lists every order of 0..n-1.
func idPermutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range idPermutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			out = append(out, append(append(append([]int{}, p[:i]...), n-1), p[i:]...))
		}
	}
	return out
}

// TestSimCloneWalkRecordsSpareCap pins objWalk on an empty slice with spare
// capacity: it is an object the disjointness check must see (a source and
// a fork sharing rbuf[len:] after a full read append into one array), but
// not a non-empty witness for the depth rule.
func TestSimCloneWalkRecordsSpareCap(t *testing.T) {
	buf := make([]byte, 0, 8)
	w := newObjWalk(t, map[reflect.Type]string{}, map[string]bool{})
	w.walk(reflect.ValueOf(struct{ B []byte }{buf}), "probe")
	if _, ok := w.objs[objKey{reflect.TypeOf(buf), reflect.ValueOf(buf).Pointer()}]; !ok {
		t.Errorf("the walk did not record an empty slice with capacity %d: a shared spare array would be invisible to checkDisjoint", cap(buf))
	}
	if w.seen["probe.B"] {
		t.Errorf("an empty slice counted as seen non-empty for the depth rule")
	}
}
