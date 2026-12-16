package host

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Tests of the crash scope (crashscope.go); testdata/crashscope is the guest.

var (
	csOnce sync.Once
	csWasm []byte
)

func crashscopeWasm(t *testing.T) []byte {
	t.Helper()
	csOnce.Do(func() { csWasm = buildWasm(t, "./testdata/crashscope") })
	if csWasm == nil {
		t.Fatal("testdata/crashscope did not build")
	}
	return csWasm
}

// csRun runs the guest in mode at seed under crash mode m (and arm, nil =
// none), with a 30 s wall deadline (a livelock fails fast).
func csRun(t *testing.T, mode string, seed uint64, m CrashMode, arm *Arm) *Result {
	t.Helper()
	return csRunWith(t, mode, seed, m, arm, nil)
}

// csRunWith is csRun with the Config changed by f (nil = none) before the
// run.
func csRunWith(t *testing.T, mode string, seed uint64, m CrashMode, arm *Arm, f func(*Config)) *Result {
	t.Helper()
	wasm := crashscopeWasm(t) // build before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := csCfg(mode, seed, m, arm, f)
	c.Fast, c.Ctx = true, ctx
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatalf("mode %s seed %d: %v", mode, seed, err)
	}
	return r
}

// csCfg is the Config csRunWith runs, without its Harness.
func csCfg(mode string, seed uint64, m CrashMode, arm *Arm, f func(*Config)) Config {
	c := Config{RunSpec: RunSpec{Seed: seed, Nodes: 1, StopAt: 10 * time.Second, Net: DefaultNet(),
		Args: func(int) []string { return []string{"-mode", mode} }, Crash: m, Arm: arm}}
	if f != nil {
		f(&c)
	}
	return c
}

// csResult is the guest's RESULT line as key=value pairs.
func csResult(t *testing.T, r *Result) map[string]string {
	t.Helper()
	for _, l := range guestLines(r.Trace) {
		if _, rest, ok := strings.Cut(l, " RESULT "); ok {
			if strings.HasPrefix(rest, "ERR") {
				t.Fatalf("guest: %s", rest)
			}
			out := map[string]string{}
			for _, f := range strings.Fields(rest) {
				k, v, _ := strings.Cut(f, "=")
				out[k] = v
			}
			return out
		}
	}
	t.Fatalf("no RESULT line in\n%s", r.Trace)
	return nil
}

func csInt(t *testing.T, m map[string]string, k string) int {
	t.Helper()
	v, err := strconv.Atoi(m[k])
	if err != nil {
		t.Fatalf("%s=%q: %v", k, m[k], err)
	}
	return v
}

// TestCrashScopeLosesUnsynced: the guest writes A, syncs it and the
// directory (candidate 4), then writes B unsynced (candidates 5 and 6) and
// ends the scope. Over 200 seeds: k is in 1..6 and each value occurs; every
// image after the syncs holds A; an image taken after B's write (k = 6)
// loses B on some seed, so the image did lose power; the live disk held B
// until crash_end; each crash is one "disk crash:" line and one crash-point.
// On a host without the scope the guest does not instantiate.
func TestCrashScopeLosesUnsynced(t *testing.T) {
	seen := map[int]bool{}
	lostAtEnd := false
	for seed := uint64(1); seed <= 200; seed++ {
		r := csRun(t, "lose", seed, CrashSeeded, nil)
		m := csResult(t, r)
		k, sync, n := csInt(t, m, "k"), csInt(t, m, "sync"), csInt(t, m, "n")
		if sync != 4 || n != 6 {
			t.Fatalf("seed %d: marks sync=%d n=%d, want 4 and 6 (create, write, fsync, dir fsync; create, write)", seed, sync, n)
		}
		if k < 1 || k > n {
			t.Fatalf("seed %d: k=%d outside 1..%d", seed, k, n)
		}
		seen[k] = true
		if m["liveB"] != "true" {
			t.Errorf("seed %d: B was not on the live disk before crash_end", seed)
		}
		if k >= sync && m["A"] != `"aaaa"` {
			t.Errorf("seed %d: k=%d is past the syncs (mark %d) and A=%s, want \"aaaa\"", seed, k, sync, m["A"])
		}
		if k == n && m["B"] == "-" {
			lostAtEnd = true
		}
		if r.DiskCrashes != 1 {
			t.Errorf("seed %d: DiskCrashes=%d, want 1", seed, r.DiskCrashes)
		}
		if len(r.OpFaults) != 1 || r.OpFaults[0].Kind != FCrashPoint || r.OpFaults[0].Op != k || !slices.Equal(r.OpFaults[0].Nodes, []int{0}) {
			t.Errorf("seed %d: OpFaults=%+v, want one crash-point at op %d on node 0", seed, r.OpFaults, k)
		}
		if want := fmt.Sprintf("crash scope: power loss after disk op %d of %d", k, n); !strings.Contains(string(r.Trace), want) {
			t.Errorf("seed %d: no %q line", seed, want)
		}
	}
	for k := 1; k <= 6; k++ {
		if !seen[k] {
			t.Errorf("k=%d never chosen in 200 seeds", k)
		}
	}
	if !lostAtEnd {
		t.Error("no image taken after B's write lost B: the image did not lose power")
	}
}

// TestCrashScopeUniform: over 400 seeds of a 20-candidate scope every k in
// 1..20 occurs and none outside (a value is missed with probability below
// 20*(19/20)^400 < 3e-8).
func TestCrashScopeUniform(t *testing.T) {
	count := map[int]int{}
	for seed := uint64(1); seed <= 400; seed++ {
		m := csResult(t, csRun(t, "uniform", seed, CrashSeeded, nil))
		if n := csInt(t, m, "n"); n != 20 {
			t.Fatalf("seed %d: n=%d, want 20", seed, n)
		}
		count[csInt(t, m, "k")]++
	}
	for k := range count {
		if k < 1 || k > 20 {
			t.Errorf("k=%d outside 1..20", k)
		}
	}
	for k := 1; k <= 20; k++ {
		if count[k] == 0 {
			t.Errorf("k=%d never chosen: %v", k, count)
		}
	}
}

// TestCrashScopeDeterministic: the same seed gives the same k and trace.
func TestCrashScopeDeterministic(t *testing.T) {
	a, b := csRun(t, "lose", 7, CrashSeeded, nil), csRun(t, "lose", 7, CrashSeeded, nil)
	if a.TraceHash != b.TraceHash || csResult(t, a)["k"] != csResult(t, b)["k"] {
		t.Fatalf("seed 7 twice: hashes %s %s", a.TraceHash, b.TraceHash)
	}
}

// TestCrashScopeStreams: the scope draws nothing from the live disk's
// stream (the reservoir and the image have streams of their own, R10): after
// the same guest under CrashSeeded and under CrashOff, the live disk's
// stream is at the same position.
func TestCrashScopeStreams(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		on, off := csRun(t, "lose", seed, CrashSeeded, nil), csRun(t, "lose", seed, CrashOff, nil)
		if x, y := on.Disks[0].Rng().Uint64(), off.Disks[0].Rng().Uint64(); x != y {
			t.Fatalf("seed %d: the live disk's next draw is %x with the scope, %x without", seed, x, y)
		}
		// Two torn images per run, each pulled from two mappings: the
		// images draw from crashImageAt(k), never the live disk's stream.
		on = csRunWith(t, "pscope", seed, CrashSeeded, nil, withDisk(tornPlain))
		off = csRunWith(t, "pscope", seed, CrashOff, nil, withDisk(tornPlain))
		if x, y := on.Disks[0].Rng().Uint64(), off.Disks[0].Rng().Uint64(); x != y || on.DiskCrashes != 2 {
			t.Fatalf("pscope seed %d: the live disk's next draw is %x with the scope, %x without; %d crashes, want 2", seed, x, y, on.DiskCrashes)
		}
	}
}

// TestCrashCandidateOps: one call of each kind inside a scope moves
// crash_mark by its crashCalls row (1 for a candidate, 0 otherwise); a
// stdout write, a failed call, an open of an existing name without
// truncation and a read-only open are not candidates. Every diskCalls name
// has a crashCalls row.
func TestCrashCandidateOps(t *testing.T) {
	for name := range diskCalls {
		if _, ok := crashCalls[name]; !ok {
			t.Errorf("diskCalls has %s, crashCalls has no row for it", name)
		}
	}
	r := csRun(t, "ops", 1, CrashSeeded, nil)
	got := map[string]int{}
	for _, l := range guestLines(r.Trace) {
		if _, rest, ok := strings.Cut(l, " OP "); ok {
			f := strings.Fields(rest)
			d, _ := strconv.Atoi(f[1])
			got[f[0]] = d
		}
	}
	notCandidate := map[string]bool{"path_open+existing": true, "path_open+read": true, "fd_write+stdout": true, "failed+unlink": true}
	unexercised := map[string]bool{"fd_tell": true, "path_filestat_set_times": true, "fd_filestat_set_times": true}
	exercised := map[string]bool{}
	for op, d := range got {
		base, _, _ := strings.Cut(op, "+")
		exercised[base] = true
		want := 0
		if crashCalls[base] && !notCandidate[op] {
			want = 1
		}
		if base == "failed" {
			want = 0
		} else if _, ok := crashCalls[base]; !ok {
			t.Errorf("op %s: no crashCalls row %s", op, base)
		}
		if d != want {
			t.Errorf("op %s moved crash_mark by %d, want %d", op, d, want)
		}
	}
	for name := range crashCalls {
		if !exercised[name] && !unexercised[name] {
			t.Errorf("crashCalls row %s is not exercised by the guest", name)
		}
	}
	if len(got) < 25 {
		t.Errorf("only %d OP lines: %v", len(got), got)
	}
}

// TestCrashScopePlan: under CrashPlan the image is taken at the plan's
// crash-point op and nowhere else, and the run records exactly that
// crash-point; with no crash-point for a scope that had candidates,
// crash_end returns 0 (noCrashPlan) so the helper stays silent; a scope
// with no candidates answers noCrashEmpty under CrashSeeded and -1 under
// CrashPlan (TestCrashScopeEmptySeeded).
func TestCrashScopePlan(t *testing.T) {
	plan := &Arm{On: "never-printed", OpsVersion: maxPlanVersion, Ops: []FaultEvent{{Kind: FCrashPoint, Nodes: []int{0}, Op: 7}}}
	for seed := uint64(1); seed <= 5; seed++ {
		r := csRun(t, "uniform", seed, CrashPlan, plan)
		if k := csInt(t, csResult(t, r), "k"); k != 7 {
			t.Errorf("seed %d: k=%d, want the plan's 7", seed, k)
		}
		if len(r.OpFaults) != 1 || r.OpFaults[0].Kind != FCrashPoint || r.OpFaults[0].Op != 7 {
			t.Errorf("seed %d: OpFaults=%+v, want exactly one crash-point at 7", seed, r.OpFaults)
		}
		for _, a := range []*Arm{nil, {On: "never-printed", OpsVersion: maxPlanVersion, Ops: []FaultEvent{{Kind: FDiskEIO, Nodes: []int{0}, Op: 1000}}}} {
			r := csRun(t, "uniform", seed, CrashPlan, a)
			if k := csInt(t, csResult(t, r), "k"); k != noCrashPlan {
				t.Errorf("seed %d, arm %v: k=%d, want %d (no crash-point in the plan)", seed, a, k, noCrashPlan)
			}
			if len(r.OpFaults) != 0 || r.DiskCrashes != 0 {
				t.Errorf("seed %d, arm %v: OpFaults=%+v DiskCrashes=%d, want none", seed, a, r.OpFaults, r.DiskCrashes)
			}
		}
	}
	// Two scopes under CrashPlan with a point only in the second: the first
	// returns noCrashPlan (0) and the second crashes at its planned op.
	plan2 := &Arm{On: "never-printed", OpsVersion: maxPlanVersion, Ops: []FaultEvent{{Kind: FCrashPoint, Nodes: []int{0}, Op: 8}}}
	m2 := csResult(t, csRun(t, "twouni", 1, CrashPlan, plan2))
	if k1, k2 := csInt(t, m2, "k1"), csInt(t, m2, "k2"); k1 != noCrashPlan || k2 != 8 {
		t.Errorf("twouni under CrashPlan (op 8): k1=%d k2=%d, want %d and 8", k1, k2, noCrashPlan)
	}
	// A scope with zero candidates: TestCrashScopeEmptySeeded.
}

// TestCrashScopeEmptySeeded: crash_end's no-crash answers are apart. A scope
// that counted no candidate answers -2 (noCrashEmpty) under CrashSeeded,
// where a crash was wanted and the guest's write gave it nothing to follow,
// and -1 under CrashOff and under CrashPlan (an empty plan is the baseline
// a shrink re-runs): the guest can fail a store that wrote nothing without
// failing the baseline. A CrashPlan scope with candidates and no
// crash-point in the plan answers 0 (TestCrashScopePlan). A failed graft
// answers below -2 (TestCrashScopeGraftFailed), so no errno of the disk
// model (a uint16) encodes to -1 or -2.
func TestCrashScopeEmptySeeded(t *testing.T) {
	const noCrashLn = "crash scope: no crash (0 disk ops in scope)"
	for _, tc := range []struct {
		mode CrashMode
		want int64 // crash_end's answer
		line bool  // the trace holds noCrashLn; CrashOff traces no crash scope line
	}{
		{CrashSeeded, -2, true},
		{CrashPlan, -1, true},
		{CrashOff, -1, false},
	} {
		r := csRun(t, "armdir", 1, tc.mode, nil)
		m := csResult(t, r)
		k := int64(csInt(t, m, "k"))
		if m["arm"] != "0" || k != tc.want {
			t.Errorf("zero-candidate scope under %v: arm=%s k=%d, want 0 and %d", tc.mode, m["arm"], k, tc.want)
		}
		if r.DiskCrashes != 0 || len(r.OpFaults) != 0 {
			t.Errorf("zero-candidate scope under %v: DiskCrashes=%d OpFaults=%+v, want none", tc.mode, r.DiskCrashes, r.OpFaults)
		}
		if has, any := strings.Contains(string(r.Trace), noCrashLn), strings.Contains(string(r.Trace), "crash scope:"); has != tc.line || !tc.line && any {
			t.Errorf("zero-candidate scope under %v: the no-crash line present %v, any crash scope line %v; want %v and %v", tc.mode, has, any, tc.line, tc.line)
		}
	}
	none, empty := noCrash, noCrashEmpty // the bit patterns as values, read as the guest reads them
	if int64(none) != -1 || int64(empty) != -2 || noCrashPlan != 0 {
		t.Errorf("crash_end's answers: noCrash=%d noCrashEmpty=%d noCrashPlan=%d, want -1, -2 and 0", int64(none), int64(empty), noCrashPlan)
	}
	for e := uint64(1); e <= 1<<16-1; e++ { // every errno the disk model has (disk.Errno is a uint16)
		if crashErr(e) > -3 {
			t.Fatalf("crashErr(%d) = %d: a graft error would read as no crash or as an empty scope", e, crashErr(e))
		}
	}
}

// TestCrashScopeEndMatrix pins crash_end's c.ops > c.first guard across
// candidates {0, 1, 2} x position {first scope, after a scope with
// candidates} x mode {CrashSeeded, CrashPlan with no point for the scope}.
// Under CrashSeeded: 0 candidates returns -2 (noCrashEmpty), 1 returns
// first+1, 2 returns in first+1..first+2. Under CrashPlan with no point for
// the tested scope (empty plan, or a point only in the prior scope): 0
// candidates returns -1 even when c.first > 0, and 1 or 2 candidates
// returns 0 (noCrashPlan).
func TestCrashScopeEndMatrix(t *testing.T) {
	type posCase struct {
		name  string // position label
		prior int    // candidates in the preceding scope; 0 = first scope
	}
	type modeCase struct {
		name string    // mode label
		mode CrashMode // host crash mode for the run
		arm  *Arm      // plan passed to Config.Arm; nil = none
		only int       // if > 0, run only when prior == only
	}
	priorPlan := &Arm{On: "never-printed", OpsVersion: maxPlanVersion, Ops: []FaultEvent{{Kind: FCrashPoint, Nodes: []int{0}, Op: 1}}}
	positions := []posCase{
		{"first", 0},
		{"after_prior", 3},
	}
	modes := []modeCase{
		{"seeded", CrashSeeded, nil, 0},
		{"plan_none", CrashPlan, nil, 0},
		{"plan_prior_only", CrashPlan, priorPlan, 3},
	}
	for _, pos := range positions {
		for _, ops := range []int{0, 1, 2} {
			for _, mc := range modes {
				if mc.only > 0 && pos.prior != mc.only {
					continue
				}
				name := fmt.Sprintf("%s/ops=%d/%s", pos.name, ops, mc.name)
				t.Run(name, func(t *testing.T) {
					r := csRunWith(t, "nops", 1, mc.mode, mc.arm, func(c *Config) {
						c.Args = func(int) []string {
							return []string{"-mode", "nops", "-prior", strconv.Itoa(pos.prior), "-ops", strconv.Itoa(ops)}
						}
					})
					m := csResult(t, r)
					first, n, k := csInt(t, m, "first"), csInt(t, m, "n"), csInt(t, m, "k")
					if first != pos.prior || n != pos.prior+ops {
						t.Fatalf("first=%d n=%d, want %d and %d", first, n, pos.prior, pos.prior+ops)
					}
					wantCrashes := 0
					if pos.prior > 0 && (mc.mode == CrashSeeded || mc.arm != nil) {
						wantCrashes = 1
					}
					switch {
					case ops == 0:
						want := "-1" // CrashPlan: nothing to crash after and no point to reach
						if mc.mode == CrashSeeded {
							want = "-2" // noCrashEmpty: a crash was wanted, the scope gave it nothing to follow
						}
						if strconv.Itoa(k) != want {
							t.Errorf("k=%d, want %s (0 candidates)", k, want)
						}
					case mc.mode == CrashSeeded:
						wantCrashes++
						if k < first+1 || k > n {
							t.Errorf("k=%d, want in %d..%d (CrashSeeded, %d candidates)", k, first+1, n, ops)
						}
					case mc.mode == CrashPlan:
						if k != noCrashPlan {
							t.Errorf("k=%d, want %d (CrashPlan with no point for %d-candidate scope)", k, noCrashPlan, ops)
						}
					}
					if r.DiskCrashes != wantCrashes || len(r.OpFaults) != wantCrashes {
						t.Errorf("DiskCrashes=%d len(OpFaults)=%d, want %d", r.DiskCrashes, len(r.OpFaults), wantCrashes)
					}
				})
			}
		}
	}
}

// TestCrashScopeOff: under CrashOff the helper's calls do nothing: no
// crash, every write survives, crash_mark stays 0, no trace line.
func TestCrashScopeOff(t *testing.T) {
	r := csRun(t, "lose", 3, CrashOff, nil)
	m := csResult(t, r)
	if m["k"] != "-1" || m["sync"] != "0" || m["n"] != "0" || m["A"] != `"aaaa"` || m["B"] != `"bbbb"` {
		t.Errorf("CrashOff result %v", m)
	}
	if r.DiskCrashes != 0 || len(r.OpFaults) != 0 || strings.Contains(string(r.Trace), "crash scope:") {
		t.Errorf("CrashOff: DiskCrashes=%d OpFaults=%v, or a crash scope line", r.DiskCrashes, r.OpFaults)
	}
}

// TestCrashScopeUnsetRefused: CrashUnset refuses a guest that imports
// crash_arm before it runs, and only such a guest; a mode outside the
// table is refused for every guest.
func TestCrashScopeUnsetRefused(t *testing.T) {
	_, err := Run(crashscopeWasm(t), Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: time.Second, Net: DefaultNet()}})
	if err == nil || !strings.Contains(err.Error(), "Config.Crash is unset") {
		t.Fatalf("CrashUnset with a crash_arm guest: err=%v", err)
	}
	if err := checkCrashImport(enospcretryWasm(t), CrashUnset); err != nil {
		t.Errorf("CrashUnset refused a guest without crash_arm: %v", err)
	}
	for _, m := range []CrashMode{CrashOff, CrashSeeded, CrashPlan} {
		if err := checkCrashImport(crashscopeWasm(t), m); err != nil {
			t.Errorf("%v refused: %v", m, err)
		}
	}
	if err := checkCrashImport(enospcretryWasm(t), CrashPlan+1); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

// TestCrashScopeOverlapBusy: a second crash_arm while a scope is open gets
// EBUSY; the root directory is refused with EINVAL.
func TestCrashScopeOverlapBusy(t *testing.T) {
	if m := csResult(t, csRun(t, "busy", 1, CrashSeeded, nil)); m["busy"] != strconv.Itoa(errnoBUSY) {
		t.Errorf("second arm: %v, want EBUSY %d", m, errnoBUSY)
	}
	if m := csResult(t, csRun(t, "root", 1, CrashSeeded, nil)); m["root"] != strconv.Itoa(errnoINVAL) {
		t.Errorf("arm of /: %v, want EINVAL %d", m, errnoINVAL)
	}
}

// TestCrashScopeSnapshotRefused: a run that opened a crash scope refuses a
// snapshot (the clone does not copy the scope's streams and image).
func TestCrashScopeSnapshotRefused(t *testing.T) {
	s := &Sim{crash: &simCrash{node: &node{name: "n0"}}}
	if _, err := s.snapshot(); err == nil || !strings.Contains(err.Error(), "crash scope") {
		t.Fatalf("snapshot with a crash scope: err=%v", err)
	}
	if err := (&Sim{}).crashSnapshotErr(); err != nil {
		t.Errorf("no scope: %v", err)
	}
}

// TestCrashScopeOtherFilesUntouched: an unsynced file outside the scope's
// directory is intact after the graft (only the directory is replaced).
func TestCrashScopeOtherFilesUntouched(t *testing.T) {
	for seed := uint64(1); seed <= 30; seed++ {
		if m := csResult(t, csRun(t, "other", seed, CrashSeeded, nil)); m["o"] != `"oooo"` {
			t.Fatalf("seed %d: /tmp/o=%s after the graft, want \"oooo\"", seed, m["o"])
		}
	}
}

// TestCrashScopeGraftDurable: the grafted tree is durable, so a second
// scope's image holds what the first left (X after scope 2 equals X after
// scope 1), on some seed X survived scope 1, and a write between the
// scopes is not a candidate.
func TestCrashScopeGraftDurable(t *testing.T) {
	kept := false
	for seed := uint64(1); seed <= 60; seed++ {
		m := csResult(t, csRun(t, "twice", seed, CrashSeeded, nil))
		if m["x1"] != m["x2"] {
			t.Errorf("seed %d: X after scope 1 = %s, after scope 2 = %s", seed, m["x1"], m["x2"])
		}
		if m["closed"] != "0" {
			t.Errorf("seed %d: a write with no scope open moved crash_mark by %s", seed, m["closed"])
		}
		kept = kept || m["x1"] == `"xxxx"`
	}
	if !kept {
		t.Error("X never survived scope 1")
	}
}

// TestCrashModeNames: each mode's name, the zero value's and an unknown
// one's.
func TestCrashModeNames(t *testing.T) {
	want := map[CrashMode]string{CrashUnset: "unset", CrashOff: "off", CrashSeeded: "seeded", CrashPlan: "plan", CrashPlan + 1: "CrashMode(4)"}
	for m, w := range want {
		if m.String() != w {
			t.Errorf("CrashMode(%d).String() = %q, want %q", uint8(m), m.String(), w)
		}
	}
}

// TestHostExportsCrash: the four crash-scope imports are exported.
func TestHostExportsCrash(t *testing.T) {
	ex, err := HostExports()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"crash_arm", "crash_mark", "crash_end", "crash_faulted"} {
		if !slices.Contains(ex[ImportModule], n) {
			t.Errorf("%s.%s missing", ImportModule, n)
		}
	}
}

// TestCrashFaultedConfig: faultCapableConfig answers yes for every fault
// that can make a disk or network call return an error, and no for a run
// that configures none — the crash scope's power loss and the latency-only
// knobs included, which cannot fail a call. An unknown or empty answer
// fails closed: the zero Config answers no only because nothing fault-like
// is set anywhere in it.
func TestCrashFaultedConfig(t *testing.T) {
	clean := Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: time.Second, Net: DefaultNet(), Crash: CrashSeeded}}
	if clean.faultCapableConfig() {
		t.Error("a clean crash run (the power loss is its only fault) reads as fault-capable")
	}
	for _, tt := range []struct {
		name string
		f    func(*Config)
	}{
		{"Arm disk rate", func(c *Config) { c.Arm = &Arm{On: "=== RUN", Disk: disk.Mode{EIOProb: 0.01}} }},
		{"Arm net reset", func(c *Config) { c.Arm = &Arm{On: "=== RUN", Net: NetConfig{ResetProb: 0.01}} }},
		{"Arm MinDisk", func(c *Config) { c.Arm = &Arm{On: "=== RUN", MinDisk: true} }},
		{"Arm op disk-eio", func(c *Config) { c.Arm = &Arm{On: "=== RUN", Ops: []FaultEvent{{Kind: FDiskEIO, Op: 1}}} }},
		{"Plan kill", func(c *Config) { c.Plan = &Plan{Faults: []FaultEvent{{Kind: FKill}}} }},
		{"Plan op disk-eio", func(c *Config) { c.Plan = &Plan{Faults: []FaultEvent{{Kind: FDiskEIO, Op: 1}}} }},
		{"DiskFaults", func(c *Config) { c.DiskFaults = []DiskFault{{}} }},
		{"DiskPicks", func(c *Config) { c.DiskPicks = []DiskPick{{}} }},
		{"RandFaults", func(c *Config) { c.RandFaults = 1 }},
		{"RandKills", func(c *Config) { c.RandKills = 1 }},
		{"Kills", func(c *Config) { c.Kills = []Kill{{}} }},
		{"Disk EIOProb", func(c *Config) { c.Disk.EIOProb = 0.01 }},
		{"Disk ENOSPCProb", func(c *Config) { c.Disk.ENOSPCProb = 0.01 }},
		{"Disk LostFsyncProb", func(c *Config) { c.Disk.LostFsyncProb = 0.01 }},
		{"Net ResetProb", func(c *Config) { c.Net.ResetProb = 0.01 }},
		{"Net LossProb", func(c *Config) { c.Net.LossProb = 0.01 }},
		{"Net PartitionDrops", func(c *Config) { c.Net.PartitionDrops = true }},
		{"Net Partitions", func(c *Config) { c.Net.Partitions = []Partition{{}} }},
		{"Net RandPartitions", func(c *Config) { c.Net.RandPartitions = 1 }},
	} {
		c := clean
		tt.f(&c)
		if !c.faultCapableConfig() {
			t.Errorf("%s: faultCapableConfig = false, want true", tt.name)
		}
	}
	// Latency-only knobs, the crash mode, and a window or plan whose only
	// faults are crash-points (a recorded run's plan replays through Arm
	// with zero rates) count for nothing: none of them can fail a call.
	for _, tt := range []struct {
		name string
		f    func(*Config)
	}{
		{"Arm bare window", func(c *Config) { c.Arm = &Arm{On: "=== RUN"} }},
		{"Arm probe only", func(c *Config) { c.Arm = &Arm{On: "=== RUN", ProbeProb: 0.5} }},
		{"Arm crash-point only", func(c *Config) {
			c.Arm = &Arm{On: "=== RUN", Ops: []FaultEvent{{Kind: FCrashPoint, Op: 1, Nodes: []int{0}}}}
		}},
		{"Plan bare", func(c *Config) { c.Plan = &Plan{} }},
		{"Plan crash-point only", func(c *Config) { c.Plan = &Plan{Faults: []FaultEvent{{Kind: FCrashPoint, Op: 1, Nodes: []int{0}}}} }},
		{"Net DropProb", func(c *Config) { c.Net.DropProb = 0.01 }}, // a dropped segment retransmits: no call errors
		{"Disk FsyncLat", func(c *Config) { c.Disk.FsyncLat = time.Millisecond }},
		{"SlowDisks", func(c *Config) { c.SlowDisks = []SlowDisk{{}} }},
		{"SlowIOs", func(c *Config) { c.SlowIOs = []SlowIO{{}} }},
		{"Pauses", func(c *Config) { c.Pauses = []Pause{{}} }},
	} {
		c := clean
		tt.f(&c)
		if c.faultCapableConfig() {
			t.Errorf("%s: faultCapableConfig = true, want false: it cannot fail a call", tt.name)
		}
	}
}

// TestCrashFaultedInjected: a fault that has actually been injected answers
// yes even though the configuration walk would say no — the disk model's
// own injected-error counters and the fault window's recorded op faults.
func TestCrashFaultedInjected(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{Net: DefaultNet()}}}
	if s.faultCapable() {
		t.Error("a bare Sim reads as fault-capable")
	}
	fs := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 1)))
	s.disks = []*disk.FS{fs}
	if s.faultCapable() {
		t.Error("a disk with no injected error reads as fault-capable")
	}
	fs.Stats.EIOs = 2
	if !s.faultCapable() {
		t.Error("a disk with an injected EIO reads as not fault-capable")
	}
	fs.Stats.EIOs = 0
	s.arm = &armState{injected: []FaultEvent{{Kind: FNetDrop}}}
	if !s.faultCapable() {
		t.Error("a recorded op fault reads as not fault-capable")
	}
}

// TestCrashFaultedRun: the guest's raw crash_faulted answers 0 on a clean
// crash run (the power loss is its only fault) and on a replay of a plan
// whose only fault is a crash-point (B1: a plan re-run sets Arm, whose
// rates a plan replay leaves at zero), and 1 when the run's configuration
// holds a fault that can fail a disk or network call.
func TestCrashFaultedRun(t *testing.T) {
	r := csRun(t, "faulted", 1, CrashSeeded, nil)
	if got := csInt(t, csResult(t, r), "faulted"); got != 0 {
		t.Errorf("a clean crash run answered %d, want 0", got)
	}
	for i, f := range []func(*Config){
		func(c *Config) { c.Disk.EIOProb = 0.01 },
		func(c *Config) { c.Arm = &Arm{On: "=== RUN", Disk: disk.Mode{EIOProb: 0.01}} },
	} {
		r := csRunWith(t, "faulted", 1, CrashSeeded, nil, f)
		if got := csInt(t, csResult(t, r), "faulted"); got != 1 {
			t.Errorf("a run with fault source %d configured answered %d, want 1", i, got)
		}
	}
	for i, f := range []func(*Config){
		func(c *Config) {
			c.Crash = CrashPlan
			c.Plan = &Plan{Faults: []FaultEvent{{Kind: FCrashPoint, Op: 1, Nodes: []int{0}}}}
		},
	} {
		r := csRunWith(t, "faulted", 1, CrashSeeded, nil, f)
		if got := csInt(t, csResult(t, r), "faulted"); got != 0 {
			t.Errorf("fault source %d (a crash-point-only plan) answered %d, want 0", i, got)
		}
	}
}

// csDiskCrash parses an image's "disk crash:" line (csCrashes' second line).
func csDiskCrash(t *testing.T, line string) (keptSec, dirtySec, keptOps, journalOps, files int) {
	t.Helper()
	if n, err := fmt.Sscanf(line, "disk crash: sectors kept %d/%d, journal ops kept %d/%d, files %d", &keptSec, &dirtySec, &keptOps, &journalOps, &files); err != nil || n != 5 {
		t.Fatalf("disk crash line %q: %d fields, %v", line, n, err)
	}
	return keptSec, dirtySec, keptOps, journalOps, files
}

// TestCrashScopeTornImageUntornDisk (crash-torn plan T2): the live disk is
// untorn posix (Config.Disk's zero value, mangosim exec's disk), and the
// scope's image tears anyway (disk.FS.CrashImage), under TornOrdered: the
// live disk has no torn rule of its own (disk.Mode.imageTornProfile). tail
// syncs T at 512 bytes, then appends three sectors and writes C, unsynced
// (n = 7: create, write, fsync, dir fsync; append, create, write). Over
// 200 seeds, among the images taken after all of it (k = 7, about 200/7 of
// them): some keep an appended sector and some lose one, some keep C's name
// and some lose it; T's size ends at the kept prefix (512 bytes and 0
// sectors, 1024 and 1, 1536 and 2, 2048 and 3), never over a lost sector.
// Every image's "disk crash:" line reports what the guest then reads, and
// names the image's profile, ordered, and no filesystem (the live disk's
// is posix, which prints none). The image leaves the live disk alone: its
// stream's next draw is a CrashPlan run's with no point (no image), and
// its stats are that run's plus the crash_end count and the graft, which is
// one fsync per grafted file, one write per non-empty one, and the
// directory's fsync.
func TestCrashScopeTornImageUntornDisk(t *testing.T) {
	keptSec, lostSec, keptName, lostName := 0, 0, 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		on := csRun(t, "tail", seed, CrashSeeded, nil)
		off := csRun(t, "tail", seed, CrashPlan, nil) // a plan with no point: no image, no crash
		m, pm := csResult(t, on), csResult(t, off)
		k, n, tl, tk := csInt(t, m, "k"), csInt(t, m, "n"), csInt(t, m, "tl"), csInt(t, m, "tk")
		if k < 1 || k > 7 || n != 7 || csInt(t, m, "sync") != 4 {
			t.Fatalf("seed %d: k=%s sync=%s n=%s, want 1 <= k <= 7 with marks 4 and 7", seed, m["k"], m["sync"], m["n"])
		}
		if pm["k"] != "0" || pm["tl"] != "2048" || pm["tk"] != "3" || pm["C"] != `"cccc"` {
			t.Fatalf("seed %d: the plan run with no point left %v, want k=0 and the live tree", seed, pm)
		}
		if x, y := on.Disks[0].Rng().Uint64(), off.Disks[0].Rng().Uint64(); x != y {
			t.Fatalf("seed %d: the live disk's next draw is %x with the scope, %x under the plan with no point", seed, x, y)
		}
		files, writes := 0, 0 // the graft's: one fsync per file and one for the directory, one write per non-empty file
		if tl >= 0 {
			files++
		}
		if tl > 0 {
			writes++
		}
		if m["C"] != "-" {
			files++
		}
		if m["C"] == `"cccc"` || m["C"] == `"\x00\x00\x00\x00"` {
			writes++
		}
		sx, sy := on.Disks[0].Stats, off.Disks[0].Stats
		if sx.Writes-sy.Writes != writes || sx.Fsyncs-sy.Fsyncs != files+1 || sx.Crashes != 1 || sy.Crashes != 0 {
			t.Errorf("seed %d (k=%d, tl=%d, C=%s): live stats with the scope %+v, under the plan with no point %+v; want +%d writes, +%d fsyncs and +1 crash", seed, k, tl, m["C"], sx, sy, writes, files+1)
		}
		sx.Writes, sx.Fsyncs, sx.Crashes = sx.Writes-writes, sx.Fsyncs-files-1, 0
		if sx != sy {
			t.Errorf("seed %d: live stats with the scope, less the graft and the crash, %+v; under the plan with no point %+v", seed, sx, sy)
		}
		crashes := csCrashes(t, on.Trace)
		if len(crashes) != 1 {
			t.Fatalf("seed %d: %d crashes, want 1", seed, len(crashes))
		}
		sc := strings.Split(crashes[0], "\n") // the power-loss line, the image's "disk crash:" line, the survive line
		if len(sc) != 3 {
			t.Fatalf("seed %d: crash lines %q", seed, crashes[0])
		}
		if !strings.HasSuffix(sc[1], " profile=ordered") || strings.Contains(sc[1], " fs=") {
			t.Errorf("seed %d: %q: want the image's profile at its end, \" profile=ordered\", and no filesystem (the live disk's is posix, which prints none)", seed, sc[1])
		}
		ks, ds, ko, jo, _ := csDiskCrash(t, sc[1])
		if ks > ds || ko > jo || (k < 6 && m["C"] != "-") {
			t.Errorf("seed %d: %s with C=%s", seed, sc[1], m["C"])
		}
		switch k {
		case 5, 6, 7:
			if tk > 3 || tl != 512*(tk+1) {
				t.Errorf("seed %d: k=%d left T at %d bytes with %d of 3 appended sectors, want its size to end at the kept prefix: 512 and 0, 1024 and 1, 1536 and 2, 2048 and 3", seed, k, tl, tk)
			}
			if k == 5 && (ds != 3 || jo != 0 || m["C"] != "-") {
				t.Errorf("seed %d: after the append alone %s and C=%s, want 3 dirty sectors, no journal op and no C", seed, sc[1], m["C"])
			}
			if k >= 6 && (jo != 1 || (m["C"] == "-") != (ko == 0)) {
				t.Errorf("seed %d: %s and C=%s, want one journal op, kept exactly when C is there", seed, sc[1], m["C"])
			}
		}
		if k == 7 {
			if ds != 4 {
				t.Errorf("seed %d: %s, want 4 dirty sectors (T's three and C's one)", seed, sc[1])
			}
			if tk > 0 {
				keptSec++
			}
			if tk < 3 {
				lostSec++
			}
			if m["C"] != "-" {
				keptName++
			} else {
				lostName++
			}
		}
	}
	if keptSec == 0 || lostSec == 0 || keptName == 0 || lostName == 0 {
		t.Errorf("images taken after the tail and C (k = 7): an appended sector kept in %d and lost in %d, C's name kept in %d and lost in %d; want all four above zero", keptSec, lostSec, keptName, lostName)
	}
}
