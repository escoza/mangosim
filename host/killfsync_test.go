package host

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// A plain kill that lands while the guest waits in an fsync is deferred to
// the fsync's end, as on Linux (SIGKILL leaves a process in D until the
// fsync completes; the research notes): the
// fsync's data is durable, the process takes no further guest step, and
// peers see it alive until then. testdata/killfsync is the guest: n0 logs
// and fsyncs records and holds a listener, n1 holds a connection to it.

var (
	kfOnce sync.Once
	kfWasm []byte
)

func killfsyncWasm(t *testing.T) []byte {
	t.Helper()
	kfOnce.Do(func() { kfWasm = buildWasm(t, "./testdata/killfsync") })
	if kfWasm == nil {
		t.Fatal("testdata/killfsync did not build")
	}
	return kfWasm
}

// kfLat is the fsync latency of every run: each fsync waits in [10, 30) ms.
const kfLat = 20 * time.Millisecond

// kfRun runs the killfsync guest on two nodes (n0 server, n1 client) for
// 700 ms with the fsync latency and a 30 s wall deadline.
func kfRun(t *testing.T, kills []Kill, tune ...func(*Config)) *Result {
	t.Helper()
	killfsyncWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: 700 * time.Millisecond,
			Net:    DefaultNet(),
			Disk:   disk.Mode{FsyncLat: kfLat},
			Kills:  kills,
			Args:   func(i int) []string { return []string{"-role", map[int]string{0: "server", 1: "client"}[i]} },
		},
		Harness: Harness{
			Ctx: ctx,
		},
	}
	for _, f := range tune {
		f(&c)
	}
	r, err := Run(killfsyncWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// kfLine is one trace line: its virtual time, who and message ("| ..." for
// guest output).
type kfLine struct {
	at       time.Duration
	who, msg string
}

func kfLines(tr []byte) []kfLine {
	var out []kfLine
	for _, l := range strings.Split(string(tr), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}
		at, ok := kfVirt(f[0])
		if !ok {
			continue
		}
		out = append(out, kfLine{at, f[1], strings.Join(f[2:], " ")})
	}
	return out
}

func kfVirt(s string) (time.Duration, bool) {
	sec, ns, ok := strings.Cut(s, ".")
	a, err1 := strconv.ParseInt(sec, 10, 64)
	b, err2 := strconv.ParseInt(ns, 10, 64)
	if !ok || err1 != nil || err2 != nil || len(ns) != 9 {
		return 0, false
	}
	return time.Duration(a)*time.Second + time.Duration(b), true
}

// find is every line of who with message msg.
func kfFind(ls []kfLine, who, msg string) []kfLine {
	var out []kfLine
	for _, l := range ls {
		if l.who == who && l.msg == msg {
			out = append(out, l)
		}
	}
	return out
}

// kfAck is the virtual time of n0.0's "ACK i" in a fault-free run: the
// fsync of record i ends then, and started at least 10 ms earlier.
func kfAck(t *testing.T, i int) time.Duration {
	t.Helper()
	ls := kfFind(kfLines(kfRun(t, nil).Trace), "n0.0", fmt.Sprintf("| ACK %d", i))
	if len(ls) != 1 {
		t.Fatalf("fault-free run: %d lines ACK %d", len(ls), i)
	}
	return ls[0].at
}

// kfRecord is the record whose fsync the kills land in.
const kfRecord = 8

// kfInstants are 3 kill instants inside the fsync wait of kfRecord, and
// that wait's end (the ACK's time).
func kfInstants(t *testing.T) ([]time.Duration, time.Duration) {
	ack := kfAck(t, kfRecord)
	return []time.Duration{ack - 9*time.Millisecond, ack - 4*time.Millisecond, ack - time.Millisecond}, ack
}

// recovered is n0.1's RECOVER count, -1 if absent.
func kfRecovered(t *testing.T, ls []kfLine) int {
	t.Helper()
	for _, l := range ls {
		if l.who == "n0.1" && strings.HasPrefix(l.msg, "| RECOVER ") {
			n, err := strconv.Atoi(strings.TrimPrefix(l.msg, "| RECOVER "))
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	return -1
}

// one returns the single line of who with msg, failing otherwise.
func kfOne(t *testing.T, ls []kfLine, tr []byte, who, msg string) kfLine {
	t.Helper()
	got := kfFind(ls, who, msg)
	if len(got) != 1 {
		t.Fatalf("%d lines %q of %s, want 1\n%s", len(got), msg, who, tr)
	}
	return got[0]
}

// TestKillFsyncDefersToDeadline: at 3 instants inside an fsync wait a plain
// kill is traced deferred at its instant; the death (KILL (after fsync),
// exit 137) comes at the wait's end; the guest prints nothing after the kill
// and never sees the fsync return (no ACK of the record); the peer sees the
// connection close only after the death; and after a power loss on the down
// process and a restart the record is durable and the port is free again.
func TestKillFsyncDefersToDeadline(t *testing.T) {
	ks, ack := kfInstants(t)
	for _, k := range ks {
		t.Run(k.String(), func(t *testing.T) {
			r := kfRun(t, []Kill{{Node: 0, At: k}, {Node: 0, At: k + 60*time.Millisecond, PowerLoss: true, RestartAt: k + 100*time.Millisecond}})
			ls := kfLines(r.Trace)
			if d := kfOne(t, ls, r.Trace, "n0.0", "KILL (deferred: fsync in progress)"); d.at != k {
				t.Fatalf("deferred kill at %v, want %v", d.at, k)
			}
			death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at
			if death <= k || death > ack || ack-death >= time.Millisecond {
				t.Fatalf("death at %v: want after the kill %v, at the fsync's end (ACK at %v in the fault-free run)", death, k, ack)
			}
			if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != death {
				t.Fatalf("exit 137 at %v, want the death %v", e.at, death)
			}
			if len(kfFind(ls, "n0.0", "KILL")) != 0 {
				t.Fatalf("a plain KILL line besides the deferred one\n%s", r.Trace)
			}
			for _, l := range ls {
				if l.who == "n0.0" && strings.HasPrefix(l.msg, "| ") && l.at > k {
					t.Fatalf("guest line after the kill: %v %q", l.at, l.msg)
				}
			}
			if len(kfFind(ls, "n0.0", fmt.Sprintf("| ACK %d", kfRecord))) != 0 {
				t.Fatal("the guest saw the deferred fsync return")
			}
			closed := kfFind(ls, "n1.0", "| PEER CLOSED")
			if len(closed) == 0 || closed[0].at < death {
				t.Fatalf("peer close %v, want one after the death %v\n%s", closed, death, r.Trace)
			}
			if got := kfRecovered(t, ls); got != kfRecord+1 {
				t.Fatalf("RECOVER %d after the power loss, want %d (the record whose fsync the kill waited for is durable)\n%s", got, kfRecord+1, r.Trace)
			}
			kfOne(t, ls, r.Trace, "n0.1", "| LISTEN ok")
		})
	}
}

// TestKillFsyncDeterministic: the same deferred-kill run twice gives the
// same trace.
func TestKillFsyncDeterministic(t *testing.T) {
	ks, _ := kfInstants(t)
	kills := []Kill{{Node: 0, At: ks[1], RestartAt: ks[1] + 50*time.Millisecond}}
	if a, b := kfRun(t, kills), kfRun(t, kills); !bytes.Equal(a.Trace, b.Trace) {
		t.Fatal("deferred-kill run not deterministic")
	}
}

// TestPowerLossInFsyncWindowLoses: a power loss in the same windows ends the
// process at once, before the fsync completes, and the record is lost.
func TestPowerLossInFsyncWindowLoses(t *testing.T) {
	ks, _ := kfInstants(t)
	for _, k := range ks {
		t.Run(k.String(), func(t *testing.T) {
			r := kfRun(t, []Kill{{Node: 0, At: k, PowerLoss: true, RestartAt: k + 100*time.Millisecond}})
			ls := kfLines(r.Trace)
			if p := kfOne(t, ls, r.Trace, "n0.0", "KILL (power loss)"); p.at != k {
				t.Fatalf("power loss at %v, want %v", p.at, k)
			}
			if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != k {
				t.Fatalf("exit 137 at %v, want %v", e.at, k)
			}
			if bytes.Contains(r.Trace, []byte("KILL (deferred")) || bytes.Contains(r.Trace, []byte("KILL (after fsync)")) {
				t.Fatalf("power loss deferred\n%s", r.Trace)
			}
			if got := kfRecovered(t, ls); got != kfRecord {
				t.Fatalf("RECOVER %d, want %d (the in-flight fsync never completed)", got, kfRecord)
			}
		})
	}
}

// TestKillOutsideFsyncIsImmediate: a kill while the guest sleeps
// (poll_oneoff) and a kill while it waits in a SpinYield spin wait (the
// other host wait) both end the process at their instant, with no deferral.
func TestKillOutsideFsyncIsImmediate(t *testing.T) {
	ack := kfAck(t, kfRecord)
	k := ack + 5*time.Millisecond // inside the 10 ms sleep after the ACK
	r := kfRun(t, []Kill{{Node: 0, At: k}})
	ls := kfLines(r.Trace)
	if l := kfOne(t, ls, r.Trace, "n0.0", "KILL"); l.at != k {
		t.Fatalf("sleep: KILL at %v, want %v", l.at, k)
	}
	if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != k {
		t.Fatalf("sleep: exit 137 at %v, want %v", e.at, k)
	}
	if bytes.Contains(r.Trace, []byte("KILL (")) {
		t.Fatalf("sleep: kill deferred\n%s", r.Trace)
	}

	const y, ks = 10 * time.Millisecond, 105 * time.Millisecond
	spinwriteWasm(t)
	c := swCfg(t, y, 200*time.Millisecond)
	c.Kills = []Kill{{Node: 0, At: ks}}
	r = swRun(t, c)
	ls = kfLines(r.Trace)
	var last kfLine
	for _, l := range ls {
		if l.who == "n0.0" && l.at < ks && !strings.HasPrefix(l.msg, "| ") {
			last = l
		}
	}
	if !strings.HasPrefix(last.msg, "spinyield ") || ks-last.at >= y {
		t.Fatalf("spin: the kill did not land in a spin wait (last host line %v %q)", last.at, last.msg)
	}
	if l := kfOne(t, ls, r.Trace, "n0.0", "KILL"); l.at != ks {
		t.Fatalf("spin: KILL at %v, want %v", l.at, ks)
	}
	if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != ks {
		t.Fatalf("spin: exit 137 at %v, want %v", e.at, ks)
	}
	if bytes.Contains(r.Trace, []byte("KILL (")) {
		t.Fatalf("spin: kill deferred\n%s", r.Trace)
	}
}

// TestKillFsyncRestartInWindow: a plan restart due inside the deferral
// window is held, not dropped: the next incarnation spawns at the death.
func TestKillFsyncRestartInWindow(t *testing.T) {
	ks, _ := kfInstants(t)
	k := ks[0]
	r := kfRun(t, []Kill{{Node: 0, At: k, RestartAt: k + time.Millisecond}})
	ls := kfLines(r.Trace)
	death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at
	if death <= k+time.Millisecond {
		t.Fatalf("death %v is not after the restart instant %v", death, k+time.Millisecond)
	}
	if sp := kfOne(t, ls, r.Trace, "n0.1", "spawn"); sp.at != death {
		t.Fatalf("n0.1 spawn at %v, want the death %v", sp.at, death)
	}
	if got := kfRecovered(t, ls); got != kfRecord+1 {
		t.Fatalf("RECOVER %d, want %d", got, kfRecord+1)
	}
	kfOne(t, ls, r.Trace, "n0.1", fmt.Sprintf("| ACK %d", kfRecord+1))
}

// TestKillFsyncSecondKill: (a) a second plain kill in the window is
// deferred too, and the process dies once; (b) a power loss in the window
// after a deferred kill ends the process at once, the fsync never completes
// (the record is lost), no deferred death follows, and the next incarnation
// fsyncs and runs to StopAt (its own node struct has no pending kill).
func TestKillFsyncSecondKill(t *testing.T) {
	ks, _ := kfInstants(t)
	k := ks[0]
	t.Run("two kills", func(t *testing.T) {
		r := kfRun(t, []Kill{{Node: 0, At: k}, {Node: 0, At: k + time.Millisecond}})
		ls := kfLines(r.Trace)
		if n := len(kfFind(ls, "n0.0", "KILL (deferred: fsync in progress)")); n != 2 {
			t.Fatalf("%d deferred lines, want 2\n%s", n, r.Trace)
		}
		death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at
		if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != death {
			t.Fatalf("exit 137 at %v, want %v", e.at, death)
		}
	})
	t.Run("then power loss", func(t *testing.T) {
		p := k + time.Millisecond
		r := kfRun(t, []Kill{{Node: 0, At: k}, {Node: 0, At: p, PowerLoss: true, RestartAt: k + 100*time.Millisecond}})
		ls := kfLines(r.Trace)
		kfOne(t, ls, r.Trace, "n0.0", "KILL (deferred: fsync in progress)")
		if l := kfOne(t, ls, r.Trace, "n0.0", "KILL (power loss)"); l.at != p {
			t.Fatalf("power loss at %v, want %v", l.at, p)
		}
		if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != p {
			t.Fatalf("exit 137 at %v, want the power loss %v", e.at, p)
		}
		if bytes.Contains(r.Trace, []byte("KILL (after fsync)")) {
			t.Fatalf("a deferred death after the power loss\n%s", r.Trace)
		}
		if got := kfRecovered(t, ls); got != kfRecord {
			t.Fatalf("RECOVER %d, want %d (the power loss cut the fsync)", got, kfRecord)
		}
		var acks int
		for _, l := range ls {
			if l.who == "n0.1" && strings.HasPrefix(l.msg, "| ACK ") {
				acks++
			}
			if l.who == "n0.1" && strings.HasPrefix(l.msg, "exit") && l.at < 700*time.Millisecond {
				t.Fatalf("n0.1 exited before StopAt: %v %q", l.at, l.msg)
			}
		}
		if acks < 5 {
			t.Fatalf("n0.1 acknowledged %d records, want its fsyncs to complete\n%s", acks, r.Trace)
		}
	})
}

// TestKillFsyncEIOStillDies: an fsync that ends in EIO (an XFS shutdown
// lands in the window) still ends a deferred kill: the EIO is traced, then
// the process dies; the guest never sees the error.
func TestKillFsyncEIOStillDies(t *testing.T) {
	ks, _ := kfInstants(t)
	k := ks[0]
	r := kfRun(t, []Kill{{Node: 0, At: k}}, func(c *Config) {
		c.DiskFaults = []DiskFault{{Node: 0, Kind: FFSShutdown, At: k + time.Millisecond, Dur: time.Second}}
	})
	ls := kfLines(r.Trace)
	death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at
	if e := kfOne(t, ls, r.Trace, "n0.0", "exit 137"); e.at != death {
		t.Fatalf("exit 137 at %v, want %v", e.at, death)
	}
	var eio bool
	for _, l := range ls {
		if l.who == "n0.0" && l.at == death && strings.HasPrefix(l.msg, "disk: EIO fsync") {
			eio = true
		}
		if l.who == "n0.0" && strings.HasPrefix(l.msg, "| ERR") {
			t.Fatalf("the guest saw the fsync's error: %q", l.msg)
		}
	}
	if !eio {
		t.Fatalf("no fsync EIO traced at the death\n%s", r.Trace)
	}
}

// TestKillFsyncLivenessRestarts: a liveness phase that starts inside the
// deferral window restarts a core node once its deferred kill lands.
func TestKillFsyncLivenessRestarts(t *testing.T) {
	ks, _ := kfInstants(t)
	k := ks[0]
	r := kfRun(t, []Kill{{Node: 0, At: k}}, func(c *Config) {
		c.Liveness = &LivenessSpec{At: Dur(k + time.Millisecond), Bound: Dur(300 * time.Millisecond), Core: []int{0, 1}}
	})
	ls := kfLines(r.Trace)
	death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at
	if sp := kfOne(t, ls, r.Trace, "n0.1", "spawn"); sp.at != death {
		t.Fatalf("n0.1 spawn at %v, want the death %v", sp.at, death)
	}
	kfOne(t, ls, r.Trace, "sim", "LIVENESS restart n0")
}

// TestFaultLinesDeferredKill: FaultLines lists a deferred kill once, at its
// plan instant, as the plain "KILL" it is in a build whose guest was not in
// an fsync then; the death line is not a fault line.
func TestFaultLinesDeferredKill(t *testing.T) {
	ks, _ := kfInstants(t)
	k := ks[1]
	r := kfRun(t, []Kill{{Node: 0, At: k}})
	var kills []string
	for _, l := range FaultLines(r.Trace) {
		if strings.Contains(l, "KILL") {
			kills = append(kills, l)
		}
	}
	want := fmt.Sprintf("%d.%09d n0.0 KILL", k/time.Second, k%time.Second)
	if len(kills) != 1 || kills[0] != want {
		t.Fatalf("kill fault lines %q, want [%q]", kills, want)
	}
}

// TestKillFsyncHoldsOnlyPlanRestarts: a deferred kill holds a plan or
// liveness restart (supInc 0) until the death; a supervisor restart of an
// earlier incarnation's self-exit is not held (supervisedCurrent: it never
// revives a later incarnation), and a node with no deferred kill holds none.
func TestKillFsyncHoldsOnlyPlanRestarts(t *testing.T) {
	s := liveSim(2, 2, []int{0, 1}, 5*time.Second)
	n := s.nodes[0]
	n.inc = 1 // incarnation 1 runs; supInc 1 below names incarnation 0's exit
	s.fire(&event{kind: evRestart, idx: 0})
	if n.restartPending {
		t.Fatal("a live node with no deferred kill held a restart")
	}
	n.killPending = true
	s.fire(&event{kind: evRestart, idx: 0, supInc: int32(n.inc)})
	if n.restartPending {
		t.Fatal("a supervisor restart of an earlier incarnation was held")
	}
	s.fire(&event{kind: evRestart, idx: 0})
	if !n.restartPending {
		t.Fatal("a plan restart in the deferral window was not held")
	}
}

// TestKillFsyncChildAndMapping: a deferred kill's death tears the process
// down as kill's live branch does. Its child dies after "KILL (after fsync)"
// and before the parent's "exit 137" (dieKilled's killKids: exited's
// procExited alone would kill it after that line). The mapped store made
// before the in-flight fsync survives into the next incarnation (pullAll;
// exited repeats it, so this pins the outcome, not the call). A supervisor
// does not restart the host-killed process (hostKill; superviseExit also
// skips exit 137, so this too pins the outcome).
func TestKillFsyncChildAndMapping(t *testing.T) {
	execWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := procCfg(12, "fsyncchild")
	c.Ctx = ctx
	c.Disk = disk.Mode{FsyncLat: kfLat}
	c.StopAt = 3 * time.Second
	c.Kills = []Kill{{Node: 0, At: time.Second, RestartAt: 2 * time.Second}}
	c.Supervisor = &SupervisorSpec{Delay: Dur(time.Millisecond), Max: 3}
	r := procRun(t, c)
	ls := kfLines(r.Trace)
	if d := kfOne(t, ls, r.Trace, "n0.0", "KILL (deferred: fsync in progress)"); d.at != time.Second {
		t.Fatalf("deferred kill at %v, want 1s", d.at)
	}
	first := func(ok func(kfLine) bool) int {
		for i, l := range ls {
			if ok(l) {
				return i
			}
		}
		t.Fatalf("no such line\n%s", r.Trace)
		return -1
	}
	death := first(func(l kfLine) bool { return l.who == "n0.0" && l.msg == "KILL (after fsync)" })
	kid := first(func(l kfLine) bool { return strings.HasPrefix(l.who, "n0.0/p") && l.msg == "KILL signal 9" })
	exit := first(func(l kfLine) bool { return l.who == "n0.0" && l.msg == "exit 137" })
	if !(death < kid && kid < exit) {
		t.Fatalf("lines death %d, child kill %d, exit %d: want the child killed between the death and the exit\n%s", death, kid, exit, r.Trace)
	}
	kfOne(t, ls, r.Trace, "n0.0", "exit 137")
	last := -1
	for _, l := range ls {
		if n, ok := strings.CutPrefix(l.msg, "| RESULT fsyncchild ack "); ok && l.who == "n0.0" {
			last, _ = strconv.Atoi(n)
		}
	}
	if last < 0 {
		t.Fatalf("no record acknowledged before the kill\n%s", r.Trace)
	}
	kfOne(t, ls, r.Trace, "n0.1", fmt.Sprintf("| RESULT fsyncchild mapped %q", fmt.Sprintf("store %06d", last+1)))
	if bytes.Contains(r.Trace, []byte("SUPERVISOR")) {
		t.Fatalf("a supervisor restart of a host-killed process\n%s", r.Trace)
	}
}

// TestKillFsyncDefaultCost is the default-cost row beside the FsyncLat
// cases above: under ext4 with FsyncLat 0 every fsync waits the profile's
// fixed 1 ms (disk fsProfile.syncCost), so a plain kill half-way through
// record kfRecord's fsync is deferred to the wait's end and the record is
// durable after a later power loss, while a power loss at the same instant
// ends the process at once and loses the record (the fsync is unapplied).
func TestKillFsyncDefaultCost(t *testing.T) {
	ext4 := func(c *Config) { c.Disk = disk.Mode{FS: disk.FSExt4} }
	acks := kfFind(kfLines(kfRun(t, nil, ext4).Trace), "n0.0", fmt.Sprintf("| ACK %d", kfRecord))
	if len(acks) != 1 {
		t.Fatalf("fault-free ext4 run: %d lines ACK %d", len(acks), kfRecord)
	}
	ack := acks[0].at
	k := ack - 500*time.Microsecond
	t.Run("kill", func(t *testing.T) {
		r := kfRun(t, []Kill{{Node: 0, At: k}, {Node: 0, At: k + 60*time.Millisecond, PowerLoss: true, RestartAt: k + 100*time.Millisecond}}, ext4)
		ls := kfLines(r.Trace)
		if d := kfOne(t, ls, r.Trace, "n0.0", "KILL (deferred: fsync in progress)"); d.at != k {
			t.Fatalf("deferred kill at %v, want %v", d.at, k)
		}
		if death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after fsync)").at; death != ack {
			t.Fatalf("death at %v, want the 1 ms wait's end %v", death, ack)
		}
		if got := kfRecovered(t, ls); got != kfRecord+1 {
			t.Fatalf("RECOVER %d, want %d (the deferred fsync completed)\n%s", got, kfRecord+1, r.Trace)
		}
	})
	t.Run("power", func(t *testing.T) {
		r := kfRun(t, []Kill{{Node: 0, At: k, PowerLoss: true, RestartAt: k + 100*time.Millisecond}}, ext4)
		ls := kfLines(r.Trace)
		if p := kfOne(t, ls, r.Trace, "n0.0", "KILL (power loss)"); p.at != k {
			t.Fatalf("power loss at %v, want %v", p.at, k)
		}
		if got := kfRecovered(t, ls); got != kfRecord {
			t.Fatalf("RECOVER %d, want %d (the fsync in its wait never completed)\n%s", got, kfRecord, r.Trace)
		}
	})
}
