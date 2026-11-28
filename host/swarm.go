package host

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Q6, swarm configuration: per seed, draw the fault rates, mix weights,
// fault count, cluster shape and workload size instead of one fixed default
// (swarm testing; FoundationDB and TigerBeetle draw their fault parameters
// per run); see the plan document, section 1.1.
//
// The draw is a pure function of (seed, space). It uses its own PCG keyed
// (seed, swarmStream) and touches no Sim stream, so it cannot shift any
// existing draw, and it is made before a Config exists (the target applies
// the SwarmChoice to its options, then builds the Config as for a
// hand-typed run). The applied options are written to Header.Args and
// Plan.Args as explicit flags, so replay and shrink need no swarm support.
// Nothing here runs unless the caller asks for it, so every stored seed's
// trace is unchanged.

// The draw's streams are swarmStream and swarmSchedStream (streams.go). The
// sched knob has its own stream, not a slot in the main one, so that its one
// draw is made whether or not the mode is on and no other knob moves when the
// mode is switched or the sched space is re-tuned (the main stream's mix redraw
// is variable-length, so a draw after the mix would shift with persistent, and
// one before it would shift every golden line). Do not change either value:
// that changes every swarm draw.

// SwarmScheds are the run-queue orders the sched mode draws among, in draw
// order (host.ParseSched spellings): changing the list or its order changes
// every sched-mode seed.
var SwarmScheds = []string{SchedFIFO, SchedRandom, "pct:1", "pct:2", "pct:4", "pct:8"}

// Swarm mode names (SwarmSpace.Modes, raftsim -swarm-modes). Without them
// the modes stay at the option's value.
const (
	SwarmModeFsyncErr    = "fsyncerr"    // D6: the failed-fsync model
	SwarmModeTornProfile = "tornprofile" // D7: the torn-crash rule
	SwarmModePersistent  = "persistent"  // D8: diskfull, badrange, fsro, fsshutdown in the mix
	SwarmModeSched       = "sched"       // run-queue order (SwarmScheds); a guest without the sched set ignores it
	// D10 (close-linux) is not in the space: disk.Mode has no such field on
	// this tree. Add the mode when the field lands.
)

// SwarmModes lists the mode names ParseSwarmModes accepts.
var SwarmModes = []string{SwarmModeFsyncErr, SwarmModeTornProfile, SwarmModePersistent, SwarmModeSched}

// ParseSwarmModes parses a comma-separated -swarm-modes value into a sorted
// list.
func ParseSwarmModes(s string) ([]string, error) {
	var out []string
	for _, m := range strings.Split(s, ",") {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		ok := false
		for _, k := range SwarmModes {
			ok = ok || k == m
		}
		if !ok {
			return nil, fmt.Errorf("unknown swarm mode %q (want %s)", m, strings.Join(SwarmModes, ", "))
		}
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

// SwarmSpace is the space SwarmDraw draws from. Every number is a field so
// the space can be re-tuned in one place. All of them are integers: the draw
// uses no floating point (see SwarmDraw).
type SwarmSpace struct {
	// Modes are the opt-in modes to draw (SwarmMode* names); the rest
	// stay at the target's option.
	Modes []string
	// RateActivePerMille is the chance, in 1/1000, that each rate knob
	// (EIO, ENOSPC, LostFsync, Drop, FsyncLat) is on in a run. When on, a
	// rate is log-uniform over [10^RateMinExp, 10^RateMaxExp): 100 steps
	// per decade, each a 3-digit mantissa from swarmMantissa, so the value
	// is a decimal literal like 1.62e-3. FsyncLat is uniform in
	// (0, FsyncLatMax] microseconds.
	RateActivePerMille int
	RateMinExp         int           // min decimal exponent of the rate grid (rates >= 10^this)
	RateMaxExp         int           // max decimal exponent of the rate grid, exclusive (rates < 10^this)
	FsyncLatMax        time.Duration // fsync latency cap; the draw is uniform in (0, this] in whole microseconds
	// MixMax is the largest weight of a mix kind (uniform 0..MixMax);
	// FaultsMax the largest fault count (uniform 0..FaultsMax).
	MixMax, FaultsMax int
	// Servers5PerMille is the chance, in 1/1000, of a 5-server cluster (else 3).
	Servers5PerMille int
	// Clients is uniform in [ClientsMin, ClientsMax].
	ClientsMin, ClientsMax int
}

// DefaultSwarmSpace is the space of the plan: rates active with p=0.25,
// log-uniform in [1e-4, 1e-2); faults 0-12; 3 servers (0.7) or 5; 1-5
// clients.
func DefaultSwarmSpace() SwarmSpace {
	return SwarmSpace{
		RateActivePerMille: 250, RateMinExp: -4, RateMaxExp: -2, FsyncLatMax: 20 * time.Millisecond,
		MixMax: 4, FaultsMax: 12, Servers5PerMille: 300, ClientsMin: 1, ClientsMax: 5,
	}
}

// swarmMantissa[j] is round(100 * 10^(j/100)), j = 0..99: the 3-digit
// mantissas of a log-uniform grid with 100 steps per decade. It is a
// literal table (generated once with math.Pow, checked against it in
// TestSwarmMantissaTable) so the draw itself never calls math.Exp/math.Log,
// whose results are assembly on some platforms and pure Go on others.
var swarmMantissa = [100]int{
	100, 102, 105, 107, 110, 112, 115, 117, 120, 123,
	126, 129, 132, 135, 138, 141, 145, 148, 151, 155,
	158, 162, 166, 170, 174, 178, 182, 186, 191, 195,
	200, 204, 209, 214, 219, 224, 229, 234, 240, 245,
	251, 257, 263, 269, 275, 282, 288, 295, 302, 309,
	316, 324, 331, 339, 347, 355, 363, 372, 380, 389,
	398, 407, 417, 427, 437, 447, 457, 468, 479, 490,
	501, 513, 525, 537, 550, 562, 575, 589, 603, 617,
	631, 646, 661, 676, 692, 708, 724, 741, 759, 776,
	794, 813, 832, 851, 871, 891, 912, 933, 955, 977,
}

// swarmRate is step i (0 <= i < 100*(maxExp-minExp)) of the log-uniform grid
// starting at 10^minExp, as a float64. It is built from a decimal literal,
// "<mantissa>e<exp>", which strconv.ParseFloat rounds correctly on every
// platform (the only float operation in the draw, and an exact one).
func swarmRate(minExp, i int) float64 {
	m := swarmMantissa[i%100]
	exp := minExp + i/100 - 2 // the mantissa has two digits after its point
	v, err := strconv.ParseFloat(strconv.Itoa(m)+"e"+strconv.Itoa(exp), 64)
	if err != nil {
		panic(err) // unreachable: a well-formed literal
	}
	return v
}

func (sp SwarmSpace) has(mode string) bool {
	for _, m := range sp.Modes {
		if m == mode {
			return true
		}
	}
	return false
}

// SwarmChoice is one seed's drawn configuration. A rate or latency of 0 means
// "not drawn": the target keeps its own value. Modes records which modes were
// enabled, so a target knows whether to overwrite FsyncErr/TornProfile.
type SwarmChoice struct {
	Modes       []string             `json:"modes,omitempty"`       // modes the space enabled (SwarmMode*), sorted; nil = none
	EIO         float64              `json:"eio,omitempty"`         // drawn disk EIO rate; 0 = not drawn
	ENOSPC      float64              `json:"enospc,omitempty"`      // drawn disk ENOSPC rate; 0 = not drawn
	LostFsync   float64              `json:"lostfsync,omitempty"`   // drawn lost-fsync rate; 0 = not drawn
	Drop        float64              `json:"drop,omitempty"`        // drawn net drop rate; 0 = not drawn
	FsyncLat    time.Duration        `json:"fsynclat,omitempty"`    // drawn fsync latency; 0 = not drawn
	FsyncErr    disk.FsyncErrMode    `json:"fsyncerr,omitempty"`    // drawn failed-fsync model; applied only with the fsyncerr mode on
	TornProfile disk.TornProfileMode `json:"tornprofile,omitempty"` // drawn torn-crash profile; zero = posix (off), applied only with the mode on
	Sched       string               `json:"sched,omitempty"`       // a SwarmScheds entry, set only with the sched mode
	Faults      int                  `json:"faults"`                // drawn fault count (uniform 0..the space's FaultsMax)
	Servers     int                  `json:"servers"`               // drawn cluster size: 3, or 5 on the space's 5-server coin
	Clients     int                  `json:"clients"`               // drawn client count, uniform in [ClientsMin, ClientsMax]
	Mix         FaultMix             `json:"mix"`                   // drawn fault kind weights; DefaultMix when the draw came up all-zero
}

// Has reports whether mode was enabled in the space that drew c.
func (c SwarmChoice) Has(mode string) bool {
	for _, m := range c.Modes {
		if m == mode {
			return true
		}
	}
	return false
}

// SwarmDraw draws seed's configuration from sp. It is a pure function: the
// same (seed, sp) gives the same choice on every machine, it consumes no
// Sim stream, and every knob makes the same number of draws whether or not
// it ends up active, so changing one knob's space never shifts another's.
//
// It is integer arithmetic throughout (PCG output, IntN, table lookups, and a
// decimal literal parsed by strconv.ParseFloat, which is correctly rounded),
// so the choice is identical by construction on every GOOS/GOARCH. The
// seed-to-config replay claim depends on that: do not introduce math.Exp,
// math.Log, float comparisons or float scaling here (TestSwarmDrawGolden and
// TestSwarmDrawNoFloatMath pin it).
func SwarmDraw(seed uint64, sp SwarmSpace) SwarmChoice {
	r := rand.New(rand.NewPCG(seed, swarmStream))
	c := SwarmChoice{Modes: append([]string(nil), sp.Modes...)}
	sort.Strings(c.Modes)
	if len(c.Modes) == 0 {
		c.Modes = nil
	}
	// rate draws an activation coin and a log-uniform step (both always).
	steps := 100 * (sp.RateMaxExp - sp.RateMinExp)
	rate := func() float64 {
		on, i := r.IntN(1000) < sp.RateActivePerMille, r.IntN(steps)
		if !on {
			return 0
		}
		return swarmRate(sp.RateMinExp, i)
	}
	c.EIO, c.ENOSPC, c.LostFsync, c.Drop = rate(), rate(), rate(), rate()
	if on, us := r.IntN(1000) < sp.RateActivePerMille, r.IntN(int(sp.FsyncLatMax/time.Microsecond)); on {
		c.FsyncLat = time.Duration(1+us) * time.Microsecond // (0, FsyncLatMax]
	}
	c.Faults = r.IntN(sp.FaultsMax + 1)
	c.Servers = 3
	if r.IntN(1000) < sp.Servers5PerMille {
		c.Servers = 5
	}
	c.Clients = sp.ClientsMin + r.IntN(sp.ClientsMax-sp.ClientsMin+1)
	fe, tp := r.IntN(100), r.IntN(100)
	if sp.has(SwarmModeFsyncErr) {
		// The former 20% btrfs slice is linux: btrfs is an alias of it
		// since the research notes. The draw stays,
		// so the draws after it do not move.
		if fe < 50 {
			c.FsyncErr = disk.FsyncErrPosix
		} else {
			c.FsyncErr = disk.FsyncErrLinux
		}
	}
	if sp.has(SwarmModeTornProfile) {
		// "off" and "posix" are the same rule (the zero value), so they
		// share one 60% slice.
		switch {
		case tp < 60:
			c.TornProfile = disk.TornPosix
		case tp < 90:
			c.TornProfile = disk.TornOrdered
		default:
			c.TornProfile = disk.TornWriteback
		}
	}
	// The sched knob draws from its own stream (swarmSchedStream), always
	// one IntN, so it makes the same draw whether or not it is on.
	sr := rand.New(rand.NewPCG(seed, swarmSchedStream))
	if si := sr.IntN(len(SwarmScheds)); sp.has(SwarmModeSched) {
		c.Sched = SwarmScheds[si]
	}
	// Mix last: its redraw on an all-zero mix is the only variable-length
	// draw. The persistent kinds are always drawn and masked off unless
	// their mode is on.
	for try := 0; try < 2; try++ {
		w := func() int { return r.IntN(sp.MixMax + 1) }
		m := FaultMix{Partition: w(), OneWay: w(), IsolateLeader: w(), Kill: w(), PowerLoss: w(),
			PowerLossAll: w(), Pause: w(), ClockStep: w(), SlowDisk: w()}
		p := func() int {
			on, u := r.IntN(100) < 25, r.IntN(sp.MixMax)+1
			if on && sp.has(SwarmModePersistent) {
				return u
			}
			return 0
		}
		m.DiskFull, m.BadRange, m.FSReadonly, m.FSShutdown = p(), p(), p(), p()
		c.Mix = m
		if m.total() > 0 {
			return c
		}
	}
	c.Mix = DefaultMix
	return c
}

// Spec is m as a -mix flag value that ParseMix reads back to m. The
// non-disk kinds a swarm draws are always listed (so a zero weight is
// explicit); the persistent disk kinds and the rows flagged quiet only when
// set. The names and their order are faultKinds' (the table is the list).
func (m FaultMix) Spec() string {
	var b strings.Builder
	for _, fk := range faultKinds {
		w := *fk.weight(&m)
		if (fk.disk || fk.quiet) && w <= 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%s=%d", fk.mix, w)
	}
	return b.String()
}
