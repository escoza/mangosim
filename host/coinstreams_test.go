package host

import (
	"bytes"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The per-operation network coins draw from streams of their own
// (StreamLayout 3): the TCP drop, loss and reset coins and the UDP loss,
// reorder and dup coins, one stream each (netDropStream to udpDupStream).
// netStream holds the message delays alone, so a coin's probability moves
// no delay and no coin of another stream.

// netCoin is one per-operation network coin: its stream, the Sim field that
// holds the stream, the NetConfig probabilities that draw from it (each draws
// only when above 0), its guest and the trace text of its fault.
type netCoin struct {
	name   string
	stream uint64
	rng    string   // the Sim field of the stream
	knobs  []string // NetConfig fields
	udp    bool     // the UDP probe guest (udpCfg "echo"), else the kv guest
	marker string
}

// netCoins is the full coin list, one entry per coin stream. The UDP loss
// coin has two knobs: DropProb and LossProb are one fault for a datagram (it
// is lost either way, nothing retransmits it), drawn from udpLossStream in
// that order.
var netCoins = []netCoin{
	{"tcp drop", netDropStream, "netDropRng", []string{"DropProb"}, false, "(retransmit after"},
	{"tcp loss", netLossStream, "netLossRng", []string{"LossProb"}, false, " LOST "},
	{"tcp reset", netResetStream, "netResetRng", []string{"ResetProb"}, false, "RESET fault"},
	{"udp loss", udpLossStream, "udpLossRng", []string{"DropProb", "LossProb"}, true, "udp LOST"},
	{"udp reorder", udpReorderStream, "udpReorderRng", []string{"UDPReorderProb"}, true, "udp REORDER"},
	{"udp dup", udpDupStream, "udpDupRng", []string{"UDPDupProb"}, true, "udp DUP"},
}

// coinKnob is the NetConfig probability field name of n.
func coinKnob(n *NetConfig, name string) reflect.Value {
	f := reflect.ValueOf(n).Elem().FieldByName(name)
	if !f.IsValid() || f.Kind() != reflect.Float64 {
		panic("NetConfig has no float64 field " + name)
	}
	return f
}

// coinCase is one row of TestCoinOffKeepsDelays: one knob of one coin.
type coinCase struct {
	name string
	coin netCoin
	knob string
}

// coinCases are the rows, one per knob of every coin of netCoins. Both runs
// of a row keep every knob of the other coins of its guest on (0.01 on the
// kv guest, 0.05 on the UDP guest) and every knob of its own coin off; the on
// run sets the row's knob (0.03, 0.15). The coin's other knobs stay off
// because they draw from the same stream, so the one would move the other's
// draws.
func coinCases() []coinCase {
	var cs []coinCase
	for _, c := range netCoins {
		for _, k := range c.knobs {
			name := c.name
			if len(c.knobs) > 1 {
				name += " " + k
			}
			cs = append(cs, coinCase{name, c, k})
		}
	}
	return cs
}

// cfg is the config of one coinCase run for seed.
func (cc coinCase) cfg(seed uint64, on bool) Config {
	var c Config
	base, hi := 0.01, 0.03
	if cc.coin.udp {
		c = udpCfg(seed, "echo")
		base, hi = 0.05, 0.15
	} else {
		c = cfg(seed, false, false)
		c.StopAt = 3 * time.Second
	}
	for _, o := range netCoins {
		if o.udp == cc.coin.udp {
			for _, k := range o.knobs {
				coinKnob(&c.Net, k).SetFloat(base)
			}
		}
	}
	for _, k := range cc.coin.knobs {
		coinKnob(&c.Net, k).SetFloat(0)
	}
	if on {
		coinKnob(&c.Net, cc.knob).SetFloat(hi)
	}
	return c
}

// coinDrawRE is a guarded coin draw: "<p> > 0 && s.<rng>.Float64() < <p>",
// with <p> a NetConfig field read as c.<P> or s.cfg.Net.<P>.
var coinDrawRE = regexp.MustCompile(`(?:c|s\.cfg\.Net)\.(\w+) > 0 && s\.(\w+)\.Float64\(\) < (?:c|s\.cfg\.Net)\.(\w+)`)

// TestNetCoinsComplete: netCoins is the whole list. Its streams are the
// coin streams netDropStream to udpDupStream, one each; every NetConfig
// probability but SlowProb (a delay: the slow coin draws from netRng) is a
// knob of a coin; and every Float64 draw in tcp.go and udp.go is a guarded
// draw of a listed (stream field, knob) pair of its guest, or the slow coin
// on netRng. A coin draw on another stream, without its guard, or not in the
// list fails.
func TestNetCoinsComplete(t *testing.T) {
	var streams []uint64
	for _, c := range netCoins {
		streams = append(streams, c.stream)
	}
	for id := uint64(netDropStream); id <= udpDupStream; id++ {
		if n := slices.Index(streams, id); n < 0 || slices.Index(streams[n+1:], id) >= 0 {
			t.Errorf("stream %d: %d coins, want 1", id, len(slices.DeleteFunc(slices.Clone(streams), func(s uint64) bool { return s != id })))
		}
	}
	if len(streams) != udpDupStream-netDropStream+1 {
		t.Errorf("%d coins, want %d", len(streams), udpDupStream-netDropStream+1)
	}
	nt := reflect.TypeFor[NetConfig]()
	for i := 0; i < nt.NumField(); i++ {
		f := nt.Field(i)
		if !strings.HasSuffix(f.Name, "Prob") || f.Name == "SlowProb" {
			continue
		}
		if !slices.ContainsFunc(netCoins, func(c netCoin) bool { return slices.Contains(c.knobs, f.Name) }) {
			t.Errorf("NetConfig.%s is a probability of no coin of netCoins", f.Name)
		}
	}
	for _, src := range []struct {
		file string
		udp  bool
	}{{"tcp.go", false}, {"udp.go", true}} {
		b, err := os.ReadFile(src.file)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"netRng SlowProb"}
		for _, c := range netCoins {
			if c.udp == src.udp {
				for _, k := range c.knobs {
					want = append(want, c.rng+" "+k)
				}
			}
		}
		var got []string
		for _, m := range coinDrawRE.FindAllStringSubmatch(string(b), -1) {
			if m[1] != m[3] {
				t.Errorf("%s: %q guards %s and compares %s", src.file, m[0], m[1], m[3])
			}
			got = append(got, m[2]+" "+m[3])
		}
		if n := bytes.Count(b, []byte(".Float64()")); n != len(got) {
			t.Errorf("%s: %d Float64 draws, %d of them guarded coin draws", src.file, n, len(got))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: coin draws %q, want %q", src.file, got, want)
		}
	}
}

// run runs c on cc's guest.
func (cc coinCase) run(t *testing.T, c Config) []byte {
	t.Helper()
	if cc.coin.udp {
		return runUDP(t, c).Trace
	}
	return run(t, c).Trace
}

// firstLineWith is the time (ns) of the first line of tr holding s, and
// false when none does.
func firstLineWith(tr []byte, s string) (int64, bool) {
	for _, l := range strings.Split(string(tr), "\n") {
		if strings.Contains(l, s) {
			return traceTime(l)
		}
	}
	return 0, false
}

// TestCoinOffKeepsDelays is the oracle of StreamLayout 3, three ways:
//   - latencyOp, the TCP delay and drop draw, leaves netRng and every other
//     coin's stream where it found them whatever DropProb is, and moves the
//     drop stream only when DropProb is above 0 (positive control);
//   - every row of the layout golden with every coin probability 0 is its
//     layout 2 trace byte for byte (the hashes in testdata/streamlayout/2.txt);
//   - end to end, for each knob of each of the six coins (coinCases, from
//     netCoins) and seeds 1 to 5: the run with
//     the coin on equals the run with it off up to the coin's first fault
//     line, and the whole trace when the coin never fires. Each coin needs a
//     seed whose prefix before its first fault holds a delivery (positive
//     control: the prefix compares message delays).
func TestCoinOffKeepsDelays(t *testing.T) {
	t.Run("latencyOp", func(t *testing.T) {
		state := func(drop float64) (net, dropS, others string) {
			c := Config{RunSpec: RunSpec{Seed: 3, Net: DefaultNet()}}
			c.Net.DropProb = drop
			s := planStreamsSim(c)
			for i := 0; i < 200; i++ {
				s.latencyOp(0, 1, "seg", -1)
			}
			others = rngState(s, s.netLossRng) + rngState(s, s.netResetRng) + rngState(s, s.udpLossRng) + rngState(s, s.udpReorderRng) + rngState(s, s.udpDupRng)
			return rngState(s, s.netRng), rngState(s, s.netDropRng), others
		}
		n0, d0, o0 := state(0)
		n5, d5, o5 := state(0.5)
		if n0 != n5 {
			t.Error("netRng differs after 200 latencyOp calls at DropProb 0 and 0.5")
		}
		if o0 != o5 {
			t.Error("another coin's stream differs after 200 latencyOp calls at DropProb 0 and 0.5")
		}
		fresh := planStreamsSim(Config{RunSpec: RunSpec{Seed: 3, Net: DefaultNet()}})
		if d0 != rngState(fresh, fresh.netDropRng) {
			t.Error("DropProb 0 moved the drop stream: a coin at probability 0 draws nothing")
		}
		if d5 == d0 {
			t.Error("DropProb 0.5 left the drop stream unmoved (positive control)")
		}
	})
	t.Run("layout 2 rows with every coin off", func(t *testing.T) {
		layoutOracle(t, 2, coinsOff)
	})
	for _, cc := range coinCases() {
		t.Run(cc.name, func(t *testing.T) {
			controls := 0
			for seed := uint64(1); seed <= 5; seed++ {
				on, off := cc.run(t, cc.cfg(seed, true)), cc.run(t, cc.cfg(seed, false))
				if strings.Contains(string(off), cc.coin.marker) {
					t.Fatalf("seed %d: the coin-off run has a %q line", seed, cc.coin.marker)
				}
				at, fired := firstLineWith(on, cc.coin.marker)
				if !fired {
					if !bytes.Equal(on, off) {
						t.Errorf("seed %d: the coin never fired, yet the traces differ", seed)
					}
					continue
				}
				pa, pb := tracePrefix(on, at), tracePrefix(off, at)
				if strings.Join(pa, "\n") != strings.Join(pb, "\n") {
					i := 0
					for i < len(pa) && i < len(pb) && pa[i] == pb[i] {
						i++
					}
					if i < len(pa) && i < len(pb) {
						t.Errorf("seed %d: line %d before the first %q (%v) differs:\n  on:  %s\n  off: %s", seed, i, cc.coin.marker, time.Duration(at), pa[i], pb[i])
					} else {
						t.Errorf("seed %d: %d and %d lines before the first %q", seed, len(pa), len(pb), cc.coin.marker)
					}
					continue
				}
				if strings.Contains(strings.Join(pa, "\n"), " deliver ") {
					controls++
				}
			}
			if controls == 0 {
				t.Errorf("no seed of 1-5 has a delivery before the coin's first fault (positive control)")
			}
			t.Logf("%s: %d control seeds", cc.name, controls)
		})
	}
}

// setCoinRngs gives a hand-built Sim the six coin streams Run gives it, keyed
// by seed, beside the netRng the caller set.
func setCoinRngs(s *Sim, seed uint64) {
	s.netDropRng, s.netLossRng, s.netResetRng = s.newRand(seed, netDropStream), s.newRand(seed, netLossStream), s.newRand(seed, netResetStream)
	s.udpLossRng, s.udpReorderRng, s.udpDupRng = s.newRand(seed, udpLossStream), s.newRand(seed, udpReorderStream), s.newRand(seed, udpDupStream)
}
