package check

// Regression and boundary tests for powerLosses's final-incarnation serve time
// (live = listen[final]) and keptHistory's completion of recovered writes
// (recoveredBefore pinned in kept as well as preKillHistory).

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestPowerLossesLive checks powerLosses's live return value on the final
// incarnation: its first listen marker when it stayed up to the stop (no exit
// or exit 137), and math.MaxInt64 when it never listened, was killed, or
// self-exited.
func TestPowerLossesLive(t *testing.T) {
	const max64 = math.MaxInt64
	for _, c := range []struct {
		name string
		tr   string
		want int64
	}{
		{
			name: "host listen after spawn",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n",
			want: 2_000_000_000,
		},
		{
			name: "first of two listen lines",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n3.000000000 n0.0  listen n0:8081 fd=21\n",
			want: 2_000_000_000,
		},
		{
			name: "guest SERVER up marker alone",
			tr:   "1.000000000 n0.0  spawn\n2.500000000 n0.0  | SERVER up nosync false\n",
			want: 2_500_000_000,
		},
		{
			name: "normal sim stop exit 137",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n9.000000000 n0.0  exit 137\n",
			want: 2_000_000_000,
		},
		{
			name: "normal sim stop exit 137 with trailing space",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n9.000000000 n0.0  exit 137 \n",
			want: 2_000_000_000,
		},
		{
			name: "spawn without listen",
			tr:   "1.000000000 n0.0  spawn\n9.000000000 n0.0  exit 137\n",
			want: max64,
		},
		{
			name: "killed final incarnation",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n5.000000000 n0.0  KILL\n5.000000000 n0.0  exit 137\n",
			want: max64,
		},
		{
			name: "power-lost final incarnation",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n5.000000000 n0.0  KILL (power loss)\n5.000000000 n0.0  exit 137\n",
			want: max64,
		},
		{
			name: "self-exited exit 1",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n5.000000000 n0.0  exit 1\n",
			want: max64,
		},
		{
			name: "self-exited exit 2",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n5.000000000 n0.0  exit 2\n",
			want: max64,
		},
		{
			name: "self-exited exit 0",
			tr:   "1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n5.000000000 n0.0  exit 0\n",
			want: max64,
		},
		{
			name: "no server lines",
			tr:   "1.000000000 n1.0  spawn\n",
			want: max64,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, got := powerLosses([]byte(c.tr), 1)
			if got != c.want {
				t.Fatalf("powerLosses live = %d, want %d", got, c.want)
			}
		})
	}
}

// TestReadBeforeSyncRefusedBeforeFinalListen checks that a refused write
// between the final incarnation's spawn and its listen line cannot excuse a
// corrupted final read on the recorded seed 844682 trace. n0.3 spawns at
// 13.185632331 and listens at 13.972131257 (after pebble.Open WAL replay and
// flush, pebble v2.1.7 open.go:494-537, adapters/pebble/guest/main.go:328-337);
// c2-227 (del k0 at 13.384014170) was refused with ECONNREFUSED (kv.info) and
// never reached Pebble. Mutating f-0 to return k0 absent must stay a
// violation.
func TestReadBeforeSyncRefusedBeforeFinalListen(t *testing.T) {
	base := string(load(t, "read-before-sync-prekill-seed844682.txt.gz"))
	wantExcused(t, "seed 844682 unmodified control", Check([]byte(base), Config{Servers: 1}))

	const f0 = "n1.0  | EV kv.ok id=f-0 val=c0-319.1\n"
	if strings.Count(base, f0) != 1 {
		t.Fatalf("fixture changed: f-0 line not found once")
	}
	bug := strings.Replace(base, f0, "n1.0  | EV kv.ok id=f-0\n", 1)
	wantNotExcused(t, "bug: final read of k0 absent with refused pre-listen delete c2-227", Check([]byte(bug), Config{Servers: 1}))

	var kept []string
	for _, l := range strings.SplitAfter(bug, "\n") {
		if strings.Contains(l, " id=c2-227 ") || strings.HasSuffix(l, " id=c2-227\n") {
			continue
		}
		kept = append(kept, l)
	}
	ctl := strings.Join(kept, "")
	wantLen := len(bug) - len("13.384014170 n1.0  | EV kv.inv id=c2-227 op=put key=k0 del=1\n") - len("13.384014170 n1.0  | EV kv.info id=c2-227\n")
	if len(ctl) != wantLen {
		t.Fatalf("control: want exactly c2-227's two lines removed")
	}
	wantNotExcused(t, "positive control: same with refused delete c2-227 removed", Check([]byte(ctl), Config{Servers: 1}))
}

// finalListenTr builds a synthetic trace testing the final incarnation's live
// boundary: n0.0 loses c9-3 (read by g) at a power loss; n0.1 spawns and (per
// mode: "host", "guest", "none") listens 1 ms later; a pending delete d9 of k9
// (not in the dump) is invoked off from that listen instant; the final read of
// k9 returns absent (only d9 kept in kept can explain it); n0.1 finishes with
// exitLine (default "exit 137").
func finalListenTr(off time.Duration, mode, exitLine string) []byte {
	ms := time.Millisecond
	r := newRV().ack("c8-1", "k9", false).ack("a9", "k9", false).put("c9-3", "k9", false).read("g", "k9", "c9-3").kill()
	r.inc, r.restarted = 1, true
	r.raw("n0.1", "spawn")
	marker := func() {
		switch mode {
		case "host":
			r.raw("n0.1", "listen n0:8080 fd=20")
		case "guest":
			r.raw("n0.1", "| SERVER up nosync false")
		default:
			r.raw("n0.1", "| SERVER open done")
		}
	}
	if off < 0 {
		r.after(ms).put("d9", "k9", true).after(-off)
		marker()
	} else {
		r.after(ms)
		marker()
		r.after(off).put("d9", "k9", true)
	}
	if mode == "host" {
		r.raw("n0.1", "| SERVER up nosync false")
	}
	r.read("h", "k9", "a9")
	r.last["k9"] = "" // final read returns absent: only d9 in kept can explain it
	b := r.done()
	if exitLine != "" && exitLine != "exit 137" {
		b = []byte(strings.Replace(string(b), "n0.1  exit 137\n", "n0.1  "+exitLine+"\n", 1))
	}
	return b
}

// TestReadBeforeSyncFinalListenBoundaries pins both sides of live = listen[final]
// (host and guest markers), a final incarnation with no listen marker, and a
// final incarnation that self-exited.
func TestReadBeforeSyncFinalListenBoundaries(t *testing.T) {
	ns := time.Nanosecond
	ex := "1 pending put(s) and the 1 get(s)"
	runRV(t, map[string]rvRow{
		"host: delete 1 ns before final listen":     {tr: finalListenTr(-ns, "host", ""), only: true},
		"host: delete at final listen instant":      {tr: finalListenTr(0, "host", ""), excused: true, counts: ex},
		"host: delete 1 ns after final listen":      {tr: finalListenTr(ns, "host", ""), excused: true, counts: ex},
		"guest: delete 1 ns before final listen":    {tr: finalListenTr(-ns, "guest", ""), only: true},
		"guest: delete at final listen instant":     {tr: finalListenTr(0, "guest", ""), excused: true, counts: ex},
		"no listen marker on final incarnation":     {tr: finalListenTr(ns, "none", ""), only: true},
		"final incarnation self-exited with exit 1": {tr: finalListenTr(ns, "host", "exit 1")},
		"final incarnation self-exited with exit 2": {tr: finalListenTr(ns, "host", "exit 2")},
		"final incarnation self-exited with exit 0": {tr: finalListenTr(ns, "host", "exit 0"), only: true},
	})
}

// recKeptTr builds the recovered-write vs kept split-brain shape: c8-1 acked
// in n0.0; w (delete of k9 if del, else set k9=w) invoked in n0.0 and
// completed per status ("ok" acked, "info" + durable, or "" pending + durable);
// n0.0 killed -9; n0.1 loses c9-1 (read by h) — plus, when del, lost d1 with
// g1("") and g2("") so preKillHistory needs w before n0.1 — and suffers a
// power loss; n0.2's g3 reads g3Val.
func recKeptTr(del bool, status, g3Val string) []byte {
	r := newRV().ack("c8-1", "k9", false).put("w", "k9", del)
	switch status {
	case "ok":
		r.end("w", "ok")
	case "info":
		r.end("w", "info").survive("w")
	default:
		r.survive("w")
	}
	r.killed("n0.0", "KILL")
	r.restart()
	if del {
		r.put("d1", "k9", true).read("g1", "k9", "").put("c9-1", "k9", false).read("h", "k9", "c9-1").read("g2", "k9", "")
	} else {
		r.put("c9-1", "k9", false).read("h", "k9", "c9-1")
	}
	return r.kill().restart().read("g3", "k9", g3Val).done()
}

// recKeptLegalTr builds a legal recovered-write trace that the generic kit
// flags (so readBeforeSyncExcuse runs and must excuse it): c8-1 acked; w
// (delete if del, else set k9=w) durable and unacked (status "info" or "") in
// n0.0; n0.0 killed -9; n0.1 reads w's effect (g1), then loses c9-1 (read by
// h) at a power loss; n0.2 reads w's effect again (g3). Without the excuse,
// g1 -> h("c9-1") -> g3 requires w to apply twice, so the kit flags it.
func recKeptLegalTr(del bool, status string) []byte {
	wVal := "w"
	if del {
		wVal = ""
	}
	r := newRV().ack("c8-1", "k9", false).put("w", "k9", del)
	if status != "" {
		r.end("w", status)
	}
	r.survive("w").killed("n0.0", "KILL")
	return r.restart().read("g1", "k9", wVal).put("c9-1", "k9", false).read("h", "k9", "c9-1").
		kill().restart().read("g3", "k9", wVal).done()
}

// recKeptTieTr tests keptHistory's exact completion instant (at-1 vs at) and
// earliest-loss selection: w (durable kv.info delete of k9) in n0.0; n0.0
// killed -9; w2 (set k9=w2, acked in the final incarnation) invoked off from
// n0.1's first line (0 = at n0.1.first, -1ns = 1 ns before it). With twoLosses,
// n0.2 also excuses a lost write on k9 before its own power loss, so w is
// recoveredBefore both n0.1 and n0.2. In the final incarnation, w2 is acked
// and g3 reads k9 absent (only linearizable if w can be ordered after w2).
func recKeptTieTr(off time.Duration, twoLosses bool) []byte {
	ms := time.Millisecond
	r := newRV().ack("c8-1", "k9", false).put("w", "k9", true).end("w", "info").survive("w")
	r.killed("n0.0", "KILL")
	r.inc, r.restarted = 1, true
	if off < 0 {
		r.after(ms).put("w2", "k9", false).after(-off).raw("n0.1", "spawn")
	} else {
		r.after(ms).raw("n0.1", "spawn")
		r.after(off).put("w2", "k9", false)
	}
	r.after(ms).say("n0.1", "SERVER up nosync false")
	r.read("g1", "k9", "").put("c9-1", "k9", false).read("h", "k9", "c9-1").kill()
	if twoLosses {
		r.restart().put("c9-2", "k9", false).read("h2", "k9", "c9-2").kill()
	}
	r.restart().end("w2", "ok").read("g3", "k9", "")
	r.last["k9"] = ""
	return r.done()
}

// TestReadBeforeSyncRecoveredWritePinnedInKept checks that a durable unacked
// write completed at p.first by preKillHistory (recoveredBefore) is also
// completed before p.first in kept, so it cannot float past a post-recovery
// read or a write invoked at p.first.
func TestReadBeforeSyncRecoveredWritePinnedInKept(t *testing.T) {
	ns := time.Nanosecond
	dupInfo := func() []byte {
		base := string(recKeptLegalTr(true, "info"))
		const line = " | EV kv.info id=w\n"
		idx := strings.Index(base, line)
		if idx < 0 {
			t.Fatalf("fixture lacks %q", line)
		}
		// Duplicate w's kv.info at the same timestamp: malformed trace must not be excused.
		nl := strings.LastIndex(base[:idx], "\n") + 1
		full := base[nl : idx+len(line)]
		return []byte(base[:idx+len(line)] + full + base[idx+len(line):])
	}
	infoBeforeInv := func() []byte {
		r := newRV().ack("c8-1", "k9", false).end("w", "info").put("w", "k9", true).survive("w")
		r.killed("n0.0", "KILL")
		return r.restart().read("g1", "k9", "").put("c9-1", "k9", false).read("h", "k9", "c9-1").
			kill().restart().read("g3", "k9", "").done()
	}
	runRV(t, map[string]rvRow{
		"bug: durable kv.info delete recovered by n0.1, n0.2 reads stale c8-1":   {tr: recKeptTr(true, "info", "c8-1"), only: true},
		"positive control: same, delete acked":                                   {tr: recKeptTr(true, "ok", "c8-1"), only: true},
		"bug: durable pending delete recovered by n0.1, n0.2 reads stale c8-1":   {tr: recKeptTr(true, "", "c8-1"), only: true},
		"bug: durable kv.info set recovered by n0.1, n0.2 reads stale c8-1":      {tr: recKeptTr(false, "info", "c8-1"), only: true},
		"legal control: durable kv.info delete recovered, n0.2 reads absent":     {tr: recKeptLegalTr(true, "info"), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"legal control: durable pending delete recovered, n0.2 reads absent":     {tr: recKeptLegalTr(true, ""), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"legal control: durable kv.info set recovered, n0.2 reads w":             {tr: recKeptLegalTr(false, "info"), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"tie boundary: write invoked at n0.1.first cannot precede recovered w":   {tr: recKeptTieTr(0, false), only: true},
		"tie control: write invoked 1 ns before n0.1.first concurrent with w":    {tr: recKeptTieTr(-ns, false), excused: true, counts: "1 pending put(s) and the 1 get(s)"},
		"two losses: earliest p.first pins w ahead of write invoked at p1.first": {tr: recKeptTieTr(0, true), only: true},
		"malformed: duplicate kv.info on recovered write refuses the excuse":     {tr: dupInfo(), only: true},
		"malformed: kv.info before kv.inv on recovered write refuses the excuse": {tr: infoBeforeInv(), only: true},
	})
	r := check(t, infoBeforeInv())
	wantNotExcused(t, "kv.info before kv.inv warning", r)
	if !slices.ContainsFunc(r.Warnings, func(w string) bool {
		return strings.Contains(w, `kv.info for unknown or completed id "w"`)
	}) {
		t.Fatalf("kv.info before kv.inv: want kit warning for id w, got warnings %v", r.Warnings)
	}
}

// recSecondLossTr builds the second-loss-only recovered-write shape: n0.0's
// power loss excuses a lost write on k5 only; w (durable unacked delete of k9)
// is invoked in n0.1, which a kill -9 ends; n0.2 loses d1 and c9-1 on k9 at
// its power loss; n0.3 reads g3Val. w is recoveredBefore only the second power
// loss (n0.2), not the first (n0.0).
func recSecondLossTr(g3Val string) []byte {
	r := newRV().ack("c5-0", "k5", false).put("c5-1", "k5", false).read("h5", "k5", "c5-1").kill().restart()
	r.ack("c8-1", "k9", false).put("w", "k9", true).end("w", "info").survive("w")
	r.killed("n0.1", "KILL")
	r.restart()
	r.put("d1", "k9", true).read("g1", "k9", "").put("c9-1", "k9", false).read("h", "k9", "c9-1").read("g2", "k9", "")
	return r.kill().restart().read("g3", "k9", g3Val).done()
}

// TestReadBeforeSyncRecoveredAtSecondLoss checks that recoveredAt visits every
// power loss, not only the first: a durable unacked write recovered only before
// a later power loss must still be pinned in kept (review #1905 r1 B1).
func TestReadBeforeSyncRecoveredAtSecondLoss(t *testing.T) {
	runRV(t, map[string]rvRow{
		"second loss only: stale c8-1 after recovered delete": {tr: recSecondLossTr("c8-1"), only: true},
		"second loss only: legal absent read":                 {tr: recSecondLossTr(""), excused: true, counts: "3 pending put(s) and the 4 get(s)"},
	})
}
