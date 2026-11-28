package host

import (
	"context"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// A plain kill that lands while the guest waits in a disk-call latency wait
// other than an fsync (Mode.WriteLat here) defers too, spelled "KILL
// (deferred: disk op)" and dying as "KILL (after disk op)" at the wait's end
// (the plan's fallback, the plan document (a): the immediate-kill
// case for a read or metadata wait is ungrounded, docs/grounding.md L1, so
// every disk-call wait defers). The guest is testdata/killfsync, the
// kill-during-fsync test's: with WriteLat set and FsyncLat 0, each record's
// write is the only wait, ending at its ACK.
//
// wlLat is the write latency of every run: each write waits in [10, 30) ms.
const wlLat = 20 * time.Millisecond

// wlRun runs the killfsync guest on two nodes for 700 ms with the write
// latency and a 30 s wall deadline.
func wlRun(t *testing.T, kills []Kill) *Result {
	t.Helper()
	killfsyncWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: 700 * time.Millisecond,
			Net:    DefaultNet(),
			Disk:   disk.Mode{WriteLat: wlLat},
			Kills:  kills,
			Args:   func(i int) []string { return []string{"-role", map[int]string{0: "server", 1: "client"}[i]} },
		},
		Harness: Harness{
			Ctx: ctx,
		},
	}
	r, err := Run(killfsyncWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// wlAck is the virtual time of n0.0's "ACK 8" in a fault-free run: record
// 8's write wait ends then (its fsync takes no time, FsyncLat 0).
func wlAck(t *testing.T) time.Duration {
	t.Helper()
	ls := kfFind(kfLines(wlRun(t, nil).Trace), "n0.0", "| ACK 8")
	if len(ls) != 1 {
		t.Fatalf("fault-free run: %d lines ACK 8", len(ls))
	}
	return ls[0].at
}

// TestKillWriteWaitDefers: at 3 instants inside record 8's write wait a
// plain kill is traced deferred with the disk-op spelling at its instant;
// the death comes at the wait's end ("KILL (after disk op)", not the fsync
// spellings); the guest never sees the write return (no ACK 8). A mutant
// that defers with the fsync spelling, kills at once, or dies as "after
// fsync" fails here.
func TestKillWriteWaitDefers(t *testing.T) {
	ack := wlAck(t)
	for _, k := range []time.Duration{ack - 9*time.Millisecond, ack - 4*time.Millisecond, ack - time.Millisecond} {
		t.Run(k.String(), func(t *testing.T) {
			r := wlRun(t, []Kill{{Node: 0, At: k}})
			ls := kfLines(r.Trace)
			if d := kfOne(t, ls, r.Trace, "n0.0", "KILL (deferred: disk op)"); d.at != k {
				t.Fatalf("deferred at %v, want %v", d.at, k)
			}
			death := kfOne(t, ls, r.Trace, "n0.0", "KILL (after disk op)")
			if death.at < k+time.Millisecond || death.at > ack {
				t.Fatalf("death at %v, want inside the wait (%v, %v]", death.at, k, ack)
			}
			for _, msg := range []string{"KILL (deferred: fsync in progress)", "KILL (after fsync)", "KILL", "| ACK 8"} {
				if n := len(kfFind(ls, "n0.0", msg)); n != 0 {
					t.Fatalf("%d lines %q of n0.0, want 0\n%s", n, msg, r.Trace)
				}
			}
		})
	}
}

// TestFaultLinesDiskOpKill: FaultLines normalises a kill deferred past a
// disk-op wait to "KILL" at its instant (like an fsync's) and does not count
// the death line ("KILL (after disk op)") as a fault.
func TestFaultLinesDiskOpKill(t *testing.T) {
	tr := []byte("1.000000000 n0.0  | x\n1.200000000 n0.0  KILL (deferred: disk op)\n1.500000000 n0.0  KILL (after disk op)\n1.500000000 n0.0  exit 137\n2.000000000 n0.0  | y\n")
	got := FaultLines(tr)
	want := []string{"1.200000000 n0.0 KILL"}
	if len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("FaultLines = %q, want %q", got, want)
	}
}
