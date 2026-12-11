package host

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// NetConfig.PartitionDrops after the heal: host/testdata/partdrop, n0 the
// server and n1 the client. n1->n0 is cut one way from 500ms to the heal;
// n1 writes at 600ms; the segment is dropped and resent at 800ms (RTO
// 200ms). The matrix pins what follows an abort, so it runs with the
// budget pdGiveUp, not Linux's: if the cut has healed by 800ms the resend
// is delivered and the connection lives on (pdHealBefore); else n1's
// socket gives up and is gone at 801ms (the RTO clamped to the budget,
// plus a jiffy), and n0's end is half-open (pdHealAfter). A segment n0 sends to the gone socket is answered
// with an RST when the path back is open; else it is retransmitted on the
// Linux RTO backoff (200ms doubling) and the first retransmit that gets
// through is answered, or n0 times out after tcpRetransTimeout. A SYN of
// the gone socket is not accepted. The research notes
// have the bug this pins (the peer's data was dropped
// without RST or trace line).

var (
	pdOnce sync.Once
	pdWasm []byte
)

func partdropWasm(t *testing.T) []byte {
	t.Helper()
	pdOnce.Do(func() { pdWasm = buildWasm(t, "./testdata/partdrop") })
	if pdWasm == nil {
		t.Fatal("partdrop guest did not build")
	}
	return pdWasm
}

const (
	pdHealBefore = 700 * time.Millisecond  // the cut heals before n1's resend at 800ms, which gets through
	pdHealAfter  = 1500 * time.Millisecond // ... after it: n1 gives up at 801ms (pdGiveUp)
	pdGiveUp     = 200 * time.Millisecond  // the matrix's PartDropGiveUp: n1's budget from its drop at 600ms
)

// pdCfg is a two-node run of scen with the n1->n0 cut [500ms, heal).
func pdCfg(seed uint64, m CloseMode, heal, stop time.Duration, args ...string) Config {
	nc := NetConfig{MinLat: time.Millisecond, MaxLat: 5 * time.Millisecond, RTO: 200 * time.Millisecond,
		PartitionDrops: true, PartDropGiveUp: pdGiveUp, Close: m,
		Partitions: []Partition{{From: 500 * time.Millisecond, To: heal, Side: []int{1}, OneWay: true}}}
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  2,
			StopAt: stop,
			Net:    nc,
			Args:   func(id int) []string { return append([]string{"-id", fmt.Sprint(id)}, args...) },
		},
	}
}

var pdT = regexp.MustCompile(` t=(\d+)`)

// pdWantFinal checks node's FINAL line: it starts with prefix and, when
// hi > 0, carries t= in [lo, hi] virtual ms.
func pdWantFinal(t *testing.T, r *Result, node int, prefix string, lo, hi int) {
	t.Helper()
	f, _ := finalsFor(t, r, 2)
	got, ok := f[node]
	if !ok || !strings.HasPrefix(got, prefix) {
		t.Errorf("n%d FINAL %q, want prefix %q\n%s", node, got, prefix, tail(r.Trace, 40))
		return
	}
	if hi == 0 {
		return
	}
	m := pdT.FindStringSubmatch(got)
	if m == nil {
		t.Errorf("n%d FINAL %q has no t=", node, got)
		return
	}
	if v, _ := strconv.Atoi(m[1]); v < lo || v > hi {
		t.Errorf("n%d FINAL %q, want t in [%d, %d] ms\n%s", node, got, lo, hi, tail(r.Trace, 40))
	}
}

// pdCell is one cell of the state matrix: n1 aborted (sender) x what the
// half-open n0 does x when the cut heals x what happens to n1's host.
type pdCell struct {
	name   string        // subtest name
	heal   time.Duration // end of the n1->n0 cut
	args   []string      // guest flags
	n0     string        // prefix of n0's FINAL; "-" = not checked
	lo, hi int           // window of n0's t=, virtual ms; hi 0 = no t= check
	n1     string        // prefix of n1's FINAL; "" = the half default (reset at the abort), "-" = not checked, "alive" = no FINAL (never reset)
	has    []string      // trace substrings that must appear
	hasnt  []string      // trace substrings that must not appear
	count  string        // trace substring that must appear exactly nCount times ("" = no count)
	nCount int
	kills  []Kill        // faults of n1's host
	recut  bool          // add a second cut of n1, both ways, [790ms, 2s)
	silent bool          // PowerLossSilent
	stop   time.Duration // StopAt; 0 = 3.5s
	modes  []CloseMode   // close modes to run; nil = both
	linux  bool          // Linux's budget (PartDropGiveUp 0), not pdGiveUp
}

// A segment n0 sends at 1s that goes unanswered is retransmitted at
// 1s + 0.2s*(2^k - 1): 1.2, 1.6, 2.4, 4.0, ... 26.4, 52.0s; the give-up is
// tcpRetransTimeout after the first send, at about 925.6s.
func pdCells() []pdCell {
	const rstData, rstFIN = "data to aborted socket: RST to n0.0", "FIN to aborted socket: RST to n0.0"
	const lost, answered = " lost to partition", "retransmit answered by RST from aborted socket at n1.0"
	const timeout = "retransmit timeout at n0.0"
	const resent, givesUp = "conn=1 resend 1B n1->n0 due 800ms (RTO)", "(RTO resend across partition: n1.0 gives up)"
	power := []Kill{{Node: 1, At: 1200 * time.Millisecond, PowerLoss: true}}
	restart := []Kill{{Node: 1, At: 1200 * time.Millisecond, RestartAt: 2 * time.Second, PowerLoss: true}}
	half := func(peer string, more ...string) []string {
		return append([]string{"-scen", "half", "-peer", peer}, more...)
	}
	return []pdCell{
		// peer writes: an RST after MinLat when the path back is open; else
		// the first retransmit after the heal gets it, never the heal itself
		// the cut heals before the resend: it is delivered, nobody is reset
		// (both stay blocked in their reads, so neither prints FINAL)
		{name: "write/heal-before", heal: pdHealBefore, args: half("write"),
			n0: "-", n1: "alive", has: []string{resent, "deliver 1B"}, hasnt: []string{givesUp, "aborted socket", "RST to"}},
		{name: "write/heal-after", heal: pdHealAfter, args: half("write"),
			n0: "write w=ok read=reset", lo: 1600, hi: 1620, has: []string{rstData + lost, answered}},
		{name: "write-after-heal/heal-after", heal: pdHealAfter, args: half("write", "-pat", "1.6s"),
			n0: "write w=ok read=reset", lo: 1600, hi: 1630, has: []string{rstData + " at 1.60"}, hasnt: []string{lost}},
		// each segment that reaches the gone socket is answered on its own
		{name: "write-twice/heal-after", heal: pdHealAfter, args: half("write", "-twice"),
			n0: "write w=ok read=reset", lo: 1600, hi: 1620, count: rstData + lost, nCount: 2, has: []string{answered}},
		// a 30s cut: the RST comes with the retransmit at 52s, not at 30s
		{name: "write/cut-30s", heal: 30 * time.Second, args: half("write"),
			n0: "write w=ok read=reset", lo: 52000, hi: 52020, has: []string{answered}, stop: 60 * time.Second},
		// a cut past the retransmit budget: ETIMEDOUT, no RST
		{name: "write/cut-past-budget", heal: 1000 * time.Second, args: half("write"),
			n0: "write w=ok read=timedout", lo: 925600, hi: 925620, has: []string{timeout}, hasnt: []string{answered},
			stop: 930 * time.Second},
		// n1's host powered off before the heal: nothing answers, ETIMEDOUT
		{name: "write/power-off-at-heal", heal: pdHealAfter, args: half("write"),
			n0: "write w=ok read=timedout", lo: 925600, hi: 925620, n1: "-", has: []string{rstData + lost, timeout},
			hasnt: []string{"answered by RST"}, kills: power, silent: true, stop: 930 * time.Second},
		// ... and a FIN sent after the heal to the powered-off host: no RST either
		{name: "shut/power-off-at-heal", heal: pdHealAfter, args: half("shut", "-pat", "1.6s"),
			n0: "shut h=ok read=timedout", lo: 926200, hi: 926220, n1: "-", has: []string{"FIN to aborted socket: n1.0 powered off, no RST", timeout},
			hasnt: []string{"answered by RST", rstFIN}, kills: power, silent: true, stop: 930 * time.Second},
		// ... and restarted after the heal: its kernel answers the next retransmit (2.4s)
		{name: "write/restart-after-heal", heal: pdHealAfter, args: half("write"),
			n0: "write w=ok read=reset", lo: 2400, hi: 2420, n1: "-",
			has: []string{"retransmit answered by RST from restarted n1.0"}, kills: restart, silent: true},
		// n1's process killed, its kernel up: the gone socket is still answered
		{name: "write/killed", heal: pdHealAfter, args: half("write", "-pat", "1.6s"),
			n0: "write w=ok read=reset", lo: 1600, hi: 1620, n1: "-", has: []string{rstData + " at 1.60"},
			kills: []Kill{{Node: 1, At: 1200 * time.Millisecond}}, modes: []CloseMode{CloseLinux}},
		// peer only reads: it sends nothing, so it stays half-open (as in TCP)
		{name: "read/heal-before", heal: pdHealBefore, args: half("read"),
			n0: "read=deadline", lo: 2000, hi: 2030, n1: "alive", has: []string{resent}, hasnt: []string{"RST to n0.0", "aborted socket", givesUp}},
		{name: "read/heal-after", heal: pdHealAfter, args: half("read"),
			n0: "read=deadline", lo: 2000, hi: 2030, hasnt: []string{"RST to n0.0", "aborted socket"}},
		{name: "read/heal-after-long", heal: pdHealAfter, args: half("read", "-rdl", "600s"),
			n0: "read=deadline", lo: 601000, hi: 601030, hasnt: []string{"RST to n0.0", "aborted socket", "retransmit"},
			stop: 605 * time.Second},
		// peer shuts its write side: the FIN gets the RST (retransmitted
		// like data when the path back is cut), the read sees it
		{name: "shut/heal-before", heal: pdHealBefore, args: half("shut"),
			n0: "-", n1: "read=eof", has: []string{resent, "FIN to n1.0"}, hasnt: []string{rstFIN, givesUp}},
		{name: "shut/heal-after", heal: pdHealAfter, args: half("shut"),
			n0: "shut h=ok read=reset", lo: 1600, hi: 1620, has: []string{rstFIN + lost, answered}, hasnt: []string{"FIN to n1.0"}},
		// peer closes: its FIN is answered too (the RST finds a closed
		// socket; across the cut it is lost and nobody retransmits)
		{name: "close/heal-before", heal: pdHealBefore, args: half("close"),
			n0: "closed", n1: "-", has: []string{resent}, hasnt: []string{"aborted socket", givesUp}},
		{name: "close/heal-after", heal: pdHealAfter, args: half("close"),
			n0: "closed", has: []string{rstFIN + lost}, hasnt: []string{"FIN to n1.0"}},
		// a dial into the cut: the SYN is held, and the data written before
		// the handshake waits behind it (Linux's connect blocks), so it is
		// not dropped and the socket is not aborted, whenever the cut heals
		{name: "syn/heal-before", heal: pdHealBefore, args: []string{"-scen", "syn"},
			n0: "accepted=1", n1: "alive", has: []string{"conn=1 deliver 1B"}, hasnt: []string{"DROP", "SYN from aborted socket"}},
		{name: "syn/heal-after", heal: pdHealAfter, args: []string{"-scen", "syn"},
			n0: "accepted=1", n1: "alive", has: []string{"conn=1 deliver 1B"}, hasnt: []string{"DROP", "SYN from aborted socket"}},
		// the resend finds a second cut (n1 cut both ways from 790ms): the
		// heal of the first does not save it; n1 gives up at 800ms
		{name: "write/recut-at-resend", heal: pdHealBefore, args: half("write", "-pat", "2.1s"), recut: true,
			n0: "write w=ok read=reset", lo: 2100, hi: 2120, has: []string{givesUp, rstData + " at 2.10"}},
		// Linux's budget: a 3s cut [500ms, 3.5s) heals before the budget is
		// spent; n1's resends at 800ms, 1.2s, 2.0s are lost and the one at
		// 3.6s is delivered; n0 reads it, nobody is reset
		{name: "linux/cut-3s", heal: 3500 * time.Millisecond, args: half("read", "-rdl", "4s"), linux: true,
			n0: "read=deadline", lo: 5000, hi: 5030, n1: "alive",
			has:   []string{"conn=1 resend 1B n1->n0 still cut, next due 3.6s (RTO backoff 3)", "conn=1 deliver 1B"},
			hasnt: []string{givesUp, "RST to", "aborted socket"}, stop: 6 * time.Second},
		// ... a cut past it: n1 gives up at the 16th RTO, 600ms + 924.6s
		{name: "linux/cut-past-budget", heal: 1000 * time.Second, args: half("read", "-rdl", "1000s"), linux: true,
			n0: "-", n1: "read=reset", has: []string{givesUp, "still cut, next due 15m25.2s (RTO backoff 15)"},
			count: "still cut, next due", nCount: 15, stop: 930 * time.Second},
	}
}

// TestPartDropHalfOpenMatrix runs every cell under its close modes and
// seeds 1-3. In every half cell n1 itself sees the abort at 800ms.
func TestPartDropHalfOpenMatrix(t *testing.T) {
	wasm := partdropWasm(t)
	for _, c := range pdCells() {
		modes := c.modes
		if modes == nil {
			modes = []CloseMode{ClosePosixSim, CloseLinux}
		}
		for _, m := range modes {
			t.Run(c.name+"/"+m.String(), func(t *testing.T) {
				for seed := uint64(1); seed <= 3; seed++ {
					pdRunCell(t, wasm, c, m, seed)
				}
			})
		}
	}
}

func pdRunCell(t *testing.T, wasm []byte, c pdCell, m CloseMode, seed uint64) {
	t.Helper()
	stop := c.stop
	if stop == 0 {
		stop = 3500 * time.Millisecond
	}
	cf := pdCfg(seed, m, c.heal, stop, c.args...)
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
	r, err := Run(wasm, cf)
	if err != nil {
		t.Fatal(err)
	}
	if c.n0 != "-" {
		pdWantFinal(t, r, 0, c.n0, c.lo, c.hi)
	}
	switch c.n1 {
	case "alive":
		f, _ := finalsFor(t, r, 2)
		if got, ok := f[1]; ok {
			t.Errorf("seed %d: n1 FINAL %q, want none (its socket lives)\n%s", seed, got, tail(r.Trace, 40))
		}
	case "":
		pdWantFinal(t, r, 1, "read=reset", 800, 810)
	case "-":
	default:
		pdWantFinal(t, r, 1, c.n1, 0, 0)
	}
	tr := string(r.Trace)
	for _, s := range c.has {
		if !strings.Contains(tr, s) {
			t.Errorf("seed %d: trace has no %q\n%s", seed, s, tail(r.Trace, 40))
		}
	}
	for _, s := range c.hasnt {
		if strings.Contains(tr, s) {
			t.Errorf("seed %d: trace has %q\n%s", seed, s, tail(r.Trace, 40))
		}
	}
	if c.count != "" {
		if n := strings.Count(tr, c.count); n != c.nCount {
			t.Errorf("seed %d: trace has %d x %q, want %d\n%s", seed, n, c.count, c.nCount, tail(r.Trace, 40))
		}
	}
}

// TestPartDropNATSSeed8 is the NATS seed 8 pattern in two nodes: n1's route
// is aborted by a one-way cut (its resend at 800ms is still cut), and n1
// re-dials into the cut. n0 must see the stale route reset on its first ping
// after the heal. The re-dial's SYN is held and the data written before the
// handshake waits behind it (synWait), so the re-dial is accepted after the
// heal and is live; before that fix its data was dropped, its socket gone
// before the SYN arrived, and the SYN refused (NATS seed 31, review 532 N4).
// Before #315 the ping went into the void (deadline) and stale SYNs were
// accepted.
func TestPartDropNATSSeed8(t *testing.T) {
	wasm := partdropWasm(t)
	for _, m := range []CloseMode{ClosePosixSim, CloseLinux} {
		for seed := uint64(1); seed <= 5; seed++ {
			cf := pdCfg(seed, m, pdHealAfter, 4*time.Second, "-scen", "nats8", "-pat", "1.6s", "-report", "3.5s")
			r, err := Run(wasm, cf)
			if err != nil {
				t.Fatal(err)
			}
			pdWantFinal(t, r, 0, "ping=reset", 1600, 1630)
			f, _ := finalsFor(t, r, 2)
			if got := f[0]; !strings.HasSuffix(got, " redials=ok") {
				t.Errorf("%v seed %d: n0 FINAL %q, want only the live re-dial accepted (redials=ok)\n%s", m, seed, got, tail(r.Trace, 40))
			}
			pdWantFinal(t, r, 1, "route=ok", 1500, 1800)
			if tr := string(r.Trace); strings.Contains(tr, "SYN from aborted socket") || !strings.Contains(tr, "DROP 2B n1->n0 (partition)") {
				t.Errorf("%v seed %d: want r1 dropped and given up, and no re-dial refused as stale\n%s", m, seed, tail(r.Trace, 40))
			}
		}
	}
}
