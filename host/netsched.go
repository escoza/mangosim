package host

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/trace"
)

// Message-order search (Config.NetSched, SPEC-netsched.md): a heuristic,
// PCTCP-style schedule over the order in which TCP segments of different
// node pairs arrive. Each directed node pair (a chain) gets one priority, its
// segments a fixed latency from it, and d-1 change points at random virtual
// times demote the chain sending then to the slowest latency. Off (the
// default), nothing here runs: no stream, no draw, no trace line.

// NetSchedMaxDepth is the largest depth d of "pctcp:<d>" (d-1 change points).
const NetSchedMaxDepth = 8

// netSchedMode is a parsed Config.NetSched.
type netSchedMode uint8

const (
	netSchedOff   netSchedMode = iota // "": the uniform latency draw alone
	netSchedPCTCP                     // "pctcp:<d>": per-chain priorities
)

// netSchedDemoted is a demoted chain's priority: the largest float64 below 1,
// so its latency is MaxLat-1 ns, the slowest the uniform draw gives.
const netSchedDemoted = 1 - 0x1p-52

// ParseNetSched parses a message-order mode: "" (off, the default) or
// "pctcp:<d>" with 1 <= d <= NetSchedMaxDepth, written canonically, so
// "pctcp:02" is refused and a mode has one spelling. It returns the mode and
// the depth (0 when off).
func ParseNetSched(v string) (mode netSchedMode, d uint32, err error) {
	if v == "" {
		return netSchedOff, 0, nil
	}
	if s, ok := strings.CutPrefix(v, "pctcp:"); ok {
		n, err := strconv.ParseUint(s, 10, 32)
		if err == nil && n >= 1 && n <= NetSchedMaxDepth && strconv.FormatUint(n, 10) == s {
			return netSchedPCTCP, uint32(n), nil
		}
	}
	return 0, 0, fmt.Errorf("netsched %q: want pctcp:<d> with 1 <= d <= %d", v, NetSchedMaxDepth)
}

// checkNetSched validates Config.NetSched (R22): its spelling, a stop time
// to draw the change points in, and no branch re-seed (a fork would share
// the chain table and the change points, which are drawn once at the start).
func (cfg Config) checkNetSched() error {
	mode, _, err := ParseNetSched(cfg.NetSched)
	if err != nil {
		return fmt.Errorf("host: Config.NetSched: %w", err)
	}
	if mode == netSchedOff {
		return nil
	}
	if cfg.StopAt <= 0 {
		return fmt.Errorf("host: Config.NetSched %q needs a stop time (Config.StopAt) to draw its change points in", cfg.NetSched)
	}
	if cfg.Branch != nil {
		return errors.New("host: Config.NetSched does not combine with a branch re-seed (-branch)")
	}
	return nil
}

// netSched is the state of an on Config.NetSched; Sim.netSched is nil when
// it is off.
type netSched struct {
	rng     *rand.Rand         // PCG (Config.Seed, pctcpStream): the change times, then chain priorities in first-send order
	changes []int64            // change times, virtual ns in [0, StopAt), ascending; len d-1 (empty at d=1)
	next    int                // index into changes of the next unfired one; len(changes) once all fired
	seg     int64              // data segments sent so far (count); SYN and FIN not counted
	chain   map[[2]int]float64 // priority in [0,1) of chain (from, to) by node id; absent until its first segment; netSchedDemoted once demoted
}

// initNetSched builds Sim.netSched when Config.NetSched is on (checked by
// checkNetSched). Off, it registers no stream, so s.pcg and every draw are
// exactly what they were before the knob.
func (s *Sim) initNetSched() {
	mode, d, err := ParseNetSched(s.cfg.NetSched)
	if err != nil {
		panic(err) // Run refuses a bad Config.NetSched before any side effect
	}
	if mode == netSchedOff {
		return
	}
	s.netSched = newNetSched(s.newRand(s.cfg.Seed, pctcpStream), d, int64(s.cfg.StopAt))
}

// newNetSched draws the d-1 change times uniform in [0, stopNs) from rng,
// before any chain priority. stopNs must be > 0 (checkNetSched).
func newNetSched(rng *rand.Rand, d uint32, stopNs int64) *netSched {
	ns := &netSched{rng: rng, chain: map[[2]int]float64{}}
	for range d - 1 {
		ns.changes = append(ns.changes, rng.Int64N(stopNs))
	}
	slices.Sort(ns.changes)
	return ns
}

// latency is the latency in virtual ns, before the slow and drop additions,
// of a segment on chain from->to sent at s.now: MinLat + floor(W*p) with
// W = MaxLat-MinLat and p the chain's priority, drawn on its first segment.
// A data segment (data) is counted, and each change time at or before s.now
// not yet fired demotes this chain and writes a "pctcp change" trace line;
// SYN and FIN (!data) take the chain's latency and change nothing else.
func (ns *netSched) latency(s *Sim, from, to int, data bool) int64 {
	c := s.cfg.Net
	k := [2]int{from, to}
	p, ok := ns.chain[k]
	if !ok {
		p = ns.rng.Float64()
		ns.chain[k] = p
	}
	if data {
		ns.seg++
		for ns.next < len(ns.changes) && ns.changes[ns.next] <= s.now {
			ns.next++
			s.tracef("net", trace.FmtPctcpDemote, ns.next, ns.seg, time.Duration(ns.changes[ns.next-1]), from, to)
			p = netSchedDemoted
			ns.chain[k] = p
		}
	}
	lat := int64(c.MinLat)
	if w := int64(c.MaxLat - c.MinLat); w > 0 {
		lat += min(int64(float64(w)*p), w-1) // p < 1, so the min only guards rounding
	}
	return lat
}
