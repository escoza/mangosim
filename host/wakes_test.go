package host

import (
	"bytes"
	"strings"
	"testing"
)

// S2: wake statistics only observe. A run with Config.Wakes has the same
// trace as one without, on both the slow and the fast (pooled) path, and the
// counters add up.
func TestWakeStatsKeepTrace(t *testing.T) {
	for _, fast := range []bool{false, true} {
		c0 := cfg(11, false, true)
		c0.Fast = fast
		base := run(t, c0)
		w := &WakeStats{}
		c := cfg(11, false, true)
		c.Fast, c.Wakes = fast, w
		got := run(t, c)
		if got.TraceHash != base.TraceHash {
			t.Fatalf("fast=%v: wake stats changed the trace: %s vs %s", fast, got.TraceHash, base.TraceHash)
		}
		if w.Runs != 1 || w.Polls == 0 || w.Blocked == 0 {
			t.Fatalf("fast=%v: runs=%d polls=%d blocked=%d", fast, w.Runs, w.Polls, w.Blocked)
		}
		if w.Immediate+w.Blocked != w.Polls {
			t.Fatalf("immediate %d + blocked %d != polls %d", w.Immediate, w.Blocked, w.Polls)
		}
		if w.WokeTimer+w.WokeFD+w.WokeBoth > w.Blocked {
			t.Fatalf("more wake reasons (%d) than blocking polls (%d)", w.WokeTimer+w.WokeFD+w.WokeBoth, w.Blocked)
		}
		var req, slept int64
		for i := range w.ReqHist {
			req += w.ReqHist[i]
			slept += w.WaitHist[i]
		}
		if req != w.Blocked {
			t.Fatalf("requested-timeout histogram has %d entries, want %d", req, w.Blocked)
		}
		if w.Segs == 0 || w.Calls["poll_oneoff"] != w.Polls {
			t.Fatalf("segs=%d poll_oneoff calls=%d polls=%d", w.Segs, w.Calls["poll_oneoff"], w.Polls)
		}
		var buf bytes.Buffer
		w.Report(&buf)
		if !strings.Contains(buf.String(), "poll_oneoff:") {
			t.Fatalf("report: %s", buf.String())
		}
		t.Logf("fast=%v slept-histogram entries=%d\n%s", fast, slept, buf.String())
	}
}

func TestWakeBucket(t *testing.T) {
	for d, want := range map[int64]int{-5: 0, 0: 0, 999: 1, 1000: 2, 999_999: 4, 1_000_000: 5, 5e9: 8} {
		if got := wakeBucket(d); got != want {
			t.Errorf("wakeBucket(%d) = %d, want %d", d, got, want)
		}
	}
}
