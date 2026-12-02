package host

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// The slow-io fault kind (plan fault-kinds-1120, PR-A2): Config.SlowIOs
// scales one node's ReadLat, WriteLat and OpLat by Factor in [At, At+Dur),
// fsync keeps slow-disk's factor, and a FaultMix that leaves SlowIO 0 is the
// pre-A2 mix byte for byte (JSON and Spec).

// TestFaultMixJSONUnchanged: FaultMix JSON for the zero mix, DefaultMix and
// the 13-weight mix is main's (3b01d47f) byte for byte: SlowIO is omitempty.
func TestFaultMixJSONUnchanged(t *testing.T) {
	all := FaultMix{Partition: 1, OneWay: 2, IsolateLeader: 3, Kill: 4, PowerLoss: 5, PowerLossAll: 6,
		Pause: 7, ClockStep: 8, SlowDisk: 9, DiskFull: 10, BadRange: 11, FSReadonly: 12, FSShutdown: 13}
	for _, c := range []struct {
		m    FaultMix
		want string
	}{
		{FaultMix{}, `{"Partition":0,"OneWay":0,"IsolateLeader":0,"Kill":0,"PowerLoss":0,"PowerLossAll":0,"Pause":0,"ClockStep":0,"SlowDisk":0,"DiskFull":0,"BadRange":0,"FSReadonly":0,"FSShutdown":0}`},
		{DefaultMix, `{"Partition":3,"OneWay":2,"IsolateLeader":3,"Kill":2,"PowerLoss":3,"PowerLossAll":1,"Pause":2,"ClockStep":2,"SlowDisk":0,"DiskFull":0,"BadRange":0,"FSReadonly":0,"FSShutdown":0}`},
		{all, `{"Partition":1,"OneWay":2,"IsolateLeader":3,"Kill":4,"PowerLoss":5,"PowerLossAll":6,"Pause":7,"ClockStep":8,"SlowDisk":9,"DiskFull":10,"BadRange":11,"FSReadonly":12,"FSShutdown":13}`},
	} {
		b, err := json.Marshal(c.m)
		if err != nil || string(b) != c.want {
			t.Errorf("json %s (%v), want main's %s", b, err, c.want)
		}
	}
	b, _ := json.Marshal(FaultMix{SlowIO: 4})
	if !strings.HasSuffix(string(b), `"FSShutdown":0,"SlowIO":4}`) {
		t.Errorf("a set SlowIO is not written last: %s", b)
	}
	var back FaultMix
	if err := json.Unmarshal(b, &back); err != nil || back != (FaultMix{SlowIO: 4}) {
		t.Errorf("SlowIO round trip: %+v %v", back, err)
	}
}

// TestSwarmMixSpecUnchanged: seeds 1-10's swarm mixes print main's
// (3b01d47f) Spec, none with slowio=, and Spec reads back to the mix.
func TestSwarmMixSpecUnchanged(t *testing.T) {
	want := []string{
		"partition=1,oneway=0,leader=2,kill=0,power=2,powerall=3,pause=3,clock=4,slowdisk=3",
		"partition=3,oneway=4,leader=3,kill=0,power=3,powerall=4,pause=0,clock=1,slowdisk=0",
		"partition=0,oneway=1,leader=0,kill=0,power=2,powerall=0,pause=0,clock=1,slowdisk=1",
		"partition=2,oneway=4,leader=2,kill=0,power=3,powerall=3,pause=1,clock=1,slowdisk=3",
		"partition=4,oneway=2,leader=4,kill=3,power=1,powerall=3,pause=0,clock=2,slowdisk=2",
		"partition=4,oneway=1,leader=4,kill=4,power=0,powerall=4,pause=4,clock=4,slowdisk=0",
		"partition=2,oneway=3,leader=0,kill=0,power=1,powerall=0,pause=1,clock=2,slowdisk=1",
		"partition=2,oneway=3,leader=2,kill=3,power=2,powerall=0,pause=1,clock=3,slowdisk=1",
		"partition=4,oneway=2,leader=1,kill=4,power=0,powerall=3,pause=0,clock=0,slowdisk=0",
		"partition=2,oneway=4,leader=1,kill=1,power=1,powerall=0,pause=2,clock=1,slowdisk=3",
	}
	for i, w := range want {
		m := SwarmDraw(uint64(i+1), DefaultSwarmSpace()).Mix
		got := m.Spec()
		if got != w || strings.Contains(got, "slowio=") {
			t.Errorf("seed %d: Spec %q, want main's %q", i+1, got, w)
		}
		var back FaultMix
		if err := ParseMix(got, &back); err != nil || back != m {
			t.Errorf("seed %d: ParseMix(Spec) = %+v %v, want %+v", i+1, back, err, m)
		}
	}
	if got := (FaultMix{SlowIO: 2}).Spec(); got != "partition=0,oneway=0,leader=0,kill=0,power=0,powerall=0,pause=0,clock=0,slowdisk=0,slowio=2" {
		t.Errorf("a set SlowIO: Spec %q", got)
	}
}

// TestParseMixSlowIO: the slowio name, its weights, and malformed shapes.
func TestParseMixSlowIO(t *testing.T) {
	for _, c := range []struct {
		spec string
		want int    // SlowIO after, from 9
		err  string // "" = no error
	}{
		{"slowio", 0, ""},
		{"slowio=1", 1, ""},
		{"slowio=0", 0, ""},
		{"slowio=14", 14, ""},
		{"slowio=1,slowio=3", 3, ""},
		{"slowio=-1", 0, `bad weight "-1" for fault kind "slowio"`},
		{"slowi", 9, `unknown fault kind "slowi"`},
		{"slowio2", 9, `unknown fault kind "slowio2"`},
		{"xslowio", 9, `unknown fault kind "xslowio"`},
		{"slowio=1\r", 0, `bad weight "1\r" for fault kind "slowio"`},
		{"slowio\r", 9, `unknown fault kind "slowio\r"`},
		{"slowio=1 ", 0, `bad weight "1 " for fault kind "slowio"`},
		{"slowio ", 9, `unknown fault kind "slowio "`},
		{" slowio", 9, `unknown fault kind " slowio"`},
		{"# comment", 9, `unknown fault kind "# comment"`},
		{"", 9, `unknown fault kind ""`},
		{"slowio=1 slowio=2", 0, `bad weight "1 slowio=2" for fault kind "slowio"`},
		{"slowio=", 0, `bad weight "" for fault kind "slowio"`},
	} {
		m := FaultMix{SlowIO: 9}
		err := ParseMix(c.spec, &m)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.err || m.SlowIO != c.want {
			t.Errorf("ParseMix(%q): SlowIO %d err %q, want %d %q", c.spec, m.SlowIO, got, c.want, c.err)
		}
		if m.SlowDisk != 0 || m.FSShutdown != 0 {
			t.Errorf("ParseMix(%q) moved another weight: %+v", c.spec, m)
		}
	}
}

// TestSlowIOFactorWindow: slowIOFactor over its window's edges (the start is
// the evSlowIO event's time, the end exclusive), the largest of overlapping
// windows, and only on its node.
func TestSlowIOFactorWindow(t *testing.T) {
	ms := time.Millisecond
	s := &Sim{nodes: []*node{{name: "n0.0"}, {name: "n1.0"}}, cfg: Config{
		RunSpec: RunSpec{
			SlowIOs: []SlowIO{
				{Node: 0, At: 1000 * ms, Dur: 4000 * ms, Factor: 50},
				{Node: 0, At: 2000 * ms, Dur: 500 * ms, Factor: 20},
				{Node: 0, At: 3000 * ms, Dur: 3000 * ms, Factor: 80},
				{Node: 1, At: 1000 * ms, Dur: 9000 * ms, Factor: 7},
			},
		},
	}}
	s.scheduleFaults()
	if got := pending(s, evSlowIO); fmt.Sprint(got) != "[0@1s 1@2s 2@3s 3@1s]" {
		t.Fatalf("evSlowIO events %v, want each at its At", got)
	}
	s.evq = nil
	fire := func(at time.Duration, i int) { s.now = int64(at); s.fireSlowIO(i) }
	want := func(at time.Duration, node, f int) {
		t.Helper()
		s.now = int64(at)
		if got := s.slowIOFactor(node); got != f {
			t.Errorf("n%d at %v: slow-io scale %d, want %d", node, at, got, f)
		}
	}
	want(1000*ms-1, 0, 1) // before the event fired
	fire(1000*ms, 0)
	want(1000*ms, 0, 50) // the start, equal
	want(1000*ms+1, 0, 50)
	want(1000*ms, 1, 1) // off-node: n1's window has not fired
	fire(1000*ms, 3)
	want(1000*ms, 1, 7) // n1 its own factor, not n0's 50
	want(1500*ms, 0, 50)
	fire(2000*ms, 1)
	want(2200*ms, 0, 50) // the largest of the two open windows
	want(2500*ms-1, 0, 50)
	fire(3000*ms, 2)
	want(3000*ms, 0, 80)
	want(5000*ms, 0, 80) // window 0 ended, window 2 still open
	want(6000*ms-1, 0, 80)
	want(6000*ms, 0, 1) // the end, equal: exclusive
	want(6000*ms+1, 0, 1)
	want(10*time.Second-1, 1, 7)
	want(10*time.Second, 1, 1)
	if !strings.Contains(s.trace.String(), "n0.0") || !strings.Contains(s.trace.String(), "SLOW IO x80 until 6s") {
		t.Errorf("trace lacks the window line:\n%s", s.trace.String())
	}
	// The guard's product: node match x in window x factor above 1.
	for _, nd := range []int{0, 1} {
		for _, in := range []bool{false, true} {
			for _, f := range []int{1, 5} {
				p := &Sim{nodes: []*node{{name: "n0.0"}, {name: "n1.0"}}, cfg: Config{RunSpec: RunSpec{SlowIOs: []SlowIO{{Node: 1, At: time.Second, Dur: time.Second, Factor: f}}}}}
				p.now = int64(time.Second)
				p.fireSlowIO(0)
				p.now = int64(2*time.Second) - 1
				if !in {
					p.now++
				}
				w := 1
				if nd == 1 && in && f > 1 {
					w = f
				}
				if got := p.slowIOFactor(nd); got != w {
					t.Errorf("node %d in=%v factor %d: scale %d, want %d", nd, in, f, got, w)
				}
			}
		}
	}
}

// TestSlowIOCloneCopies: clone gives the copy its own SlowIOs and slowIOEnd
// (spare capacity included), so a fork's window never edits its parent's.
func TestSlowIOCloneCopies(t *testing.T) {
	s := &Sim{cfg: Config{RunSpec: RunSpec{SlowIOs: make([]SlowIO, 1, 4)}}, dfw: simFaultWins{slowIOEnd: make([]int64, 1, 4)}}
	c := s.clone()
	c.cfg.SlowIOs[0].Factor = 9
	c.dfw.slowIOEnd[0] = 9
	c.cfg.SlowIOs = append(c.cfg.SlowIOs, SlowIO{Factor: 3})
	c.dfw.slowIOEnd = append(c.dfw.slowIOEnd, 3)
	if s.cfg.SlowIOs[0].Factor != 0 || s.dfw.slowIOEnd[0] != 0 || s.cfg.SlowIOs[:2][1].Factor != 0 || s.dfw.slowIOEnd[:2][1] != 0 {
		t.Fatalf("clone shares slow-io state with its parent: %+v %v", s.cfg.SlowIOs[:2], s.dfw.slowIOEnd[:2])
	}
}

// TestLivenessSlowIO: a core node's open slow-io window ends at the phase
// and its later one is dropped; a non-core node's open window and later one
// last to StopAt; the caller's list is not edited.
func TestLivenessSlowIO(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	sios := []SlowIO{{Node: 0, At: 4 * time.Second, Dur: 3 * time.Second, Factor: 10}, {Node: 2, At: 4 * time.Second, Dur: 3 * time.Second, Factor: 10},
		{Node: 1, At: 7 * time.Second, Dur: time.Second, Factor: 10}, {Node: 2, At: 7 * time.Second, Dur: time.Second, Factor: 10}}
	s.cfg.SlowIOs = sios
	for i, sd := range sios {
		if sd.At >= 5*time.Second {
			s.push(int64(sd.At), &event{kind: evSlowIO, idx: i})
		}
	}
	s.now = int64(4 * time.Second)
	s.fireSlowIO(0)
	s.fireSlowIO(1)
	liveFire(t, s)
	check := func(what string, got, want any) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	check("pending slow ios", pending(s, evSlowIO), []string{"3@7s"})
	check("n2's later slow io", s.cfg.SlowIOs[3].Dur, 3*time.Second)
	check("caller's slow io", sios[3].Dur, time.Second)
	check("slow io ends", s.dfw.slowIOEnd, []int64{int64(5 * time.Second), int64(10 * time.Second)})
	tr := s.trace.String()
	for _, w := range []string{"LIVENESS end slow-io 0 n0", "LIVENESS hold slow-io 1 n2 until 10s", "LIVENESS drop slow-io n1 at 7s"} {
		if !strings.Contains(tr, w) {
			t.Errorf("trace lacks %q:\n%s", w, tr)
		}
	}
}

// TestLivenessSlowDisk is TestLivenessSlowIO's shape for slow-disk (#997
// r2): the slowEnd walk touches every window, not only the first or the
// last of the list. Two windows are open at the phase (the first a core
// node's, which ends at At; the last a non-core node's, which is held to
// StopAt), a third ends exactly at At (end <= At: untouched, no LIVENESS
// line), and of the two later ones the core node's is dropped while the
// non-core node's is stretched to StopAt. The caller's list is not edited.
func TestLivenessSlowDisk(t *testing.T) {
	s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
	sds := []SlowDisk{
		{Node: 0, At: 4 * time.Second, Dur: 3 * time.Second, Factor: 10}, // 0: core, open at At: ends there
		{Node: 2, At: 4 * time.Second, Dur: 3 * time.Second, Factor: 10}, // 1: non-core, open at At: held to StopAt
		{Node: 1, At: 4 * time.Second, Dur: time.Second, Factor: 10},     // 2: ends exactly at At: untouched
		{Node: 1, At: 7 * time.Second, Dur: time.Second, Factor: 10},     // 3: later, core: dropped
		{Node: 2, At: 7 * time.Second, Dur: time.Second, Factor: 10},     // 4: later, non-core: stretched to StopAt
	}
	s.cfg.SlowDisks = sds
	for i, sd := range sds {
		if sd.At >= 5*time.Second {
			s.push(int64(sd.At), &event{kind: evSlow, idx: i})
		}
	}
	s.now = int64(4 * time.Second)
	for i := 0; i < 3; i++ {
		s.fireSlow(i)
	}
	liveFire(t, s)
	check := func(what string, got, want any) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	check("pending slow disks", pending(s, evSlow), []string{"4@7s"})
	check("n2's later slow disk", s.cfg.SlowDisks[4].Dur, 3*time.Second)
	check("caller's slow disk", sds[4].Dur, time.Second)
	check("slow disk ends", s.dfw.slowEnd, []int64{int64(5 * time.Second), int64(10 * time.Second), int64(5 * time.Second)})
	var lines []string
	for _, l := range strings.Split(s.trace.String(), "\n") {
		if strings.Contains(l, "LIVENESS") && strings.Contains(l, "slow-disk") {
			lines = append(lines, l)
		}
	}
	check("liveness slow-disk lines", lines, []string{
		"5.000000000 sim   LIVENESS end slow-disk 0 n0",
		"5.000000000 sim   LIVENESS hold slow-disk 1 n2 until 10s",
		"5.000000000 sim   LIVENESS drop slow-disk n1 at 7s",
	})
}

// TestLivenessWindowEdge: the liveness phase (At 5s, StopAt 10s, core
// {0, 1}) touches a fired slow-disk or slow-io window only if it is still
// open at At (end > At): a core node's window ends at At ("LIVENESS end"),
// a non-core node's is held to StopAt ("LIVENESS hold"). A window that ended
// before At, or exactly at At, keeps its end and gets no LIVENESS line.
func TestLivenessWindowEdge(t *testing.T) {
	const at, stop = int64(5 * time.Second), int64(10 * time.Second)
	for _, kind := range []string{"slow-disk", "slow-io"} {
		for _, nd := range []int{0, 2} {
			for _, d := range []int64{-1, 0, 1} {
				t.Run(fmt.Sprintf("%s/n%d/%+d", kind, nd, d), func(t *testing.T) {
					s := liveSim(4, 3, []int{0, 1}, 5*time.Second)
					end := []int64{at + d}
					if kind == "slow-disk" {
						s.cfg.SlowDisks, s.dfw.slowEnd = []SlowDisk{{Node: nd, At: 4 * time.Second, Dur: time.Second, Factor: 10}}, end
					} else {
						s.cfg.SlowIOs, s.dfw.slowIOEnd = []SlowIO{{Node: nd, At: 4 * time.Second, Dur: time.Second, Factor: 10}}, end
					}
					liveFire(t, s)
					wantEnd, wantLines := at+d, []string(nil)
					switch {
					case d <= 0:
					case nd == 0:
						wantEnd = at
						wantLines = []string{fmt.Sprintf("5.000000000 sim   LIVENESS end %s 0 n0", kind)}
					default:
						wantEnd = stop
						wantLines = []string{fmt.Sprintf("5.000000000 sim   LIVENESS hold %s 0 n2 until 10s", kind)}
					}
					got := s.dfw.slowIOEnd
					if kind == "slow-disk" {
						got = s.dfw.slowEnd
					}
					if len(got) != 1 || got[0] != wantEnd {
						t.Errorf("window ends = %v, want [%v]", got, wantEnd)
					}
					var lines []string
					for _, l := range strings.Split(s.trace.String(), "\n") {
						if strings.Contains(l, "slow-") {
							lines = append(lines, l)
						}
					}
					if fmt.Sprint(lines) != fmt.Sprint(wantLines) {
						t.Errorf("slow lines = %q, want %q\n%s", lines, wantLines, s.trace.String())
					}
				})
			}
		}
	}
}

// slRun runs the calllat guest on nodes nodes with mode m, slow-io windows
// and kills.
func slRun(t *testing.T, nodes int, m disk.Mode, sios []SlowIO, kills []Kill) *Result {
	t.Helper()
	calllatWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Config{
		RunSpec: RunSpec{
			Seed:    1,
			Nodes:   nodes,
			StopAt:  20 * time.Second,
			Net:     DefaultNet(),
			Disk:    m,
			SlowIOs: sios,
			Kills:   kills,
			Args:    func(int) []string { return []string{"-reps", strconv.Itoa(clReps)} },
		},
		Harness: Harness{
			Ctx: ctx,
		},
	}
	r, err := Run(calllatWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestSlowIOScalesCalls: through the calllat guest, a x5 window from 1ms on
// n1 makes every read, write and metadata call of n1 that starts in it wait
// in [2.5ms, 7.5ms) (a latency of 0 counts as 1 ms), fsync keeps its own
// unscaled FsyncLat wait, the calls no knob covers take no time, and n0
// (off-node) is not slowed.
func TestSlowIOScalesCalls(t *testing.T) {
	r := slRun(t, 2, disk.Mode{FsyncLat: clLat}, []SlowIO{{Node: 1, At: time.Millisecond, Dur: time.Minute, Factor: 5}}, nil)
	if !strings.Contains(string(r.Trace), "SLOW IO x5 until 1m0.001s") {
		t.Fatalf("no SLOW IO line\n%s", r.Trace)
	}
	for _, who := range []string{"n0.0", "n1.0"} {
		got := clWaits(t, r.Trace, who)
		scaled := 0
		for call, k := range clKnob {
			for _, o := range got[call] {
				switch {
				case call == "fsync":
					if o.took < clLat/2 || o.took >= 3*clLat/2 {
						t.Errorf("%s fsync took %v, want its unscaled [%v, %v)", who, o.took, clLat/2, 3*clLat/2)
					}
				case k == "" || who == "n0.0" || o.at-o.took < time.Millisecond:
					if o.took != 0 {
						t.Errorf("%s %s at %v took %v, want 0", who, call, o.at, o.took)
					}
				default:
					scaled++
					if o.took < 2500*time.Microsecond || o.took >= 7500*time.Microsecond {
						t.Errorf("%s %s at %v took %v, want [2.5ms, 7.5ms)", who, call, o.at, o.took)
					}
				}
			}
		}
		if who == "n1.0" && scaled < clReps {
			t.Errorf("n1.0: only %d scaled calls", scaled)
		}
	}
}

// TestSlowIORestartInWindow (#997 r1): a node killed and restarted inside
// its own open slow-io window. The window is the Sim's (slowIOEnd), not the
// dead incarnation's, so the restarted n0.1's calls are scaled exactly as
// TestSlowIOScalesCalls asserts: every knob-covered call that starts before
// the window's end waits in [2.5ms, 7.5ms) (a latency of 0 counts as 1 ms),
// a call that starts at or after it takes no time, and fsync keeps its own
// unscaled FsyncLat wait throughout.
func TestSlowIORestartInWindow(t *testing.T) {
	end := 401 * time.Millisecond // the window: [1ms, 401ms)
	r := slRun(t, 1, disk.Mode{FsyncLat: clLat},
		[]SlowIO{{Node: 0, At: time.Millisecond, Dur: 400 * time.Millisecond, Factor: 5}},
		[]Kill{{Node: 0, At: 3 * time.Millisecond, RestartAt: 4 * time.Millisecond}})
	if !strings.Contains(string(r.Trace), "SLOW IO x5 until 401ms") {
		t.Fatalf("no SLOW IO line\n%s", r.Trace)
	}
	if sp := kfOne(t, kfLines(r.Trace), r.Trace, "n0.1", "spawn"); sp.at >= end {
		t.Fatalf("n0.1 spawned at %v, want inside the window that ends at %v\n%s", sp.at, end, r.Trace)
	}
	got := clWaits(t, r.Trace, "n0.1")
	scaled, after := 0, 0
	for call, k := range clKnob {
		for _, o := range got[call] {
			switch {
			case call == "fsync":
				if o.took < clLat/2 || o.took >= 3*clLat/2 {
					t.Errorf("n0.1 fsync took %v, want its unscaled [%v, %v)", o.took, clLat/2, 3*clLat/2)
				}
			case k == "":
				if o.took != 0 {
					t.Errorf("n0.1 %s at %v took %v, want 0", call, o.at, o.took)
				}
			case o.at-o.took < end:
				scaled++
				if o.took < 2500*time.Microsecond || o.took >= 7500*time.Microsecond {
					t.Errorf("n0.1 %s at %v took %v, want the window's [2.5ms, 7.5ms)", call, o.at, o.took)
				}
			default:
				after++
				if o.took != 0 {
					t.Errorf("n0.1 %s at %v took %v after the window's end, want 0", call, o.at, o.took)
				}
			}
		}
	}
	if scaled == 0 || after == 0 {
		t.Errorf("n0.1: %d calls inside the window and %d after its end, want some of each", scaled, after)
	}
}

// TestSlowIOForkAfterFault: a snapshot taken inside an open slow-io window
// (and one before it fires) forks to the uninterrupted run's trace: the
// window's end and factor survive the snapshot.
func TestSlowIOForkAfterFault(t *testing.T) {
	c := Config{
		RunSpec: RunSpec{
			Seed:    3,
			Nodes:   1,
			StopAt:  2 * time.Second,
			Net:     DefaultNet(),
			SlowIOs: []SlowIO{{Node: 0, At: 300 * time.Millisecond, Dur: 3 * time.Second, Factor: 3}},
			Args:    func(int) []string { return []string{"-rounds", "15", "-period", "100ms"} },
		},
		Harness: Harness{
			Fast: true,
		},
	}
	wasm := walRecoverWasm(t)
	want, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(want.Trace), "SLOW IO x3") || strings.Count(string(want.Trace), "VIOLATION") == 0 {
		t.Fatalf("the window did not slow recovery:\n%s", want.Trace)
	}
	for _, at := range []time.Duration{250 * time.Millisecond, 380 * time.Millisecond} {
		c.Branch = &Branch{At: at, Keep: true}
		sn, err := TakeSnapshot(wasm, c)
		if err != nil {
			t.Fatalf("snapshot at %v: %v", at, err)
		}
		got, err := sn.Fork(0, nil)
		if err != nil {
			t.Fatal(err)
		}
		traceDiff(t, fmt.Sprintf("fork at %v vs straight", at), want.Trace, got.Trace)
	}
}

// TestSlowIOBranchSchedulesOnlyNew: at a branch point (Branch.Keep false)
// applyBranch schedules only the slow-io windows the post-branch draw added.
// A window planned before the branch already has its event (or has fired),
// so scheduling it again would open it a second time.
func TestSlowIOBranchSchedulesOnlyNew(t *testing.T) {
	for _, added := range []int{0, 1, 2} {
		s := &Sim{cfg: Config{
			RunSpec: RunSpec{
				Nodes:   1,
				Branch:  &Branch{Seed: 7},
				SlowIOs: []SlowIO{{Node: 0, At: 300 * time.Millisecond, Dur: time.Second, Factor: 3}},
			},
		},
			byName: map[string]*node{}, pcg: map[*rand.Rand]*rand.PCG{}}
		s.schedRng = s.newRand(1, schedStream)
		s.netRng = s.newRand(1, netStream)
		setCoinRngs(s, 1)
		s.schedChaosRng = s.newRand(1, schedChaosStream)
		p := &Plan{}
		for i := 0; i < added; i++ {
			p.Faults = append(p.Faults, FaultEvent{ID: i + 1, At: Dur(time.Duration(2+i) * time.Second), Kind: FSlowIO,
				Nodes: []int{0}, Dur: Dur(time.Second), Factor: 5})
		}
		s.cfg.Plan = p
		s.applyBranch(7)
		got := []int{}
		for _, e := range s.evq {
			if e.kind == evSlowIO {
				got = append(got, e.idx)
			}
		}
		sort.Ints(got)
		want := []int{}
		for i := 1; i <= added; i++ {
			want = append(want, i)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("added %d: slow-io events for windows %v, want %v (only the post-branch ones)", added, got, want)
		}
	}
}

var (
	wrOnce sync.Once
	wrWasm []byte
)

func walRecoverWasm(t *testing.T) []byte {
	t.Helper()
	wrOnce.Do(func() { wrWasm = buildWasm(t, "./testdata/walrecover") })
	if wrWasm == nil {
		t.Fatal("testdata/walrecover did not build")
	}
	return wrWasm
}

// wrRun runs the walrecover guest; it returns its RECOVER and VIOLATION
// counts and fails on an ERR line or a missing DONE.
func wrRun(t *testing.T, c Config) (recovered, violations int, tr []byte) {
	t.Helper()
	walRecoverWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c.Seed, c.Nodes, c.Net, c.Ctx = 5, 1, DefaultNet(), ctx
	c.Args = func(int) []string { return []string{"-rounds", "120", "-period", "50ms"} }
	r, err := Run(walRecoverWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	s := string(r.Trace)
	if strings.Contains(s, "| ERR ") || !strings.Contains(s, "| DONE") {
		t.Fatalf("guest error or no DONE\n%s", s)
	}
	return strings.Count(s, "| RECOVER 8 "), strings.Count(s, "| VIOLATION "), r.Trace
}

// TestSlowIOPositiveControl is the disk-call latency positive control (plan
// fault-kinds-1120 (a)): examples/wal's recovery under a deadline sized for
// zero-cost I/O. A ReadLat of 2ms breaks the invariant, and so does a
// slow-io mix over a base latency that alone keeps it; on the same seed
// without them it holds.
func TestSlowIOPositiveControl(t *testing.T) {
	base := Config{RunSpec: RunSpec{StopAt: 8 * time.Second}}
	n, v, _ := wrRun(t, base)
	t.Logf("zero-cost I/O: %d recoveries, %d violations", n, v)
	if n != 120 || v != 0 {
		t.Errorf("zero-cost I/O: %d recoveries, %d violations, want 120, 0", n, v)
	}
	rl := base
	rl.Disk = disk.Mode{ReadLat: 2 * time.Millisecond}
	n, v, _ = wrRun(t, rl)
	t.Logf("ReadLat 2ms: %d recoveries, %d violations", n, v)
	if n != 120 || v == 0 {
		t.Errorf("ReadLat 2ms: %d recoveries, %d violations, want 120 and some", n, v)
	}
	lat := base
	lat.Disk = disk.Mode{ReadLat: 20 * time.Microsecond, WriteLat: 20 * time.Microsecond, OpLat: 20 * time.Microsecond}
	n, v, _ = wrRun(t, lat)
	t.Logf("base lat 20us, no faults: %d recoveries, %d violations", n, v)
	if n != 120 || v != 0 {
		t.Errorf("base lat 20us: %d recoveries, %d violations, want 120, 0", n, v)
	}
	mix := lat
	mix.RandFaults, mix.FaultMix = 4, FaultMix{SlowIO: 1}
	n, v, tr := wrRun(t, mix)
	t.Logf("base lat 20us, -mix slowio=1, 4 faults: %d recoveries, %d violations, %d SLOW IO windows", n, v, strings.Count(string(tr), "SLOW IO x"))
	if n != 120 || v == 0 || !strings.Contains(string(tr), "SLOW IO x") {
		t.Errorf("slow-io mix: %d recoveries, %d violations, want 120 and some", n, v)
	}
}
