package host

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Determinism of the crash scope's image across modes (crash-torn plan,
// PR A): a plan run that names a crash-point gets the image the seeded run
// got there when the live disk there is the same in both runs, and a
// candidate the image does not follow changes nothing the guest or the
// live disk sees.

// csCrashLine is one trace line of a scope's crash: its power-loss line,
// the image's "disk crash:" line and its survive line, without the time.
var csCrashLine = regexp.MustCompile(`(?m)^\S+ n\d+\.\d+ +(crash scope: power loss .*|disk crash: .*|crash scope: \d+ files, .*)$`)

// csCrashes is the trace's scope crashes in order, each its three lines
// (csCrashLine) joined by newlines.
func csCrashes(t *testing.T, tr []byte) []string {
	t.Helper()
	var ls []string
	for _, m := range csCrashLine.FindAllSubmatch(tr, -1) {
		ls = append(ls, string(m[1]))
	}
	if len(ls)%3 != 0 {
		t.Fatalf("%d crash lines, want 3 per crash:\n%s", len(ls), strings.Join(ls, "\n"))
	}
	var out []string
	for i := 0; i < len(ls); i += 3 {
		if !strings.HasPrefix(ls[i], "crash scope: power loss") || !strings.HasPrefix(ls[i+1], "disk crash:") {
			t.Fatalf("crash lines out of order: %q", ls[i:i+3])
		}
		out = append(out, strings.Join(ls[i:i+3], "\n"))
	}
	return out
}

// crashPlanArm is a plan holding a crash-point at each op of ks on node 0.
func crashPlanArm(ks ...int) *Arm {
	a := &Arm{On: "never-printed", OpsVersion: maxPlanVersion}
	for _, k := range ks {
		a.Ops = append(a.Ops, FaultEvent{Kind: FCrashPoint, Nodes: []int{0}, Op: k})
	}
	return a
}

// TestCrashScopePlanImageEqualsSeeded (T4): on a torn disk, two scopes with
// two writable mappings of one file, a store stored back between two
// candidates and unsynced writes. Per seed the seeded run's points k1 and
// k2, then plans {k1,k2}, {k2} and {k1}: each scope that crashes in the
// plan run has the seeded run's power-loss, "disk crash:" and survive
// lines, returns the seeded k and leaves the seeded directory digest. The
// "only scope 2's point" row checks that scope 2's image does not depend
// on scope 1's image having drawn first (each image has its own stream).
// It holds given the same live disk at scope 2's point: the image's crash
// draws over every unsynced sector of the whole disk, so scope 1's
// leftovers (its grafted tree in one run, its live tree in the other)
// would change scope 2's draws and outcome. pscope removes /tmp/s durably
// before scope 2 for that reason; a guest that keeps it fails this test.
// So this is not a general multi-scope shrink property: a plan that drops
// scope 1's point can change scope 2's outcome when scope 1 left state.
func TestCrashScopePlanImageEqualsSeeded(t *testing.T) {
	for seed := uint64(1); seed <= 16; seed++ {
		sd := csRunWith(t, "pscope", seed, CrashSeeded, nil, withDisk(tornPlain))
		if len(sd.OpFaults) != 2 {
			t.Fatalf("seed %d: seeded OpFaults=%+v, want two crash-points", seed, sd.OpFaults)
		}
		sm, sc := csResult(t, sd), csCrashes(t, sd.Trace)
		k1, k2 := sd.OpFaults[0].Op, sd.OpFaults[1].Op
		if len(sc) != 2 || sm["k1"] != strconv.Itoa(k1) || sm["k2"] != strconv.Itoa(k2) {
			t.Fatalf("seed %d: seeded k1=%s k2=%s, %d crashes; want %d %d, 2", seed, sm["k1"], sm["k2"], len(sc), k1, k2)
		}
		for _, row := range []struct {
			name   string
			ks     []int
			scopes []int // the seeded scopes (0, 1) the plan run crashes
		}{
			{"both points", []int{k1, k2}, []int{0, 1}},
			{"only scope 2's point", []int{k2}, []int{1}},
			{"only scope 1's point", []int{k1}, []int{0}},
		} {
			pr := csRunWith(t, "pscope", seed, CrashPlan, crashPlanArm(row.ks...), withDisk(tornPlain))
			pm, pc := csResult(t, pr), csCrashes(t, pr.Trace)
			if len(pc) != len(row.scopes) {
				t.Errorf("seed %d, %s: %d crashes, want %d", seed, row.name, len(pc), len(row.scopes))
				continue
			}
			for i, si := range row.scopes {
				if pc[i] != sc[si] {
					t.Errorf("seed %d, %s: scope %d crashed as\n%s\nwant the seeded run's\n%s", seed, row.name, si+1, pc[i], sc[si])
				}
				key, dig := []string{"k1", "k2"}[si], []string{"s", "t"}[si]
				if pm[key] != sm[key] || pm[dig] != sm[dig] {
					t.Errorf("seed %d, %s: scope %d %s=%s %s=%s, want the seeded %s and %s", seed, row.name, si+1, key, pm[key], dig, pm[dig], sm[key], sm[dig])
				}
			}
		}
	}
}

// csNoPull is pscope's o1 when nothing but the guest's own stores reached
// mapping b: b[0] 0 (a's 'A' not pushed), b[1000] 'B', a[1000] 'C',
// b[2000] 0, after each of the four candidates it notes.
const csNoPull = "0.66.67.0,0.66.67.0,0.66.67.0,0.66.67.0"

// TestCrashScopeNoLiveEffect (T6): what the guest sees before crash_end is
// the same under CrashSeeded as under CrashPlan with no point, on every
// seed: a second mapping of the file a candidate's image was pulled from
// (pscope's o1, o2), and a parent's read of a file its child stored to
// through a mapping and never synced (pkid's read). The image's pull must
// change the image only. pkid's read is compared across the two modes, not
// with a fixed byte: the simulator moves a mapped store to the page cache
// only at a pull (MMAP.md), so the read is 0 in both today, while on Linux
// the child's MAP_SHARED store is in the shared page cache at once and the
// read would be 'K'; a later coherence fix changes both modes alike.
func TestCrashScopeNoLiveEffect(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		s := csResult(t, csRunWith(t, "pscope", seed, CrashSeeded, nil, withDisk(tornPlain)))
		p := csResult(t, csRunWith(t, "pscope", seed, CrashPlan, nil, withDisk(tornPlain)))
		if s["o1"] != csNoPull || p["o1"] != csNoPull || s["o2"] != p["o2"] {
			t.Errorf("seed %d: o1 seeded %s, plan %s, want %s; o2 seeded %s, plan %s", seed, s["o1"], p["o1"], csNoPull, s["o2"], p["o2"])
		}
		ks := csResult(t, csExecRunMode(t, seed, CrashSeeded, "-mode", "pkid"))
		kp := csResult(t, csExecRunMode(t, seed, CrashPlan, "-mode", "pkid"))
		if ks["read"] != kp["read"] {
			t.Errorf("seed %d: the parent read byte %s (seeded, k=%s) and %s (plan) of a file its child stored to unsynced, want one byte", seed, ks["read"], ks["k"], kp["read"])
		}
	}
}

// csExecRunMode is csExecRun under crash mode m.
func csExecRunMode(t *testing.T, seed uint64, m CrashMode, args ...string) *Result {
	t.Helper()
	wasm := crashscopeExecWasm(t) // build before the deadline starts
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := csCfg("", seed, m, nil, func(c *Config) {
		c.Argv0 = SelfExe
		c.Args = func(int) []string { return args }
	})
	c.Fast, c.Ctx = true, ctx
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatalf("%v seed %d: %v", args, seed, err)
	}
	return r
}

// csArmedOffHash pins pscope's trace hash under CrashOff at seed 3 on a
// torn disk, recorded on origin/main 7b358f0aa before the image-only pull
// (H1: a run whose scope never crashes keeps its hash).
const csArmedOffHash = "15cf6438db146040c2db8bb8f54b7bbf9243c589a181522c7828042183fbf056"

// TestCrashScopeNoHelperHashes (T3): a guest that never arms has one trace
// hash under CrashOff, CrashSeeded and CrashPlan; a guest that arms under
// CrashOff keeps the hash pinned from main.
func TestCrashScopeNoHelperHashes(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		var hs []string
		for _, m := range []CrashMode{CrashOff, CrashSeeded, CrashPlan} {
			r := csRunWith(t, "noarm", seed, m, nil, withDisk(tornPlain))
			csResult(t, r)
			hs = append(hs, r.TraceHash)
		}
		if hs[0] != hs[1] || hs[1] != hs[2] {
			t.Errorf("seed %d: noarm hashes under off, seeded, plan: %v, want one", seed, hs)
		}
	}
	r := csRunWith(t, "pscope", 3, CrashOff, nil, withDisk(tornPlain))
	if r.TraceHash != csArmedOffHash {
		t.Errorf("pscope seed 3 under CrashOff: trace hash %s, want main's %s", r.TraceHash, csArmedOffHash)
	}
}
