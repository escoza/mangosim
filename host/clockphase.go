package host

import (
	"fmt"
	"math/rand/v2"
)

// ClockPhaseMode selects the realtime clock's start (Config.ClockPhase).
type ClockPhaseMode uint8

const (
	// ClockPhaseNone: the realtime clock starts at epoch (2026-01-01T00:00:00Z)
	// in every run.
	ClockPhaseNone ClockPhaseMode = iota
	// ClockPhaseSeed: the realtime clock starts at epoch plus a phase drawn
	// once per run from PCG stream (Seed, clockPhaseStream), uniform in
	// [0, clockPhaseMaxSec) seconds with a uniform nanosecond part.
	ClockPhaseSeed
)

// clockPhaseMaxSec bounds the drawn whole seconds: 180 days, so the realtime
// clock stays in 2026-01-01..2026-06-30 (no year, leap-day or 32-bit-seconds
// edge).
const clockPhaseMaxSec = 180 * 86400

func (m ClockPhaseMode) String() string {
	switch m {
	case ClockPhaseNone:
		return "none"
	case ClockPhaseSeed:
		return "seed"
	}
	return fmt.Sprintf("ClockPhaseMode(%d)", uint8(m))
}

// ParseClockPhase parses a ClockPhaseMode name ("none", "seed").
func ParseClockPhase(s string) (ClockPhaseMode, error) {
	for m := ClockPhaseNone; m <= ClockPhaseSeed; m++ {
		if s == m.String() {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown clock phase mode %q (none, seed)", s)
}

func (m ClockPhaseMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

func (m *ClockPhaseMode) UnmarshalText(b []byte) error {
	v, err := ParseClockPhase(string(b))
	if err == nil {
		*m = v
	}
	return err
}

// checkClockPhase validates Config.ClockPhase.
func (cfg Config) checkClockPhase() error {
	if cfg.ClockPhase > ClockPhaseSeed {
		return fmt.Errorf("host: Config.ClockPhase %v: want none or seed", cfg.ClockPhase)
	}
	return nil
}

// drawClockPhase draws the realtime phase in ns from its own PCG (seed,
// clockPhaseStream), never a Sim stream, so the draw moves nothing else:
// whole seconds first, then the nanosecond part (R11).
func drawClockPhase(seed uint64) int64 {
	r := rand.New(rand.NewPCG(seed, clockPhaseStream))
	sec := r.Int64N(clockPhaseMaxSec)
	ns := r.Int64N(1e9)
	return sec*1e9 + ns
}

// initClockPhase sets s.clk.realPhase once, before any node runs. Off, it draws
// nothing and realPhase stays 0, so every trace is what it was before the
// knob. A snapshot copy keeps the scalar (*c = *s) and never re-inits.
func (s *Sim) initClockPhase() {
	if s.cfg.ClockPhase == ClockPhaseSeed {
		s.clk.realPhase = drawClockPhase(s.cfg.Seed)
	}
}

// realBase is the realtime clock's value at s.now == 0, before per-node
// offsets: epoch plus the run's phase. Every sim-to-wall conversion uses it
// (clockTimeGet, filestat times, abstimeDeadline); TestEpochOnlyInRealBase
// keeps it the only reader of epoch.
func (s *Sim) realBase() int64 { return epoch + s.clk.realPhase }
