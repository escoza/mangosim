package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// streamLayoutRow is one run of the stream-layout golden: a small kv guest
// run that draws from some of the streams.
type streamLayoutRow struct {
	name string // "<class>/<what> s<seed>"
	cfg  Config // the run
	udp  bool   // the UDP probe guest (udpCfg) instead of the kv guest
}

// streamLayoutRows are the runs testdata/streamlayout/<N>.txt pins: with no
// plan draw (each TCP coin at its default, off, or on), with the kv
// harness's random partitions and kills, with a timed plan, and (from
// layout 3) the UDP probe with its three coins on.
func streamLayoutRows() []streamLayoutRow {
	base := func(seed uint64) Config {
		c := cfg(seed, false, false)
		c.StopAt = 4 * time.Second
		return c
	}
	var rows []streamLayoutRow
	add := func(name string, seed uint64, edit func(*Config)) {
		c := base(seed)
		edit(&c)
		rows = append(rows, streamLayoutRow{fmt.Sprintf("%s s%d", name, seed), c, false})
	}
	for seed := uint64(1); seed <= 3; seed++ {
		add("noplan/default", seed, func(*Config) {})
		add("noplan/drop0", seed, func(c *Config) { c.Net.DropProb = 0 })
		add("noplan/loss", seed, func(c *Config) { c.Net.LossProb = 0.05 })
		add("noplan/reset", seed, func(c *Config) { c.Net.ResetProb = 0.02 })
		add("legacy/parts+kills", seed, func(c *Config) { c.Net.RandPartitions, c.RandKills = 1, 1 })
		add("plan/faults4", seed, func(c *Config) {
			c.RandFaults, c.FaultMix = 4, FaultMix{Partition: 1, Kill: 1, Pause: 1}
			c.FaultFrom, c.FaultTo = 400*time.Millisecond, 2*time.Second
		})
		add("plan/faults4-drop0", seed, func(c *Config) {
			c.RandFaults, c.FaultMix = 4, FaultMix{Partition: 1, Kill: 1, Pause: 1}
			c.FaultFrom, c.FaultTo = 400*time.Millisecond, 2*time.Second
			c.Net.DropProb = 0
		})
	}
	for seed := uint64(1); seed <= 3; seed++ {
		c := udpCfg(seed, "echo")
		c.Net.DropProb, c.Net.UDPReorderProb, c.Net.UDPDupProb = 0.1, 0.2, 0.2
		rows = append(rows, streamLayoutRow{fmt.Sprintf("udp/coins s%d", seed), c, true})
	}
	return rows
}

// coinsOff reports whether c draws no per-operation network coin: every
// knob of every coin of netCoins is 0.
func coinsOff(c Config) bool {
	for _, k := range netCoins {
		for _, kn := range k.knobs {
			if coinKnob(&c.Net, kn).Float() != 0 {
				return false
			}
		}
	}
	return true
}

// noPlanDraw reports whether c draws no fault plan: no timed faults and
// none of the kv harness's random partitions or kills.
func noPlanDraw(c Config) bool {
	return c.RandFaults == 0 && c.Net.RandPartitions == 0 && c.RandKills == 0 && c.Plan == nil
}

// streamLayoutFile is the golden of layout n.
func streamLayoutFile(n int) string {
	return filepath.Join("testdata", "streamlayout", fmt.Sprintf("%d.txt", n))
}

// layoutRowHash runs r on its guest and returns its trace hash.
func layoutRowHash(t *testing.T, r streamLayoutRow) string {
	t.Helper()
	if r.udp {
		return runUDP(t, r.cfg).TraceHash
	}
	return run(t, r.cfg).TraceHash
}

// streamLayoutHashes runs every row and returns "name hash" lines.
func streamLayoutHashes(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, r := range streamLayoutRows() {
		fmt.Fprintf(&b, "%s %s\n", r.name, layoutRowHash(t, r))
	}
	return b.String()
}

// layoutOracle runs the rows whose config keep accepts and compares each
// one's hash with its line in layout n's file: the draws keep selects are
// the same at layout n and at this host's. Every kept row must have a line
// there, and at least one row must be kept (positive control).
func layoutOracle(t *testing.T, n int, keep func(Config) bool) {
	t.Helper()
	b, err := os.ReadFile(streamLayoutFile(n))
	if err != nil {
		t.Fatal(err)
	}
	old := map[string]string{}
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		i := strings.LastIndexByte(l, ' ')
		if i < 0 {
			t.Fatalf("layout %d file: malformed line %q", n, l)
		}
		old[l[:i]] = l[i+1:]
	}
	kept := 0
	for _, r := range streamLayoutRows() {
		if !keep(r.cfg) {
			continue
		}
		kept++
		want, ok := old[r.name]
		if !ok {
			t.Errorf("row %s: no line in layout %d's file", r.name, n)
			continue
		}
		if got := layoutRowHash(t, r); got != want {
			t.Errorf("row %s moved from its layout %d trace: hash %s, want %s", r.name, n, got, want)
		}
	}
	if kept == 0 {
		t.Fatalf("no row kept for layout %d (positive control)", n)
	}
}

// TestStreamLayoutGolden pins the trace hashes of the rows above for this
// host's StreamLayout (R28): a change that moves a draw from one stream to
// another changes some row, and must bump StreamLayout and add the next
// file. MANGOSIM_UPDATE_STREAMLAYOUT=1 writes the file of the current
// layout, and refuses to overwrite one that exists: an existing layout's
// hashes are history, recorded by the tree that drew with it.
func TestStreamLayoutGolden(t *testing.T) {
	got := streamLayoutHashes(t)
	p := streamLayoutFile(StreamLayout)
	want, err := os.ReadFile(p)
	if os.Getenv("MANGOSIM_UPDATE_STREAMLAYOUT") == "1" {
		if err == nil {
			t.Fatalf("%s exists: a layout's file is never rewritten; a moved draw bumps StreamLayout and adds a new file", p)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err != nil {
		t.Fatalf("%v: StreamLayout %d has no golden; record it with MANGOSIM_UPDATE_STREAMLAYOUT=1", err, StreamLayout)
	}
	if got != string(want) {
		t.Errorf("stream layout %d moved: a draw changed stream without a StreamLayout bump. Bump StreamLayout and add a new file (%s holds layout %d's hashes)\ngot\n%swant\n%s",
			StreamLayout, p, StreamLayout, got, want)
	}
}

// TestNoPlanDrawKeepsLayout1 is the oracle of StreamLayout 2, kept at
// layout 3: a run that draws no fault plan (no RandFaults, RandPartitions or
// RandKills) and no network coin (every coin probability 0) draws its
// message delays from netStream from the first value, as layout 1 did, so
// its trace equals the layout 1 trace byte for byte. A run with a coin on
// moved at layout 3 by design (TestCoinOffKeepsDelays).
func TestNoPlanDrawKeepsLayout1(t *testing.T) {
	layoutOracle(t, 1, func(c Config) bool { return noPlanDraw(c) && coinsOff(c) })
}
