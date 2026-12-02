package sim

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
)

// buildTestGuest compiles a guest to wasm the way host's tests do (the same
// toolchain that runs the tests).
func buildTestGuest(t *testing.T, dir string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "guest.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-o", out, dir)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", dir, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Faults: true (the default mix: 2 random partitions + 2 random kills) with
// c.Servers = 2 on 3 nodes never partitions or kills node 2, and node 1 is
// still faulted (positive control).
func TestFaultsHonoursServers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := buildTestGuest(t, "./testdata/replguest")
	s := Scenario{
		Guest: "./testdata/replguest", Nodes: 3, Stop: 5 * time.Second, Faults: true,
		Timeout: 30 * time.Second, // a stuck seed fails fast instead of hanging the test
		Tune:    func(c *host.Config) { c.Servers = 2 },
	}
	part := regexp.MustCompile(`plan partition \[(\d+)\]`)
	kill := regexp.MustCompile(`plan kill n(\d+)`)
	mod := host.Load(wasm)
	n1 := 0
	for seed := uint64(1); seed <= 10; seed++ {
		r, _, _, err := s.runOne(mod, seed)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		for _, m := range part.FindAllStringSubmatch(string(r.Trace), -1) {
			if m[1] == "2" {
				t.Fatalf("seed %d: Faults:true partitioned node 2 with Servers=2:\n%s", seed, m[0])
			}
			if m[1] == "1" {
				n1++
			}
		}
		for _, m := range kill.FindAllStringSubmatch(string(r.Trace), -1) {
			if m[1] == "2" {
				t.Fatalf("seed %d: Faults:true killed node 2 with Servers=2:\n%s", seed, m[0])
			}
			if m[1] == "1" {
				n1++
			}
		}
	}
	if n1 == 0 {
		t.Fatal("no seed faulted node 1 (positive control)")
	}
	t.Logf("10 seeds: %d plan lines faulted node 1", n1)
}

// Faults: true with one fault target (Scenario.Servers = 1): there is no
// server besides node 0 to kill, so the default mix plans no random kills,
// and its partitions still fire, on node 0 only. A Tune that sets
// c.Servers = 1 while the default 2 kills remain is refused by host
// instead (the "default, Tune Servers=1" row of TestFaultsKillCounts), so
// the count never silently vanishes. On origin/main the same scenario
// killed nodes 1..Nodes-1, the client included.
func TestFaultsOneServerRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := buildTestGuest(t, "./testdata/replguest")
	part := regexp.MustCompile(`plan partition \[(\d+)\]`)
	kill := regexp.MustCompile(`plan kill n(\d+)`)
	mod := host.Load(wasm)
	parts := 0
	for _, nodes := range []int{2, 3} {
		s := Scenario{
			Guest: "./testdata/replguest", Nodes: nodes, Stop: 5 * time.Second, Faults: true,
			Timeout: 30 * time.Second, // a stuck seed fails fast instead of hanging the test
			Servers: 1,
		}
		for seed := uint64(1); seed <= 5; seed++ {
			r, _, _, err := s.runOne(mod, seed)
			if err != nil {
				t.Fatalf("nodes=%d seed %d: %v", nodes, seed, err)
			}
			if ks := kill.FindAll(r.Trace, -1); len(ks) != 0 {
				t.Fatalf("nodes=%d seed %d: Faults:true drew %d kill lines with Servers=1:\n%s", nodes, seed, len(ks), ks)
			}
			for _, m := range part.FindAllStringSubmatch(string(r.Trace), -1) {
				if m[1] != "0" {
					t.Fatalf("nodes=%d seed %d: Faults:true partitioned node %s with Servers=1", nodes, seed, m[1])
				}
				parts++
			}
		}
	}
	if parts == 0 {
		t.Fatal("no seed drew a partition (positive control)")
	}
	t.Logf("10 runs: %d partition lines, all node 0; 0 kill lines", parts)
}

// The Faults kill default against an explicit kill count: the default
// follows Scenario.Servers and is final before Tune runs, so a Tune that
// reads c.RandKills works on the real default (as on main), while a count
// anyone set — Scenario.Kills or Tune's c.RandKills, any value, 0
// included — wins verbatim. A Tune that sets c.Servers = 1 while the
// default 2 kills remain, or writes a positive count with one server,
// gets host's refusal: never a silent 0. Negative counts are refused too
// (sim refuses Scenario.Kills < 0; host any negative RandKills), so no
// value is reinterpreted as "no kills". A Tune writing RandKills = 2
// itself used to alias the default of 2 and vanish without an error
// (review r2, B1), and a pending-default marker made a Tune's
// RandKills++ plan 0 kills instead of 3 (review r3, N2).
func TestFaultsKillCounts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a wasm guest and runs it")
	}
	wasm := buildTestGuest(t, "./testdata/replguest")
	mod := host.Load(wasm)
	kill := regexp.MustCompile(`plan kill n(\d+)`)
	part := regexp.MustCompile(`plan partition \[(\d+)\]`)
	for _, tc := range []struct {
		name    string
		nodes   int // 0 = 3
		servers int // Scenario.Servers; 0 = unset (all nodes)
		faults  bool
		kills   int // Scenario.Kills
		tune    func(c *host.Config)
		wantErr string // "" = the run must succeed
		wantKil int    // exact plan kill lines wanted
		minPart int    // plan partition lines wanted at least
	}{
		{"default, Servers unset", 0, 0, true, 0, nil, "", 2, 0},
		{"default, Nodes 5", 5, 0, true, 0, nil, "", 2, 0},
		{"default, Scenario Servers=1", 0, 1, true, 0, nil, "", 0, 1},
		{"default, Scenario Servers=2", 0, 2, true, 0, nil, "", 2, 0},
		{"default, Tune Servers=1 (default 2 remain)", 0, 0, true, 0, func(c *host.Config) { c.Servers = 1 }, "RandKills=2 but Servers=1", 0, 0},
		{"default, Tune Servers=Nodes", 0, 0, true, 0, func(c *host.Config) { c.Servers = 3 }, "", 2, 0},
		{"Tune RandKills++ (Servers unset, as main)", 0, 0, true, 0, func(c *host.Config) { c.RandKills++ }, "", 3, 0},
		{"Tune max(RandKills, 1)", 0, 0, true, 0, func(c *host.Config) { c.RandKills = max(c.RandKills, 1) }, "", 2, 0},
		{"Scenario Kills=2, Tune Servers=1", 0, 0, true, 2, func(c *host.Config) { c.Servers = 1 }, "RandKills=2 but Servers=1", 0, 0},
		{"Tune RandKills=1, Servers=1", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 1; c.Servers = 1 }, "RandKills=1 but Servers=1", 0, 0},
		{"Tune RandKills=2, Servers=1", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 2; c.Servers = 1 }, "RandKills=2 but Servers=1", 0, 0},
		{"Tune RandKills=3, Servers=1", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 3; c.Servers = 1 }, "RandKills=3 but Servers=1", 0, 0},
		{"Tune RandKills=0, Servers=Nodes", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 0; c.Servers = 3 }, "", 0, 0},
		{"Tune RandKills=1, Servers=Nodes", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 1; c.Servers = 3 }, "", 1, 0},
		{"Tune RandKills=2, Servers=Nodes", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 2; c.Servers = 3 }, "", 2, 0},
		{"Tune RandKills=3, Servers=Nodes", 0, 0, true, 0, func(c *host.Config) { c.RandKills = 3; c.Servers = 3 }, "", 3, 0},
		{"no Faults, Tune Servers=2", 0, 0, false, 0, func(c *host.Config) { c.Servers = 2 }, "", 0, 0},
		{"Scenario Kills=-1 (Faults)", 0, 0, true, -1, nil, "negative kill count", 0, 0},
		{"Scenario Kills=-1 (no Faults)", 0, 0, false, -1, nil, "negative kill count", 0, 0},
		{"Tune RandKills=-1", 0, 0, true, 0, func(c *host.Config) { c.RandKills = -1 }, "negative kill count", 0, 0},
	} {
		nodes := tc.nodes
		if nodes == 0 {
			nodes = 3
		}
		s := Scenario{
			Guest: "./testdata/replguest", Nodes: nodes, Stop: 5 * time.Second, Faults: tc.faults, Kills: tc.kills,
			Timeout: 30 * time.Second, // a stuck seed fails fast instead of hanging the test
			Servers: tc.servers, Tune: tc.tune,
		}
		r, _, _, err := s.runOne(mod, 1)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: %v, want a clean run", tc.name, err)
				continue
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err %v, want the refusal %q", tc.name, err, tc.wantErr)
			continue
		}
		if tc.wantErr != "" {
			continue
		}
		if ks := kill.FindAll(r.Trace, -1); len(ks) != tc.wantKil {
			t.Errorf("%s: %d plan kill lines (%s), want exactly %d", tc.name, len(ks), ks, tc.wantKil)
		}
		if ps := part.FindAll(r.Trace, -1); len(ps) < tc.minPart {
			t.Errorf("%s: %d plan partition lines, want at least %d (positive control)", tc.name, len(ps), tc.minPart)
		}
	}
}

// The Faults kill default is final before Tune sees the config (it follows
// Scenario.Servers), so a Tune that reads c.RandKills — adds to it, caps
// it, branches on it — works on the real default, exactly as on main. With
// a pending-default marker instead, Tune saw -1 and its RandKills++ planned
// 0 kills instead of 3 (review r3, N2). Config-level, so no guest runs.
func TestFaultsTuneSeesDefaultKills(t *testing.T) {
	if c := (Scenario{Nodes: 3}).config(1); c.Servers != 0 {
		t.Errorf("Servers unset: c.Servers %d, want 0 (all nodes)", c.Servers)
	}
	if c := (Scenario{Nodes: 3, Servers: 2}).config(1); c.Servers != 2 {
		t.Errorf("Servers=2: c.Servers %d, want 2", c.Servers)
	}
	spread := 10 * time.Second * 3 / 4 // the mix's spread over the default Stop
	for _, tc := range []struct {
		name      string
		nodes     int // 0 = 3
		servers   int
		tune      func(c *host.Config)
		wantKills int
		wantWin   time.Duration // RandKillWindow after Tune; 0 = the mix's spread
	}{
		{"default, Nodes 3", 0, 0, nil, 2, 0},
		{"default, Nodes 5", 5, 0, nil, 2, 0},
		{"default, Servers=2", 0, 2, nil, 2, 0},
		{"default, Servers=1", 0, 1, nil, 0, 0},
		{"RandKills++ adds to the default", 0, 0, func(c *host.Config) { c.RandKills++ }, 3, 0},
		{"max(RandKills, 1) caps nothing", 0, 0, func(c *host.Config) { c.RandKills = max(c.RandKills, 1) }, 2, 0},
		{"a branch on RandKills fires", 0, 0, func(c *host.Config) {
			if c.RandKills > 0 {
				c.RandKillWindow = 3 * time.Second
			}
		}, 2, 3 * time.Second},
		{"a Tune-written 0 still wins", 0, 0, func(c *host.Config) { c.RandKills = 0 }, 0, 0},
		{"Servers=1: the default itself is 0", 0, 1, func(c *host.Config) { c.RandKills++ }, 1, 0},
	} {
		nodes := tc.nodes
		if nodes == 0 {
			nodes = 3
		}
		s := Scenario{Nodes: nodes, Faults: true, Servers: tc.servers, Tune: tc.tune}
		c := s.config(1)
		if c.RandKills != tc.wantKills {
			t.Errorf("%s: RandKills %d, want %d", tc.name, c.RandKills, tc.wantKills)
		}
		wantWin := tc.wantWin
		if wantWin == 0 {
			wantWin = spread
		}
		if c.RandKillWindow != wantWin {
			t.Errorf("%s: RandKillWindow %v, want %v", tc.name, c.RandKillWindow, wantWin)
		}
	}
}

// A negative Scenario.Kills is refused by sim itself — in validate, so Run
// and Sweep refuse before building the guest — and any negative RandKills
// that reaches host anyway (runOne's path, or one a Tune writes) is
// refused by host's checkFaults: no value is silently reinterpreted as
// "no kills" (review r3, N1: -1 used to alias a marker and become 2
// kills).
func TestScenarioRefusesNegativeKills(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kills   int
		wantErr string // "" = accepted
	}{
		{"Kills=-1 with Faults", -1, "sim: Scenario.Kills=-1: negative kill count"},
		{"Kills=-1 without Faults", -1, "sim: Scenario.Kills=-1: negative kill count"},
		{"Kills=-2", -2, "sim: Scenario.Kills=-2: negative kill count"},
		{"Kills=0", 0, ""},
	} {
		s := Scenario{Guest: "./testdata/replguest", Nodes: 3, Faults: true, Kills: tc.kills}
		err := s.validate()
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: %v, want accepted", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.wantErr)
		}
	}
	// The exported entry refuses before building anything.
	if _, err := Sweep(Scenario{Guest: "./no-such-guest", Kills: -1}, Options{A: 1, B: 1}); err == nil ||
		!strings.Contains(err.Error(), "sim: Scenario.Kills=-1: negative kill count") {
		t.Fatalf("Sweep: %v, want the negative-count refusal before any build", err)
	}
}
