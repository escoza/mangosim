package host

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
)

// D10 (NetConfig.Close): host/testdata/netrealism, two nodes over
// simnet, n0 the server and n1 the client.

var (
	nrOnce sync.Once
	nrWasm []byte
	nrErr  error
)

func netrealismWasm(t *testing.T) []byte {
	t.Helper()
	nrOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mangosim-netrealism")
		if err != nil {
			nrErr = err
			return
		}
		defer os.RemoveAll(dir)
		out := filepath.Join(dir, "nr.wasm")
		gocmd, err := goenv.Tool()
		if err != nil {
			nrErr = err
			return
		}
		cmd := exec.Command(gocmd, "build", "-trimpath", "-buildvcs=false", "-o", out, "./testdata/netrealism")
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
		if b, err := cmd.CombinedOutput(); err != nil {
			nrErr = fmt.Errorf("build netrealism: %v\n%s", err, b)
			return
		}
		nrWasm, nrErr = os.ReadFile(out)
	})
	if nrErr != nil {
		t.Fatal(nrErr)
	}
	return nrWasm
}

// nrCfg is a two-node run of scenario scen.
func nrCfg(seed uint64, scen string, nc NetConfig, kills ...Kill) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  2,
			StopAt: 3 * time.Second,
			Net:    nc,
			Kills:  kills,
			Args:   func(id int) []string { return []string{"-id", fmt.Sprint(id), "-scen", scen} },
		},
	}
}

// nrOffCases are the runs TestCloseOffUnchanged pins: every close path
// with the default Close and DefaultNet's latencies and drops.
func nrOffCases() []struct {
	name  string
	scen  string
	kills []Kill
} {
	k := []Kill{{Node: 0, At: time.Second}}
	return []struct {
		name  string
		scen  string
		kills []Kill
	}{
		{"kill", "kill", k},
		{"power", "kill", []Kill{{Node: 0, At: time.Second, PowerLoss: true}}},
		{"restart", "kill", []Kill{{Node: 0, At: time.Second, RestartAt: 1500 * time.Millisecond}}},
		{"exit", "exit", nil},
		{"unread", "unread", k},
		{"closeunread", "closeunread", nil},
		{"writeafterclose", "writeafterclose", nil},
	}
}

// TestCloseOffUnchanged: with the default Close the netrealism runs give
// the trace hashes recorded on origin/main before D10 (seeds 1-10 per
// case). MANGOSIM_UPDATE_NETREALISM_GOLDEN=1 rewrites the golden (run it on
// the baseline tree, not on a change under test).
func TestCloseOffUnchanged(t *testing.T) {
	const golden = "testdata/netrealism-off-hashes.txt"
	wasm := netrealismWasm(t)
	var b strings.Builder
	for _, c := range nrOffCases() {
		for seed := uint64(1); seed <= 10; seed++ {
			r, err := Run(wasm, nrCfg(seed, c.scen, DefaultNet(), c.kills...))
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s %d %s\n", c.name, seed, r.TraceHash)
			if seed == 1 {
				f, _ := finalsFor(t, r, 2)
				t.Logf("%s seed 1: n0 %q n1 %q", c.name, f[0], f[1])
			}
		}
	}
	if os.Getenv("MANGOSIM_UPDATE_NETREALISM_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("netrealism hashes with the default Close moved:\n%s\nwant\n%s", got, want)
	}
}

// nrNet is a quiet network (latency only) under close mode m.
func nrNet(m CloseMode) NetConfig {
	return NetConfig{MinLat: time.Millisecond, MaxLat: 5 * time.Millisecond, Close: m}
}

// nrRun runs scen under both close modes and returns the results.
func nrRun(t *testing.T, seed uint64, scen string, kills ...Kill) (posix, linux *Result) {
	t.Helper()
	wasm := netrealismWasm(t)
	var err error
	if posix, err = Run(wasm, nrCfg(seed, scen, nrNet(ClosePosixSim), kills...)); err != nil {
		t.Fatal(err)
	}
	if linux, err = Run(wasm, nrCfg(seed, scen, nrNet(CloseLinux), kills...)); err != nil {
		t.Fatal(err)
	}
	return posix, linux
}

// TestRSTNeverOvertakesFINLinux: n0 writes "hello" and closes at once while
// n1 sends "x" at a seed-dependent moment. When n0 closes with FIN, n1 must
// read "hello" and then EOF whatever the timing: a segment that reaches the
// closed socket is answered with an RST that comes after the FIN, never
// before it (a false ECONNRESET otherwise). Some seeds must exercise the
// data-after-close path, or the sweep proves nothing.
func TestRSTNeverOvertakesFINLinux(t *testing.T) {
	wasm := netrealismWasm(t)
	rsts := 0
	for seed := uint64(1); seed <= 150; seed++ {
		delay := time.Duration(seed%10) * time.Millisecond
		cf := Config{
			RunSpec: RunSpec{
				Seed:   seed,
				Nodes:  2,
				StopAt: 3 * time.Second,
				Net:    nrNet(CloseLinux),
				Args: func(id int) []string {
					return []string{"-id", fmt.Sprint(id), "-scen", "race", "-delay", delay.String()}
				},
			},
		}
		r, err := Run(wasm, cf)
		if err != nil {
			t.Fatal(err)
		}
		tr := string(r.Trace)
		if !strings.Contains(tr, "close by n0.0: FIN") {
			continue // x arrived first: n0 closed with unread data, a legitimate RST
		}
		if strings.Contains(tr, "data after close: RST to n1.0") {
			rsts++
		}
		f, _ := finalsFor(t, r, 2)
		if got := f[1]; got != "eof n=5" {
			t.Errorf("seed %d delay %v: n1 FINAL %q, want %q\n%s", seed, delay, got, "eof n=5", tail(r.Trace, 30))
		}
	}
	if rsts == 0 {
		t.Error("no seed sent data to the closed socket: the race is not exercised")
	}
	t.Logf("%d of 150 seeds answered data after close with RST", rsts)
}

func wantFinal(t *testing.T, what string, r *Result, node int, want string) {
	t.Helper()
	f, _ := finalsFor(t, r, 2)
	if got := f[node]; got != want {
		t.Errorf("%s: n%d FINAL %q, want %q\n%s", what, node, got, want, tail(r.Trace, 30))
	}
}

func wantTrace(t *testing.T, what string, r *Result, line string, present bool) {
	t.Helper()
	if strings.Contains(string(r.Trace), line) != present {
		t.Errorf("%s: trace has %q = %v, want %v\n%s", what, line, !present, present, tail(r.Trace, 30))
	}
}

// TestKillSendsFINLinux: a kill -9 of n0 (its receive buffer empty) and a
// guest that exits by itself close their sockets with FIN under CloseLinux:
// n1 reads "hello" then io.EOF, its first write afterwards succeeds and the
// data reaching the dead node is answered with RST, so the second write
// fails with EPIPE (the RST found the connection in CLOSE_WAIT, C9). Under
// ClosePosixSim the same runs reset (today's behaviour).
func TestKillSendsFINLinux(t *testing.T) {
	for _, c := range []struct {
		scen  string
		kills []Kill
	}{{"kill", []Kill{{Node: 0, At: time.Second}}}, {"exit", nil}} {
		for seed := uint64(1); seed <= 3; seed++ {
			posix, linux := nrRun(t, seed, c.scen, c.kills...)
			wantFinal(t, c.scen+" posix", posix, 1, "reset n=5 w1=reset w2=reset")
			wantFinal(t, c.scen+" linux", linux, 1, "eof n=5 w1=ok w2=pipe")
			wantTrace(t, c.scen+" linux", linux, "close by n0.0: FIN", true)
			wantTrace(t, c.scen+" linux", linux, "data after close: RST to n1.0", true)
			wantTrace(t, c.scen+" posix", posix, "close by", false)
			wantTrace(t, c.scen+" posix", posix, "data after close", false)
		}
	}
}

// TestPowerLossResetsLinux: a power loss resets as before under CloseLinux
// (D10 leaves it alone; D11 models its silence): the trace is byte-identical
// to ClosePosixSim's up to n1's verdict. (After it, n1's exit closes a reset
// socket, which sends nothing under CloseLinux and a redundant RST under
// ClosePosixSim.)
// TestGuestExit137ReleasesFDs: a guest's own os.Exit(137) is a plain exit,
// not a host kill: its connections close as for any other exit code
// (bughunt 6; main took code 137 for a kill and released nothing).
func TestGuestExit137ReleasesFDs(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		posix, linux := nrRun(t, seed, "exit137")
		wantTrace(t, "exit137 posix", posix, "n0.0  exit 137", true)
		wantFinal(t, "exit137 posix", posix, 1, "reset n=5 w1=reset w2=reset")
		wantFinal(t, "exit137 linux", linux, 1, "eof n=5 w1=ok w2=pipe")
		wantTrace(t, "exit137 linux", linux, "close by n0.0: FIN", true)
	}
}

func TestPowerLossResetsLinux(t *testing.T) {
	upToFinal := func(tr []byte) []byte {
		i := bytes.Index(tr, []byte("| FINAL "))
		if i < 0 {
			t.Fatalf("no FINAL line:\n%s", tr)
		}
		return tr[:i]
	}
	for seed := uint64(1); seed <= 3; seed++ {
		posix, linux := nrRun(t, seed, "kill", Kill{Node: 0, At: time.Second, PowerLoss: true})
		wantFinal(t, "power linux", linux, 1, "reset n=5 w1=reset w2=reset")
		traceDiff(t, "power loss: linux vs posix", upToFinal(posix.Trace), upToFinal(linux.Trace))
	}
}

// TestKillUnreadRSTLinux: n0 is killed with n1's "ping" unread in its
// receive buffer: it resets under both modes (Linux __tcp_close).
func TestKillUnreadRSTLinux(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		posix, linux := nrRun(t, seed, "unread", Kill{Node: 0, At: time.Second})
		wantFinal(t, "unread posix", posix, 1, "reset n=0")
		wantFinal(t, "unread linux", linux, 1, "reset n=0")
		wantTrace(t, "unread linux", linux, "close by n0.0: RST (unread 4B)", true)
	}
}

// TestCloseUnreadRSTLinux: n1 reads "A" and close()s with "B" unread: n0's
// next read gives ECONNRESET under CloseLinux, io.EOF under ClosePosixSim.
func TestCloseUnreadRSTLinux(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		posix, linux := nrRun(t, seed, "closeunread")
		for _, r := range []*Result{posix, linux} {
			wantFinal(t, "closeunread", r, 1, `read=ok "A" closed`)
		}
		wantFinal(t, "closeunread posix", posix, 0, "eof n=0")
		wantFinal(t, "closeunread linux", linux, 0, "reset n=0")
		wantTrace(t, "closeunread linux", linux, "close by n1.0: RST (unread 1B)", true)
	}
}

// TestWriteAfterPeerCloseLinux: n1 reads everything and closes (FIN under
// both modes); n0's first write succeeds, and under CloseLinux the data
// reaching the closed socket is answered with RST, so the second write
// fails with EPIPE (CLOSE_WAIT, C9), not ECONNRESET. ClosePosixSim drops the data silently.
func TestWriteAfterPeerCloseLinux(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		posix, linux := nrRun(t, seed, "writeafterclose")
		wantFinal(t, "writeafterclose posix", posix, 0, "w1=ok w2=ok")
		wantFinal(t, "writeafterclose linux", linux, 0, "w1=ok w2=pipe")
		wantTrace(t, "writeafterclose linux", linux, "close by n1.0: FIN", true)
		wantTrace(t, "writeafterclose linux", linux, "data after close: RST to n0.0", true)
	}
}

// TestCloseLinuxDeterministic: under CloseLinux with DefaultNet's drops and
// slow segments, every case gives the same trace twice, and a fork from a
// snapshot (Fast, Keep) around the close and the FIN's or RST's arrival
// equals the straight run.
func TestCloseLinuxDeterministic(t *testing.T) {
	wasm := netrealismWasm(t)
	for _, c := range nrOffCases() {
		for _, seed := range []uint64{1, 2} {
			nc := DefaultNet()
			nc.Close = CloseLinux
			cf := nrCfg(seed, c.scen, nc, c.kills...)
			a, err := Run(wasm, cf)
			if err != nil {
				t.Fatal(err)
			}
			b, err := Run(wasm, cf)
			if err != nil {
				t.Fatal(err)
			}
			traceDiff(t, c.name+" linux twice", a.Trace, b.Trace)
		}
	}
	for _, c := range []struct {
		scen  string
		kills []Kill
		at    []time.Duration
	}{
		{"kill", []Kill{{Node: 0, At: time.Second}}, []time.Duration{time.Second + 500*time.Microsecond, 1100 * time.Millisecond}},
		{"writeafterclose", nil, []time.Duration{300 * time.Millisecond, 561 * time.Millisecond}},
		{"closeunread", nil, []time.Duration{350 * time.Millisecond, 460 * time.Millisecond}},
	} {
		cf := nrCfg(1, c.scen, nrNet(CloseLinux), c.kills...)
		cf.Fast = true
		want, err := Run(wasm, cf)
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range c.at {
			cf.Branch = &Branch{At: at, Keep: true}
			sn, err := TakeSnapshot(wasm, cf)
			if err != nil {
				t.Fatal(err)
			}
			got, err := sn.Fork(0, nil)
			if err != nil {
				t.Fatal(err)
			}
			traceDiff(t, fmt.Sprintf("%s: fork at %v vs straight", c.scen, at), want.Trace, got.Trace)
			t.Logf("%s: snapshot asked at %v, taken at %v", c.scen, at, sn.At)
		}
	}
}
