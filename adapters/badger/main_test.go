// Package badgeradapter is the mangosim adapter for badger v4: a one-node
// key-value server whose acknowledged writes the checker requires to survive kills
// and power loss.
package badgeradapter

// Scenario tests: build the guest with the stock wasip1 toolchain and run it
// under the host (one badger server, one client node, -servers 1). The slow
// ones live in canary/, stop/ and recovery/ (a package is one test binary, and
// `go test ./...` runs the binaries in parallel).

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/sim"

	"badgeradapter/internal/harness"
)

func TestMain(m *testing.M) { harness.Main(m) }

// Fault-free: the workload really runs (puts acked, the dump reopen finds them
// all, the client reaches CLIENT DONE) and nothing is flagged.
func TestFaultFreeClean(t *testing.T) {
	out, r := harness.Run(t, 1, harness.Opts(t, 0, ""))
	if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("fault-free seed 1 not clean: %s / %v", r.Summary(), out.Report.Violations)
	}
	s := r.Stats
	if !s.Done || !s.Dumped || s.Acked == 0 || s.Puts == 0 || s.Effects < s.Acked {
		t.Fatalf("vacuous or incomplete run: %s", r.Summary())
	}
}

// Kill-only faults (process restarts, no power loss) never lose an acked put on
// the fixed build: the page cache survives a process kill.
func TestKillOnlyClean(t *testing.T) {
	o := harness.Opts(t, 4, "kill=3")
	for seed := uint64(1); seed <= 3; seed++ {
		if out, r := harness.Run(t, seed, o); !harness.Clean(out, r) {
			t.Fatalf("seed %d: %s / %v", seed, r.Summary(), r.Violations)
		}
	}
}

// Seeds 4 (-fs ext4) and 44 (posix) of the pre-flight argv were kv
// linearizability violations that came from the guest: an injected fsync EIO
// fails a put with HTTP 500 after badger has already applied it to the
// memtable, and the guest re-sent the same op id and value, so one logged write
// was applied twice. A failed or timed-out put now ends as kv.info and is never
// resent under its id. Both seeds are clean with the fix, as is seed 4 with the
// EIO at n0:1160 suppressed.
//
// Stream layout 2 moved the fault plans. Seed 44 (posix) now ends in a restart
// failure with no injected fault ("FATAL open /data: while opening memtables"),
// the strict model's power-loss class that 19 of posix seeds 1-40 hit at layout
// 1 and 16 at layout 2 (searches streams3f5-badger-put-main, -search). The posix
// case is now seed 6, the lowest of 1-80 that is clean, injects an EIO (n0:130,
// fsync ino=8) and has an unknown put (search streams3f5-badger-search).
func preflightOpts(t *testing.T, fs disk.FSProfile) sim.RaftOptions {
	o := harness.Opts(t, 4, "kill=3,power=3,slowdisk=1,clock=1")
	o.EIO = 0.0002
	o.FS = fs
	return o
}

func TestPutErrorIsUnknownNotRetried(t *testing.T) {
	cases := []struct {
		name string
		seed uint64
		fs   disk.FSProfile
		pick string
	}{
		{"seed4-ext4", 4, disk.FSExt4, ""},
		{"seed6-posix", 6, disk.FSPosix, ""},
		{"seed4-ext4-pick", 4, disk.FSExt4, "n0:1160=ok"},
	}
	for _, c := range cases {
		o := preflightOpts(t, c.fs)
		if c.pick != "" {
			if err := host.PickFlag(&o.Picks)(c.pick); err != nil {
				t.Fatal(err)
			}
		}
		out, r := harness.Run(t, c.seed, o)
		if out.Bad() || !r.OK() || len(r.Warnings) != 0 {
			t.Errorf("%s: %s / %v / %v", c.name, r.Summary(), r.Violations, out.Report.Violations)
		}
		// No op id is invoked twice: a resend would show as a second kv.inv.
		seen := map[string]bool{}
		putOp, unknown := map[string]bool{}, 0
		for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
			if i := strings.Index(ln, "EV kv.inv "); i >= 0 {
				f := strings.Fields(ln[i:])
				id := f[2]
				if seen[id] {
					t.Errorf("%s: op %s invoked twice", c.name, id)
				}
				seen[id] = true
				putOp[strings.TrimPrefix(id, "id=")] = strings.Contains(ln[i:], " op=put ")
			}
		}
		for _, ln := range strings.Split(string(out.Result.Trace), "\n") {
			if i := strings.Index(ln, "EV kv.info "); i >= 0 {
				if f := strings.Fields(ln[i:]); putOp[strings.TrimPrefix(f[2], "id=")] {
					unknown++
				}
			}
		}
		if len(seen) == 0 {
			t.Errorf("%s: no kv.inv in the trace (vacuous)", c.name)
		}
		// The case must have happened: a put whose outcome is unknown (kv.info). Without one the
		// no-resend assertion above holds for any client. At stream layout 2 the cases have 55, 27 and 55.
		t.Logf("%s: %d ops, %d unknown puts", c.name, len(seen), unknown)
		if unknown == 0 {
			t.Errorf("%s: no put ended as kv.info, so the no-resend check is vacuous (the seed no longer reaches an unknown put?)", c.name)
		}
	}
}

// Same seed, same trace hash, with faults on.
func TestReplayDeterministic(t *testing.T) {
	o := harness.Opts(t, 4, "kill=3,power=3,slowdisk=1")
	a, _ := harness.Run(t, 2, o)
	b, _ := harness.Run(t, 2, o)
	if a.Result.TraceHash != b.Result.TraceHash {
		t.Fatalf("trace hashes differ: %s vs %s", a.Result.TraceHash, b.Result.TraceHash)
	}
}
