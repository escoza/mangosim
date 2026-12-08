package host

import (
	"fmt"
	"math/rand/v2"
	"time"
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

// ClockPhaseMax is the exclusive upper bound of ClockPhaseSeed's drawn phase: [0, ClockPhaseMax).
const ClockPhaseMax = clockPhaseMaxSec * time.Second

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

// EpochMin and EpochMax bound Config.Epoch (checkEpoch): whole seconds in UTC
// in [EpochMin, EpochMax). The window is conservative on purpose: it keeps
// epoch + phase + clock-skew far from the int64 nanosecond edges (1678, 2262),
// and it is a two-way door (a wider one can follow).
var (
	EpochMin = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	EpochMax = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// DefaultEpoch returns the default realtime clock start when Config.Epoch is
// zero (unset).
func DefaultEpoch() time.Time { return time.Unix(0, epoch).UTC() }

// checkEpoch validates Config.Epoch: the zero value (unset) is always fine;
// else whole seconds, within the window.
func (cfg Config) checkEpoch() error {
	if cfg.Epoch.IsZero() {
		return nil
	}
	if cfg.Epoch.Nanosecond() != 0 {
		return fmt.Errorf("host: Config.Epoch %s: want whole seconds", cfg.Epoch.Format(time.RFC3339Nano))
	}
	if cfg.Epoch.Before(EpochMin) || !cfg.Epoch.Before(EpochMax) {
		return fmt.Errorf("host: Config.Epoch %s: want a time in [%s, %s)", cfg.Epoch.Format(time.RFC3339), EpochMin.Format(time.RFC3339), EpochMax.Format(time.RFC3339))
	}
	return nil
}

// initClockPhase sets s.clk.realEpoch and s.clk.realPhase once, before any
// node runs. Off, it draws nothing and realPhase stays 0, so every trace is
// what it was before the knobs. A snapshot copy keeps both scalars (*c = *s
// plus the clk slice copies) and never re-inits.
func (s *Sim) initClockPhase() {
	s.clk.realEpoch = epoch // time.Time{}.UnixNano() is not 0, so the unset value is mapped here, once
	if !s.cfg.Epoch.IsZero() {
		s.clk.realEpoch = s.cfg.Epoch.UnixNano()
	}
	if s.cfg.ClockPhase == ClockPhaseSeed {
		s.clk.realPhase = drawClockPhase(s.cfg.Seed)
	}
}

// realBase is the realtime clock's value at s.now == 0, before per-node
// offsets: the run's epoch (the constant unless Config.Epoch moves it) plus
// the run's phase. Every sim-to-wall conversion uses it (clockTimeGet,
// filestat times, abstimeDeadline); TestEpochOnlyInRealBase keeps
// initClockPhase and DefaultEpoch the only readers of epoch, and realBase
// the only reader of realEpoch.
func (s *Sim) realBase() int64 { return s.clk.realEpoch + s.clk.realPhase }
