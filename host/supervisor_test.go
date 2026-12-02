package host

import (
	"bytes"
	"cmp"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Tests of the supervisor restart (supervisor.go). Each guard of
// superviseExit has a test that fails when the guard is removed; the
// plan's test cells are in the plan document's "Test plan".

var (
	reSpawnLine = regexp.MustCompile(`(?m)^(\d+)\.(\d+) (n\d+\.\d+) +spawn$`)
	reSupLine   = regexp.MustCompile(`(?m)^(\d+)\.(\d+) sim +(SUPERVISOR .*)$`)
)

// traceAt is a trace line's virtual time.
func traceAt(sec, ns []byte) time.Duration {
	s, _ := strconv.ParseInt(string(sec), 10, 64)
	n, _ := strconv.ParseInt(string(ns), 10, 64)
	return time.Duration(s)*time.Second + time.Duration(n)
}

// spawns are the incarnations r spawned, "name@time", in trace order.
func spawns(r *Result) []string {
	var out []string
	for _, m := range reSpawnLine.FindAllSubmatch(r.Trace, -1) {
		out = append(out, fmt.Sprintf("%s@%v", m[3], traceAt(m[1], m[2])))
	}
	return out
}

// supLines are r's SUPERVISOR lines, "msg@time", in trace order.
func supLines(r *Result) []string {
	var out []string
	for _, m := range reSupLine.FindAllSubmatch(r.Trace, -1) {
		out = append(out, fmt.Sprintf("%s@%v", m[3], traceAt(m[1], m[2])))
	}
	return out
}

// supOn is c with the policy Delay delay, Max max.
func supOn(c Config, delay time.Duration, max int) Config {
	c.Supervisor = &SupervisorSpec{Delay: Dur(delay), Max: max}
	return c
}

// supRun runs the supervisor guest under c.
func supRun(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(supervisorWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// names drops the "@time" of spawns' entries.
func names(sp []string) []string {
	out := make([]string, len(sp))
	for i, s := range sp {
		out[i], _, _ = strings.Cut(s, "@")
	}
	return out
}

// hasSpawn reports whether r spawned incarnation name.
func hasSpawn(r *Result, name string) bool { return slices.Contains(names(spawns(r)), name) }

// The invariant: a server's self-exit with a failure code is followed,
// exactly Delay later, by a spawn of the next incarnation, announced by one
// SUPERVISOR line; off, the trace ends the node at its exit, and on, the
// trace up to the SUPERVISOR line is the trace without the policy.
func TestSupervisorRestartsSelfExit(t *testing.T) {
	c := supCfg(1, 1, "-exit", "0", "-after", "1s", "-code", "1")
	off := supRun(t, c)
	if !bytes.Contains(off.Trace, []byte("n0.0  exit 1\n")) || hasSpawn(off, "n0.1") || len(supLines(off)) != 0 {
		t.Fatalf("control: want n0.0 to exit 1 and stay dead without the policy, spawns %v\n%s", spawns(off), tail(off.Trace, 20))
	}
	on := supRun(t, supOn(c, 500*time.Millisecond, 1))
	sl := supLines(on)
	if len(sl) != 1 || !strings.HasPrefix(sl[0], "SUPERVISOR restart n0 inc=0 after 500ms exit=1@") {
		t.Fatalf("SUPERVISOR lines %q, want one for n0 inc=0", sl)
	}
	_, at, _ := strings.Cut(sl[0], "@")
	sp := spawns(on)
	exitAt, err := time.ParseDuration(at)
	if err != nil {
		t.Fatal(err)
	}
	if len(sp) != 2 || sp[1] != "n0.1@"+(exitAt+500*time.Millisecond).String() {
		t.Fatalf("spawns %v, want n0.0 and n0.1 500ms after %s", sp, at)
	}
	if !bytes.Contains(on.Trace, []byte("n0.1  | BOOT 1")) || bytes.Contains(on.Trace, []byte("n0.1  exit 1\n")) {
		t.Fatalf("n0.1 did not boot from the same disk and run to the end:\n%s", tail(on.Trace, 20))
	}
	i := bytes.Index(on.Trace, []byte("SUPERVISOR"))
	if j := bytes.LastIndexByte(on.Trace[:i], '\n') + 1; !bytes.Equal(on.Trace[:j], off.Trace[:j]) {
		t.Fatal("the trace before the SUPERVISOR line differs from the run without the policy")
	}
}

// A clean exit (0) is a shutdown and a guest's own exit 137 is excluded
// like a kill's: neither restarts; any other code does.
func TestSupervisorIgnoresCleanExit(t *testing.T) {
	for _, tc := range []struct {
		code    int
		restart bool
	}{{0, false}, {137, false}, {1, true}, {2, true}, {255, true}} {
		r := supRun(t, supOn(supCfg(1, 1, "-exit", "0", "-code", fmt.Sprint(tc.code)), 500*time.Millisecond, 3))
		if !bytes.Contains(r.Trace, []byte(fmt.Sprintf("n0.0  exit %d\n", tc.code))) {
			t.Fatalf("code %d: no exit line\n%s", tc.code, tail(r.Trace, 10))
		}
		if got := hasSpawn(r, "n0.1"); got != tc.restart || (len(supLines(r)) == 1) != tc.restart {
			t.Errorf("code %d: restarted=%v SUPERVISOR %q, want restart %v", tc.code, got, supLines(r), tc.restart)
		}
	}
}

// A host kill or power loss is not a self-exit: with no RestartAt the node
// stays dead, with the policy on.
func TestSupervisorIgnoresHostKill(t *testing.T) {
	for _, power := range []bool{false, true} {
		c := supOn(supCfg(1, 1, "-exit", ""), 500*time.Millisecond, 5)
		c.Kills = []Kill{{Node: 0, At: time.Second, PowerLoss: power}}
		r := supRun(t, c)
		if !bytes.Contains(r.Trace, []byte("n0.0  KILL")) {
			t.Fatalf("power=%v: control: no KILL line", power)
		}
		if sl := supLines(r); len(sl) != 0 || hasSpawn(r, "n0.1") {
			t.Errorf("power=%v: a host kill was supervised: %q, spawns %v", power, sl, spawns(r))
		}
	}
}

// Max binds across incarnations: the count lives on the Sim, not on the
// per-incarnation node. A guest that exits on every boot restarts Max times
// and then stays dead; a kill's own restart does not use up the budget.
func TestSupervisorMaxAcrossIncarnations(t *testing.T) {
	for _, max := range []int{1, 3} {
		r := supRun(t, supOn(supCfg(1, 1, "-exit", "0", "-exits", "-1"), 500*time.Millisecond, max))
		var want []string
		for i := 0; i <= max; i++ {
			want = append(want, fmt.Sprintf("n0.%d", i))
		}
		if got := names(spawns(r)); !slices.Equal(got, want) {
			t.Errorf("max %d: spawns %v, want %v", max, got, want)
		}
		if sl := supLines(r); len(sl) != max || !strings.HasPrefix(sl[max-1], fmt.Sprintf("SUPERVISOR restart n0 inc=%d ", max-1)) {
			t.Errorf("max %d: SUPERVISOR lines %q", max, sl)
		}
	}
	// n0.0 is killed at 500ms (before its exit) and restarted by the kill;
	// n0.1's exit is then the first supervised one.
	c := supOn(supCfg(1, 1, "-exit", "0", "-exits", "-1"), 500*time.Millisecond, 1)
	c.Kills = []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond}}
	r := supRun(t, c)
	if got := names(spawns(r)); !slices.Equal(got, []string{"n0.0", "n0.1", "n0.2"}) {
		t.Errorf("kill then exits: spawns %v, want n0.0 n0.1 n0.2", got)
	}
	if sl := supLines(r); len(sl) != 1 || !strings.HasPrefix(sl[0], "SUPERVISOR restart n0 inc=1 ") {
		t.Errorf("kill then exits: SUPERVISOR lines %q, want one for inc=1", sl)
	}
}

// The client (and any node id >= Servers) is never restarted; a server
// exiting in the same run is (the control).
func TestSupervisorClientNotRestarted(t *testing.T) {
	r := supRun(t, supOn(supCfg(2, 1, "-exit", "0,1"), 500*time.Millisecond, 1))
	if !bytes.Contains(r.Trace, []byte("n1.0  exit 1\n")) || !hasSpawn(r, "n0.1") {
		t.Fatalf("control: want the client to exit 1 and server n0 to restart, spawns %v", spawns(r))
	}
	if hasSpawn(r, "n1.1") || bytes.Contains(r.Trace, []byte("SUPERVISOR restart n1 ")) {
		t.Fatalf("the client was supervised: spawns %v, %q", spawns(r), supLines(r))
	}
}

// A forked child process (os/exec, proc.go) that exits with a failure code
// is not the node's service: exited runs for it too, but the policy ignores
// it.
func TestSupervisorForkedChildNotSupervised(t *testing.T) {
	r := procRun(t, supOn(procCfg(4, "codes"), 500*time.Millisecond, 5))
	if !regexp.MustCompile(`(?m) n0\.0/p\d+ +exit 3$`).Match(r.Trace) {
		t.Fatalf("control: no child exit 3\n%s", tail(r.Trace, 20))
	}
	if sl := supLines(r); len(sl) != 0 || hasSpawn(r, "n0.1") {
		t.Fatalf("a child's exit was supervised: %q, spawns %v", sl, spawns(r))
	}
}

// Kill and restart events of the plan and the supervisor's restart do not
// double up: a restart that finds the node running is a no-op, and a later
// kill (or power loss) of the supervised incarnation is the plan's, with its
// own RestartAt, never supervised.
func TestSupervisorWithKillRestart(t *testing.T) {
	// n0.0 exits ~1s (restart due ~1.5s); the kill at 1.2s finds it dead
	// and its restart at 1.4s spawns n0.1; the supervisor's is then a no-op.
	c := supOn(supCfg(1, 1, "-exit", "0"), 500*time.Millisecond, 5)
	c.Kills = []Kill{{Node: 0, At: 1200 * time.Millisecond, RestartAt: 1400 * time.Millisecond}}
	r := supRun(t, c)
	if got := spawns(r); !slices.Equal(got, []string{"n0.0@0s", "n0.1@1.4s"}) || len(supLines(r)) != 1 {
		t.Errorf("race: spawns %v, SUPERVISOR %q: want n0.1 once, from the kill's restart", got, supLines(r))
	}
	for _, power := range []bool{false, true} {
		c := supOn(supCfg(1, 1, "-exit", "0"), 500*time.Millisecond, 5)
		c.Kills = []Kill{{Node: 0, At: 3 * time.Second, RestartAt: 4 * time.Second, PowerLoss: power}}
		r := supRun(t, c)
		if got := names(spawns(r)); !slices.Equal(got, []string{"n0.0", "n0.1", "n0.2"}) {
			t.Errorf("power=%v: spawns %v, want n0.0 n0.1 n0.2", power, got)
		}
		if !bytes.Contains(r.Trace, []byte("n0.1  KILL")) || !bytes.Contains(r.Trace, []byte("n0.2  | BOOT 2")) {
			t.Errorf("power=%v: n0.1 was not killed or n0.2 did not boot from the disk\n%s", power, tail(r.Trace, 20))
		}
		if sl := supLines(r); len(sl) != 1 {
			t.Errorf("power=%v: SUPERVISOR lines %q, want only n0.0's", power, sl)
		}
	}
}

// The supervisor's restart belongs to the incarnation that exited: when a
// plan restart revives the node inside the delay, the pending supervisor
// event is a no-op even if the new incarnation is dead again when it fires.
// Review 828 on #445, probe (a): n0.0 exits ~1s (supervisor restart due
// ~1.5s); the kill at 1.2s finds it dead and its restart at 1.3s spawns
// n0.1; n0.1's permanent kill or power loss at 1.4s must leave it dead.
func TestSupervisorStaleAfterPermanentKill(t *testing.T) {
	for _, power := range []bool{false, true} {
		c := supOn(supCfg(1, 1, "-exit", "0"), 500*time.Millisecond, 1)
		c.Kills = []Kill{
			{Node: 0, At: 1200 * time.Millisecond, RestartAt: 1300 * time.Millisecond},
			{Node: 0, At: 1400 * time.Millisecond, PowerLoss: power},
		}
		r := supRun(t, c)
		if !bytes.Contains(r.Trace, []byte("n0.1  KILL")) {
			t.Fatalf("power=%v: control: n0.1 was not killed\n%s", power, tail(r.Trace, 20))
		}
		if got := spawns(r); !slices.Equal(got, []string{"n0.0@0s", "n0.1@1.3s"}) {
			t.Errorf("power=%v: spawns %v, want n0.0 and n0.1 only: n0.1's permanent kill was undone", power, got)
		}
		if sl := supLines(r); len(sl) != 1 || !strings.HasPrefix(sl[0], "SUPERVISOR restart n0 inc=0 ") {
			t.Errorf("power=%v: SUPERVISOR lines %q, want only n0.0's", power, sl)
		}
	}
}

// Max counts supervised exits (each has its SUPERVISOR line, which means
// "scheduled", not "spawned"): a later
// incarnation's self-exit that superviseExit did not take (Max spent) is
// not restarted by an earlier incarnation's pending event. Review 828 on
// #445, probe (b): every boot exits 1s in; n0.0's restart is due at 3s; the
// plan's kill at 1.1s and restart at 1.2s spawn n0.1, which exits at 2.2s
// with Max 1 spent.
func TestSupervisorStaleAfterLaterExit(t *testing.T) {
	c := supOn(supCfg(1, 1, "-exit", "0", "-exits", "-1", "-after", "1s"), 2*time.Second, 1)
	c.Kills = []Kill{{Node: 0, At: 1100 * time.Millisecond, RestartAt: 1200 * time.Millisecond}}
	r := supRun(t, c)
	if !bytes.Contains(r.Trace, []byte("n0.1  exit 1\n")) {
		t.Fatalf("control: n0.1 did not exit 1\n%s", tail(r.Trace, 20))
	}
	sl := supLines(r)
	if got := spawns(r); !slices.Equal(got, []string{"n0.0@0s", "n0.1@1.2s"}) {
		t.Errorf("spawns %v, want n0.0 and n0.1 only (Max 1, SUPERVISOR %q)", got, sl)
	}
	if len(sl) != 1 || !strings.HasPrefix(sl[0], "SUPERVISOR restart n0 inc=0 ") {
		t.Errorf("SUPERVISOR lines %q, want only n0.0's", sl)
	}
}

// With budget left, the later incarnation's own exit is supervised on its
// own clock: the stale event of n0.0 does not spawn, n0.1's does, Delay
// after n0.1's exit, so each spawn after a self-exit has its own line.
func TestSupervisorLaterExitOwnDelay(t *testing.T) {
	c := supOn(supCfg(1, 1, "-exit", "0", "-exits", "2", "-after", "1s"), 2*time.Second, 2)
	c.Kills = []Kill{{Node: 0, At: 1100 * time.Millisecond, RestartAt: 1200 * time.Millisecond}}
	r := supRun(t, c)
	sl := supLines(r)
	if len(sl) != 2 || !strings.HasPrefix(sl[1], "SUPERVISOR restart n0 inc=1 ") {
		t.Fatalf("SUPERVISOR lines %q, want n0.0's and n0.1's", sl)
	}
	_, at, _ := strings.Cut(sl[1], "@")
	exitAt, err := time.ParseDuration(at)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"n0.0@0s", "n0.1@1.2s", "n0.2@" + (exitAt + 2*time.Second).String()}
	if got := spawns(r); !slices.Equal(got, want) {
		t.Errorf("spawns %v, want %v: n0.2 2s after n0.1's exit at %s, none from n0.0's event", got, want, at)
	}
}

// supLive is three servers, n2 outside the pinned core {0, 1}, with a
// liveness phase at 2s and the policy on.
func supLive(exit, after string) Config {
	c := supOn(supCfg(3, 3, "-exit", exit, "-after", after), 500*time.Millisecond, 1)
	c.Liveness = &LivenessSpec{At: Dur(2 * time.Second), Bound: Dur(2 * time.Second), Core: []int{0, 1}}
	return c
}

// The liveness phase makes a non-core server's faults permanent, a
// self-exit included: a non-core server that exits after the phase started
// is not supervised; one that exited before, with its restart due after,
// has the restart cancelled by the phase; a core server that exits after
// the phase started is supervised. Each cell has a control without the
// phase.
func TestSupervisorLiveness(t *testing.T) {
	for _, tc := range []struct {
		name, exit, after string
		node              int
		sup, restart      bool
		cancel            string // the LIVENESS cancel line, "" = none
	}{
		{"non-core after", "2", "3s", 2, false, false, ""},
		{"non-core before, due after", "2", "1800ms", 2, true, false, "LIVENESS cancel restart n2 at 2.3"},
		{"core after", "0", "3s", 0, true, true, ""},
	} {
		c := supLive(tc.exit, tc.after)
		ctl := c
		ctl.Liveness = nil
		name := fmt.Sprintf("n%d.1", tc.node)
		if r := supRun(t, ctl); !hasSpawn(r, name) {
			t.Fatalf("%s: control: n%d not restarted without the phase", tc.name, tc.node)
		}
		r := supRun(t, c)
		sl := supLines(r)
		if (len(sl) == 1) != tc.sup || hasSpawn(r, name) != tc.restart {
			t.Errorf("%s: SUPERVISOR %q, spawns %v: want supervised %v, restarted %v", tc.name, sl, spawns(r), tc.sup, tc.restart)
		}
		if got := bytes.Contains(r.Trace, []byte("LIVENESS cancel restart")); got != (tc.cancel != "") ||
			(tc.cancel != "" && !bytes.Contains(r.Trace, []byte(tc.cancel))) {
			t.Errorf("%s: cancel line present=%v, want %q\n%s", tc.name, got, tc.cancel, tail(r.Trace, 15))
		}
	}
}

// restartHeld is the fire-time half of the liveness guard: a restart of a
// non-core server that reaches fire after the phase started (none does
// today, superviseExit pushes none) leaves the node dead, with a cancel
// line; a core server's restart spawns.
func TestSupervisorRestartHeldAtFire(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, time.Second)
	s.pcg, s.byName = map[*rand.Rand]*rand.PCG{}, map[string]*node{}
	s.nodes[2].state = stDead
	liveFire(t, s)
	s.fire(&event{kind: evRestart, idx: 2})
	if s.nodes[2].inc != 0 || !bytes.Contains(s.trace.Bytes(), []byte("LIVENESS cancel restart n2 at 1s")) {
		t.Fatalf("non-core n2 restarted at fire time (inc %d)\n%s", s.nodes[2].inc, s.trace.String())
	}
}

// The restart count is part of the snapshot: a fork taken after the first
// supervised restart does not restart a second time (Max 1), and forks of
// one snapshot count independently. Branch Keep makes each fork equal to
// the plain run. The two "pending" cases fork while the supervisor's event
// is in the queue (the test checks that the snapshot holds it), so its
// incarnation (supInc) must survive the snapshot's copy of the queue: a copy
// that lost it turns the pending restart into one of another incarnation
// (review 833 on #445, N1).
func TestSupervisorSnapshotKeepsCount(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		delay  time.Duration
		kills  []Kill
		at     time.Duration
		forks  int
		spawns []string // the plain run's spawns, when pinned
		queue  []string // the restarts pending in the snapshot, when pinned
	}{
		// n0.0 exits ~1s, n0.1 spawns ~3s; branch at 3.5s; n0.1 exits ~4s
		{"after the restart", []string{"-exit", "0", "-exits", "-1"}, 2 * time.Second, nil, 3500 * time.Millisecond, 1, nil, nil},
		// branch at 500ms, before n0.0's exit: each fork restarts once
		{"two forks", []string{"-exit", "0"}, 500 * time.Millisecond, nil, 500 * time.Millisecond, 2, nil, nil},
		// n0.0 exits at 1s, its restart is due at 1.5s. The plan kill at
		// 1.1s (a no-op on the dead n0.0) is the scheduler point the
		// branch at 1.05s forks at (with no event between the exit and
		// the restart, the fork would land at 1.5s, after it fired), so
		// the snapshot holds the supervisor event, supInc 1 (n0.0's inc
		// 0 + 1). It still belongs to the dead n0.0: each fork spawns
		// n0.1 at 1.5s (review 835 on #445, B1)
		{"pending, current", []string{"-exit", "0"}, 500 * time.Millisecond,
			[]Kill{{Node: 0, At: 1100 * time.Millisecond}}, 1050 * time.Millisecond, 2,
			[]string{"n0.0@0s", "n0.1@1.5s"}, []string{"n0@1.5s sup=1"}},
		// n0.0 exits at 1s, its restart is due at 3s; the branch at 1.05s
		// forks at the plan kill (1.1s), with the plan restart (1.2s,
		// supInc 0) and the supervisor's pending. The plan revives the
		// node at 1.2s and n0.1 exits at 2.2s with Max 1 spent: the
		// supervisor event is stale and must not spawn n0.2
		{"pending, stale", []string{"-exit", "0", "-exits", "-1", "-after", "1s"}, 2 * time.Second,
			[]Kill{{Node: 0, At: 1100 * time.Millisecond, RestartAt: 1200 * time.Millisecond}}, 1050 * time.Millisecond, 2,
			[]string{"n0.0@0s", "n0.1@1.2s"}, []string{"n0@1.2s sup=0", "n0@3s sup=1"}},
	} {
		c := supOn(supCfg(1, 1, tc.args...), tc.delay, 1)
		c.Kills = tc.kills
		c.Fast, c.Branch = true, &Branch{At: tc.at, Keep: true}
		want := supRun(t, c)
		if len(supLines(want)) != 1 {
			t.Fatalf("%s: control: SUPERVISOR %q, want one", tc.name, supLines(want))
		}
		if tc.spawns != nil && !slices.Equal(spawns(want), tc.spawns) {
			t.Fatalf("%s: control: spawns %v, want %v", tc.name, spawns(want), tc.spawns)
		}
		sn, err := TakeSnapshot(supervisorWasm(t), c)
		if err != nil {
			t.Fatal(err)
		}
		// The fork point really has these restarts pending: a case whose
		// fork moves past them (timings changed) fails here instead of
		// passing vacuously.
		if q := pendingRestarts(sn.sim); tc.queue != nil && !slices.Equal(q, tc.queue) {
			t.Fatalf("%s: snapshot at %v: pending restarts %v, want %v", tc.name, sn.At, q, tc.queue)
		}
		for i := 0; i < tc.forks; i++ {
			got, err := sn.Fork(0, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.TraceHash != want.TraceHash || (tc.spawns != nil && !slices.Equal(spawns(got), tc.spawns)) {
				t.Errorf("%s: fork %d: SUPERVISOR %q, spawns %v; the plain run has %q, %v", tc.name, i, supLines(got), spawns(got), supLines(want), spawns(want))
			}
		}
	}
}

// pendingRestarts are the evRestart events in s's queue, "n<node>@<due>
// sup=<supInc>", by due time.
func pendingRestarts(s *Sim) []string {
	var evs []*event
	for _, e := range s.evq {
		if e.kind == evRestart {
			evs = append(evs, e)
		}
	}
	slices.SortFunc(evs, func(a, b *event) int { return cmp.Compare(a.at, b.at) })
	out := []string{}
	for _, e := range evs {
		out = append(out, fmt.Sprintf("n%d@%v sup=%d", e.idx, time.Duration(e.at), e.supInc))
	}
	return out
}

// On, the same seed gives the same trace twice; on a guest that never
// exits by itself (the kv guest, with random kills) the policy changes
// nothing at all.
func TestSupervisorHashStable(t *testing.T) {
	c := supOn(supCfg(4, 3, "-exit", "0,1,2", "-exits", "-1", "-after", "700ms"), 300*time.Millisecond, 2)
	c.RandKills, c.Net.RandPartitions = 1, 1
	a, b := supRun(t, c), supRun(t, c)
	if a.TraceHash != b.TraceHash || len(supLines(a)) == 0 {
		t.Fatalf("same seed: %s vs %s, %d SUPERVISOR lines", a.TraceHash, b.TraceHash, len(supLines(a)))
	}
	for seed := uint64(1); seed <= 3; seed++ {
		off := run(t, cfg(seed, true, true))
		on := run(t, supOn(cfg(seed, true, true), 500*time.Millisecond, 1))
		if on.TraceHash != off.TraceHash {
			t.Errorf("seed %d: the policy changed a run with no self-exit (%d SUPERVISOR lines)", seed, len(supLines(on)))
		}
	}
}

// GeneratePlan records the policy in Plan.Supervisor, the plan round-trips
// through JSON and Clone, and a run of the plan alone (no
// Config.Supervisor) reproduces the seed's trace; a plan with another delay
// gives another trace.
func TestSupervisorReplayFromPlan(t *testing.T) {
	c := supOn(supCfg(1, 1, "-exit", "0"), 500*time.Millisecond, 1)
	p, err := GeneratePlan(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Supervisor == nil || *p.Supervisor != *c.Supervisor {
		t.Fatalf("plan supervisor %+v, want %+v", p.Supervisor, c.Supervisor)
	}
	if b := p.Marshal(); !bytes.Contains(b, []byte(`"supervisor": {`)) && !bytes.Contains(b, []byte(`"supervisor":{`)) {
		t.Fatalf("plan JSON has no supervisor:\n%s", b)
	}
	q, _, err := ParsePlan(p.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	want := supRun(t, c)
	pc := c
	pc.Plan, pc.Supervisor = q, nil
	if got := supRun(t, pc); got.TraceHash != want.TraceHash {
		t.Fatalf("plan run %s, seed run %s", got.TraceHash, want.TraceHash)
	}
	other := q.Clone()
	other.Supervisor.Delay = Dur(700 * time.Millisecond)
	if q.Supervisor.Delay != Dur(500*time.Millisecond) {
		t.Fatal("Clone shares Plan.Supervisor")
	}
	pc.Plan = other
	if got := supRun(t, pc); got.TraceHash == want.TraceHash || !hasSpawn(got, "n0.1") {
		t.Fatalf("delay 700ms gave the 500ms trace (or no restart): %v", spawns(got))
	}
	off, err := GeneratePlan(supCfg(1, 1))
	if err != nil {
		t.Fatal(err)
	}
	if off.Supervisor != nil || bytes.Contains(off.Marshal(), []byte("supervisor")) {
		t.Fatal("a plan without the policy mentions it")
	}
}

// checkSupervisor fails closed on a malformed policy, from Config or from
// the plan, and Run refuses it before anything runs.
func TestCheckSupervisor(t *testing.T) {
	ok := func() Config {
		return Config{RunSpec: RunSpec{Nodes: 2, Supervisor: &SupervisorSpec{Delay: Dur(time.Second), Max: 1}}}
	}
	for _, tc := range []struct {
		name string
		edit func(c *Config)
		want string // "" = valid
	}{
		{"default", func(c *Config) {}, ""},
		{"off", func(c *Config) { c.Supervisor = nil }, ""},
		{"delay 0", func(c *Config) { c.Supervisor.Delay = 0 }, ""},
		{"max 0", func(c *Config) { c.Supervisor.Max = 0 }, "max > 0"},
		{"max <0", func(c *Config) { c.Supervisor.Max = -1 }, "max > 0"},
		{"delay <0", func(c *Config) { c.Supervisor.Delay = -1 }, "delay >= 0"},
		{"interval <0", func(c *Config) { c.Supervisor.Interval = -1 }, "interval >= 0"},
		{"interval 0", func(c *Config) { c.Supervisor.Interval = 0 }, ""},
		{"plan bad", func(c *Config) { c.Plan = &Plan{Supervisor: &SupervisorSpec{Max: 0}} }, "max > 0"},
		{"plan wins", func(c *Config) { c.Supervisor.Max = 0; c.Plan = &Plan{Supervisor: &SupervisorSpec{Max: 1}} }, ""},
	} {
		c := ok()
		tc.edit(&c)
		err := c.checkSupervisor()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: err %v, want one containing %q", tc.name, err, tc.want)
		}
	}
	if err := (&Plan{Supervisor: &SupervisorSpec{Delay: -1, Max: 1}}).Validate(1); err == nil {
		t.Error("Plan.Validate accepted a negative supervisor delay")
	}
	r, err := Run(supervisorWasm(t), supOn(supCfg(1, 1), time.Second, 0))
	if err == nil || r != nil {
		t.Fatalf("Run with max 0: %v, %v", r, err)
	}
}

// The header carries the policy when set and has no key when not, so every
// header without it is byte-identical; it round-trips through the file.
func TestHeaderSupervisor(t *testing.T) {
	h := NewHeader([]byte("wasm"), 1, nil, disk.Strict)
	if off := h.Marshal([]byte("body\n")); bytes.Contains(off, []byte("supervisor")) {
		t.Fatalf("header without the policy mentions it:\n%s", off)
	}
	h.Supervisor = &SupervisorSpec{Delay: Dur(500 * time.Millisecond), Max: 1}
	b := h.Marshal([]byte("body\n"))
	got, body, err := ReadTraceFile(b, TraceForRerun)
	if err != nil {
		t.Fatal(err)
	}
	if got.Supervisor == nil || *got.Supervisor != *h.Supervisor || string(body) != "body\n" {
		t.Fatalf("round trip: %+v, body %q", got.Supervisor, body)
	}
	if !bytes.Contains(b, []byte(`"supervisor":{"delay":"500ms","max":1}`)) {
		t.Errorf("header line has no supervisor key:\n%s", b)
	}
	// Interval 0 (the default) is omitted, so every pre-window header stays
	// byte-identical; a window is carried and round-trips.
	if bytes.Contains(b, []byte("interval")) {
		t.Errorf("a policy without a window carries an interval:\n%s", b)
	}
	h.Supervisor.Interval = Dur(2 * time.Second)
	b = h.Marshal([]byte("body\n"))
	if !bytes.Contains(b, []byte(`"supervisor":{"delay":"500ms","max":1,"interval":"2s"}`)) {
		t.Errorf("header line carries no interval:\n%s", b)
	}
	if got, _, err := ReadTraceFile(b, TraceForRerun); err != nil || got.Supervisor == nil || got.Supervisor.Interval != Dur(2*time.Second) {
		t.Fatalf("interval round trip: %v, %+v, %v", err, got.Supervisor, got.Supervisor)
	}
}
