package host

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// netSchedDefaultGolden holds the trace hashes of the runs
// TestNetSchedDefaultUnchanged pins, recorded on the base SHA before
// Config.NetSched existed (the header line names it).
const netSchedDefaultGolden = "testdata/netsched-default-hashes.txt"

// netSchedCase is one default-path run family TestNetSchedDefaultUnchanged pins.
type netSchedCase struct {
	name string                   // golden line prefix
	wasm []byte                   // guest module
	cfg  func(seed uint64) Config // the run of one seed, NetSched unset
}

// netSchedDefaultCases: the simnet kv guest with random partitions and kills,
// and the netrealism kill, power and unread scenarios, which send SYN, FIN and
// RST.
func netSchedDefaultCases(t *testing.T) []netSchedCase {
	k := []Kill{{Node: 0, At: time.Second}}
	nr := netrealismWasm(t)
	return []netSchedCase{
		{"kv", guestWasm, func(seed uint64) Config { return cfg(seed, false, true) }},
		{"kill", nr, func(seed uint64) Config { return nrCfg(seed, "kill", DefaultNet(), k...) }},
		{"power", nr, func(seed uint64) Config {
			return nrCfg(seed, "kill", DefaultNet(), Kill{Node: 0, At: time.Second, PowerLoss: true})
		}},
		{"unread", nr, func(seed uint64) Config { return nrCfg(seed, "unread", DefaultNet(), k...) }},
	}
}

// TestNetSchedDefaultUnchanged: with Config.NetSched unset, the default-path
// runs (seeds 1-20 per case) give the trace hashes recorded on the base SHA
// before the knob existed, and no trace line mentions pctcp.
// MANGOSIM_UPDATE_NETSCHED_GOLDEN=1 MANGOSIM_NETSCHED_BASE=<sha> rewrites the
// golden (run it on the baseline tree, not on a change under test).
func TestNetSchedDefaultUnchanged(t *testing.T) {
	var b strings.Builder
	for _, c := range netSchedDefaultCases(t) {
		for seed := uint64(1); seed <= 20; seed++ {
			r, err := Run(c.wasm, c.cfg(seed))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(r.Trace), "pctcp") {
				t.Errorf("%s seed %d: default-path trace mentions pctcp", c.name, seed)
			}
			fmt.Fprintf(&b, "%s %d %s\n", c.name, seed, r.TraceHash)
		}
	}
	const hdrPrefix = "# recorded at base "
	if os.Getenv("MANGOSIM_UPDATE_NETSCHED_GOLDEN") == "1" {
		hdr := hdrPrefix + os.Getenv("MANGOSIM_NETSCHED_BASE") + " by MANGOSIM_UPDATE_NETSCHED_GOLDEN=1 MANGOSIM_NETSCHED_BASE=<sha> go test ./host -run '^TestNetSchedDefaultUnchanged$'\n"
		if err := os.WriteFile(netSchedDefaultGolden, []byte(hdr+b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(netSchedDefaultGolden)
	if err != nil {
		t.Fatal(err)
	}
	hdr, want, ok := strings.Cut(string(raw), "\n")
	if !ok || !strings.HasPrefix(hdr, hdrPrefix) {
		t.Fatalf("%s: missing the header line", netSchedDefaultGolden)
	}
	if got := b.String(); got != want {
		t.Errorf("default-path hashes moved:\n%s\nwant\n%s", got, want)
	}
}
