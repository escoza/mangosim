package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	probeOnce sync.Once
	probeWasm []byte
)

func probesrvWasm(t *testing.T) []byte {
	t.Helper()
	probeOnce.Do(func() { probeWasm = buildWasm(t, "./testdata/probesrv") })
	if probeWasm == nil {
		t.Fatal("probesrv guest did not build")
	}
	return probeWasm
}

func probeNet(closeMode CloseMode) NetConfig {
	return NetConfig{
		MinLat: time.Millisecond,
		MaxLat: 5 * time.Millisecond,
		RTO:    50 * time.Millisecond,
		Close:  closeMode,
	}
}

func probeCfg(seed uint64, stop time.Duration, arm *Arm, extra ...string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  2,
			StopAt: stop,
			Net:    probeNet(ClosePosixSim),
			Arm:    arm,
			Args: func(id int) []string {
				a := []string{"-id", fmt.Sprint(id)}
				return append(a, extra...)
			},
		},
	}
}

func runProbe(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(probesrvWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func countSub(b []byte, sub string) int {
	return bytes.Count(b, []byte(sub))
}

func probeFaultsOf(fs []FaultEvent, kind string) []FaultEvent {
	var out []FaultEvent
	for _, f := range fs {
		if f.Kind == kind {
			out = append(out, f)
		}
	}
	return out
}

// TestProbeOpensAfterAccept: a guest accept loop accepts one client inside the
// arm window, triggering a silent prober (conn 2) whose handler stays blocked
// in Read past 10 virtual minutes under both PowerLossReset and
// PowerLossSilent (no D11 keepalive timer ends a live prober).
func TestProbeOpensAfterAccept(t *testing.T) {
	for _, pm := range []PowerLossMode{PowerLossReset, PowerLossSilent} {
		t.Run(pm.String(), func(t *testing.T) {
			c := probeCfg(1, 11*time.Minute, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1})
			c.Net.PowerLoss = pm
			c.Arm.Net.PowerLoss = pm
			r := runProbe(t, c)
			if !bytes.Contains(r.Trace, []byte("| ACCEPTED 2\n")) {
				t.Fatalf("prober not accepted:\n%s", r.Trace)
			}
			if bytes.Contains(r.Trace, []byte("| READ 2 ")) {
				t.Fatalf("prober handler unblocked before 11m:\n%s", r.Trace)
			}
			if bytes.Contains(r.Trace, []byte("probe close")) || bytes.Contains(r.Trace, []byte("timeout at")) {
				t.Fatalf("prober closed or timed out early:\n%s", r.Trace)
			}
			ps := probeFaultsOf(r.OpFaults, FNetProbe)
			if len(ps) != 1 || ps[0].Op != 0 || !slices.Equal(ps[0].Nodes, []int{0}) {
				t.Fatalf("OpFaults = %v, want one net-probe op 0 on n0", r.OpFaults)
			}
		})
	}
}

// TestProbeOffIsByteIdentical: ProbeProb 0 matches origin/main's trace hash
// (no draws, no new lines), and ProbeProb 1 with an empty plan (Ops: [])
// draws from netProbeStream only and equals ProbeProb 0 byte for byte.
func TestProbeOffIsByteIdentical(t *testing.T) {
	// Pinned against origin/main (70c103c5f): tcponceCfg(1, ctlNet(0), nil).
	// Checked on probesrv too with MaxLat > MinLat so any netRng draw moves it.
	a := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim)}, "-clients", "2", "-off", "150"))
	b := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim), ProbeProb: 1, Ops: []FaultEvent{}, OpsVersion: PlanVersion}, "-clients", "2", "-off", "150"))
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatalf("ProbeProb=1 with empty Ops differs from ProbeProb=0 (stream leak)")
	}
	if countSub(a.Trace, "probe ") != 0 || len(a.OpFaults) != 0 {
		t.Fatalf("ProbeProb=0 emitted prober lines or faults: %v", a.OpFaults)
	}
	// Baseline tcponce run with ProbeProb 0 matches origin/main's exact hash.
	base := runOnce(t, tcponceCfg(1, ctlNet(0), nil))
	empty := tcponceCfg(1, ctlNet(0), []FaultEvent{})
	empty.Arm.ProbeProb = 1
	rEmpty := runOnce(t, empty)
	if !bytes.Equal(base.Trace, rEmpty.Trace) {
		t.Fatalf("tcponce: ProbeProb=1 with empty Ops differs from ProbeProb=0")
	}
	sum := sha256.Sum256(base.Trace)
	if got := hex.EncodeToString(sum[:]); got != tcponceSeed1SHA {
		t.Errorf("tcponce seed 1 sha256 = %s, want %s (origin/main)", got, tcponceSeed1SHA)
	}
}

// tcponceSeed1SHA is the sha256 of tcponceCfg(1, ctlNet(0), nil) recorded on
// origin/main before net-probe existed.
const tcponceSeed1SHA = "e580549e8af15d7eb37bd8d6b25a43f105cfa8052ef01ba70c71218640687fca"

// TestProbeReplayAndRemove: records a run with both net-probe and syn-drop,
// replays it byte-for-byte from OpFaults, removes net-probe (no prober opens
// and the syn-drop still hits the same SYN op), and verifies the plan
// overrides drawn outcomes in both directions.
func TestProbeReplayAndRemove(t *testing.T) {
	rates := probeNet(ClosePosixSim)
	rates.DropProb = 0.5
	var seed uint64
	var rec *Result
	for s := uint64(1); s <= 64; s++ {
		r := runProbe(t, probeCfg(s, 600*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: rates, ProbeProb: 0.5}, "-pre", "1", "-clients", "3", "-off", "400"))
		if len(probeFaultsOf(r.OpFaults, FNetProbe)) > 0 && len(probeFaultsOf(r.OpFaults, FSYNDrop)) > 0 {
			seed, rec = s, r
			break
		}
	}
	if rec == nil {
		t.Fatal("no seed in 1..64 drew both net-probe and syn-drop")
	}
	// Pre-READY accept must not be counted: first armed accept is Op 0.
	for _, f := range probeFaultsOf(rec.OpFaults, FNetProbe) {
		if f.Op < 0 || !strings.HasSuffix(f.String(), fmt.Sprintf(" n0 accept #%d", f.Op)) {
			t.Errorf("bad net-probe FaultEvent: %+v (%q)", f, f.String())
		}
	}
	replay := runProbe(t, probeCfg(seed, 600*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: rates, ProbeProb: 0.5, Ops: append([]FaultEvent{}, rec.OpFaults...), OpsVersion: PlanVersion}, "-pre", "1", "-clients", "3", "-off", "400"))
	if !bytes.Equal(rec.Trace, replay.Trace) || !sameOpFaults(rec.OpFaults, replay.OpFaults) {
		t.Fatalf("seed %d: replay differs from recorded run", seed)
	}
	// Remove net-probe: no prober opens, and syn-drop still hits the exact same SYN ops.
	noProbe := withoutKind(rec.OpFaults, FNetProbe)
	rm := runProbe(t, probeCfg(seed, 600*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: rates, ProbeProb: 0.5, Ops: noProbe, OpsVersion: PlanVersion}, "-pre", "1", "-clients", "3", "-off", "400"))
	if countSub(rm.Trace, "probe open") != 0 || len(probeFaultsOf(rm.OpFaults, FNetProbe)) != 0 {
		t.Fatalf("seed %d: removed net-probe still fired:\n%s", seed, rm.Trace)
	}
	wantSYNs := probeFaultsOf(rec.OpFaults, FSYNDrop)
	gotSYNs := probeFaultsOf(rm.OpFaults, FSYNDrop)
	if len(gotSYNs) != len(wantSYNs) {
		t.Fatalf("seed %d: syn-drops after removing net-probe = %v, want %v", seed, gotSYNs, wantSYNs)
	}
	for i := range wantSYNs {
		if gotSYNs[i].Op != wantSYNs[i].Op {
			t.Errorf("seed %d: syn-drop[%d] op = %d, want %d (prober shifted SYN stream)", seed, i, gotSYNs[i].Op, wantSYNs[i].Op)
		}
	}
	// Plan forces a prober even when ProbeProb == 0 (proves plan is honoured).
	forced := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim), ProbeProb: 0, Ops: []FaultEvent{{Kind: FNetProbe, Nodes: []int{0}, Op: 0}}, OpsVersion: PlanVersion}, "-pre", "1", "-clients", "1", "-off", "150"))
	if countSub(forced.Trace, "probe open") != 1 || len(probeFaultsOf(forced.OpFaults, FNetProbe)) != 1 {
		t.Fatalf("explicit net-probe plan with ProbeProb=0 did not inject:\n%s", forced.Trace)
	}
}

// TestProbeUnarmed: no prober fires before Arm.On, after Arm.Off, or when
// Arm.On never prints; unarmed accepts do not advance armState.accepts.
func TestProbeUnarmed(t *testing.T) {
	never := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "NEVER", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-pre", "1", "-clients", "2"))
	if countSub(never.Trace, "probe open") != 0 || len(never.OpFaults) != 0 {
		t.Fatalf("prober fired when window never opened:\n%s", never.Trace)
	}
	// 1 pre-READY accept, then 1 armed accept (must be Op 0, not Op 1).
	pre := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-pre", "1", "-clients", "1", "-off", "150"))
	ps := probeFaultsOf(pre.OpFaults, FNetProbe)
	if len(ps) != 1 || ps[0].Op != 0 {
		t.Fatalf("after 1 unarmed accept, first armed accept got OpFaults=%v, want Op=0", pre.OpFaults)
	}
	// Window closes at 5ms (before client dials at 50ms): armed accept is now unarmed.
	closed := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-clients", "1", "-off", "5"))
	if countSub(closed.Trace, "probe open") != 0 || len(closed.OpFaults) != 0 {
		t.Fatalf("prober fired after window Off:\n%s", closed.Trace)
	}
}

// TestProbeCap: per-listener cap (at most 1 live prober per listener), per-run
// cap (at most 4 drawn probers per run), and an explicit plan overrides both.
func TestProbeCap(t *testing.T) {
	// Per-listener cap: 5 clients accepted while the first prober stays live.
	oneLis := runProbe(t, probeCfg(1, 400*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-clients", "5", "-gap", "20"))
	if got := len(probeFaultsOf(oneLis.OpFaults, FNetProbe)); got != 1 {
		t.Errorf("per-listener cap: %d probers opened, want 1", got)
	}
	// Two listeners on one node: cap is per listener, not per run, so each gets
	// its own live prober while neither gets a second.
	twoLis := runProbe(t, probeCfg(1, 400*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-listeners", "2", "-clients", "2", "-gap", "30"))
	if got := len(probeFaultsOf(twoLis.OpFaults, FNetProbe)); got != 2 {
		t.Errorf("two-listener cap: %d probers opened, want 2:\n%s", got, twoLis.Trace)
	}
	if !bytes.Contains(twoLis.Trace, []byte("probe open to n0:9000")) || !bytes.Contains(twoLis.Trace, []byte("probe open to n0:9001")) {
		t.Errorf("two-listener cap: want a prober on both n0:9000 and n0:9001:\n%s", twoLis.Trace)
	}
	// Per-run cap: server closes each conn right away, freeing the listener; 6 clients -> max 4 probers.
	perRun := runProbe(t, probeCfg(1, 600*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-clients", "6", "-gap", "40", "-close-conn"))
	if got := len(probeFaultsOf(perRun.OpFaults, FNetProbe)); got != probeRunCap {
		t.Errorf("per-run cap: %d probers opened, want %d", got, probeRunCap)
	}
	// Explicit plan overrides both caps (5 net-probe events on one listener while handlers stay open).
	ops := make([]FaultEvent, 5)
	for i := range ops {
		ops[i] = FaultEvent{ID: i, Kind: FNetProbe, Nodes: []int{0}, Op: i}
	}
	plan := runProbe(t, probeCfg(1, 500*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1, Ops: ops, OpsVersion: PlanVersion}, "-clients", "5", "-gap", "20"))
	if got := len(probeFaultsOf(plan.OpFaults, FNetProbe)); got != 5 {
		t.Errorf("plan override: %d probers opened, want 5", got)
	}
}

// TestProbeCapKey pins the per-listener cap key in armState.hasLiveProber:
// given one live prober on n0.0:9000, listeners differing from it in only
// the node, only the port, only the incarnation, or in pointer identity
// (re-bound on the same node, incarnation, and port) must all report
// hasLiveProber == false and allow armAccept to open a new prober; only the
// prober's own listener object is suppressed.
func TestProbeCapKey(t *testing.T) {
	cases := []struct {
		name    string                                 // table row label
		cand    func(l0 *listener, n1 *node) *listener // candidate listener to test against l0
		wantArm bool                                   // true = candidate may arm a new prober
	}{
		{
			name: "differs only in node",
			cand: func(l0 *listener, n1 *node) *listener {
				return &listener{key: "n1:9000", port: l0.port, owner: n1}
			},
			wantArm: true,
		},
		{
			name: "differs only in port",
			cand: func(l0 *listener, _ *node) *listener {
				return &listener{key: "n0:9001", port: l0.port + 1, owner: l0.owner}
			},
			wantArm: true,
		},
		{
			name: "differs only in incarnation",
			cand: func(l0 *listener, _ *node) *listener {
				n0r := &node{id: l0.owner.id, inc: l0.owner.inc + 1, name: "n0.1", state: stBlocked}
				return &listener{key: l0.key, port: l0.port, owner: n0r}
			},
			wantArm: true,
		},
		{
			name: "differs only in listener object",
			cand: func(l0 *listener, _ *node) *listener {
				return &listener{key: l0.key, port: l0.port, owner: l0.owner}
			},
			wantArm: true,
		},
		{
			name: "differs in none",
			cand: func(l0 *listener, _ *node) *listener {
				return l0
			},
			wantArm: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := pfSim()
			s.pcg = map[*rand.Rand]*rand.PCG{}
			s.cfg.Seed = 1
			s.cfg.Arm = &Arm{On: "READY", ProbeProb: 1}
			s.arm = &armState{armed: true, probeRng: s.newRand(1, netProbeStream)}
			l0 := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
			s.armAccept(l0)
			if len(s.arm.probers) != 1 || !s.arm.hasLiveProber(l0) {
				t.Fatalf("setup: probers=%d hasLiveProber(l0)=%v, want 1/true", len(s.arm.probers), s.arm.hasLiveProber(l0))
			}
			cand := tc.cand(l0, s.nodes[1])
			if got := s.arm.hasLiveProber(cand); got == tc.wantArm {
				t.Fatalf("hasLiveProber(%s) = %v, want %v", tc.name, got, !tc.wantArm)
			}
			before := len(s.arm.probers)
			s.armAccept(cand)
			armed := len(s.arm.probers) == before+1
			if armed != tc.wantArm {
				t.Fatalf("armAccept(%s): armed=%v (probers %d->%d), want %v", tc.name, armed, before, len(s.arm.probers), tc.wantArm)
			}
			if tc.wantArm {
				if !s.arm.hasLiveProber(cand) || s.arm.probers[len(s.arm.probers)-1].peer.listening != cand {
					t.Fatalf("armAccept(%s): new prober not attached to cand", tc.name)
				}
			}
		})
	}
}

// TestProbeDrawPosition pins R10/R11 for netProbeStream: every armed accept
// draws exactly one coin when ProbeProb > 0, even when a live prober, the
// per-run cap, or an explicit plan suppresses opening.
func TestProbeDrawPosition(t *testing.T) {
	newDrawSim := func(seed uint64, prob float64, plan map[armKey]bool) (*Sim, *listener, *rand.Rand) {
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = seed
		s.cfg.Arm = &Arm{On: "READY", ProbeProb: prob}
		s.arm = &armState{armed: true, probeRng: s.newRand(seed, netProbeStream), plan: plan}
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		return s, l, rand.New(rand.NewPCG(seed, netProbeStream))
	}
	t.Run("per-listener cap", func(t *testing.T) {
		s, l, ref := newDrawSim(1, 0.5, nil)
		suppressed, reopened := 0, 0
		for op := range 12 {
			wantHit := ref.Float64() < 0.5
			wasLive := s.arm.hasLiveProber(l)
			before := len(s.arm.probers)
			s.armAccept(l)
			if s.arm.accepts != op+1 {
				t.Fatalf("op %d: accepts = %d, want %d", op, s.arm.accepts, op+1)
			}
			opened := len(s.arm.probers) == before+1
			if wasLive {
				if opened {
					t.Fatalf("op %d: opened while prober live", op)
				}
				suppressed++
				if suppressed == 2 {
					s.probeClose(s.arm.probers[len(s.arm.probers)-1], "test")
				}
			} else if s.arm.probes < probeRunCap {
				if opened != wantHit {
					t.Fatalf("op %d: opened=%v, want %v (stream draw shifted)", op, opened, wantHit)
				}
				if opened && suppressed >= 2 {
					reopened++
				}
			}
		}
		if suppressed < 2 || reopened == 0 {
			t.Fatalf("vacuous run: suppressed=%d reopened=%d", suppressed, reopened)
		}
		if got, want := s.arm.probeRng.Uint64(), ref.Uint64(); got != want {
			t.Fatalf("probeRng after 12 accepts = %#x, want %#x (wrong draw count)", got, want)
		}
	})
	t.Run("per-run cap", func(t *testing.T) {
		s, l, ref := newDrawSim(1, 1, nil)
		s.lis = map[string]*listener{l.key: l}
		for range probeRunCap + 4 {
			_ = ref.Float64()
			before := len(s.arm.probers)
			s.armAccept(l)
			if len(s.arm.probers) > before {
				pfLoop(s, s.now+int64(2*time.Millisecond))
				s.probeClose(s.arm.probers[len(s.arm.probers)-1], "test")
			}
		}
		if s.arm.probes != probeRunCap {
			t.Fatalf("probes = %d, want %d", s.arm.probes, probeRunCap)
		}
		if got, want := s.arm.probeRng.Uint64(), ref.Uint64(); got != want {
			t.Fatalf("probeRng after cap = %#x, want %#x (skipped draws past cap)", got, want)
		}
	})
	t.Run("explicit plan", func(t *testing.T) {
		s, l, ref := newDrawSim(1, 0.5, map[armKey]bool{})
		for range 5 {
			_ = ref.Float64()
			s.armAccept(l)
		}
		if len(s.arm.probers) != 0 || s.arm.probes != 0 {
			t.Fatalf("empty plan opened %d probers (delivered %d)", len(s.arm.probers), s.arm.probes)
		}
		if got, want := s.arm.probeRng.Uint64(), ref.Uint64(); got != want {
			t.Fatalf("probeRng under plan = %#x, want %#x (skipped draws under plan)", got, want)
		}
	})
	t.Run("probesrv end-to-end", func(t *testing.T) {
		// With -close-conn and -gap 40 (well above MinLat/MaxLat), each opened
		// prober is accepted and closed before the next client arrives. A
		// prober's own accept does not advance armState.accepts or draw from
		// netProbeStream, so the 8 guest clients occupy ops 0..7 in order.
		r := runProbe(t, probeCfg(1, 800*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 0.5}, "-clients", "8", "-gap", "40", "-close-conn"))
		ref := rand.New(rand.NewPCG(1, netProbeStream))
		var wantOps []int
		for op := range 8 {
			if ref.Float64() < 0.5 && len(wantOps) < probeRunCap {
				wantOps = append(wantOps, op)
			}
		}
		var gotOps []int
		for _, f := range probeFaultsOf(r.OpFaults, FNetProbe) {
			gotOps = append(gotOps, f.Op)
		}
		if len(wantOps) < 2 || !slices.Equal(gotOps, wantOps) {
			t.Fatalf("net-probe ops = %v, want %v (draw position shifted)", gotOps, wantOps)
		}
	})
}

// TestProbeRecordsListenerNode pins that a prober opened on a non-n0 listener
// records that listener's node id in FaultEvent.Nodes and formats as "n1 accept #0".
func TestProbeRecordsListenerNode(t *testing.T) {
	arm := func(ops []FaultEvent) *Arm {
		a := &Arm{On: "READY", Off: "DONE", Net: probeNet(ClosePosixSim), ProbeProb: 1}
		if ops != nil {
			a.Ops, a.OpsVersion = ops, PlanVersion
		}
		return a
	}
	r := runProbe(t, probeCfg(1, 300*time.Millisecond, arm(nil), "-srv", "1", "-off", "150"))
	if !bytes.Contains(r.Trace, []byte("probe open to n1:9000")) {
		t.Fatalf("expected prober on n1:9000:\n%s", r.Trace)
	}
	ps := probeFaultsOf(r.OpFaults, FNetProbe)
	if len(ps) != 1 || ps[0].Op != 0 || !slices.Equal(ps[0].Nodes, []int{1}) {
		t.Fatalf("OpFaults = %v, want one net-probe op 0 on n1", r.OpFaults)
	}
	if !strings.HasSuffix(ps[0].String(), " n1 accept #0") {
		t.Fatalf("FaultEvent.String() = %q, want suffix %q", ps[0].String(), " n1 accept #0")
	}
	replay := runProbe(t, probeCfg(1, 300*time.Millisecond, arm(append([]FaultEvent{}, r.OpFaults...)), "-srv", "1", "-off", "150"))
	if !bytes.Equal(r.Trace, replay.Trace) || !sameOpFaults(r.OpFaults, replay.OpFaults) {
		t.Fatalf("n1 prober replay differs from recorded run")
	}
}

// TestProbeConfigCheck validates Arm.ProbeProb bounds, the Arm.On requirement,
// and the plan version check for FNetProbe.
func TestProbeConfigCheck(t *testing.T) {
	for _, tc := range []struct {
		name string // test case label
		arm  *Arm   // config Arm under test
		want string // "" = accepted, else required error substring
	}{
		{"zero without On", &Arm{ProbeProb: 0}, ""},
		{"valid 0.5 with On", &Arm{On: "READY", ProbeProb: 0.5}, ""},
		{"valid 1 with On", &Arm{On: "READY", ProbeProb: 1}, ""},
		{"negative", &Arm{On: "READY", ProbeProb: -0.1}, "want 0 to 1"},
		{"above 1", &Arm{On: "READY", ProbeProb: 1.1}, "want 0 to 1"},
		{"NaN", &Arm{On: "READY", ProbeProb: math.NaN()}, "want 0 to 1"},
		{"+Inf", &Arm{On: "READY", ProbeProb: math.Inf(1)}, "want 0 to 1"},
		{"-Inf", &Arm{On: "READY", ProbeProb: math.Inf(-1)}, "want 0 to 1"},
		{"positive without On", &Arm{ProbeProb: 0.5}, "needs Arm.On"},
		{"net-probe in v2 plan", &Arm{On: "READY", Ops: []FaultEvent{{Kind: FNetProbe, Op: 0}}, OpsVersion: 2}, "net-probe in a version 2 plan"},
		{"net-probe in v3 plan", &Arm{On: "READY", Ops: []FaultEvent{{Kind: FNetProbe, Op: 0}}, OpsVersion: 3}, ""},
	} {
		err := (Config{RunSpec: RunSpec{Nodes: 1, Arm: tc.arm}}).checkArm()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: got %v, want nil", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

// probeQueuedSim builds a guestless Sim with one prober queued on l (in
// l.queue, not yet accepted) so the two cells with no guest fd (queued +
// server FIN, queued + write) can be asserted directly.
func probeQueuedSim() (*Sim, *listener, *endpoint, *endpoint) {
	s, _, _ := pfSim()
	n := s.nodes[0]
	l := &listener{key: "n0:9000", port: 9000, owner: n}
	s.lis = map[string]*listener{l.key: l}
	s.cfg.Arm = &Arm{On: "READY"}
	s.arm = &armState{armed: true}
	s.openProber(l, 0)
	pfLoop(s, int64(5*time.Millisecond))
	return s, l, l.queue[0], l.queue[0].peer
}

// TestProbeStateMatrix covers prober state {queued, accepted, syn-in-flight} x
// event {server FIN, server RST, listener closed, window Off, owner exits,
// owner killed, owner killed then window Off, owner killed and restarted,
// owner power-silent kill (SYNReturn off, and on), partition cut with
// SYNReturn on, write to prober}, with a trace or state assertion per cell.
func TestProbeStateMatrix(t *testing.T) {
	testProbeMatrixQueued(t)
	testProbeMatrixAccepted(t)
	testProbeMatrixLifecycle(t)
	testProbeMatrixSynInFlight(t)
}

func probeArm1(cm CloseMode) *Arm {
	return &Arm{On: "READY", Off: "DONE", Net: probeNet(cm), ProbeProb: 1}
}

func testProbeMatrixQueued(t *testing.T) {
	t.Run("queued/server FIN", func(t *testing.T) {
		s, _, srv, c := probeQueuedSim()
		s.sendFIN(srv)
		pfLoop(s, int64(20*time.Millisecond))
		tr := s.trace.String()
		if !strings.Contains(tr, "probe close (server FIN)") || !srv.eof || !c.closed {
			t.Fatalf("queued/server FIN: srv.eof=%v c.closed=%v\n%s", srv.eof, c.closed, tr)
		}
	})
	t.Run("queued/server RST", func(t *testing.T) {
		s, _, srv, c := probeQueuedSim()
		s.sendRST(srv)
		pfLoop(s, int64(20*time.Millisecond))
		tr := s.trace.String()
		if !strings.Contains(tr, "probe close (server RST)") || !c.reset || !c.closed {
			t.Fatalf("queued/server RST: c.reset=%v c.closed=%v\n%s", c.reset, c.closed, tr)
		}
	})
	t.Run("queued/listener closed", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-accept-more=false", "-close-lis"))
		if !bytes.Contains(r.Trace, []byte("probe close (server RST)")) {
			t.Fatalf("queued/listener closed: missing server RST close:\n%s", r.Trace)
		}
	})
	t.Run("queued/window Off", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-accept-more=false", "-off", "80"))
		if !bytes.Contains(r.Trace, []byte("probe close (window off)")) || !bytes.Contains(r.Trace, []byte("conn=2 FIN to n0.0")) {
			t.Fatalf("queued/window Off: missing window off close or FIN:\n%s", r.Trace)
		}
	})
	t.Run("queued/owner exits", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-accept-more=false", "-exit", "80"))
		if !bytes.Contains(r.Trace, []byte("probe close (server RST)")) {
			t.Fatalf("queued/owner exits: missing server RST close:\n%s", r.Trace)
		}
	})
	t.Run("queued/owner killed", func(t *testing.T) {
		c := probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-accept-more=false")
		c.Kills = []Kill{{Node: 0, At: 100 * time.Millisecond}}
		r := runProbe(t, c)
		if !bytes.Contains(r.Trace, []byte("probe close (server RST)")) {
			t.Fatalf("queued/owner killed: missing server RST close:\n%s", r.Trace)
		}
	})
	t.Run("queued/write to prober", func(t *testing.T) {
		s, _, srv, c := probeQueuedSim()
		s.send(srv, []byte("one"))
		s.send(srv, []byte("two"))
		pfLoop(s, int64(20*time.Millisecond))
		tr := s.trace.String()
		if strings.Count(tr, "probe discard") != 1 || len(c.rbuf) != 0 {
			t.Fatalf("queued/write: discards=%d len(rbuf)=%d\n%s", strings.Count(tr, "probe discard"), len(c.rbuf), tr)
		}
	})
	t.Run("queued/power-silent", func(t *testing.T) {
		// Unchanged from origin/main: closeListenerSilent closes each queued
		// prober silently without RST or keepalive timer and clears l.queue.
		s, l, _, c := probeQueuedSim()
		s.cfg.Net.PowerLoss = PowerLossSilent
		s.closeListenerSilent(l)
		if !c.closed || len(l.queue) != 0 || len(s.evq) != 0 || s.arm.hasLiveProber(l) {
			t.Fatalf("queued/power-silent: closed=%v queue=%d evq=%d live=%v", c.closed, len(l.queue), len(s.evq), s.arm.hasLiveProber(l))
		}
	})
}

func testProbeMatrixAccepted(t *testing.T) {
	t.Run("accepted/server FIN", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-close-conn"))
		if !bytes.Contains(r.Trace, []byte("probe close (server FIN)")) || countSub(r.Trace, "conn=2 FIN to n0.0") != 2 {
			t.Fatalf("accepted/server FIN: want server FIN close and reply FIN:\n%s", r.Trace)
		}
	})
	t.Run("accepted/server RST", func(t *testing.T) {
		a := probeArm1(ClosePosixSim)
		a.Net.ResetProb = 1
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, a, "-writes", "1"))
		if !bytes.Contains(r.Trace, []byte("conn=2 probe close (server RST)")) {
			t.Fatalf("accepted/server RST: missing server RST close:\n%s", r.Trace)
		}
	})
	t.Run("accepted/listener closed", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-close-lis"))
		if !bytes.Contains(r.Trace, []byte("| LISTENER closed")) || bytes.Contains(r.Trace, []byte("probe close")) {
			t.Fatalf("accepted/listener closed: prober should stay open after listener close:\n%s", r.Trace)
		}
	})
	t.Run("accepted/window Off", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-off", "100"))
		if !bytes.Contains(r.Trace, []byte("probe close (window off)")) || !bytes.Contains(r.Trace, []byte("| READ 2 err=eof")) {
			t.Fatalf("accepted/window Off: missing close or EOF:\n%s", r.Trace)
		}
	})
	t.Run("accepted/owner exits", func(t *testing.T) {
		for _, tc := range []struct {
			cm   CloseMode // socket close mode under test
			want string    // expected prober close line substring
		}{
			{ClosePosixSim, "probe close (server RST)"},
			{CloseLinux, "probe close (server FIN)"},
		} {
			c := probeCfg(1, 300*time.Millisecond, probeArm1(tc.cm), "-exit", "100")
			c.Net.Close = tc.cm
			r := runProbe(t, c)
			if !bytes.Contains(r.Trace, []byte(tc.want)) {
				t.Errorf("accepted/owner exits (%s): missing %q:\n%s", tc.cm, tc.want, r.Trace)
			}
		}
	})
	t.Run("accepted/write to prober", func(t *testing.T) {
		c := probeCfg(1, 300*time.Millisecond, probeArm1(CloseLinux), "-writes", "2", "-off", "100")
		c.Net.Close = CloseLinux
		r := runProbe(t, c)
		if countSub(r.Trace, "conn=2 probe discard 5B") != 1 {
			t.Fatalf("want exactly 1 probe discard line for 2 writes:\n%s", r.Trace)
		}
		if !bytes.Contains(r.Trace, []byte("| READ 2 err=eof")) || bytes.Contains(r.Trace, []byte("conn=2 RST to")) {
			t.Fatalf("under CloseLinux, discarded writes must still close with FIN, not RST:\n%s", r.Trace)
		}
	})
}

func testProbeMatrixLifecycle(t *testing.T) {
	t.Run("accepted/owner killed", func(t *testing.T) {
		for _, tc := range []struct {
			name  string        // sub-case label
			cm    CloseMode     // socket close mode under test
			power bool          // true = power loss, false = plain kill
			pm    PowerLossMode // network power-loss mode
			want  string        // expected trace line substring
		}{
			{"posix", ClosePosixSim, false, PowerLossReset, "probe close (server RST)"},
			{"linux", CloseLinux, false, PowerLossReset, "probe close (server FIN)"},
			{"power-silent", ClosePosixSim, true, PowerLossSilent, "KILL (power loss)"},
		} {
			c := probeCfg(1, 200*time.Second, probeArm1(tc.cm))
			c.Net.Close, c.Net.PowerLoss = tc.cm, tc.pm
			c.Arm.Net.PowerLoss = tc.pm
			c.Kills = []Kill{{Node: 0, At: 100 * time.Millisecond, PowerLoss: tc.power}}
			r := runProbe(t, c)
			if !bytes.Contains(r.Trace, []byte(tc.want)) || bytes.Contains(r.Trace, []byte("timeout at")) {
				t.Errorf("accepted/owner killed (%s): want %q, no timeout:\n%s", tc.name, tc.want, r.Trace)
			}
		}
		// Direct check of silentClose's prober branch (during kill before stDead):
		// marks the prober closed, clears hasLiveProber, and pushes no phantom
		// D11 keepalive timer onto s.evq.
		s, l, srv, c := probeQueuedSim()
		l.queue = nil
		s.cfg.Net.PowerLoss = PowerLossSilent
		s.silentClose(srv)
		if !c.closed || s.arm.hasLiveProber(l) {
			t.Fatalf("silentClose on prober: c.closed=%v hasLiveProber=%v, want true/false", c.closed, s.arm.hasLiveProber(l))
		}
		for _, ev := range s.evq {
			if ev.kind == evTimer && ev.idx == timerKeepAlive && ev.b == c {
				t.Fatalf("silentClose armed phantom keepalive timer for prober conn=%d", c.conn)
			}
		}
	})
	t.Run("accepted/owner killed then window Off", func(t *testing.T) {
		// Kill n0 while a prober is accepted, then have n1 close the window
		// inside MinLat before the kill's RST arrives: closeProbers must skip
		// the dead owner's prober (no "probe close (window off)" and no FIN).
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a, "-client-off", "125")
		c.Net = net20
		c.Kills = []Kill{{Node: 0, At: 120 * time.Millisecond}}
		r := runProbe(t, c)
		killAt := bytes.Index(r.Trace, []byte("n0.0  KILL\n"))
		offAt := bytes.Index(r.Trace, []byte("sim   faults disarmed\n"))
		if !bytes.Contains(r.Trace, []byte("| ACCEPTED 2\n")) || killAt < 0 || offAt <= killAt {
			t.Fatalf("want ACCEPTED 2, KILL, then faults disarmed:\n%s", r.Trace)
		}
		if bytes.Contains(r.Trace, []byte("probe close (window off)")) || bytes.Contains(r.Trace, []byte("conn=2 FIN to")) {
			t.Fatalf("dead owner's prober closed on window Off:\n%s", r.Trace)
		}
		// Power-silent kill then Off: no prober line at all after KILL (power loss).
		ps := probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-client-off", "130")
		ps.Net.PowerLoss = PowerLossSilent
		ps.Arm.Net.PowerLoss = PowerLossSilent
		ps.Kills = []Kill{{Node: 0, At: 100 * time.Millisecond, PowerLoss: true}}
		rp := runProbe(t, ps)
		pk := bytes.Index(rp.Trace, []byte("KILL (power loss)\n"))
		po := bytes.Index(rp.Trace, []byte("sim   faults disarmed\n"))
		if pk < 0 || po <= pk {
			t.Fatalf("power-silent: want KILL (power loss) before faults disarmed:\n%s", rp.Trace)
		}
		if tail := rp.Trace[pk:]; bytes.Contains(tail, []byte("probe ")) || bytes.Contains(tail, []byte("conn=2 ")) {
			t.Fatalf("power-silent: prober line emitted after KILL:\n%s", tail)
		}
	})
}

func testProbeMatrixSynInFlight(t *testing.T) {
	t.Run("syn-in-flight/listener closed", func(t *testing.T) {
		// An uncancelled prober SYN whose listener closed before arrival is
		// dropped silently as untaken (no connID/probes bump, no orphan trace).
		s, _, _ := pfSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		p := s.arm.probers[0]
		pfLoop(s, int64(5*time.Millisecond))
		s.closeListener(l)
		pfLoop(s, int64(25*time.Millisecond))
		tr := s.trace.String()
		if !p.closed || !p.proberSettled || p.synWait || p.conn != 0 || s.connID != 0 || s.arm.probes != 0 || len(s.evq) != 0 {
			t.Fatalf("syn-in-flight/listener closed: closed=%v settled=%v synWait=%v conn=%d connID=%d probes=%d evq=%d\n%s",
				p.closed, p.proberSettled, p.synWait, p.conn, s.connID, s.arm.probes, len(s.evq), tr)
		}
		if tr != "" {
			t.Fatalf("syn-in-flight/listener closed left orphan trace:\n%s", tr)
		}
	})
	t.Run("syn-in-flight/owner killed and restarted", func(t *testing.T) {
		// Kill and restart n0 inside MinLat while the prober's SYN is in flight:
		// n0.1 re-listens on n0:9000 before the SYN would arrive, yet the prober's
		// SYN does not rebind to n0.1 and is dropped silently (no SYN arrived,
		// no refused at arrival, no probe open/close, no FNetProbe fault).
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a)
		c.Net = net20
		c.Kills = []Kill{{Node: 0, At: 75 * time.Millisecond, RestartAt: 80 * time.Millisecond}}
		r := runProbe(t, c)
		if !bytes.Contains(r.Trace, []byte("n0.1  listen n0:9000")) {
			t.Fatalf("missing n0.1 listen:\n%s", r.Trace)
		}
		if len(probeFaultsOf(r.OpFaults, FNetProbe)) != 0 {
			t.Fatalf("unexpected FNetProbe fault: %v", r.OpFaults)
		}
		for _, bad := range []string{"probe open", "probe close", "conn=2 SYN arrived", "conn=2 refused at arrival", "conn=2 RST to"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("prober SYN rebound or left orphan trace (%q):\n%s", bad, r.Trace)
			}
		}
	})
	t.Run("syn-in-flight/owner power-silent kill", func(t *testing.T) {
		// Power-silent kill of n0 inside MinLat while the prober's SYN is in
		// flight: prober skips synLost and is dropped silently as untaken (no
		// powered-off lost-SYN line, no SYN retry, no orphan refusal/RST lines).
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		net20.PowerLoss = PowerLossSilent
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 2*time.Second, a)
		c.Net = net20
		c.Kills = []Kill{{Node: 0, At: 75 * time.Millisecond, PowerLoss: true}}
		r := runProbe(t, c)
		if !bytes.Contains(r.Trace, []byte("KILL (power loss)\n")) {
			t.Fatalf("missing KILL (power loss):\n%s", r.Trace)
		}
		if len(probeFaultsOf(r.OpFaults, FNetProbe)) != 0 {
			t.Fatalf("unexpected FNetProbe fault: %v", r.OpFaults)
		}
		for _, bad := range []string{"probe open", "probe close", "conn=2 refused at arrival", "conn=2 RST to", "conn=2 SYN to powered-off", "conn=2 SYN retransmit", "conn=2 SYN lost", "conn=2 SYN-ACK lost"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("prober SYN hit synLost or left orphan trace (%q):\n%s", bad, r.Trace)
			}
		}
		// Direct state check: c.closed/proberSettled are set, c.syn stays 0,
		// connID/probes stay 0, and no retry event remains in s.evq.
		s, _, _ := pfSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		s.cfg.Net.PowerLoss = PowerLossSilent
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		p := s.arm.probers[0]
		pfLoop(s, int64(5*time.Millisecond))
		l.dead = true
		s.nodes[0].poweredOff = true
		s.nodes[0].state = stDead
		delete(s.lis, l.key)
		pfLoop(s, int64(25*time.Millisecond))
		tr := s.trace.String()
		if !p.closed || !p.proberSettled || p.syn != 0 || p.conn != 0 || s.connID != 0 || s.arm.probes != 0 || len(s.evq) != 0 {
			t.Fatalf("power-silent syn-in-flight: closed=%v settled=%v syn=%d conn=%d connID=%d probes=%d evq=%d\n%s",
				p.closed, p.proberSettled, p.syn, p.conn, s.connID, s.arm.probes, len(s.evq), tr)
		}
		if tr != "" {
			t.Fatalf("power-silent syn-in-flight left orphan trace:\n%s", tr)
		}
	})
	t.Run("syn-in-flight/partition cut with SYNReturn on", func(t *testing.T) {
		// A partition cuts n0 off from n1 inside MinLat while the prober's SYN
		// is in flight, with NetConfig.SYNReturn on. A prober is a loopback
		// connection of n0 (openProber) and synArrive skips synLost for it,
		// so the SYN is neither held at arrival nor lost: it arrives at
		// +MinLat inside the cut, the prober connects, and nothing closes it.
		const from, to = 75 * time.Millisecond, time.Second
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		net20.SYNReturn = true
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, to, a)
		c.Net = net20
		c.Net.Partitions = []Partition{{From: from, To: to, Side: []int{0}}}
		r := runProbe(t, c)
		accept1 := lineTime(r.Trace, "accept conn=1")
		opened, arrived := lineTime(r.Trace, "conn=2 probe open to"), lineTime(r.Trace, "conn=2 SYN arrived at n0:9000")
		if accept1 < 0 || accept1 >= int64(from) || arrived <= accept1 || arrived >= int64(to) {
			t.Fatalf("want conn=1 accept before %v and prober SYN arrived inside the cut [%v, %v): accept1 %v, arrived %v\n%s",
				from, from, to, time.Duration(accept1), time.Duration(arrived), r.Trace)
		}
		// Not held: one MinLat from the triggering accept to the arrival, inside the cut.
		if d := time.Duration(arrived - accept1); d != net20.MinLat {
			t.Fatalf("prober's SYN arrived %v after conn=1 accept, want %v:\n%s", d, net20.MinLat, r.Trace)
		}
		if opened != arrived {
			t.Fatalf("probe open at %v, want SYN arrival time %v:\n%s", time.Duration(opened), time.Duration(arrived), r.Trace)
		}
		if !bytes.Contains(r.Trace, []byte("| ACCEPTED 2\n")) {
			t.Fatalf("prober did not connect inside the cut:\n%s", r.Trace)
		}
		for _, bad := range []string{"held SYN", "conn=2 SYN-ACK lost to partition", "conn=2 SYN lost to partition", "conn=2 SYN retransmit stopped", "conn=2 refused at arrival", "conn=2 probe close"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("prober's SYN held, lost or closed under the cut (%q):\n%s", bad, r.Trace)
			}
		}
		// Direct state check, as in the power-silent cell: the cut starts
		// inside MinLat (10 ms into a 20 ms flight) on a guestless Sim with
		// SYNReturn on.
		s, _, _ := pfSim(Partition{From: 10 * time.Millisecond, To: time.Second, Side: []int{0}})
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		s.cfg.Net.SYNReturn = true
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		p := s.arm.probers[0]
		pfLoop(s, int64(25*time.Millisecond))
		tr := s.trace.String()
		if p.synWait || p.closed || p.reset || p.syn != 0 || len(l.queue) != 1 || len(s.evq) != 0 {
			t.Fatalf("partition syn-in-flight: synWait=%v closed=%v reset=%v syn=%d queue=%d evq=%d, want false/false/false/0/1/0\n%s",
				p.synWait, p.closed, p.reset, p.syn, len(l.queue), len(s.evq), tr)
		}
		if !strings.Contains(tr, "SYN arrived at n0:9000") || strings.Contains(tr, "held ") || strings.Contains(tr, "lost to partition") {
			t.Fatalf("partition syn-in-flight trace:\n%s", tr)
		}
	})
	t.Run("syn-in-flight/owner power-silent kill with SYNReturn on", func(t *testing.T) {
		// The power-silent cell with NetConfig.SYNReturn on, so the return-path
		// cause of synLost is armed beside the powered-off host: the prober
		// still skips synLost and is dropped silently as untaken (no lost-SYN
		// line, no retry, no orphan refusal/RST lines).
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		net20.PowerLoss = PowerLossSilent
		net20.SYNReturn = true
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 2*time.Second, a)
		c.Net = net20
		c.Kills = []Kill{{Node: 0, At: 75 * time.Millisecond, PowerLoss: true}}
		r := runProbe(t, c)
		if !bytes.Contains(r.Trace, []byte("KILL (power loss)\n")) {
			t.Fatalf("missing KILL (power loss):\n%s", r.Trace)
		}
		if len(probeFaultsOf(r.OpFaults, FNetProbe)) != 0 {
			t.Fatalf("unexpected FNetProbe fault: %v", r.OpFaults)
		}
		for _, bad := range []string{"probe open", "probe close", "conn=2 refused at arrival", "conn=2 RST to", "conn=2 SYN to powered-off", "conn=2 SYN retransmit", "conn=2 SYN lost", "conn=2 SYN-ACK lost"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("prober SYN hit synLost or left orphan trace under SYNReturn (%q):\n%s", bad, r.Trace)
			}
		}
	})
}

// TestProbeAcceptDoesNotShiftOpStream (S1): accepting a prober must not
// advance armState.accepts (stream 5), draw from netProbeStream, or spawn a
// new prober. Covers plan shrinking (removing an earlier net-probe op keeps
// later ops at the same Op index), window Off->On reopen with a closed queued
// prober, and explicit plans with consecutive Op indices on a single client.
func TestProbeAcceptDoesNotShiftOpStream(t *testing.T) {
	t.Run("remove_earlier_op_single_listener", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 400*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-clients", "2", "-gap", "40", "-close-conn"))
		ps := probeFaultsOf(r.OpFaults, FNetProbe)
		if len(ps) != 2 || ps[0].Op != 0 || ps[1].Op != 1 {
			t.Fatalf("recorded net-probe ops = %v, want [Op:0, Op:1]", ps)
		}
		// Removing Op:0 must leave the second client at Op:1 so the shrunk plan still fires.
		r2 := runProbe(t, probeCfg(1, 400*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1, Ops: []FaultEvent{ps[1]}, OpsVersion: PlanVersion}, "-clients", "2", "-gap", "40", "-close-conn"))
		ps2 := probeFaultsOf(r2.OpFaults, FNetProbe)
		if len(ps2) != 1 || ps2[0].Op != ps[1].Op {
			t.Fatalf("shrunk plan keeping %v fired %v, want 1 fault at Op:%d", ps[1], ps2, ps[1].Op)
		}
	})
	t.Run("remove_earlier_op_two_listeners", func(t *testing.T) {
		r := runProbe(t, probeCfg(1, 400*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1}, "-listeners", "2", "-clients", "2", "-gap", "30"))
		ps := probeFaultsOf(r.OpFaults, FNetProbe)
		if len(ps) != 2 {
			t.Fatalf("recorded net-probe ops = %v, want 2", ps)
		}
		r2 := runProbe(t, probeCfg(1, 400*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 1, Ops: []FaultEvent{ps[1]}, OpsVersion: PlanVersion}, "-listeners", "2", "-clients", "2", "-gap", "30"))
		ps2 := probeFaultsOf(r2.OpFaults, FNetProbe)
		if len(ps2) != 1 || ps2[0].Op != ps[1].Op {
			t.Fatalf("two-listener shrunk plan keeping %v fired %v, want 1 fault at Op:%d", ps[1], ps2, ps[1].Op)
		}
	})
	t.Run("closed_queued_prober_after_off_on", func(t *testing.T) {
		// Client 1 accepted at ~51ms -> Prober 1 queued at ~52ms; server sleeps
		// 60ms before next Accept. Window closes at 70ms (marking Prober 1
		// closed in l.queue) and reopens at 90ms. Accepting closed Prober 1 at
		// ~111ms must not spawn a second prober with zero clients in window 2.
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, probeArm1(ClosePosixSim), "-clients", "1", "-accept-delay", "60", "-off", "50", "-reopen", "70"))
		disarm := bytes.Index(r.Trace, []byte("sim   faults disarmed\n"))
		rearm := bytes.LastIndex(r.Trace, []byte("sim   faults armed\n"))
		acc2 := bytes.Index(r.Trace, []byte("| ACCEPTED 2\n"))
		if disarm < 0 || rearm <= disarm || acc2 <= rearm {
			t.Fatalf("setup ordering failed (disarm=%d rearm=%d acc2=%d):\n%s", disarm, rearm, acc2, r.Trace)
		}
		if got := countSub(r.Trace, "probe open"); got != 1 {
			t.Fatalf("probe open count = %d, want 1 (closed queued prober spawned new prober):\n%s", got, r.Trace)
		}
		if ps := probeFaultsOf(r.OpFaults, FNetProbe); len(ps) != 1 {
			t.Fatalf("OpFaults = %v, want 1 net-probe", ps)
		}
	})
	t.Run("explicit_plan_no_cascade_on_single_client", func(t *testing.T) {
		ops := []FaultEvent{
			{ID: 0, Kind: FNetProbe, Nodes: []int{0}, Op: 0},
			{ID: 1, Kind: FNetProbe, Nodes: []int{0}, Op: 1},
			{ID: 2, Kind: FNetProbe, Nodes: []int{0}, Op: 2},
		}
		r := runProbe(t, probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Net: probeNet(ClosePosixSim), ProbeProb: 0, Ops: ops, OpsVersion: PlanVersion}, "-clients", "1"))
		if ps := probeFaultsOf(r.OpFaults, FNetProbe); len(ps) != 1 || ps[0].Op != 0 {
			t.Fatalf("single client with plan [0,1,2] fired %v, want only Op:0", ps)
		}
	})
}

// TestProbeSynInFlightWindowOff (S2): closing the arm window (Off) before a
// prober's SYN arrives (including at MinLat=0) must cancel the in-flight SYN
// without queuing or accepting it after faults disarmed, without triggering a
// CloseLinux data-after-close RST, and without leaving an orphaned evFIN after
// listener close or kill.
func TestProbeSynInFlightWindowOff(t *testing.T) {
	t.Run("live_listener_not_queued_or_accepted", func(t *testing.T) {
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a, "-off", "55")
		c.Net = net20
		r := runProbe(t, c)
		if !bytes.Contains(r.Trace, []byte("sim   faults disarmed\n")) {
			t.Fatalf("missing faults disarmed:\n%s", r.Trace)
		}
		if len(probeFaultsOf(r.OpFaults, FNetProbe)) != 0 {
			t.Fatalf("unexpected FNetProbe fault: %v", r.OpFaults)
		}
		for _, bad := range []string{"probe open", "probe close", "conn=2 SYN arrived", "accept conn=2", "conn=2 FIN to"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("cancelled syn-in-flight prober emitted %q:\n%s", bad, r.Trace)
			}
		}
	})
	t.Run("closelinux_no_rst_after_disarm", func(t *testing.T) {
		net20 := probeNet(CloseLinux)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a, "-off", "55", "-writes", "1")
		c.Net = net20
		r := runProbe(t, c)
		for _, bad := range []string{"probe open", "probe close", "conn=2 SYN arrived", "accept conn=2", "conn=2 data after close", "conn=2 RST to", "conn=2 FIN to"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("CloseLinux syn-in-flight off emitted %q:\n%s", bad, r.Trace)
			}
		}
	})
	t.Run("zero_minlat_same_instant_off", func(t *testing.T) {
		s, _, _ := pfSim()
		s.cfg.Net = NetConfig{} // MinLat == 0
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		c := s.arm.probers[0]
		s.closeProbers()
		pfLoop(s, int64(5*time.Millisecond))
		tr := s.trace.String()
		if len(l.queue) != 0 || len(s.evq) != 0 || c.synWait || !c.closed || !c.proberSettled || s.connID != 0 || s.arm.probes != 0 {
			t.Fatalf("MinLat=0 off: len(queue)=%d len(evq)=%d synWait=%v closed=%v settled=%v connID=%d probes=%d\n%s",
				len(l.queue), len(s.evq), c.synWait, c.closed, c.proberSettled, s.connID, s.arm.probes, tr)
		}
		if tr != "" {
			t.Fatalf("MinLat=0 off left orphan trace:\n%s", tr)
		}
	})
	t.Run("window_off_then_listener_close_no_orphaned_fin", func(t *testing.T) {
		s, _, _ := pfSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		pfLoop(s, int64(5*time.Millisecond))
		s.closeProbers()
		pfLoop(s, int64(10*time.Millisecond))
		s.closeListener(l)
		pfLoop(s, int64(35*time.Millisecond))
		tr := s.trace.String()
		if tr != "" || len(s.evq) != 0 || s.connID != 0 || s.arm.probes != 0 {
			t.Fatalf("off then listener close: len(evq)=%d connID=%d probes=%d trace=%q", len(s.evq), s.connID, s.arm.probes, tr)
		}
	})
	t.Run("window_off_then_kill_no_orphaned_fin", func(t *testing.T) {
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a, "-off", "55")
		c.Net = net20
		c.Kills = []Kill{{Node: 0, At: 80 * time.Millisecond}}
		r := runProbe(t, c)
		if !bytes.Contains(r.Trace, []byte("sim   faults disarmed\n")) || !bytes.Contains(r.Trace, []byte("n0.0  KILL")) {
			t.Fatalf("want faults disarmed and KILL:\n%s", r.Trace)
		}
		for _, bad := range []string{"probe open", "probe close", "conn=2 FIN to", "conn=2 SYN arrived", "conn=2 refused at arrival"} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("off then kill emitted %q:\n%s", bad, r.Trace)
			}
		}
	})
	t.Run("window_off_then_power_loss", func(t *testing.T) {
		// Group (a): a cancelled SYN followed by PowerLossSilent or
		// PowerLossReset is completely silent (no probe close, refusal, RST,
		// FIN, or powered-off SYN lines).
		for _, pm := range []PowerLossMode{PowerLossSilent, PowerLossReset} {
			t.Run(pm.String(), func(t *testing.T) {
				net20 := probeNet(ClosePosixSim)
				net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
				net20.PowerLoss = pm
				a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
				c := probeCfg(1, 300*time.Millisecond, a, "-off", "55")
				c.Net = net20
				c.Kills = []Kill{{Node: 0, At: 80 * time.Millisecond, PowerLoss: true}}
				r := runProbe(t, c)
				offIdx := bytes.Index(r.Trace, []byte("sim   faults disarmed\n"))
				killIdx := bytes.Index(r.Trace, []byte("n0.0  KILL (power loss)\n"))
				if offIdx < 0 || killIdx <= offIdx {
					t.Fatalf("want faults disarmed before KILL (power loss):\n%s", r.Trace)
				}
				for _, bad := range []string{
					"probe open",
					"probe close",
					"conn=2 FIN to",
					"conn=2 SYN arrived",
					"conn=2 refused at arrival",
					"conn=2 RST to",
					"conn=2 SYN to powered-off",
					"conn=2 SYN retransmit",
				} {
					if bytes.Contains(r.Trace, []byte(bad)) {
						t.Fatalf("off then power-loss (%s) emitted %q:\n%s", pm, bad, r.Trace)
					}
				}
			})
		}
		// Direct state check for PowerLossSilent: c.synWait clears, c.syn stays
		// 0, and s.evq drains completely when the cancelled SYN lands.
		s, _, _ := pfSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		s.cfg.Net.PowerLoss = PowerLossSilent
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		p := s.arm.probers[0]
		pfLoop(s, int64(5*time.Millisecond))
		s.closeProbers()
		pfLoop(s, int64(10*time.Millisecond))
		l.dead = true
		s.nodes[0].poweredOff = true
		s.nodes[0].state = stDead
		delete(s.lis, l.key)
		pfLoop(s, int64(30*time.Millisecond))
		tr := s.trace.String()
		if !p.closed || p.synWait || p.syn != 0 || s.connID != 0 || s.arm.probes != 0 || len(s.evq) != 0 {
			t.Fatalf("off then power-silent state: closed=%v synWait=%v syn=%d connID=%d probes=%d evq=%d\n%s",
				p.closed, p.synWait, p.syn, s.connID, s.arm.probes, len(s.evq), tr)
		}
		if tr != "" {
			t.Fatalf("off then power-silent trace:\n%s", tr)
		}
	})
	t.Run("window_off_then_kill_and_restart", func(t *testing.T) {
		// Group (b): a cancelled SYN arriving after the owner died, restarted,
		// and re-listened on the same port must neither rebind to n0.1 nor
		// emit any probe, refusal, RST, or FIN lines.
		net30 := probeNet(ClosePosixSim)
		net30.MinLat, net30.MaxLat = 30*time.Millisecond, 30*time.Millisecond
		a := &Arm{On: "READY", Off: "DONE", Net: net30, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a, "-off", "65")
		c.Net = net30
		c.Kills = []Kill{{Node: 0, At: 90 * time.Millisecond, RestartAt: 95 * time.Millisecond}}
		r := runProbe(t, c)
		offIdx := bytes.Index(r.Trace, []byte("sim   faults disarmed\n"))
		killIdx := bytes.Index(r.Trace, []byte("n0.0  KILL\n"))
		relistIdx := bytes.Index(r.Trace, []byte("n0.1  listen n0:9000"))
		if offIdx < 0 || killIdx <= offIdx || relistIdx <= killIdx {
			t.Fatalf("want window off < KILL < n0.1 listen (off=%d kill=%d relist=%d):\n%s", offIdx, killIdx, relistIdx, r.Trace)
		}
		for _, bad := range []string{
			"probe open",
			"probe close",
			"conn=2 FIN to",
			"conn=2 SYN arrived",
			"conn=2 refused at arrival",
			"conn=2 RST to",
			"accept conn=2",
		} {
			if bytes.Contains(r.Trace, []byte(bad)) {
				t.Fatalf("off then kill+restart emitted %q:\n%s", bad, r.Trace)
			}
		}
		// Direct check with restarted n0.1 re-listening in s.lis before evSYN
		// fires: l1.queue stays empty, c.synWait clears, and evq drains.
		s, _, _ := pfSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		l0 := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l0.key: l0}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE"}
		s.arm = &armState{armed: true}
		s.openProber(l0, 0)
		p := s.arm.probers[0]
		pfLoop(s, int64(5*time.Millisecond))
		s.closeProbers()
		pfLoop(s, int64(10*time.Millisecond))
		l0.dead = true
		s.nodes[0].state = stDead
		n0r := &node{id: 0, inc: 1, name: "n0.1", state: stBlocked}
		s.nodes[0] = n0r
		l1 := &listener{key: "n0:9000", port: 9000, owner: n0r}
		s.lis[l1.key] = l1
		pfLoop(s, int64(30*time.Millisecond))
		tr := s.trace.String()
		if !p.closed || p.synWait || len(l1.queue) != 0 || s.connID != 0 || s.arm.probes != 0 || len(s.evq) != 0 {
			t.Fatalf("off then restart state: closed=%v synWait=%v l1.queue=%d connID=%d probes=%d evq=%d\n%s",
				p.closed, p.synWait, len(l1.queue), s.connID, s.arm.probes, len(s.evq), tr)
		}
		if tr != "" {
			t.Fatalf("off then restart trace:\n%s", tr)
		}
	})
	t.Run("off_reopen_second_prober_before_syn_arrives", func(t *testing.T) {
		// SYN_IN_FLIGHT x Off -> On (adopted from review #1913 r1): window
		// closes while prober 1's SYN is in flight, reopens, and prober 2 opens
		// before prober 1's cancelled SYN would land. Prober 1 is dropped
		// silently without allocating connID/port, and prober 2 arrives as
		// conn=1 / probePort(0) with no FIN and an empty evq.
		s, _, _ := pfSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE"}
		s.arm = &armState{armed: true}
		s.openProber(l, 0)
		c1 := s.arm.probers[0]
		pfLoop(s, int64(5*time.Millisecond))
		s.closeProbers()
		s.arm.armed = false
		pfLoop(s, int64(10*time.Millisecond))
		s.arm.armed = true
		if s.arm.hasLiveProber(l) {
			t.Fatal("cancelled syn-in-flight prober still reported live")
		}
		s.openProber(l, 0)
		c2 := s.arm.probers[1]
		pfLoop(s, int64(40*time.Millisecond))
		tr := s.trace.String()
		if len(l.queue) != 1 || l.queue[0].conn != 1 || c2.conn != 1 || c2.lport != probePort(0) || s.connID != 1 || s.arm.probes != 1 || len(s.evq) != 0 {
			t.Fatalf("off->on reopen: queue=%d c2.conn=%d c2.lport=%d connID=%d probes=%d evq=%d\n%s",
				len(l.queue), c2.conn, c2.lport, s.connID, s.arm.probes, len(s.evq), tr)
		}
		if c1.synWait || !c1.closed || c1.conn != 0 || c2.synWait || c2.closed {
			t.Fatalf("off->on reopen flags: c1=(synWait=%v closed=%v conn=%d) c2=(synWait=%v closed=%v)", c1.synWait, c1.closed, c1.conn, c2.synWait, c2.closed)
		}
		if !strings.Contains(tr, "conn=1 probe open to") || !strings.Contains(tr, "conn=1 SYN arrived") {
			t.Fatalf("off->on reopen missing expected trace lines:\n%s", tr)
		}
		for _, bad := range []string{"probe close", "FIN to", "refused at arrival", "conn=2"} {
			if strings.Contains(tr, bad) {
				t.Fatalf("off->on reopen emitted %q:\n%s", bad, tr)
			}
		}
	})
}

// TestPowerLossSilentWriteInFlightNoRetransTimer (S3): a PowerLossSilent with
// a server write to a prober in flight must not arm a phantom timerRetrans on
// the dead server endpoint, and armRetrans must skip any closed, reset, or
// dead-owner sender endpoint.
func TestPowerLossSilentWriteInFlightNoRetransTimer(t *testing.T) {
	t.Run("prober_write_in_flight", func(t *testing.T) {
		s, l, srv, c := probeQueuedSim()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.cfg.Net.MaxLat = 20 * time.Millisecond
		s.cfg.Net.PowerLoss = PowerLossSilent
		l.queue = nil
		srv.accepted = true
		s.nodes[0].fds = map[int32]*fdEntry{}
		s.nodes[0].flags = map[int32]uint16{}
		s.nodes[0].alloc(&fdEntry{ep: srv})
		s.send(srv, []byte("hello"))
		pfLoop(s, int64(10*time.Millisecond))
		s.powerLoss = true
		s.releaseFDs(s.nodes[0])
		s.powerLoss = false
		s.nodes[0].state = stDead
		if !srv.closed || !c.closed || !s.nodes[0].poweredOff {
			t.Fatalf("setup: srv.closed=%v c.closed=%v poweredOff=%v", srv.closed, c.closed, s.nodes[0].poweredOff)
		}
		pfLoop(s, int64(30*time.Millisecond))
		if srv.pending != 0 || len(s.evq) != 0 {
			t.Fatalf("PowerLossSilent with write in flight armed retransmit timer: pending=%v len(evq)=%d", time.Duration(srv.pending), len(s.evq))
		}
	})
	t.Run("armRetrans_sender_guards", func(t *testing.T) {
		cases := []struct {
			name    string          // sub-case label
			mutate  func(*endpoint) // prepares sender endpoint state before armRetrans
			wantArm bool            // true = armRetrans should schedule timerRetrans
		}{
			{"closed_only", func(ep *endpoint) { ep.closed = true }, false},
			{"reset_only", func(ep *endpoint) { ep.reset = true }, false},
			{"dead_owner_only", func(ep *endpoint) { ep.owner.state = stDead }, false},
			{"live_sender", func(*endpoint) {}, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s, a, _ := pfSim()
				s.cfg.Net.PowerLoss = PowerLossSilent
				tc.mutate(a)
				s.armRetrans(a)
				armed := a.pending != 0 && len(s.evq) == 1
				if armed != tc.wantArm {
					t.Fatalf("armRetrans(%s): armed=%v (pending=%d evq=%d), want %v", tc.name, armed, a.pending, len(s.evq), tc.wantArm)
				}
			})
		}
	})
}

// TestProbeCloseLinuxKillNoReplyFIN (S4): under CloseLinux, a plain kill or
// exit of the prober's owner sends FIN from the server end; when that FIN
// reaches the prober after the owner is stDead, probeClose must trace
// "probe close (server FIN)" without pushing a reply evFIN back to the dead
// owner.
func TestProbeCloseLinuxKillNoReplyFIN(t *testing.T) {
	t.Run("kill", func(t *testing.T) {
		c := probeCfg(1, 300*time.Millisecond, probeArm1(CloseLinux))
		c.Net.Close = CloseLinux
		c.Kills = []Kill{{Node: 0, At: 100 * time.Millisecond}}
		r := runProbe(t, c)
		killIdx := bytes.Index(r.Trace, []byte("n0.0  KILL"))
		if killIdx < 0 {
			t.Fatalf("missing KILL in trace:\n%s", r.Trace)
		}
		tail := r.Trace[killIdx:]
		if !bytes.Contains(tail, []byte("conn=2 probe close (server FIN)")) {
			t.Fatalf("missing probe close (server FIN) after KILL:\n%s", tail)
		}
		if got := countSub(tail, "conn=2 FIN to n0.0"); got != 1 {
			t.Fatalf("FIN lines after KILL = %d, want 1 (no reply FIN to dead owner):\n%s", got, tail)
		}
	})
	t.Run("exit", func(t *testing.T) {
		c := probeCfg(1, 300*time.Millisecond, probeArm1(CloseLinux), "-exit", "100")
		c.Net.Close = CloseLinux
		r := runProbe(t, c)
		exitIdx := bytes.Index(r.Trace, []byte("n0.0  exit 0"))
		if exitIdx < 0 {
			t.Fatalf("missing exit 0 in trace:\n%s", r.Trace)
		}
		tail := r.Trace[exitIdx:]
		if !bytes.Contains(tail, []byte("conn=2 probe close (server FIN)")) {
			t.Fatalf("missing probe close (server FIN) after exit:\n%s", tail)
		}
		if got := countSub(tail, "conn=2 FIN to n0.0"); got != 1 {
			t.Fatalf("FIN lines after exit = %d, want 1 (no reply FIN to dead owner):\n%s", got, tail)
		}
	})
	t.Run("power_loss_reset", func(t *testing.T) {
		// Group (c): ACCEPTED x PowerLossReset under CloseLinux. Unchanged from
		// origin/main because releaseFDs sets linux = CloseLinux && !powerLoss,
		// so a PowerLossReset sends RST (probeReset), never closeLinux/FIN.
		c := probeCfg(1, 300*time.Millisecond, probeArm1(CloseLinux))
		c.Net.Close = CloseLinux
		c.Net.PowerLoss = PowerLossReset
		c.Arm.Net.PowerLoss = PowerLossReset
		c.Kills = []Kill{{Node: 0, At: 100 * time.Millisecond, PowerLoss: true}}
		r := runProbe(t, c)
		accIdx := bytes.Index(r.Trace, []byte("| ACCEPTED 2\n"))
		killIdx := bytes.Index(r.Trace, []byte("n0.0  KILL (power loss)\n"))
		if accIdx < 0 || killIdx <= accIdx {
			t.Fatalf("want ACCEPTED 2 before KILL (power loss):\n%s", r.Trace)
		}
		tail := r.Trace[killIdx:]
		if !bytes.Contains(tail, []byte("conn=2 probe close (server RST)")) {
			t.Fatalf("missing probe close (server RST) after PowerLossReset:\n%s", tail)
		}
		if bytes.Contains(tail, []byte("conn=2 FIN to")) || bytes.Contains(tail, []byte("probe close (server FIN)")) {
			t.Fatalf("PowerLossReset under CloseLinux must send RST, not FIN:\n%s", tail)
		}
	})
	t.Run("server_fin_in_flight_then_power_loss_reset", func(t *testing.T) {
		// Adjacent S4 case under CloseLinux + PowerLossReset: server closes
		// conn=2 (sending evFIN) before PowerLossReset kills n0.0 inside
		// MinLat, so evFIN reaches the prober after c.owner.state == stDead.
		// probeClose must trace "server FIN" and push no reply FIN.
		net20 := probeNet(CloseLinux)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		net20.PowerLoss = PowerLossReset
		a := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
		c := probeCfg(1, 300*time.Millisecond, a, "-close-conn")
		c.Net = net20
		c.Kills = []Kill{{Node: 0, At: 100 * time.Millisecond, PowerLoss: true}}
		r := runProbe(t, c)
		closedIdx := bytes.Index(r.Trace, []byte("| CLOSED 2\n"))
		killIdx := bytes.Index(r.Trace, []byte("n0.0  KILL (power loss)\n"))
		probeFinIdx := bytes.Index(r.Trace, []byte("conn=2 probe close (server FIN)"))
		if closedIdx < 0 || killIdx <= closedIdx || probeFinIdx <= killIdx {
			t.Fatalf("want CLOSED 2 < KILL (power loss) < probe close (server FIN):\n%s", r.Trace)
		}
		if got := countSub(r.Trace, "conn=2 FIN to n0.0"); got != 1 {
			t.Fatalf("conn=2 FIN lines = %d, want 1 (no reply FIN after PowerLossReset):\n%s", got, r.Trace)
		}
	})
}

// TestProbeDeliveredAccountingMatrix verifies that FNetProbe (and its
// FmtConnProbeOpen trace line) is recorded only once the prober's SYN is
// delivered to the listener's accept queue, across MinLat (0 vs 1ms) x server
// close timing (before vs after SYN, via window Off, listener close, and run
// end) x drawn vs explicit plan (taken vs Result.PlanUntaken).
func TestProbeDeliveredAccountingMatrix(t *testing.T) {
	planOp0 := []FaultEvent{{ID: 7, Kind: FNetProbe, Nodes: []int{0}, Op: 0}}
	for _, minLat := range []time.Duration{0, time.Millisecond} {
		for _, planned := range []bool{false, true} {
			for _, tc := range []struct {
				name      string                    // close/cancel timing scenario
				wantTaken bool                      // true = SYN reaches listener before close/cancel
				run       func(s *Sim, l *listener) // drives the sim to close/cancel/end
			}{
				{
					name:      "close_after_syn",
					wantTaken: true,
					run: func(s *Sim, l *listener) {
						pfLoop(s, int64(minLat+time.Millisecond))
						s.closeListener(l)
						s.closeProbers()
						pfLoop(s, int64(minLat+5*time.Millisecond))
					},
				},
				{
					name:      "window_off_before_syn",
					wantTaken: false,
					run: func(s *Sim, l *listener) {
						s.closeListener(l)
						s.closeProbers()
						pfLoop(s, int64(minLat+5*time.Millisecond))
					},
				},
				{
					name:      "listener_close_before_syn",
					wantTaken: false,
					run: func(s *Sim, l *listener) {
						s.closeListener(l)
						pfLoop(s, int64(minLat+5*time.Millisecond))
					},
				},
				{
					name:      "sim_end_before_syn",
					wantTaken: false,
					run: func(s *Sim, _ *listener) {
						// Simulation finishes before evSYN pops (no window Off, no listener close).
						for _, n := range s.nodes {
							n.state = stDead
						}
						s.finish(time.Now(), 0)
					},
				},
			} {
				mode := "drawn"
				if planned {
					mode = "planned"
				}
				sub := fmt.Sprintf("minlat=%v/%s/%s", minLat, tc.name, mode)
				t.Run(sub, func(t *testing.T) {
					s, _, _ := pfSim()
					s.pcg = map[*rand.Rand]*rand.PCG{}
					s.cfg.Seed = 1
					s.cfg.Net = NetConfig{MinLat: minLat, MaxLat: minLat}
					arm := &Arm{On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1}
					if planned {
						arm.Ops = planOp0
						arm.OpsVersion = PlanVersion
					}
					s.cfg.Arm = arm
					if err := s.armInit(); err != nil {
						t.Fatal(err)
					}
					s.arm.armed = true
					l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
					s.lis = map[string]*listener{l.key: l}

					s.armAccept(l)
					// Immediately after armAccept, before evSYN pops, the prober must NOT be counted yet.
					if len(s.arm.injected) != 0 {
						t.Fatalf("recorded FNetProbe before SYN arrived: injected=%v", s.arm.injected)
					}
					if strings.Contains(s.trace.String(), "probe open") {
						t.Fatalf("traced probe open before SYN arrived:\n%s", s.trace.String())
					}

					tc.run(s, l)
					tr := s.trace.String()
					injected := probeFaultsOf(s.arm.injected, FNetProbe)
					if tc.wantTaken {
						if len(injected) != 1 || injected[0].Op != 0 || !slices.Equal(injected[0].Nodes, []int{0}) {
							t.Fatalf("taken: injected=%v, want 1 net-probe op 0 on n0\n%s", injected, tr)
						}
						if len(s.arm.untaken) != 0 {
							t.Fatalf("taken: untaken=%v, want empty\n%s", s.arm.untaken, tr)
						}
						if !s.arm.minDone {
							t.Fatalf("taken: minDone=false, want true")
						}
						if strings.Count(tr, "probe open to n0:9000") != 1 || strings.Count(tr, "SYN arrived at n0:9000") != 1 {
							t.Fatalf("taken: want 1 probe open and 1 SYN arrived:\n%s", tr)
						}
						openAt := lineTime([]byte(tr), "probe open to n0:9000")
						arrAt := lineTime([]byte(tr), "SYN arrived at n0:9000")
						if openAt != arrAt || openAt != int64(minLat) {
							t.Fatalf("taken: probe open at %v, SYN arrived at %v, want both %v:\n%s", time.Duration(openAt), time.Duration(arrAt), minLat, tr)
						}
					} else {
						if len(injected) != 0 {
							t.Fatalf("untaken: injected=%v, want empty\n%s", injected, tr)
						}
						if s.arm.minDone {
							t.Fatalf("untaken: minDone=true, want false")
						}
						if s.connID != 0 || s.arm.probes != 0 {
							t.Fatalf("untaken: connID=%d probes=%d, want 0/0\n%s", s.connID, s.arm.probes, tr)
						}
						if tr != "" {
							t.Fatalf("untaken: unexpected trace lines:\n%s", tr)
						}
						if planned {
							if len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 7 || s.arm.untaken[0].Kind != FNetProbe || s.arm.untaken[0].Op != 0 {
								t.Fatalf("planned untaken: untaken=%+v, want [ID:7 net-probe op 0]\n%s", s.arm.untaken, tr)
							}
						} else if len(s.arm.untaken) != 0 {
							t.Fatalf("drawn untaken: untaken=%+v, want empty\n%s", s.arm.untaken, tr)
						}
					}
				})
			}
		}
	}
	// Hand-crafted plan event without Nodes still keeps its ID in PlanUntaken.
	t.Run("plan_without_nodes_keeps_id", func(t *testing.T) {
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = 1
		s.cfg.Net = NetConfig{}
		s.cfg.Arm = &Arm{
			On:         "READY",
			Off:        "DONE",
			Ops:        []FaultEvent{{ID: 11, Kind: FNetProbe, Op: 0}},
			OpsVersion: PlanVersion,
		}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		s.arm.armed = true
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.armAccept(l)
		s.closeProbers()
		if len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 11 || s.arm.untaken[0].Kind != FNetProbe || s.arm.untaken[0].Op != 0 {
			t.Fatalf("untaken = %+v, want [ID:11 net-probe op 0]", s.arm.untaken)
		}
	})
}

// TestProbeMultiProberSettle exercises finishProbers and closeProbers with two
// probers where one SYN has already been delivered and the other is still in
// flight (both first-settled/second-in-flight and first-in-flight/second-settled),
// catching both first-only and last-only loop truncations.
func TestProbeMultiProberSettle(t *testing.T) {
	ops := []FaultEvent{
		{ID: 7, Kind: FNetProbe, Nodes: []int{0}, Op: 0},
		{ID: 8, Kind: FNetProbe, Nodes: []int{0}, Op: 1},
	}
	newTwo := func() (*Sim, *listener, *listener) {
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = 1
		s.cfg.Net = NetConfig{MinLat: time.Millisecond, MaxLat: time.Millisecond}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1, Ops: ops, OpsVersion: PlanVersion}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		s.arm.armed = true
		l0 := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		l1 := &listener{key: "n0:9001", port: 9001, owner: s.nodes[0]}
		s.lis = map[string]*listener{l0.key: l0, l1.key: l1}
		return s, l0, l1
	}

	t.Run("finish_second_in_flight", func(t *testing.T) {
		s, l0, l1 := newTwo()
		s.armAccept(l0)
		pfLoop(s, int64(2*time.Millisecond))
		s.armAccept(l1) // SYN due at 3ms, still in flight at finish
		for _, n := range s.nodes {
			n.state = stDead
		}
		res := s.finish(time.Now(), 0)
		if len(res.OpFaults) != 1 || res.OpFaults[0].Op != 0 {
			t.Fatalf("OpFaults = %+v, want [op 0]", res.OpFaults)
		}
		if len(res.PlanUntaken) != 1 || res.PlanUntaken[0].ID != 8 || res.PlanUntaken[0].Op != 1 {
			t.Fatalf("PlanUntaken = %+v, want [ID:8 net-probe op 1]", res.PlanUntaken)
		}
	})

	t.Run("finish_first_in_flight", func(t *testing.T) {
		s, l0, l1 := newTwo()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.armAccept(l0) // SYN due at 20ms
		s.cfg.Net.MinLat = time.Millisecond
		s.armAccept(l1) // SYN due at 1ms
		pfLoop(s, int64(5*time.Millisecond))
		for _, n := range s.nodes {
			n.state = stDead
		}
		res := s.finish(time.Now(), 0)
		if len(res.OpFaults) != 1 || res.OpFaults[0].Op != 1 {
			t.Fatalf("OpFaults = %+v, want [op 1]", res.OpFaults)
		}
		if len(res.PlanUntaken) != 1 || res.PlanUntaken[0].ID != 7 || res.PlanUntaken[0].Op != 0 {
			t.Fatalf("PlanUntaken = %+v, want [ID:7 net-probe op 0]", res.PlanUntaken)
		}
	})

	t.Run("close_second_in_flight", func(t *testing.T) {
		s, l0, l1 := newTwo()
		s.armAccept(l0)
		pfLoop(s, int64(2*time.Millisecond))
		s.armAccept(l1)
		s.closeProbers()
		if len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 8 || s.arm.untaken[0].Op != 1 {
			t.Fatalf("untaken = %+v, want [ID:8 net-probe op 1]", s.arm.untaken)
		}
	})

	t.Run("close_first_in_flight", func(t *testing.T) {
		s, l0, l1 := newTwo()
		s.cfg.Net.MinLat = 20 * time.Millisecond
		s.armAccept(l0)
		s.cfg.Net.MinLat = time.Millisecond
		s.armAccept(l1)
		pfLoop(s, int64(5*time.Millisecond))
		s.closeProbers()
		if len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 7 || s.arm.untaken[0].Op != 0 {
			t.Fatalf("untaken = %+v, want [ID:7 net-probe op 0]", s.arm.untaken)
		}
	})
}

// TestProbeUntakenLeavesNoState verifies Bug 2040-1: an untaken prober leaves
// no simulator or trace side effects (connID, armState.probes / probePort,
// trace lines, event count, or virtual clock advance), so replaying a recorded
// run without the untaken op produces a byte-identical trace.
func TestProbeUntakenLeavesNoState(t *testing.T) {
	t.Run("no_connid_port_or_trace_on_untaken", func(t *testing.T) {
		for _, why := range []string{"window_off", "listener_closed", "owner_dead"} {
			t.Run(why, func(t *testing.T) {
				s, _, _ := pfSim()
				s.pcg = map[*rand.Rand]*rand.PCG{}
				s.cfg.Seed = 1
				s.cfg.Net = NetConfig{MinLat: 20 * time.Millisecond, MaxLat: 20 * time.Millisecond}
				s.cfg.Arm = &Arm{On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1}
				if err := s.armInit(); err != nil {
					t.Fatal(err)
				}
				s.arm.armed = true
				l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
				s.lis = map[string]*listener{l.key: l}
				s.armAccept(l)
				if s.connID != 0 || s.arm.probes != 0 {
					t.Fatalf("after openProber: connID=%d probes=%d, want 0/0", s.connID, s.arm.probes)
				}
				switch why {
				case "window_off":
					s.closeProbers()
				case "listener_closed":
					s.closeListener(l)
				case "owner_dead":
					s.nodes[0].state = stDead
				}
				pfLoop(s, int64(25*time.Millisecond))
				if s.connID != 0 || s.arm.probes != 0 || s.trace.Len() != 0 {
					t.Fatalf("%s: connID=%d probes=%d trace=%q, want 0/0/empty", why, s.connID, s.arm.probes, s.trace.String())
				}
				c := s.arm.probers[0]
				if !c.closed || c.synWait || !c.proberSettled || c.conn != 0 {
					t.Fatalf("%s: prober state closed=%v synWait=%v settled=%v conn=%d", why, c.closed, c.synWait, c.proberSettled, c.conn)
				}
			})
		}
	})

	t.Run("untaken_does_not_shift_subsequent_connid_port_or_cap", func(t *testing.T) {
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = 1
		s.cfg.Net = NetConfig{MinLat: time.Millisecond, MaxLat: time.Millisecond}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		s.arm.armed = true
		lClosed := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{lClosed.key: lClosed}
		s.armAccept(lClosed)
		s.closeListener(lClosed)
		// Deliver probeRunCap (4) more probers on open listeners: none may lose
		// a cap slot, a connID, or a probePort to the untaken prober on lClosed.
		for i := range probeRunCap {
			l := &listener{key: fmt.Sprintf("n0:%d", 9001+i), port: 9001 + i, owner: s.nodes[0]}
			s.lis[l.key] = l
			s.armAccept(l)
		}
		pfLoop(s, int64(5*time.Millisecond))
		if s.connID != probeRunCap || s.arm.probes != probeRunCap {
			t.Fatalf("connID=%d probes=%d, want %d/%d", s.connID, s.arm.probes, probeRunCap, probeRunCap)
		}
		for i := range probeRunCap {
			c := s.arm.probers[i+1]
			if c.conn != i+1 || c.lport != probePort(i) {
				t.Fatalf("prober %d: conn=%d lport=%d, want %d/%d", i, c.conn, c.lport, i+1, probePort(i))
			}
		}
	})

	t.Run("drawn_concurrent_cap_enforced_at_arrival", func(t *testing.T) {
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = 1
		s.cfg.Net = NetConfig{MinLat: time.Millisecond, MaxLat: time.Millisecond}
		s.cfg.Arm = &Arm{On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		s.arm.armed = true
		s.lis = map[string]*listener{}
		// Queue probeRunCap+1 probers concurrently before any SYN arrives.
		for i := range probeRunCap + 1 {
			l := &listener{key: fmt.Sprintf("n0:%d", 9000+i), port: 9000 + i, owner: s.nodes[0]}
			s.lis[l.key] = l
			s.armAccept(l)
		}
		pfLoop(s, int64(5*time.Millisecond))
		if s.arm.probes != probeRunCap || s.connID != probeRunCap || len(s.arm.injected) != probeRunCap {
			t.Fatalf("probes=%d connID=%d injected=%d, want all %d", s.arm.probes, s.connID, len(s.arm.injected), probeRunCap)
		}
		extra := s.arm.probers[probeRunCap]
		if !extra.closed || extra.synWait || !extra.proberSettled || extra.conn != 0 {
			t.Fatalf("capped prober state: closed=%v synWait=%v settled=%v conn=%d", extra.closed, extra.synWait, extra.proberSettled, extra.conn)
		}
	})

	t.Run("past_stop_evsyn_pruned", func(t *testing.T) {
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = 1
		s.cfg.Net = NetConfig{MinLat: 20 * time.Millisecond, MaxLat: 20 * time.Millisecond}
		s.cfg.Arm = &Arm{
			On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1,
			Ops: []FaultEvent{{ID: 9, Kind: FNetProbe, Nodes: []int{0}, Op: 0}}, OpsVersion: PlanVersion,
		}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		s.arm.armed = true
		l := &listener{key: "n0:9000", port: 9000, owner: s.nodes[0]}
		s.lis = map[string]*listener{l.key: l}
		s.armAccept(l) // evSYN due at 20ms, past stop=10ms
		s.pruneDeadProbers(int64(10 * time.Millisecond))
		if len(s.evq) != 0 || s.now != 0 || s.connID != 0 || s.arm.probes != 0 {
			t.Fatalf("after pruneDeadProbers(10ms): evq=%d now=%v connID=%d probes=%d, want all 0", len(s.evq), time.Duration(s.now), s.connID, s.arm.probes)
		}
		if len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 9 {
			t.Fatalf("untaken = %+v, want [ID:9]", s.arm.untaken)
		}
	})

	t.Run("sim_loop_untaken_matches_empty_plan_byte_for_byte", func(t *testing.T) {
		// Client accepts at ~50ms -> prober SYN queued at +20ms (~70ms). Window
		// closes at 55ms and guest exits at 60ms before SYN would arrive: drawn
		// run must match empty-plan run byte-for-byte (same quiescent time, no
		// connID shift, no orphan probe close line).
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		drawnCfg := probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}, "-off", "55", "-exit", "60")
		drawnCfg.Net = net20
		drawn := runProbe(t, drawnCfg)

		emptyCfg := probeCfg(1, 300*time.Millisecond, &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1, Ops: []FaultEvent{}, OpsVersion: PlanVersion}, "-off", "55", "-exit", "60")
		emptyCfg.Net = net20
		empty := runProbe(t, emptyCfg)

		if len(drawn.OpFaults) != 0 {
			t.Fatalf("drawn OpFaults = %v, want empty", drawn.OpFaults)
		}
		if !bytes.Equal(drawn.Trace, empty.Trace) {
			t.Fatalf("untaken prober trace differs from empty-plan trace:\n--- drawn ---\n%s\n--- empty ---\n%s", drawn.Trace, empty.Trace)
		}
		if drawn.Events != empty.Events || drawn.VirtEnd != empty.VirtEnd {
			t.Fatalf("drawn Events=%d VirtEnd=%v != empty Events=%d VirtEnd=%v", drawn.Events, drawn.VirtEnd, empty.Events, empty.VirtEnd)
		}
	})

	t.Run("prune_pops_every_adjacent_dead_syn", func(t *testing.T) {
		// Two probers on two listeners, opened at one instant: their SYNs
		// sit next to each other at the head of s.evq. Window Off cancels
		// both, so one prune call must pop both (a first-only prune leaves
		// the second for Sim.loop to advance the clock to).
		s, _, _ := pfSim()
		s.pcg = map[*rand.Rand]*rand.PCG{}
		s.cfg.Seed = 1
		s.cfg.Net = NetConfig{MinLat: 20 * time.Millisecond, MaxLat: 20 * time.Millisecond}
		s.cfg.Arm = &Arm{
			On: "READY", Off: "DONE", Net: s.cfg.Net, ProbeProb: 1,
			Ops: []FaultEvent{{ID: 4, Kind: FNetProbe, Nodes: []int{0}, Op: 0}, {ID: 6, Kind: FNetProbe, Nodes: []int{0}, Op: 1}}, OpsVersion: PlanVersion,
		}
		if err := s.armInit(); err != nil {
			t.Fatal(err)
		}
		s.arm.armed = true
		s.lis = map[string]*listener{}
		for i := range 2 {
			l := &listener{key: fmt.Sprintf("n0:%d", 9000+i), port: 9000 + i, owner: s.nodes[0]}
			s.lis[l.key] = l
			s.armAccept(l)
		}
		if len(s.evq) != 2 {
			t.Fatalf("evq = %d events, want the 2 prober SYNs", len(s.evq))
		}
		s.closeProbers()
		s.pruneDeadProbers(int64(time.Second))
		if len(s.evq) != 0 || s.now != 0 || s.events != 0 || s.connID != 0 || s.arm.probes != 0 {
			t.Fatalf("after one prune: evq=%d now=%v events=%d connID=%d probes=%d, want all 0", len(s.evq), time.Duration(s.now), s.events, s.connID, s.arm.probes)
		}
		if len(s.arm.untaken) != 2 || s.arm.untaken[0].ID != 4 || s.arm.untaken[1].ID != 6 {
			t.Fatalf("untaken = %+v, want [ID:4 ID:6]", s.arm.untaken)
		}
	})

	t.Run("sim_loop_two_adjacent_untaken_match_empty_plan_byte_for_byte", func(t *testing.T) {
		// Server n0 listens on 9000 and 9001 and starts accepting at 180ms
		// (-accept-start 160 after READY at 20ms), after both client dials
		// sit in the backlogs: both accepts run at one instant, so both
		// prober SYNs are due at 200ms, next to each other in s.evq. Window
		// Off at 190ms (-off 170) cancels both before they arrive. Drawn and
		// planned runs must match the empty-plan run byte for byte, with the
		// same Events and VirtEnd: neither dead SYN moves the clock or
		// counts an event.
		net20 := probeNet(ClosePosixSim)
		net20.MinLat, net20.MaxLat = 20*time.Millisecond, 20*time.Millisecond
		runOff := func(off string, ops []FaultEvent) *Result {
			arm := &Arm{On: "READY", Off: "DONE", Net: net20, ProbeProb: 1}
			if ops != nil {
				arm.Ops, arm.OpsVersion = ops, PlanVersion
			}
			c := probeCfg(1, 300*time.Millisecond, arm, "-listeners", "2", "-accept-start", "160", "-off", off)
			c.Net = net20
			return runProbe(t, c)
		}
		run := func(ops []FaultEvent) *Result { return runOff("170", ops) }
		// Positive control: with Off at 220ms both drawn probers open,
		// at one instant, so the dead-SYN rows below are not vacuous.
		live := runOff("200", nil)
		if !bytes.Contains(live.Trace, []byte("probe open to n0:9000 syn@200ms")) || !bytes.Contains(live.Trace, []byte("probe open to n0:9001 syn@200ms")) {
			t.Fatalf("control: want both probers open at 200ms, trace:\n%s", live.Trace)
		}
		empty := run([]FaultEvent{})
		if bytes.Count(empty.Trace, []byte("| ACCEPTED 1\n")) != 2 {
			t.Fatalf("empty-plan run: want both listeners' first accept, trace:\n%s", empty.Trace)
		}
		planned := []FaultEvent{{ID: 2, Kind: FNetProbe, Nodes: []int{0}, Op: 0}, {ID: 3, Kind: FNetProbe, Nodes: []int{0}, Op: 1}}
		for _, c := range []struct {
			name    string
			ops     []FaultEvent
			untaken int
		}{{"drawn", nil, 0}, {"planned", planned, 2}} {
			r := run(c.ops)
			if len(r.OpFaults) != 0 || len(r.PlanUntaken) != c.untaken {
				t.Fatalf("%s: OpFaults=%v PlanUntaken=%v, want none and %d", c.name, r.OpFaults, r.PlanUntaken, c.untaken)
			}
			if !bytes.Equal(r.Trace, empty.Trace) {
				t.Fatalf("%s: trace differs from empty-plan trace:\n--- %s ---\n%s\n--- empty ---\n%s", c.name, c.name, r.Trace, empty.Trace)
			}
			if r.Events != empty.Events || r.VirtEnd != empty.VirtEnd {
				t.Fatalf("%s: Events=%d VirtEnd=%v, want empty's Events=%d VirtEnd=%v", c.name, r.Events, r.VirtEnd, empty.Events, empty.VirtEnd)
			}
		}
	})
}
