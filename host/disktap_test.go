package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/internal/diskkeep"
)

// walkText is a disk as DiskTap's tests read it: one "a/b=data" line per
// regular file in Walk's order, "a/b/" per directory. A nil tree (a sink
// handed none) reads as "<nil>".
func walkText(d disk.Tree) string {
	if d == nil {
		return "<nil>"
	}
	var sb strings.Builder
	d.Walk(func(path []string, dir bool, data []byte) error {
		p := strings.Join(path, "/")
		if dir {
			sb.WriteString(p + "/\n")
		} else {
			sb.WriteString(p + "=" + string(data) + "\n")
		}
		return nil
	})
	return sb.String()
}

// lossCall, lineCall and endCall are what recTap records per call.
type lossCall struct {
	node   int      // the node id the call was for
	name   string   // the node's trace name
	virtNS int64    // the call's virtual time, ns
	walk   string   // the disk's files as walked inside the call
	clone  *disk.FS // a Clone taken inside the call, nil when cloneOff
}

type lineCall struct {
	node   int    // the node id the call was for
	name   string // the node's trace name
	virtNS int64  // the line's trace row's virtual time, ns
	line   string // the line's text, no newline
	walk   string // the disk's files as walked inside the call; "" when walkLines is off
}

type endCall struct {
	names  []string // the node names, in node order
	virtNS int64    // the run's last virtual time, ns
	walks  []string // each node's disk as walked, in node order
}

// tapLog is the calls of one run as checkPerNode reads them, the shape both
// recorders keep: recTap's (the host tap's) and recSink's (TapFor's sink's,
// which has no lines).
type tapLog struct {
	losses []lossCall // the PowerLoss calls, in trace order
	lines  []lineCall // the OutLine calls, in trace order; empty in a sink's log
	ends   []endCall  // the End calls, in trace order; one per finished run
}

// recTap is a recording DiskTap: every call is kept, with a walk of the disk
// it was handed (and, at a power loss, a Clone taken in that call, which the
// test walks after the run). cloneOff leaves no clone; walkLines off leaves a
// line's disk unwalked.
type recTap struct {
	tapLog
	cloneOff  bool // true = no Clone at a power loss
	walkLines bool // true = also walk the disk at each OutLine
}

func (p *recTap) PowerLoss(node int, name string, virtNS int64, d *disk.FS) {
	c := lossCall{node: node, name: name, virtNS: virtNS, walk: walkText(d)}
	if !p.cloneOff {
		c.clone, _ = d.Clone(rand.New(rand.NewPCG(1, 2)))
	}
	p.losses = append(p.losses, c)
}

func (p *recTap) OutLine(node int, name string, virtNS int64, line []byte, d *disk.FS) {
	c := lineCall{node: node, name: name, virtNS: virtNS, line: string(line)}
	if p.walkLines {
		c.walk = walkText(d)
	}
	p.lines = append(p.lines, c)
}

func (p *recTap) End(names []string, virtNS int64, disks []*disk.FS) {
	e := endCall{names: append([]string(nil), names...), virtNS: virtNS}
	for _, d := range disks {
		e.walks = append(e.walks, walkText(d))
	}
	p.ends = append(p.ends, e)
}

// recSink is a recording DiskSink, what TapFor adapts: every tree it is
// handed is walked inside the call and kept in tapLog's shapes, so
// checkPerNode reads a sink's record as it reads the host tap's. A sink has
// no OutLine, so its log has no lines.
type recSink struct{ tapLog } // the shared log shapes; a sink's record has no lines

func (s *recSink) PowerLoss(node int, name string, virtNS int64, tr disk.Tree) {
	s.losses = append(s.losses, lossCall{node: node, name: name, virtNS: virtNS, walk: walkText(tr)})
}

func (s *recSink) End(names []string, virtNS int64, ts []disk.Tree) {
	e := endCall{names: append([]string(nil), names...), virtNS: virtNS}
	for _, tr := range ts {
		e.walks = append(e.walks, walkText(tr))
	}
	s.ends = append(s.ends, e)
}

// quietTap is a DiskTap that counts its calls and reads nothing.
type quietTap struct{ n int }

func (q *quietTap) PowerLoss(int, string, int64, *disk.FS)       { q.n++ }
func (q *quietTap) OutLine(int, string, int64, []byte, *disk.FS) { q.n++ }
func (q *quietTap) End([]string, int64, []*disk.FS)              { q.n++ }

// cancelTap is a DiskTap that cancels cancel at its n-th OutLine call and
// counts the OutLine and End calls; it reads no disk. On Config.Ctx it stops
// the run at a fixed point of the trace: the loop sees Ctx done when the
// printing step ends.
type cancelTap struct {
	n      int // the OutLine call, counted from 1, that cancels
	cancel context.CancelFunc
	lines  int
	ends   int
}

func (c *cancelTap) PowerLoss(int, string, int64, *disk.FS) {}
func (c *cancelTap) OutLine(int, string, int64, []byte, *disk.FS) {
	c.lines++
	if c.lines == c.n {
		c.cancel()
	}
}
func (c *cancelTap) End([]string, int64, []*disk.FS) { c.ends++ }

// noFail fails the test on a guest failure row in the trace.
func noFail(t *testing.T, r *Result) {
	t.Helper()
	if bytes.Contains(r.Trace, []byte("| FAIL")) || bytes.Contains(r.Trace, []byte("| ERR")) {
		t.Fatalf("guest failure:\n%s", r.Trace)
	}
}

// The mmap probe guest's durable case (durableGuest) is the fixture of the
// power-loss rows: it syncs "SYNCED" into /d/dur through a mapping, stores
// "LOST" after it without a sync, prints a line after each and waits to be
// killed. After a power loss the file holds the durable bytes only, and the
// next incarnation prints what it reads.
const (
	durableGuest = "../mangosim/mmap/probeguest"
	durableFile  = "d/\nd/dur=SYNCED0000\n"
)

// liveLoss is a power loss of the live process, back 100ms later; downLoss
// lands while the restarted process is down (it read the file and exited).
var (
	liveLoss = Kill{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true}
	downLoss = Kill{Node: 0, At: 1000 * time.Millisecond, PowerLoss: true}
)

// durableArgs is the mmap probe guest's durable case.
var durableArgs = []string{"-case", "durable"}

// tapCfg is a one-node config under seed 7 stopped at stop with the given
// disk mode, kills, guest args and tap; nodes 0 is one node.
func tapCfg(mode disk.Mode, kills []Kill, stop time.Duration, tap DiskTap, nodes int, args []string) Config {
	if nodes == 0 {
		nodes = 1
	}
	return Config{RunSpec: RunSpec{
		Seed: 7, Nodes: nodes, StopAt: stop, Net: DefaultNet(), Disk: mode, Kills: kills,
		Args: func(int) []string { return args },
	}, Harness: Harness{DiskTap: tap}}
}

// durableCfg is tapCfg for the durable case.
func durableCfg(mode disk.Mode, kills []Kill, stop time.Duration, tap DiskTap) Config {
	return tapCfg(mode, kills, stop, tap, 0, durableArgs)
}

// rowAt is the trace row of node name at virtual time ns: its prefix as the
// trace prints it ("%d.%09d %-5s ") and then text, which a guest row gives
// with its own "| " column.
func rowAt(ns int64, name, text string) string {
	return fmt.Sprintf("%d.%09d %-5s %s", ns/1e9, ns%1e9, name, text)
}

// TestDiskTapPoints: the host shows the tap the disk at the three capture
// points and nowhere else.
//
// Power losses: a run with two, the first of a live process (kill's live
// path: the crash runs after the teardown) and the second of a node that is
// already down (the down path), gives two PowerLoss calls in trace order,
// each at its own "disk crash:" row's virtual time with the node's id and
// trace name, and the disk as walked in the call is the durable state
// ("SYNCED0000": the synced store, not the unsynced "LOST"; a tap taken
// before Crash would read "SYNCEDLOST"), equal to a Clone taken in the call
// and walked after the run. One End call follows with every node's name and
// disk at the run's last virtual time. A plain kill is no capture point.
//
// Stdout lines: the taplines guest writes a, prints one line, writes b,
// prints two lines and a tail. OutLine is called three times, in order, with
// the line's bytes and no newline, each at its own trace row's time, and not
// for the tail; a walk at the first line sees a and not b.
func TestDiskTapPoints(t *testing.T) {
	t.Run("power losses", func(t *testing.T) {
		wasm := buildWasm(t, durableGuest)
		tap := &recTap{}
		r, err := Run(wasm, durableCfg(disk.Mode{}, []Kill{liveLoss, downLoss}, 1100*time.Millisecond, tap))
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		if len(tap.losses) != 2 {
			t.Fatalf("%d PowerLoss calls, want 2:\n%s", len(tap.losses), r.Trace)
		}
		for i, want := range []struct{ name, kill string }{{"n0.0", "KILL (power loss)"}, {"n0.1", "KILL (power loss, process down)"}} {
			c := tap.losses[i]
			if c.node != 0 || c.name != want.name {
				t.Errorf("PowerLoss %d: node %d %q, want 0 %q", i, c.node, c.name, want.name)
			}
			if c.walk != durableFile {
				t.Errorf("PowerLoss %d walked %q, want the durable %q", i, c.walk, durableFile)
			}
			if c.clone == nil || walkText(c.clone) != c.walk {
				t.Errorf("PowerLoss %d: the Clone taken in the call walks %q, the call walked %q", i, walkText(c.clone), c.walk)
			}
			killAt := bytes.Index(r.Trace, []byte(rowAt(c.virtNS, want.name, want.kill)))
			crashAt := bytes.Index(r.Trace, []byte(rowAt(c.virtNS, want.name, crashLine)))
			if killAt < 0 || crashAt < 0 || crashAt < killAt {
				t.Errorf("PowerLoss %d: no %q row then %q row of %s at its time %d\n%s", i, want.kill, crashLine, want.name, c.virtNS, r.Trace)
			}
		}
		if !(tap.losses[0].virtNS < tap.losses[1].virtNS) {
			t.Errorf("PowerLoss calls are not in trace order: %d then %d", tap.losses[0].virtNS, tap.losses[1].virtNS)
		}
		if !bytes.Contains(r.Trace, []byte("| READ SYNCED0000")) {
			t.Errorf("the restarted process did not read the durable bytes:\n%s", r.Trace)
		}
		if len(tap.ends) != 1 {
			t.Fatalf("%d End calls, want 1", len(tap.ends))
		}
		e := tap.ends[0]
		if len(e.names) != 1 || len(e.walks) != 1 || e.names[0] != "n0.1" {
			t.Errorf("End got names %q and %d disks, want [n0.1] and 1", e.names, len(e.walks))
		}
		if e.walks[0] != durableFile || e.virtNS != int64(r.VirtEnd) {
			t.Errorf("End walked %q at %d, want %q at the run's end %d", e.walks[0], e.virtNS, durableFile, r.VirtEnd)
		}
	})
	t.Run("plain kill is no capture", func(t *testing.T) {
		plain := liveLoss
		plain.PowerLoss = false
		tap := &recTap{}
		r, err := Run(buildWasm(t, durableGuest), durableCfg(disk.Mode{}, []Kill{plain}, 900*time.Millisecond, tap))
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		if len(tap.losses) != 0 || len(tap.ends) != 1 {
			t.Errorf("a plain kill gave %d PowerLoss and %d End calls, want 0 and 1", len(tap.losses), len(tap.ends))
		}
	})
	// Two nodes whose disks differ: taplines with -node <id> writes a synced
	// d/who naming the node, a power loss lands on each, and both print. Every
	// call is handed the disk of the node it names, never node 0's: the walk
	// at node 1's power loss and at each of its lines holds d/who=1 and not
	// d/who=0, in trace order, and End hands both disks, in node order.
	t.Run("two nodes, distinct disks", func(t *testing.T) {
		wasm := buildWasm(t, "./testdata/taplines")
		tap := &recTap{cloneOff: true, walkLines: true}
		kills := []Kill{
			{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true},
			{Node: 1, At: 700 * time.Millisecond, RestartAt: 800 * time.Millisecond, PowerLoss: true},
		}
		cfg := tapCfg(disk.Mode{}, kills, 900*time.Millisecond, tap, 2, nil)
		cfg.Args = func(id int) []string { return []string{"-node", fmt.Sprint(id)} }
		r, err := Run(wasm, cfg)
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		if len(tap.losses) != 2 {
			t.Fatalf("%d PowerLoss calls, want 2:\n%s", len(tap.losses), r.Trace)
		}
		for i, want := range []string{"n0.0", "n1.0"} {
			c := tap.losses[i]
			// A power loss keeps the synced d/who and loses a and b.
			if w := fmt.Sprintf("d/\nd/who=%d\n", i); c.node != i || c.name != want || c.walk != w {
				t.Errorf("PowerLoss %d: node %d %s walked %q, want %d %s %q", i, c.node, c.name, c.walk, i, want, w)
			}
		}
		if len(tap.lines) == 0 {
			t.Fatalf("no OutLine calls:\n%s", r.Trace)
		}
		for _, g := range tap.lines {
			own, other := fmt.Sprintf("d/who=%d\n", g.node), fmt.Sprintf("d/who=%d\n", 1-g.node)
			if !strings.Contains(g.walk, own) || strings.Contains(g.walk, other) {
				t.Errorf("OutLine of node %d (%s, %q) walked %q, want its own disk holding %q and not %q", g.node, g.name, g.line, g.walk, own, other)
			}
			if !strings.HasPrefix(g.name, fmt.Sprintf("n%d.", g.node)) {
				t.Errorf("OutLine of node %d is named %q, want the trace name of node %d", g.node, g.name, g.node)
			}
		}
		if len(tap.ends) != 1 || len(tap.ends[0].names) != 2 || len(tap.ends[0].walks) != 2 {
			t.Fatalf("End calls %+v, want one with two nodes", tap.ends)
		}
		// End sees the page cache: the restarted incarnations wrote a and b again.
		if e := tap.ends[0]; e.names[0] != "n0.1" || e.names[1] != "n1.1" ||
			e.walks[0] != "d/\nd/a=AAA\nd/b=BBB\nd/who=0\n" || e.walks[1] != "d/\nd/a=AAA\nd/b=BBB\nd/who=1\n" {
			t.Errorf("End got %q with walks %q, want [n0.1 n1.1] over their own disk", e.names, e.walks)
		}
	})
	t.Run("stdout lines", func(t *testing.T) {
		wasm := buildWasm(t, "./testdata/taplines")
		tap := &recTap{walkLines: true}
		r, err := Run(wasm, Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: 300 * time.Millisecond, Net: DefaultNet()}, Harness: Harness{DiskTap: tap}})
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		want := []struct {
			line string
			hasA bool // a walk at the line sees /d/a
			hasB bool // and /d/b
		}{{"LINE one", true, false}, {"LINE two", true, true}, {"LINE three", true, true}}
		if len(tap.lines) != len(want) {
			t.Fatalf("%d OutLine calls, want %d: %+v\n%s", len(tap.lines), len(want), tap.lines, r.Trace)
		}
		for i, w := range want {
			g := tap.lines[i]
			if g.node != 0 || g.name != "n0.0" || g.line != w.line {
				t.Errorf("OutLine %d = node %d %s %q, want 0 n0.0 %q", i, g.node, g.name, g.line, w.line)
			}
			if strings.Contains(g.line, "\n") || strings.Contains(g.line, "TAIL") {
				t.Errorf("OutLine %d got %q: a newline or the tail", i, g.line)
			}
			if hasA, hasB := strings.Contains(g.walk, "d/a=AAA\n"), strings.Contains(g.walk, "d/b=BBB\n"); hasA != w.hasA || hasB != w.hasB {
				t.Errorf("the walk at %q holds a=%v b=%v, want %v %v:\n%s", w.line, hasA, hasB, w.hasA, w.hasB, g.walk)
			}
			// The call's time is its own trace row's.
			if !bytes.Contains(r.Trace, []byte(rowAt(g.virtNS, "n0.0", "| "+w.line)+"\n")) {
				t.Errorf("no trace row %q at the call's time %d\n%s", w.line, g.virtNS, r.Trace)
			}
		}
		for i := 1; i < len(tap.lines); i++ {
			if !(tap.lines[i-1].virtNS <= tap.lines[i].virtNS) {
				t.Errorf("OutLine calls out of order: %d then %d", tap.lines[i-1].virtNS, tap.lines[i].virtNS)
			}
		}
		if !bytes.Contains(r.Trace, []byte("| TAIL\n")) {
			t.Errorf("the tail was not traced at exit:\n%s", r.Trace)
		}
		if len(tap.ends) != 1 {
			t.Errorf("%d End calls, want 1", len(tap.ends))
		}
	})
}

// TestDiskTapStoppedNoEnd: a stopped run gets no End call. The tap cancels
// Config.Ctx at the guest's second stdout line, so the run stops at a fixed
// point of the trace (the loop sees Ctx done when the printing step ends)
// and Run returns ErrStopped and no Result. Both lines reached OutLine, and
// End was never called: a sink is never handed the trees of a cut run.
func TestDiskTapStoppedNoEnd(t *testing.T) {
	wasm := buildWasm(t, durableGuest)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tap := &cancelTap{n: 2, cancel: cancel}
	cfg := durableCfg(disk.Mode{}, nil, 1100*time.Millisecond, tap)
	cfg.Ctx = ctx
	r, err := Run(wasm, cfg)
	if !errors.Is(err, ErrStopped) || r != nil {
		t.Fatalf("a run whose tap cancels Ctx: result %v, err %v; want no Result and an error wrapping ErrStopped", r, err)
	}
	if tap.lines != 2 || tap.ends != 0 {
		t.Errorf("the stopped run: %d lines reached OutLine and %d End calls, want 2 and 0", tap.lines, tap.ends)
	}
}

// TestDiskTapNodeStates is the plan's state matrix for the disk tap, node
// {live, dead, mid-restart} x fault {kill, power loss}: only a power loss
// taps, and it taps in all three node states; a plain kill taps in none. The
// live rows (power loss, plain kill) and dead x power loss are
// TestDiskTapPoints'; these are the cells it leaves.
//
// Mid-restart x power loss: a plain kill at 500ms takes the node down, its
// restart is due at 800ms, and a power loss lands at 600ms, while no
// process runs and the restart is pending. The down path taps: one PowerLoss
// call, for the incarnation that was killed (n0.0), at its "KILL (power
// loss, process down)" and "disk crash:" rows' time inside the restart
// window, with the durable bytes; the restart then reads them.
//
// A plain kill of a down node, mid-restart or dead (the restarted process
// read the file and exited), is a no-op: no PowerLoss call, and the trace
// holds the one KILL row of the kill that took the node down.
func TestDiskTapNodeStates(t *testing.T) {
	wasm := buildWasm(t, durableGuest)
	const down = "KILL (power loss, process down)"
	t.Run("mid-restart power loss", func(t *testing.T) {
		tap := &recTap{cloneOff: true}
		kills := []Kill{
			{Node: 0, At: 500 * time.Millisecond, RestartAt: 800 * time.Millisecond},
			{Node: 0, At: 600 * time.Millisecond, PowerLoss: true},
		}
		r, err := Run(wasm, durableCfg(disk.Mode{}, kills, 1100*time.Millisecond, tap))
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		if len(tap.losses) != 1 {
			t.Fatalf("%d PowerLoss calls, want 1 for the power loss at 600ms:\n%s", len(tap.losses), r.Trace)
		}
		c := tap.losses[0]
		if c.node != 0 || c.name != "n0.0" {
			t.Errorf("PowerLoss: node %d %q, want 0 %q, the incarnation that was killed", c.node, c.name, "n0.0")
		}
		if !(int64(500*time.Millisecond) <= c.virtNS && c.virtNS < int64(800*time.Millisecond)) {
			t.Errorf("PowerLoss at %dns, want inside the restart window [500ms, 800ms)", c.virtNS)
		}
		if c.walk != durableFile {
			t.Errorf("PowerLoss walked %q, want the durable %q", c.walk, durableFile)
		}
		if !bytes.Contains(r.Trace, []byte(rowAt(c.virtNS, "n0.0", down)+"\n")) || !bytes.Contains(r.Trace, []byte(rowAt(c.virtNS, "n0.0", crashLine))) {
			t.Errorf("no %q row then %q row of n0.0 at the call's time %d\n%s", down, crashLine, c.virtNS, r.Trace)
		}
		if !bytes.Contains(r.Trace, []byte("| READ SYNCED0000")) {
			t.Errorf("the restarted process did not read the durable bytes:\n%s", r.Trace)
		}
		if len(tap.ends) != 1 || len(tap.ends[0].names) != 1 || tap.ends[0].names[0] != "n0.1" {
			t.Errorf("End calls %+v, want one naming [n0.1]", tap.ends)
		}
	})
	t.Run("plain kill of a down node is no capture", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			kills []Kill
		}{
			// Mid-restart: the kill at 600ms lands on the node the 500ms kill
			// took down, before its 800ms restart.
			{"mid-restart", []Kill{
				{Node: 0, At: 500 * time.Millisecond, RestartAt: 800 * time.Millisecond},
				{Node: 0, At: 600 * time.Millisecond},
			}},
			// Dead: the 600ms restart read the file and exited; the kill at
			// 800ms finds no process.
			{"dead", []Kill{
				{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond},
				{Node: 0, At: 800 * time.Millisecond},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tap := &recTap{cloneOff: true}
				r, err := Run(wasm, durableCfg(disk.Mode{}, tc.kills, 1100*time.Millisecond, tap))
				if err != nil {
					t.Fatal(err)
				}
				noFail(t, r)
				if len(tap.losses) != 0 {
					t.Errorf("%d PowerLoss calls, want 0: a plain kill is no capture point", len(tap.losses))
				}
				if n := bytes.Count(r.Trace, []byte(" KILL\n")); n != 1 {
					t.Errorf("%d KILL rows, want the one of the kill that took the node down:\n%s", n, r.Trace)
				}
				if len(tap.ends) != 1 {
					t.Errorf("%d End calls, want 1", len(tap.ends))
				}
			})
		}
	})
}

// perNodeKills is the power-loss plan of TestDiskTapPerNode: one power loss
// per node, node 0's and node 1's on the live path, and node 2's on the down
// path (a plain kill at 800ms takes it down, its restart is due at 880ms, and
// the loss lands at 840ms).
var perNodeKills = []Kill{
	{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true},
	{Node: 1, At: 650 * time.Millisecond, RestartAt: 750 * time.Millisecond, PowerLoss: true},
	{Node: 2, At: 800 * time.Millisecond, RestartAt: 880 * time.Millisecond},
	{Node: 2, At: 840 * time.Millisecond, PowerLoss: true},
}

// perNodeCfg is tapCfg for TestDiskTapPerNode: three nodes on taplines with
// -node <k>, so node k's disk holds d/who=<k>, synced, from its first step.
func perNodeCfg(tap DiskTap) Config {
	cfg := tapCfg(disk.Mode{}, perNodeKills, 1000*time.Millisecond, tap, 3, nil)
	cfg.Args = func(id int) []string { return []string{"-node", fmt.Sprint(id)} }
	return cfg
}

// checkPerNode is the tap's per-node property over the record of one run of n
// nodes on perNodeCfg's guest: node k's disk holds d/who=<k> from its first
// step, and no other node's d/who. For every node k, each PowerLoss call
// naming k (by id and by its trace name n<k>.<inc>) walked k's own disk, and
// k got one call per power loss kills plans for it; when trace is not nil
// (the run's, for a tap with OutLine), each OutLine call naming k walked k's
// own disk at the virtual time of its line's own trace row, and k got at
// least one; and one End call names every node, in node order, over each
// one's own disk. A nil trace is a record with no lines (TapFor's sink).
func checkPerNode(t *testing.T, log *tapLog, n int, kills []Kill, trace []byte) {
	t.Helper()
	who := func(k int) string { return fmt.Sprintf("d/who=%d\n", k) }
	// own reports whether walk holds node k's d/who and no other node's.
	own := func(walk string, k int) bool {
		for j := 0; j < n; j++ {
			if strings.Contains(walk, who(j)) != (j == k) {
				return false
			}
		}
		return true
	}
	// named reports whether name is the trace name of node id's incarnation.
	named := func(name string, id int) bool { return strings.HasPrefix(name, fmt.Sprintf("n%d.", id)) }
	wantLosses := make([]int, n)
	for _, k := range kills {
		if k.PowerLoss {
			wantLosses[k.Node]++
		}
	}
	gotLosses := make([]int, n)
	for i, c := range log.losses {
		if c.node < 0 || c.node >= n {
			t.Errorf("PowerLoss %d: node %d, want a node of the %d-node run", i, c.node, n)
			continue
		}
		gotLosses[c.node]++
		if !named(c.name, c.node) {
			t.Errorf("PowerLoss %d: node %d is named %q, want the trace name of node %d", i, c.node, c.name, c.node)
		}
		if !own(c.walk, c.node) {
			t.Errorf("PowerLoss %d: node %d %s walked %q, want node %d's own disk", i, c.node, c.name, c.walk, c.node)
		}
	}
	for k, got := range gotLosses {
		if got != wantLosses[k] {
			t.Errorf("node %d got %d PowerLoss calls, want %d", k, got, wantLosses[k])
		}
	}
	if trace != nil {
		gotLines := make([]int, n)
		for i, g := range log.lines {
			if g.node < 0 || g.node >= n {
				t.Errorf("OutLine %d: node %d, want a node of the %d-node run", i, g.node, n)
				continue
			}
			gotLines[g.node]++
			if !named(g.name, g.node) {
				t.Errorf("OutLine %d: node %d is named %q, want the trace name of node %d", i, g.node, g.name, g.node)
			}
			if !own(g.walk, g.node) {
				t.Errorf("OutLine %d: node %d %s (%q) walked %q, want node %d's own disk", i, g.node, g.name, g.line, g.walk, g.node)
			}
			// The call's time is its line's own trace row's.
			if !bytes.Contains(trace, []byte(rowAt(g.virtNS, g.name, "| "+g.line)+"\n")) {
				t.Errorf("OutLine %d: node %d %s (%q) at %d, want the time of its own trace row", i, g.node, g.name, g.line, g.virtNS)
			}
		}
		for k, got := range gotLines {
			if got == 0 {
				t.Errorf("node %d got no OutLine call", k)
			}
		}
	}
	if len(log.ends) != 1 {
		t.Fatalf("%d End calls, want 1", len(log.ends))
	}
	e := log.ends[0]
	if len(e.names) != n || len(e.walks) != n {
		t.Fatalf("End got %d names and %d disks, want %d of each: %q", len(e.names), len(e.walks), n, e.names)
	}
	for i, name := range e.names {
		if !named(name, i) {
			t.Errorf("End entry %d is named %q, want the trace name of node %d", i, name, i)
		}
		if !own(e.walks[i], i) {
			t.Errorf("End entry %d (%s) walked %q, want node %d's own disk", i, name, e.walks[i], i)
		}
	}
}

// TestDiskTapPerNode is the tap's wrong-node property on both of its lines,
// the host tap's (recTap) and TapFor's (a recSink behind the adapter), over
// one run of three nodes whose disks differ: a power loss on each node, lines
// from every node, and the end. checkPerNode is the one check both records
// go through: every call naming node k carries node k's own disk and id, and
// no node is left without its calls. Node 0 is not special: a tap that hands
// node 0's disk for every node, or that passes node 0's calls only, fails
// here as on any other node.
func TestDiskTapPerNode(t *testing.T) {
	wasm := buildWasm(t, "./testdata/taplines")
	t.Run("host tap", func(t *testing.T) {
		tap := &recTap{cloneOff: true, walkLines: true}
		r, err := Run(wasm, perNodeCfg(tap))
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		checkPerNode(t, &tap.tapLog, 3, perNodeKills, r.Trace)
	})
	t.Run("TapFor sink", func(t *testing.T) {
		sink := &recSink{}
		r, err := Run(wasm, perNodeCfg(TapFor(sink)))
		if err != nil {
			t.Fatal(err)
		}
		noFail(t, r)
		checkPerNode(t, &sink.tapLog, 3, perNodeKills, nil)
	})
}

// TestDiskTapTraceIdentical: a tap changes no trace (H1, R2). Seeds 1 to 5
// under four configs (plain; an EIO probability with read latency; torn
// ext4 with two power losses; two ticking nodes with two power losses, where
// the scheduler's pick between the two is drawn after each crash) trace byte
// for byte the same with no tap, a
// tap that records and clones at every power loss, a tap that also walks the
// disk at every stdout line, and a real diskkeep.Sink behind TapFor writing
// into a temp directory, which then holds a manifest for the reproduced run.
// A guest that hits the injected EIO ends in its own error row; that row is
// part of the trace compared, not a test failure.
func TestDiskTapTraceIdentical(t *testing.T) {
	wasm := buildWasm(t, durableGuest)
	ticks := buildWasm(t, "./testdata/taplines")
	kills := []Kill{liveLoss, downLoss}
	// Both nodes crash together and come back together, and the taplines
	// guest in its -loop mode wakes both every 100ms, so a scheduler pick
	// between the two draws the scheduler's stream after each tap.
	twoNodes := []Kill{
		{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true},
		{Node: 1, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true},
	}
	for _, tc := range []struct {
		name  string
		wasm  []byte
		args  []string // the guest's args
		first string   // the guest's first stdout line
		mode  disk.Mode
		nodes int // 0 = 1
		kills []Kill
	}{
		{"plain", wasm, durableArgs, "SYNCED", disk.Mode{}, 0, nil},
		{"EIO with read latency", wasm, durableArgs, "SYNCED", disk.Mode{EIOProb: 0.02, ReadLat: 2 * time.Millisecond}, 0, nil},
		{"torn ext4 with power losses", wasm, durableArgs, "SYNCED", disk.Mode{FS: disk.FSExt4, Torn: true}, 0, kills},
		// Two ticking nodes with power losses: a pick between the two draws
		// the scheduler's stream after each crash, so a tap that drew from
		// it would move the trace.
		{"two ticking nodes with power losses", ticks, []string{"-loop"}, "TICK", disk.Mode{}, 2, twoNodes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for seed := uint64(1); seed <= 5; seed++ {
				var want []byte
				for _, tv := range []struct {
					name string
					tap  func() DiskTap
				}{
					{"no tap", func() DiskTap { return nil }},
					{"recording", func() DiskTap { return &recTap{} }},
					{"walks every line", func() DiskTap { return &recTap{walkLines: true, cloneOff: true} }},
					{"diskkeep.Sink", func() DiskTap {
						dir := filepath.Join(t.TempDir(), "keep")
						req, err := diskkeep.Parse(dir, "", "")
						if err != nil {
							t.Fatal(err)
						}
						sink, err := req.Open(diskkeep.RunInfo{Target: "host", Seed: seed})
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							sum, err := sink.Close("sha", true)
							if err != nil {
								t.Errorf("Close: %v", err)
							}
							// One capture per power loss and one end capture per node, each a directory.
							nodes := max(tc.nodes, 1)
							want := len(tc.kills) + nodes
							if sum.Captures != want {
								t.Errorf("the sink took %d captures, want %d", sum.Captures, want)
							}
							dirs := []string{"MANIFEST.json"}
							for i, k := range tc.kills { // the kills in time order, as the run applies them
								dirs = append(dirs, fmt.Sprintf("crash-%04d-n%d", i+1, k.Node))
							}
							for i := 0; i < nodes; i++ {
								dirs = append(dirs, fmt.Sprintf("end-n%d", i))
							}
							for _, d := range dirs {
								if _, err := os.Stat(filepath.Join(dir, d)); err != nil {
									t.Errorf("the sink wrote no %s: %v", d, err)
								}
							}
						})
						return TapFor(sink)
					}},
				} {
					r, err := Run(tc.wasm, tapCfg(tc.mode, tc.kills, 1100*time.Millisecond, tv.tap(), tc.nodes, tc.args))
					if err != nil {
						t.Fatalf("seed %d, %s: %v", seed, tv.name, err)
					}
					if want == nil {
						want = r.Trace
						if n := bytes.Count(want, []byte(crashLine)); (tc.kills != nil) != (n == 2) {
							t.Fatalf("seed %d: %d crash lines in the plain trace:\n%s", seed, n, want)
						}
						if !bytes.Contains(want, []byte("| "+tc.first+"\n")) {
							t.Fatalf("seed %d: the guest did not reach its first line:\n%s", seed, want)
						}
					} else if !bytes.Equal(want, r.Trace) {
						t.Errorf("seed %d: the trace with the %s tap differs from the one with no tap (%d vs %d bytes):\n%s\n---\n%s", seed, tv.name, len(want), len(r.Trace), want, r.Trace)
					}
				}
			}
		})
	}
}

// TestCrashDiskTraceUnchanged pins the crashDisk refactor of kill's two
// paths: each traces its own KILL line, then (when the crash applies a
// cross-file pick) the CROSS-FILE line and the "disk crash:" line, in the
// order the two inline copies wrote them, and not the other path's KILL line.
// The walmarker guest under torn crashes, seed 3, as TestResultDiskCrashesCrossFile.
func TestCrashDiskTraceUnchanged(t *testing.T) {
	walMarkerWasm(t) // build before the deadline starts (a once-only build)
	pick := FaultEvent{At: Dur(1200 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}}
	loss := lossAt(1500*time.Millisecond, 300*time.Millisecond)
	const live, down = "KILL (power loss)\n", "KILL (power loss, process down)\n"
	for _, tc := range []struct {
		name, kill, other string
		plan              *Plan
	}{
		{"live process", live, down, wmPlan(pick, loss)},
		{"process down", down, live, wmPlan(pick, killAt(1300*time.Millisecond, 0), loss)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			c, _ := wmConfig(ctx, 3, "", tc.plan)
			c.StopAt = 3 * time.Second
			r := wmResult(t, c)
			if !pickApplied.Match(r.Trace) {
				t.Errorf("no applied cross-file line right before the crash line\n%s", r.Trace)
			}
			checkDiskCrashes(t, r, 1, []string{tc.kill}, []string{tc.other})
			rest := r.Trace
			for _, w := range []string{strings.TrimSuffix(tc.kill, "\n"), "CROSS-FILE ", " disk crash: "} {
				i := bytes.Index(rest, []byte(w))
				if i < 0 {
					t.Fatalf("no %q row after the ones before it:\n%s", w, r.Trace)
				}
				rest = rest[i+len(w):]
			}
		})
	}
}

// TestDiskTapRefusedWithBranch: a tap does not go with a branched run, and
// the refusal is one check, checkForkAdjust, that a fresh config's check and
// a fork's adjust both run. A tap on a config with no branch passes check;
// one with a branch is refused by check, by Run and by TakeSnapshot before
// any side effect (the tap gets no call); a ForkWith whose adjust sets a tap
// is refused, and the same fork with an adjust that sets no tap runs.
func TestDiskTapRefusedWithBranch(t *testing.T) {
	wasm := walMarkerWasm(t)
	fresh, _ := wmConfig(context.Background(), 3, "", nil)
	tap := &quietTap{}
	plain := fresh
	plain.DiskTap = tap
	if err := plain.check(); err != nil {
		t.Errorf("a tap on a config with no branch is refused: %v", err)
	}
	branched := fresh
	branched.Branch = &Branch{At: 1 * time.Second, Keep: true}
	branched.DiskTap = tap
	for _, c := range []struct {
		name string
		call func() error
	}{
		{"check", branched.check},
		{"Run", func() error { _, err := Run(wasm, branched); return err }},
		{"TakeSnapshot", func() error { _, err := TakeSnapshot(wasm, branched); return err }},
	} {
		if err := c.call(); err == nil || !strings.Contains(err.Error(), "Config.DiskTap") || !strings.Contains(err.Error(), "branch") {
			t.Errorf("%s with a tap and a branch: %v, want an error naming Config.DiskTap and the branch", c.name, err)
		}
	}
	if tap.n != 0 {
		t.Errorf("the refused runs called the tap %d times", tap.n)
	}
	snapCfg := fresh
	snapCfg.Branch = &Branch{At: 1 * time.Second, Keep: true}
	snapCfg.Ctx = wallCtx(t, 30*time.Second)
	sn, err := TakeSnapshot(wasm, snapCfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sn.ForkWith(0, nil, func(c *Config) { c.DiskTap = tap }); err == nil || !strings.Contains(err.Error(), "Config.DiskTap") {
		t.Errorf("ForkWith whose adjust sets a tap: %v, want an error naming Config.DiskTap", err)
	}
	if tap.n != 0 {
		t.Errorf("the refused fork called the tap %d times", tap.n)
	}
	r, err := sn.ForkWith(0, nil, func(c *Config) { c.StopAt, c.Ctx = 4*time.Second, wallCtx(t, 30*time.Second) })
	if err != nil {
		t.Fatalf("ForkWith with an adjust that sets no tap: %v", err)
	}
	if len(r.Disks) != 1 || r.Disks[0] == sn.sim.disks[0] {
		t.Errorf("the fork's disk is not a clone of the snapshot's")
	}
}
