package host

import "fmt"

// checkClockCharge validates Config.ClockCharge.
func (cfg Config) checkClockCharge() error {
	if cfg.ClockCharge < 0 {
		return fmt.Errorf("host: Config.ClockCharge %v: want >= 0", cfg.ClockCharge)
	}
	return nil
}

// initClockCharge registers stream (Seed, clockChargeStream) when the charge
// is on. When it is off no stream exists, so s.pcg, the snapshot copies and
// applyBranch are exactly what they were before the knob.
func (s *Sim) initClockCharge() {
	if s.cfg.ClockCharge > 0 {
		s.clk.clockRng = s.newRand(s.cfg.Seed, clockChargeStream)
	}
}

// abstimeDeadline turns an absolute poll_oneoff timeout on clock id (0 =
// realtime) into a sim-clock deadline: it inverts clockTimeGet, so it removes
// the node's offsets and its compute skew.
func (s *Sim) abstimeDeadline(node int, id uint32, timeout int64) int64 {
	if id == 0 {
		return timeout - s.realBase() - s.clk.realOff[node] - s.clk.compSkew[node]
	}
	return timeout - monoBase - s.clk.monoOff[node] - s.clk.compSkew[node]
}
