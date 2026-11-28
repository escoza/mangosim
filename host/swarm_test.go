package host

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

func TestSwarmDrawDeterministic(t *testing.T) {
	sp := DefaultSwarmSpace()
	seen := map[string]bool{}
	for seed := uint64(1); seed <= 1000; seed++ {
		a, b := SwarmDraw(seed, sp), SwarmDraw(seed, sp)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: two draws differ: %+v vs %+v", seed, a, b)
		}
		j, _ := json.Marshal(a)
		seen[string(j)] = true
	}
	if len(seen) < 900 {
		t.Fatalf("1000 seeds gave only %d distinct choices", len(seen))
	}
}

func TestSwarmDrawDistribution(t *testing.T) {
	sp := DefaultSwarmSpace()
	const n = 10000
	var eio, enospc, lost, drop, lat, s5 int
	clients := map[int]int{}
	for seed := uint64(1); seed <= n; seed++ {
		c := SwarmDraw(seed, sp)
		for _, r := range []struct {
			v   float64
			cnt *int
		}{{c.EIO, &eio}, {c.ENOSPC, &enospc}, {c.LostFsync, &lost}, {c.Drop, &drop}} {
			if r.v == 0 {
				continue
			}
			*r.cnt++
			if lo, hi := math.Pow10(sp.RateMinExp), math.Pow10(sp.RateMaxExp); r.v < lo || r.v >= hi || math.IsNaN(r.v) {
				t.Fatalf("seed %d: rate %v outside [1e%d, 1e%d)", seed, r.v, sp.RateMinExp, sp.RateMaxExp)
			}
		}
		if c.FsyncLat != 0 {
			lat++
			if c.FsyncLat < 0 || c.FsyncLat > sp.FsyncLatMax {
				t.Fatalf("seed %d: fsynclat %v", seed, c.FsyncLat)
			}
		}
		if c.Servers != 3 && c.Servers != 5 {
			t.Fatalf("seed %d: servers %d", seed, c.Servers)
		}
		if c.Servers == 5 {
			s5++
		}
		if c.Clients < 1 || c.Clients > 5 {
			t.Fatalf("seed %d: clients %d", seed, c.Clients)
		}
		clients[c.Clients]++
		if c.Faults < 0 || c.Faults > sp.FaultsMax {
			t.Fatalf("seed %d: faults %d", seed, c.Faults)
		}
		if c.Mix.total() == 0 {
			t.Fatalf("seed %d: empty mix", seed)
		}
		if c.Mix.DiskFull+c.Mix.BadRange+c.Mix.FSReadonly+c.Mix.FSShutdown != 0 {
			t.Fatalf("seed %d: persistent kinds without the mode: %+v", seed, c.Mix)
		}
	}
	for name, cnt := range map[string]int{"eio": eio, "enospc": enospc, "lostfsync": lost, "drop": drop, "fsynclat": lat} {
		if f := float64(cnt) / n; f < 0.20 || f > 0.30 {
			t.Errorf("%s active in %.1f%% of seeds, want 20-30%%", name, 100*f)
		}
	}
	if f := float64(s5) / n; f < 0.25 || f > 0.35 {
		t.Errorf("5 servers in %.1f%% of seeds, want about 30%%", 100*f)
	}
	for c := 1; c <= 5; c++ {
		if clients[c] < n/10 {
			t.Errorf("clients=%d drawn %d times of %d", c, clients[c], n)
		}
	}
}

// Without -swarm-modes the opt-in modes are never drawn.
func TestSwarmModesOffByDefault(t *testing.T) {
	sp := DefaultSwarmSpace()
	for seed := uint64(1); seed <= 2000; seed++ {
		c := SwarmDraw(seed, sp)
		if c.FsyncErr != disk.FsyncErrPosix || c.TornProfile != disk.TornPosix || len(c.Modes) != 0 {
			t.Fatalf("seed %d: modes drawn with none enabled: %+v", seed, c)
		}
	}
}

// With the modes on, they are drawn; enabling them never shifts another
// knob's draw (every knob makes the same draws either way).
func TestSwarmModesOn(t *testing.T) {
	base := DefaultSwarmSpace()
	all := base
	all.Modes = SwarmModes
	var fe [2]int // posix, linux
	var tp [3]int
	persistent := 0
	scheds := map[string]int{}
	for seed := uint64(1); seed <= 3000; seed++ {
		a, b := SwarmDraw(seed, base), SwarmDraw(seed, all)
		fe[b.FsyncErr]++
		tp[b.TornProfile]++
		if b.Mix.DiskFull+b.Mix.BadRange+b.Mix.FSReadonly+b.Mix.FSShutdown > 0 {
			persistent++
		}
		a.Modes, b.Modes = nil, nil
		a.FsyncErr, a.TornProfile, b.FsyncErr, b.TornProfile = 0, 0, 0, 0
		if a.Sched != "" {
			t.Fatalf("seed %d: Sched %q drawn with the sched mode off", seed, a.Sched)
		}
		scheds[b.Sched]++
		b.Sched = ""
		a.Mix, b.Mix = FaultMix{}, FaultMix{} // the persistent kinds are the mode
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: enabling modes shifted another knob: %+v vs %+v", seed, a, b)
		}
	}
	for _, n := range append(fe[:], tp[:]...) {
		if n == 0 {
			t.Fatalf("a mode value was never drawn: fsyncerr %v tornprofile %v", fe, tp)
		}
	}
	if persistent == 0 {
		t.Fatal("persistent kinds never drawn")
	}
	// Every sched is drawn, each parses, and none is rare (uniform: 500 of
	// 3000 each, so under 350 means a skewed stream).
	if len(scheds) != len(SwarmScheds) {
		t.Fatalf("sched values drawn: %v, want all of %v", scheds, SwarmScheds)
	}
	for v, n := range scheds {
		if _, _, err := ParseSched(v); err != nil {
			t.Errorf("drawn sched %q: %v", v, err)
		}
		if n < 350 {
			t.Errorf("sched %q drawn %d of 3000 times, want about 500", v, n)
		}
	}
}

// The sched knob draws from its own stream: switching the mode on or off, or
// the other modes, never changes the other knobs (TestSwarmModesOn), and the
// value it draws does not depend on the other modes or the persistent mix
// redraw.
func TestSwarmSchedIndependent(t *testing.T) {
	only := DefaultSwarmSpace()
	only.Modes = []string{SwarmModeSched}
	all := DefaultSwarmSpace()
	all.Modes = SwarmModes
	for seed := uint64(1); seed <= 3000; seed++ {
		if a, b := SwarmDraw(seed, only).Sched, SwarmDraw(seed, all).Sched; a != b || a == "" {
			t.Fatalf("seed %d: sched %q with the sched mode alone, %q with every mode", seed, a, b)
		}
	}
}

// A drawn mix and latency survive the flag round trip exactly.
func TestSwarmDrawParsesBack(t *testing.T) {
	sp := DefaultSwarmSpace()
	sp.Modes = SwarmModes
	for seed := uint64(1); seed <= 500; seed++ {
		c := SwarmDraw(seed, sp)
		var m FaultMix
		if err := ParseMix(c.Mix.Spec(), &m); err != nil || m != c.Mix {
			t.Fatalf("seed %d: mix %+v -> %q -> %+v (%v)", seed, c.Mix, c.Mix.Spec(), m, err)
		}
		d, err := time.ParseDuration(c.FsyncLat.String())
		if err != nil || d != c.FsyncLat {
			t.Fatalf("seed %d: fsynclat %v does not round-trip", seed, c.FsyncLat)
		}
	}
}

func TestParseSwarmModes(t *testing.T) {
	m, err := ParseSwarmModes("tornprofile, fsyncerr")
	if err != nil || !reflect.DeepEqual(m, []string{"fsyncerr", "tornprofile"}) {
		t.Fatalf("got %v, %v", m, err)
	}
	if _, err := ParseSwarmModes("fsyncerr,bogus"); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

// The swarm draw owns its stream: the key is not one the host's newRand
// calls use (1, 2, 1000+..., 3000+i, childStream >= 1<<20), and swarm.go
// never touches a Sim stream.
func TestSwarmStreamIsOwn(t *testing.T) {
	if swarmStream == 1 || swarmStream == 2 || swarmStream >= 1000 {
		t.Fatalf("swarmStream %d collides with a host stream", swarmStream)
	}
	if swarmSchedStream == swarmStream || swarmSchedStream == schedChaosStream || swarmSchedStream == clockChargeStream || swarmSchedStream == 4 || swarmSchedStream == 5 || swarmSchedStream == 6 || swarmSchedStream == 1 || swarmSchedStream == 2 || swarmSchedStream >= 1000 {
		t.Fatalf("swarmSchedStream %d collides with a stream", swarmSchedStream)
	}
	b, err := os.ReadFile("swarm.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "//") {
			continue
		}
		for _, bad := range []string{"netRng", "schedRng", "newRand(", "Sim"} {
			if strings.Contains(code, bad) {
				t.Errorf("swarm.go code refers to %q: %s", bad, code)
			}
		}
	}
}
