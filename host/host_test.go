package host

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
)

var guestWasm []byte

// TestMain compiles ../guest with GOOS=wasip1 GOARCH=wasm using the same
// toolchain that runs the tests, so the tests always exercise the current Go.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mangosim-test")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "guest.wasm")
	gobin, err := goenv.Tool()
	if err != nil {
		panic(err)
	}
	cmd := exec.Command(gobin, "build", "-o", out, "../guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building guest: %v\n%s", err, b)
		os.Exit(1)
	}
	guestWasm, err = os.ReadFile(out)
	if err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func cfg(seed uint64, fixed, faults bool) Config {
	c := Config{
		RunSpec: RunSpec{
			Seed:       seed,
			Nodes:      3,
			StopAt:     10 * time.Second,
			Net:        DefaultNet(),
			TraceSched: true,
			Args: func(id int) []string {
				a := []string{"-id", fmt.Sprint(id)}
				if fixed {
					a = append(a, "-fixed")
				}
				return a
			},
		},
	}
	if faults {
		c.Net.RandPartitions = 1
		c.RandKills = 1
	}
	return c
}

func run(t *testing.T, c Config) *Result {
	t.Helper()
	r, err := Run(guestWasm, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// AC1: the same seed gives a byte-identical event trace, twice (with faults
// and full scheduler tracing on), and a different seed gives a different one.
func TestSameSeedSameTrace(t *testing.T) {
	for _, faults := range []bool{false, true} {
		a := run(t, cfg(42, false, faults))
		b := run(t, cfg(42, false, faults))
		if !bytes.Equal(a.Trace, b.Trace) {
			t.Fatalf("faults=%v: traces differ for the same seed (%s vs %s)", faults, a.TraceHash, b.TraceHash)
		}
		if len(a.Trace) < 10000 || a.Steps < 100 {
			t.Fatalf("trace suspiciously small: %d bytes, %d steps", len(a.Trace), a.Steps)
		}
		c := run(t, cfg(43, false, faults))
		if bytes.Equal(a.Trace, c.Trace) {
			t.Fatalf("faults=%v: seeds 42 and 43 gave the same trace", faults)
		}
		t.Logf("faults=%v seed=42 sha256=%s bytes=%d steps=%d events=%d (twice identical); seed=43 sha256=%s",
			faults, a.TraceHash, len(a.Trace), a.Steps, a.Events, c.TraceHash)
	}
}

// AC2: a seed sweep finds the planted reordering bug; it is not hit on every
// seed (it depends on delays/interleavings) and the reported seed replays.
func TestSweepFindsBug(t *testing.T) {
	var bad []uint64
	const N = 30
	for s := uint64(1); s <= N; s++ {
		if _, div := finalsFor(t, run(t, cfg(s, false, false)), 3); div {
			bad = append(bad, s)
		}
	}
	t.Logf("buggy build: %d/%d seeds diverge: %v", len(bad), N, bad)
	if len(bad) == 0 {
		t.Fatal("sweep did not find the planted bug")
	}
	if len(bad) == N {
		t.Fatal("bug fires on every seed; it should depend on interleaving")
	}
	r := run(t, cfg(bad[0], false, false))
	f, div := finalsFor(t, r, 3)
	if !div {
		t.Fatalf("seed %d did not replay the divergence", bad[0])
	}
	t.Logf("replay seed %d: n0=%q n2=%q n1=%q", bad[0], f[0], f[2], f[1])
}

// Control: with the version check the same sweep (plus partitions and a
// kill/restart) never diverges, so divergences are the planted bug, not sim noise.
func TestFixedNeverDiverges(t *testing.T) {
	for s := uint64(1); s <= 30; s++ {
		r := run(t, cfg(s, true, true))
		if f, div := finalsFor(t, r, 3); div {
			t.Fatalf("fixed build diverged on seed %d: %v", s, f)
		}
	}
}

// AC3: kill and restart of one node. n2 is killed at 600ms (mid-workload),
// restarted at 900ms, re-syncs via snapshot, and the cluster converges.
// Deterministic across two runs.
func TestKillRestart(t *testing.T) {
	c := cfg(7, true, false)
	c.Kills = []Kill{{Node: 2, At: 600 * time.Millisecond, RestartAt: 900 * time.Millisecond}}
	a := run(t, c)
	b := run(t, c)
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatal("kill/restart trace not deterministic")
	}
	tr := string(a.Trace)
	for _, want := range []string{
		"0.600000000 n2.0  KILL",
		"n2.0  exit 137",
		"RST to n0.0",
		"0.900000000 n2.1  spawn",
		"n2.1  listen n2:8080",
		"n2.1  | snapshot loaded",
		"n2.1  | FINAL ",
	} {
		if !strings.Contains(tr, want) {
			t.Fatalf("trace missing %q", want)
		}
	}
	f, div := finalsFor(t, a, 3)
	if div {
		t.Fatalf("cluster did not converge after restart: %v", f)
	}
	t.Logf("kill/restart ok, sha256=%s final=%q", a.TraceHash, f[0])
}

// Partition: n1 is cut off 300ms..1300ms; traffic is held then delivered,
// and the fixed cluster still converges.
func TestPartitionHeals(t *testing.T) {
	c := cfg(11, true, false)
	c.Net.Partitions = []Partition{{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{1}}}
	r := run(t, c)
	if !strings.Contains(string(r.Trace), "by partition until 1.3s") {
		t.Fatal("no traffic was held by the partition")
	}
	if f, div := finalsFor(t, r, 3); div {
		t.Fatalf("did not converge after heal: %v", f)
	}
}

// Hard drops: -drop kills the segment for good and resets the connection
// after the RTO; a partition with PartitionDrops drops instead of holding.
// Both are traced, deterministic, and absent when off.
func TestNetHardDrops(t *testing.T) {
	c := cfg(5, true, false)
	c.Net.LossProb = 0.02
	a, b := run(t, c), run(t, c)
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatal("hard-drop run not deterministic")
	}
	if !strings.Contains(string(a.Trace), " LOST ") || !strings.Contains(string(a.Trace), "RST to") {
		t.Fatal("no hard drop / reset traced")
	}
	if strings.Contains(string(run(t, cfg(5, true, false)).Trace), " LOST ") {
		t.Fatal("hard drops with LossProb=0")
	}

	p := cfg(11, true, false)
	p.Net.PartitionDrops = true
	p.Net.Partitions = []Partition{{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{1}}}
	r := run(t, p)
	if !strings.Contains(string(r.Trace), "(partition)") {
		t.Fatal("partition dropped nothing")
	}
	// Only data written before the handshake is held (synWait: it waits
	// behind its held SYN); a dropping partition that held data otherwise
	// would also have dropped nothing, which the check above catches.
	if tr := string(r.Trace); strings.Contains(tr, "held seg") && !strings.Contains(tr, "held SYN") {
		t.Fatal("PartitionDrops held data segments without a held SYN")
	}
	if r2 := run(t, p); !bytes.Equal(r.Trace, r2.Trace) {
		t.Fatal("partition-drop run not deterministic")
	}
}

// TCP is in order: once a segment of one direction is dropped (hard loss or
// a dropping partition), nothing later on that direction reaches the peer;
// only the reset does.
func TestHardDropLeavesNoHole(t *testing.T) {
	reDrop := regexp.MustCompile(`^(\d+)\.(\d+) net +conn=(\d+) (?:LOST|DROP) \d+B n(\d)->n(\d)`)
	reDel := regexp.MustCompile(`^(\d+)\.(\d+) net +conn=(\d+) deliver \d+B \S+ to n(\d)\.`)
	drops := 0
	for _, mode := range []string{"loss", "partition"} {
		for seed := uint64(1); seed <= 4; seed++ {
			c := cfg(seed, true, false)
			switch mode {
			case "loss":
				c.Net.LossProb = 0.03
			case "partition":
				c.Net.PartitionDrops = true
				// a hole needs a give-up: with Linux's budget the 1 s
				// cut heals first and the resends get through
				// (TestPartDropHealSurvives)
				c.Net.PartDropGiveUp = 200 * time.Millisecond
				c.Net.Partitions = []Partition{{From: 300 * time.Millisecond, To: 1300 * time.Millisecond, Side: []int{1}}}
			}
			r := run(t, c)
			dead := map[[2]string]bool{} // (conn, destination node) after a drop
			for _, l := range strings.Split(string(r.Trace), "\n") {
				if m := reDrop.FindStringSubmatch(l); m != nil {
					dead[[2]string{m[3], m[5]}] = true
					drops++
				} else if m := reDel.FindStringSubmatch(l); m != nil && dead[[2]string{m[3], m[4]}] {
					t.Fatalf("%s seed %d: segment delivered after a hole: %s", mode, seed, l)
				}
			}
		}
	}
	if drops < 5 {
		t.Fatalf("only %d drops in total; the test proves nothing", drops)
	}
	t.Logf("%d drops, none followed by a delivery on the same direction", drops)
}
