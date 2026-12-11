package host

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// D11 (NetConfig.PowerLoss, KeepAlive): the netrealism guest's rd, wr, dial
// and restart scenarios. n0 is the server, n1 the client; the FINAL lines
// carry the virtual seconds a call took (t=), so the timer tests assert
// windows, not exact instants: a segment's latency is 1-5 ms and the
// retransmit give-up is armed when the segment reaches the dead host.

// npNet is a quiet network under power-loss mode m with keepalive ka.
func npNet(m PowerLossMode, ka time.Duration) NetConfig {
	return NetConfig{MinLat: time.Millisecond, MaxLat: 5 * time.Millisecond, PowerLoss: m, KeepAlive: ka}
}

// npCfg is a two-node run of scenario scen with extra guest flags.
func npCfg(seed uint64, scen string, nc NetConfig, stop time.Duration, extra []string, kills ...Kill) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  2,
			StopAt: stop,
			Net:    nc,
			Kills:  kills,
			Args: func(id int) []string {
				return append([]string{"-id", fmt.Sprint(id), "-scen", scen}, extra...)
			},
		},
	}
}

func npRun(t *testing.T, cf Config) *Result {
	t.Helper()
	r, err := Run(netrealismWasm(t), cf)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// npBound gives cf a 30 s wall-clock Config.Ctx. The dial-and-write tests
// park segments behind a lost SYN; a bug there re-fires them at one virtual
// instant forever. The sim loop checks Ctx on every event, so such a
// livelock fails the test (Run returns ErrStopped) in 30 s, not at the
// package's 10 minute test timeout.
func npBound(t *testing.T, cf Config) Config {
	t.Helper()
	netrealismWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cf.Ctx = ctx
	return cf
}

var npPower = []Kill{{Node: 0, At: time.Second, PowerLoss: true}}

// wantFinalT checks a FINAL line of the form "<prefix> t=<s>" with s in
// [lo, hi] (whole virtual seconds).
func wantFinalT(t *testing.T, what string, r *Result, node int, prefix string, lo, hi int) {
	t.Helper()
	f, _ := finalsFor(t, r, 2)
	got, ok := f[node]
	var s int
	if !ok || !strings.HasPrefix(got, prefix+" t=") {
		t.Errorf("%s: n%d FINAL %q, want %q t=%d..%d\n%s", what, node, got, prefix, lo, hi, tail(r.Trace, 30))
		return
	}
	fmt.Sscanf(strings.TrimPrefix(got, prefix+" t="), "%d", &s)
	if s < lo || s > hi {
		t.Errorf("%s: n%d FINAL %q, want t in %d..%d s\n%s", what, node, got, lo, hi, tail(r.Trace, 30))
	}
}

// TestSilentPowerLossReadBlocks: n1 reads with no deadline while n0 loses
// power at 1 s. Silent: nothing arrives, so at 100 s n1 has no verdict and
// the trace holds no FIN or RST; the keepalive (Go's 15 s + 9 x 15 s) gives
// ETIMEDOUT at 151 s (40 s: 41 s); KeepAlive -1 never does. The default mode resets
// within milliseconds.
func TestSilentPowerLossReadBlocks(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		r := npRun(t, npCfg(seed, "rd", npNet(PowerLossSilent, 0), 100*time.Second, nil, npPower...))
		f, _ := finalsFor(t, r, 2)
		if got, ok := f[1]; ok {
			t.Errorf("seed %d silent at 100s: n1 FINAL %q, want none (read blocks)\n%s", seed, got, tail(r.Trace, 30))
		}
		wantTrace(t, "silent", r, "RST", false)
		wantTrace(t, "silent", r, "close by", false)

		r = npRun(t, npCfg(seed, "rd", npNet(PowerLossSilent, 0), 200*time.Second, nil, npPower...))
		wantFinalT(t, "silent keepalive", r, 1, "timedout n=0", 151, 151)
		wantTrace(t, "silent keepalive", r, "keepalive timeout at n1.0", true)

		r = npRun(t, npCfg(seed, "rd", npNet(PowerLossSilent, 40*time.Second), 200*time.Second, nil, npPower...))
		wantFinalT(t, "silent keepalive 40s", r, 1, "timedout n=0", 41, 41)

		r = npRun(t, npCfg(seed, "rd", npNet(PowerLossSilent, -1), 2000*time.Second, nil, npPower...))
		f, _ = finalsFor(t, r, 2)
		if got, ok := f[1]; ok {
			t.Errorf("seed %d silent KeepAlive -1 at 2000s: n1 FINAL %q, want none\n%s", seed, got, tail(r.Trace, 30))
		}

		r = npRun(t, npCfg(seed, "rd", npNet(PowerLossReset, 0), 5*time.Second, nil, npPower...))
		wantFinalT(t, "reset mode", r, 1, "reset n=0", 1, 1)
	}
}

// TestSilentPowerLossReadDeadline: the same guest with SetReadDeadline(5s)
// gets the deadline at 6 s: the guest's own deadline is the fix Silent mode
// rewards.
func TestSilentPowerLossReadDeadline(t *testing.T) {
	r := npRun(t, npCfg(1, "rd", npNet(PowerLossSilent, 0), 30*time.Second, []string{"-rdl", "5s"}, npPower...))
	wantFinalT(t, "deadline", r, 1, "deadline n=0", 5, 6)
}

// TestSilentPowerLossWriteTimesOut: n1 writes at 2 s to the dead host (the
// write succeeds locally) and then reads: ETIMEDOUT comes tcpRetransTimeout
// (924.6 s) after that write, not at 151 s, because the keepalive stands
// down while data is unacknowledged.
func TestSilentPowerLossWriteTimesOut(t *testing.T) {
	r := npRun(t, npCfg(1, "wr", npNet(PowerLossSilent, 0), 1000*time.Second, []string{"-at", "2s"}, npPower...))
	wantFinalT(t, "write timeout", r, 1, "timedout n=0 w1=ok", 927, 927)
	wantTrace(t, "write timeout", r, "retransmit timeout at n1.0", true)
	wantTrace(t, "write timeout", r, "keepalive timeout", false)
}

// TestDialPoweredOffTimesOut: a dial to a powered-off host connects (the
// sim's dial is synchronous) but the first read gives ETIMEDOUT tcpSynTimeout
// (131 s) after the SYN arrived, after 11 lost sends.
func TestDialPoweredOffTimesOut(t *testing.T) {
	r := npRun(t, npCfg(1, "dial", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, npPower...))
	wantFinalT(t, "dial powered off", r, 1, "timedout n=0", 133, 133)
	wantTrace(t, "dial powered off", r, "SYN to powered-off n0.0 lost", true)
	wantTrace(t, "dial powered off", r, "SYN timeout at n1.0", true)
	wantTrace(t, "dial powered off", r, "lost (send 11)", true)
	wantTrace(t, "dial powered off", r, "lost (send 12)", false)
}

// TestDialKilledRefusedUnchanged: a dial to a plain-killed host is refused
// at once, under Silent as under the default; so is a dial to a powered-off
// host under the default mode.
func TestDialKilledRefusedUnchanged(t *testing.T) {
	plain := []Kill{{Node: 0, At: time.Second}}
	for _, c := range []struct {
		what  string
		nc    NetConfig
		kills []Kill
	}{
		{"silent, kill", npNet(PowerLossSilent, 0), plain},
		{"reset, kill", npNet(PowerLossReset, 0), plain},
		{"reset, power loss", npNet(PowerLossReset, 0), npPower},
	} {
		r := npRun(t, npCfg(1, "dial", c.nc, 200*time.Second, []string{"-at", "2s"}, c.kills...))
		wantFinalT(t, c.what, r, 1, "dial refused", 2, 2)
	}
}

// TestRestartResetsStale: n0 loses power at 1 s and restarts at 3 s. n1's
// write at 5 s succeeds locally, the dead connection's stale segment gets an
// RST within one latency, the second write fails, and a re-dial at 6 s
// works.
func TestRestartResetsStale(t *testing.T) {
	kill := []Kill{{Node: 0, At: time.Second, RestartAt: 3 * time.Second, PowerLoss: true}}
	for seed := uint64(1); seed <= 3; seed++ {
		r := npRun(t, npCfg(seed, "restart", npNet(PowerLossSilent, 0), 10*time.Second, []string{"-at", "5s"}, kill...))
		wantFinal(t, "restart", r, 1, "w1=ok w2=reset redial=ok n=5")
		wantTrace(t, "restart", r, "data after close: RST to n1.0", true)
	}
}

// TestSilentForkEqualsStraight: a fork from a snapshot taken while a timer
// chain is running (keepalive ticks; SYN retransmits at 10 s, the SYN give-up
// at 100 s; data retransmits at 30 s and 500 s) equals the straight run: the
// timers are plain events stopped by endpoint state, so the snapshot carries them.
func TestSilentForkEqualsStraight(t *testing.T) {
	wasm := netrealismWasm(t)
	for _, c := range []struct {
		scen  string
		extra []string
		stop  time.Duration
		at    []time.Duration
	}{
		{"rd", nil, 200 * time.Second, []time.Duration{50 * time.Second, 150*time.Second + 500*time.Millisecond}},
		{"dial", []string{"-at", "2s"}, 200 * time.Second, []time.Duration{10 * time.Second, 100 * time.Second}},
		{"wr", []string{"-at", "2s"}, 1000 * time.Second, []time.Duration{30 * time.Second, 500 * time.Second}},
	} {
		cf := npCfg(1, c.scen, npNet(PowerLossSilent, 0), c.stop, c.extra, npPower...)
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
			if sn.At < at-time.Second {
				t.Errorf("%s: snapshot taken at %v, asked at %v", c.scen, sn.At, at)
			}
		}
	}
}

// TestSilentOffUnchanged: with PowerLoss Silent but no power loss in the run
// (the kv guest's random kills are plain kills), the seed 1-30 trace hashes
// equal the golden recorded before D11: Silent changes nothing until a power
// loss happens.
func TestSilentOffUnchanged(t *testing.T) {
	want, err := os.ReadFile("testdata/simnet-kv-hashes.txt")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for seed := uint64(1); seed <= 30; seed++ {
		c := cfg(seed, false, true)
		c.Net.PowerLoss = PowerLossSilent
		fmt.Fprintf(&b, "%d %s\n", seed, run(t, c).TraceHash)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("kv hashes under PowerLoss Silent without a power loss moved:\n%s\nwant\n%s", got, want)
	}
}

// TestTimerSchedules pins the waits of the three chains to the plan's
// constants: the SYN waits are 1, 1, 1, 1, 1, 2, 4, ... s and sum to 131 s;
// the retransmit waits double from 200 ms to 120 s and sum to 924.6 s; Go's
// default keepalive ticks every 15 s.
func TestTimerSchedules(t *testing.T) {
	var syn, re time.Duration
	var first []int64
	for k := 0; k < synTries; k++ {
		syn += synWait(k)
		if k < 7 {
			first = append(first, int64(synWait(k)/time.Second))
		}
	}
	for k := 0; k < retransTries; k++ {
		re += retransWait(k)
	}
	if fmt.Sprint(first) != "[1 1 1 1 1 2 4]" || syn != tcpSynTimeout {
		t.Errorf("SYN waits %v... sum %v, want [1 1 1 1 1 2 4]... sum %v", first, syn, tcpSynTimeout)
	}
	if retransWait(0) != tcpRTOMin || retransWait(9) != 102400*time.Millisecond || retransWait(10) != tcpRTOMax || re != tcpRetransTimeout {
		t.Errorf("retransmit waits %v %v %v sum %v, want 200ms 1m42.4s 2m0s sum %v", retransWait(0), retransWait(9), retransWait(10), re, tcpRetransTimeout)
	}
	if st := (&Sim{}).keepAliveStep(); st != 15*time.Second {
		t.Errorf("keepalive step %v, want 15s", st)
	}
}

// TestSilentWriteDeadlineFromFirst: n1 writes at 2 s and again at 500 s to
// the dead host. ETIMEDOUT comes 924.6 s after the FIRST segment (927 s),
// not after the last (1425 s): a writer that sends more often than every
// 924.6 s (raft heartbeats) still times out.
func TestSilentWriteDeadlineFromFirst(t *testing.T) {
	r := npRun(t, npCfg(1, "wr", npNet(PowerLossSilent, 0), 1000*time.Second, []string{"-at", "2s", "-at2", "500s"}, npPower...))
	wantFinalT(t, "two writes", r, 1, "timedout n=0 w1=ok,ok", 927, 927)
	wantTrace(t, "two writes", r, "retransmit timeout at n1.0", true)
}

// TestDialDuringPowerOffRestart: n0 loses power at 1 s and restarts at 3 s;
// n1 dials at 2 s. The SYN is lost, and its retransmit at about 3 s (1 s
// after it arrived) reaches the restarted host: a connect if n0 listens again
// by then (n1 reads "hello"), an RST if it does not yet (-ldelay 500ms: it
// listens at 3.5 s). Either way the dial resolves at 3 s, not at 133 s.
func TestDialDuringPowerOffRestart(t *testing.T) {
	kill := []Kill{{Node: 0, At: time.Second, RestartAt: 3 * time.Second, PowerLoss: true}}
	for seed := uint64(1); seed <= 3; seed++ {
		r := npRun(t, npCfg(seed, "dial", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, kill...))
		wantFinalT(t, "dial, listening again", r, 1, "ok n=5", 3, 3)
		wantTrace(t, "dial, listening again", r, "lost (send 1)", true)
		wantTrace(t, "dial, listening again", r, "lost (send 2)", false)

		r = npRun(t, npCfg(seed, "dial", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s", "-ldelay", "500ms"}, kill...))
		wantFinalT(t, "dial, not listening yet", r, 1, "reset n=0", 3, 3)
		wantTrace(t, "dial, not listening yet", r, "refused at arrival", true)
	}
}

// TestSilentProbesAfterRestart: n0 loses power at 1 s and restarts at 3 s.
// An idle peer's first keepalive probe (at 16 s, 15 s after the power loss)
// reaches the restarted host and gets an RST: reset at 16 s, not ETIMEDOUT at
// 151 s. A peer that wrote at 2 s (n0 restarting at 4 s here) retransmits at
// about 2.2, 2.6, 3.4 and 5 s; the one at 5 s gets the RST, not the 4 s restart.
func TestSilentProbesAfterRestart(t *testing.T) {
	kill := []Kill{{Node: 0, At: time.Second, RestartAt: 3 * time.Second, PowerLoss: true}}
	r := npRun(t, npCfg(1, "rd", npNet(PowerLossSilent, 0), 200*time.Second, nil, kill...))
	wantFinalT(t, "keepalive after restart", r, 1, "reset n=0", 16, 16)
	wantTrace(t, "keepalive after restart", r, "keepalive answered by RST from restarted n0.0", true)

	for _, restart := range []time.Duration{4 * time.Second, 3500 * time.Millisecond} {
		// 3.5 s falls between the third retransmit (3.4 s) and the fourth
		// (5 s); a chain whose first wait were 400 ms would answer at 4 s.
		what := fmt.Sprintf("retransmit after restart at %v", restart)
		r = npRun(t, npCfg(1, "wr", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, Kill{Node: 0, At: time.Second, RestartAt: restart, PowerLoss: true}))
		wantFinalT(t, what, r, 1, "reset n=0 w1=ok", 5, 5)
		wantTrace(t, what, r, "retransmit answered by RST from restarted n0.0", true)
	}
}

// npRestart3 is n0's power loss at 1 s with a restart at 3 s.
var npRestart3 = Kill{Node: 0, At: time.Second, RestartAt: 3 * time.Second, PowerLoss: true}

// TestDialWriteDuringPowerOff: n0 loses power at 1 s and restarts at 3 s;
// n1 dials at 2 s and writes "x" at once, while its SYN is lost. Linux
// queues the byte in SYN_SENT and sends it after the connect: the SYN
// retransmit at about 3 s connects to the restarted n0, n0 reads "x", n1
// reads "hello", and nothing resets either side (no data retransmit chain
// was armed against the dead incarnation).
func TestDialWriteDuringPowerOff(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		r := npRun(t, npBound(t, npCfg(seed, "dialw", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, npRestart3)))
		wantFinalT(t, "dial+write", r, 1, "w=ok ok n=5", 3, 3)
		wantFinal(t, "dial+write", r, 0, `srv got="x" ok`)
		wantTrace(t, "dial+write", r, "lost (send 1)", true)
		wantTrace(t, "dial+write", r, "RST", false)
		wantTrace(t, "dial+write", r, "retransmit", false)
	}
}

// TestDialWriteSYNGiveUp: n0 loses power at 1 s and never restarts; n1 dials
// at 2 s and writes "x" at once. The held "x" follows every SYN send, and
// after the last SYN the connect fails with ETIMEDOUT 131 s after the first
// (virtual 133 s): the held "x" is dropped and nothing fires again (no
// RST reply, no data retransmit chain, no delivery). The Ctx bound makes a
// livelock of the held segment fail fast.
func TestDialWriteSYNGiveUp(t *testing.T) {
	for seed := uint64(1); seed <= 3; seed++ {
		r := npRun(t, npBound(t, npCfg(seed, "dialw", npNet(PowerLossSilent, 0), 400*time.Second, []string{"-at", "2s", "-linger", "30s"}, npPower...)))
		wantFinal(t, "dial+write give-up", r, 1, "w=ok n=0 then=timedout")
		wantTrace(t, "dial+write give-up", r, "FINAL w=ok timedout n=0 t=133", true)
		wantTrace(t, "dial+write give-up", r, "SYN timeout at n1.0", true)
		wantTrace(t, "dial+write give-up", r, "SYN to powered-off n0.0 lost (send 11)", true)
		wantTrace(t, "dial+write give-up", r, "RST to n1", false) // the exit RST to the dead n0 is not a reply
		wantTrace(t, "dial+write give-up", r, "retransmit", false)
		wantTrace(t, "dial+write give-up", r, "deliver", false)
	}
}

// TestDialHalfCloseDuringConnect: as TestDialWriteDuringPowerOff, but n1
// also shuts its write side right after the write, while the SYN is lost. The
// FIN is queued behind the SYN like the byte: n0 reads "x" and then EOF only
// once the connect at about 3 s is done, and the FIN reaches n0 after the
// SYN. (Linux moves a socket that calls shutdown(WR) in SYN_SENT to CLOSE
// and would drop the SYN retransmits and the byte; the sim keeps the connect
// going, see the Simplifications in docs/internal/record.md.)
func TestDialHalfCloseDuringConnect(t *testing.T) {
	r := npRun(t, npBound(t, npCfg(1, "dialh", npNet(PowerLossSilent, 0), 200*time.Second, []string{"-at", "2s"}, npRestart3)))
	wantFinalT(t, "dial+write+shutdown", r, 1, "w=ok h=ok ok n=5", 3, 3)
	wantFinal(t, "dial+write+shutdown", r, 0, `srv got="x" then=eof`)
	syn, fin := bytes.Index(r.Trace, []byte("SYN arrived at")), bytes.Index(r.Trace, []byte("FIN to n0."))
	if syn < 0 || fin < syn {
		t.Errorf("FIN to n0.0 at %d, SYN arrived at %d: want the FIN after the connect\n%s", fin, syn, tail(r.Trace, 30))
	}
}

// TestSYNStopsWithClient: n0 loses power at 1 s and restarts at 3 s; n1
// dials at 2 s, and its SYN is lost. If n1 closes the socket at once, or is
// killed or loses power at 2.5 s, the SYN retransmit at about 3 s is not
// sent: the restarted n0 never accepts (no phantom connection, no FINAL on
// n0), and the bytes n1 wrote are not delivered.
func TestSYNStopsWithClient(t *testing.T) {
	for _, c := range []struct {
		what, scen, stop string
		kills            []Kill
	}{
		{"close", "dialc", "n1.0 closed", []Kill{npRestart3}},
		{"kill", "dialw", "n1.0 dead", []Kill{npRestart3, {Node: 1, At: 2500 * time.Millisecond}}},
		{"power loss", "dialw", "n1.0 dead", []Kill{npRestart3, {Node: 1, At: 2500 * time.Millisecond, PowerLoss: true}}},
	} {
		r := npRun(t, npBound(t, npCfg(1, c.scen, npNet(PowerLossSilent, 0), 20*time.Second, []string{"-at", "2s", "-linger", "10s"}, c.kills...)))
		f, _ := finalsFor(t, r, 2)
		if got, ok := f[0]; ok {
			t.Errorf("%s: n0 FINAL %q, want none (no accept)\n%s", c.what, got, tail(r.Trace, 30))
		}
		wantTrace(t, c.what, r, "lost (send 1)", true)
		wantTrace(t, c.what, r, "SYN retransmit stopped: "+c.stop, true)
		wantTrace(t, c.what, r, "SYN arrived at", false)
		wantTrace(t, c.what, r, "deliver", false)
	}
}

// TestSYNRetransmitPartitioned: as TestDialDuringPowerOffRestart, with n0
// cut off from 2.5 s to 4.5 s. The SYN retransmits at about 3 and 4 s cross
// the partition and are lost (held or dropped mode alike); the one at about
// 5 s connects.
func TestSYNRetransmitPartitioned(t *testing.T) {
	for _, drops := range []bool{false, true} {
		nc := npNet(PowerLossSilent, 0)
		nc.PartitionDrops = drops
		nc.Partitions = []Partition{{From: 2500 * time.Millisecond, To: 4500 * time.Millisecond, Side: []int{0}}}
		what := fmt.Sprintf("partition drops=%v", drops)
		r := npRun(t, npCfg(1, "dial", nc, 200*time.Second, []string{"-at", "2s"}, npRestart3))
		wantFinalT(t, what, r, 1, "ok n=5", 5, 5)
		wantTrace(t, what, r, "SYN lost to partition (send 2)", true)
		wantTrace(t, what, r, "SYN lost to partition (send 3)", true)
		wantTrace(t, what, r, "SYN lost to partition (send 4)", false)
	}
}

// TestCheckNet: an unknown mode, a KeepAlive below -1, and a KeepAlive under
// PowerLossReset (where nothing reads it, yet it would enter the run id) are
// refused; the defaults and the Silent settings pass.
func TestCheckNet(t *testing.T) {
	for _, c := range []struct {
		nc NetConfig
		ok bool
	}{
		{NetConfig{}, true},
		{NetConfig{PowerLoss: PowerLossSilent}, true},
		{NetConfig{PowerLoss: PowerLossSilent, KeepAlive: 40 * time.Second}, true},
		{NetConfig{PowerLoss: PowerLossSilent, KeepAlive: -1}, true},
		{NetConfig{PowerLoss: PowerLossSilent, KeepAlive: -2}, false},
		{NetConfig{KeepAlive: 40 * time.Second}, false},
		{NetConfig{KeepAlive: -1}, false},
		{NetConfig{PowerLoss: PowerLossSilent + 1}, false},
		{NetConfig{PartitionDrops: true, PartDropGiveUp: time.Second}, true},
		{NetConfig{PartitionDrops: true, PartDropGiveUp: -time.Second}, false},
		{NetConfig{PartDropGiveUp: time.Second}, false},
		{NetConfig{RTO: time.Nanosecond}, true},
		{NetConfig{RTO: -time.Nanosecond}, false},
		{NetConfig{PartitionDrops: true, RTO: -time.Nanosecond}, false},
	} {
		if err := checkNet(c.nc); (err == nil) != c.ok {
			t.Errorf("checkNet(%+v) = %v, want ok %v", c.nc, err, c.ok)
		}
	}
}
