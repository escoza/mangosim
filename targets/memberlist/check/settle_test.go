package check

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- the settle window per gone member (goneAtEnd) ---

// leaveAt10 has node l begin its graceful leave at 10 s (LEAVE start, its own
// state=left at incarnation 0). restart says how that ends: "" completes the
// leave (LEFT, STAYOUT by the leaver itself); "stayout" is killed at 11 s,
// before LEFT, and restarted as incarnation 1, which prints STAYOUT at 13 s;
// "silent" is the same restart but the run ends before it prints anything —
// the leftAt case, gone although its last process runs.
func leaveAt10(b *tb, l int, restart string) *tb {
	w := fmt.Sprintf("n%d.0", l)
	b.host(10*time.Second, w, "| LEAVE start").
		host(10*time.Second, w, fmt.Sprintf("| EVENT leave node%d state=left inc=0", l))
	switch restart {
	case "":
		b.host(10*time.Second, w, "| LEFT").host(10*time.Second, w, "| STAYOUT")
	case "stayout", "silent":
		b.host(11*time.Second, w, "exit 137").host(12*time.Second, fmt.Sprintf("n%d.1", l), "spawn")
		if restart == "stayout" {
			b.host(13*time.Second, fmt.Sprintf("n%d.1", l), "| STAYOUT")
		}
	}
	return b
}

// tellLeave has every server but l relay the leave at 10.5 s.
func tellLeave(b *tb, l, servers int) *tb {
	for n := 0; n < servers; n++ {
		if n != l {
			b.host(10500*time.Millisecond, fmt.Sprintf("n%d.0", n), fmt.Sprintf("| EVENT leave node%d state=left inc=0", l))
		}
	}
	return b
}

// The settle window per count and kind of gone member, at the tb knobs
// (probe_interval=1s, probe_timeout=500ms, suspicion 24 s, push_pull 30 s,
// reconnect 2 s): settle = max(push_pull, (n-1-g)*interval +
// g*max(8*interval, probe_timeout) + suspicion) + reconnect + interval, with
// g = servers - live. Every row also pins the complement itself
// (Stats.Gone == servers - Stats.Live): gone and live come from the one
// goneAtEnd predicate, so the window's input cannot drift from the set
// convergence judges.
func TestSettleGone(t *testing.T) {
	for _, row := range []struct {
		name         string
		servers      int
		probeTimeout string // "" = the cfgLine 500ms
		build        func(b *tb)
		settle       time.Duration
		live         int
		clean        bool
	}{
		{"g=0 nobody gone", 3, "", func(b *tb) {}, 33 * time.Second, 3, true},
		{"g=1 leaver", 3, "", func(b *tb) {
			leaveAt10(b, 2, "")
			tellLeave(b, 2, 3)
			b.dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0, 1).listAt(59*time.Second, "n1.0", 0, 1)
		}, 36 * time.Second, 2, true},
		{"g=1 exited", 3, "", func(b *tb) {
			b.host(20*time.Second, "n2.0", "exit 137")
			b.dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0, 1).listAt(59*time.Second, "n1.0", 0, 1)
		}, 36 * time.Second, 2, true},
		{"g=1 restarted leaver, STAYOUT printed", 3, "", func(b *tb) {
			leaveAt10(b, 2, "stayout")
			tellLeave(b, 2, 3)
			b.dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0, 1).listAt(59*time.Second, "n1.0", 0, 1)
		}, 36 * time.Second, 2, true},
		{"g=1 restarted leaver, run ends before STAYOUT", 3, "", func(b *tb) {
			leaveAt10(b, 2, "silent")
			tellLeave(b, 2, 3)
			b.dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0, 1).listAt(59*time.Second, "n1.0", 0, 1)
		}, 36 * time.Second, 2, true},
		{"g=1 killed while writing the leave marker", 3, "", func(b *tb) {
			// The guest fsyncs the marker before it prints LEAVE start (guest
			// leave(): mark, then the line), so a kill in that window leaves a
			// node that stays out with no LEAVE start in the trace: only the
			// stayout arm makes it gone, leftAt has nothing.
			b.host(10*time.Second, "n2.0", "exit 137")
			b.host(11*time.Second, "n2.1", "spawn").host(12*time.Second, "n2.1", "| STAYOUT")
			b.dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0, 1).listAt(59*time.Second, "n1.0", 0, 1)
		}, 36 * time.Second, 2, true},
		{"g=2 leaver and exited", 3, "", func(b *tb) {
			leaveAt10(b, 2, "")
			tellLeave(b, 2, 3)
			b.host(20*time.Second, "n1.0", "exit 137")
			b.dropAt(59*time.Second, "n1.0").dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0)
		}, 43 * time.Second, 1, true},
		{"g=1 leaver, probe_timeout=9s", 3, "9s", func(b *tb) {
			leaveAt10(b, 2, "")
			tellLeave(b, 2, 3)
			b.dropAt(59*time.Second, "n2.0").listAt(59*time.Second, "n0.0", 0, 1).listAt(59*time.Second, "n1.0", 0, 1)
		}, 37 * time.Second, 2, true},
		{"g=2 leaver and crashed, n=5", 5, "", func(b *tb) {
			leaveAt10(b, 4, "")
			tellLeave(b, 4, 5)
			b.host(20*time.Second, "n3.0", "exit 137")
			b.dropAt(59*time.Second, "n3.0").dropAt(59*time.Second, "n4.0")
			b.listAt(59*time.Second, "n0.0", 0, 1, 2).listAt(59*time.Second, "n1.0", 0, 1, 2).listAt(59*time.Second, "n2.0", 0, 1, 2)
		}, 45 * time.Second, 3, true},
		{"g=n-1, n=5", 5, "", func(b *tb) {
			leaveAt10(b, 4, "")
			tellLeave(b, 4, 5)
			for _, n := range []int{1, 2, 3} {
				b.host(20*time.Second, fmt.Sprintf("n%d.0", n), "exit 137")
				b.dropAt(59*time.Second, fmt.Sprintf("n%d.0", n))
			}
			b.dropAt(59*time.Second, "n4.0").listAt(59*time.Second, "n0.0", 0)
		}, 59 * time.Second, 1, false}, // After = 10 s + 59 s > end: inconclusive, stats only
	} {
		t.Run(row.name, func(t *testing.T) {
			b := tbN(row.servers)
			if row.probeTimeout != "" {
				old := "| " + cfgLine
				np := "| " + strings.Replace(cfgLine, "probe_timeout=500ms", "probe_timeout="+row.probeTimeout, 1)
				for i := range b.lines {
					b.lines[i].text = strings.Replace(b.lines[i].text, old, np, 1)
				}
			}
			row.build(b)
			r := Check(b.bytes(), Config{Servers: row.servers})
			if r.Stats.Settle != row.settle || r.Stats.Live != row.live || r.Stats.Gone != row.servers-row.live {
				t.Fatalf("settle=%v live=%d gone=%d, want settle=%v live=%d gone=%d: %s",
					r.Stats.Settle, r.Stats.Live, r.Stats.Gone, row.settle, row.live, row.servers-row.live, r.Summary())
			}
			if row.clean {
				wantClean(t, r)
			}
		})
	}
}

// gone is the complement of the live set on every recorded trace too (all
// memberlist traces are 5-server): both come from the one goneAtEnd
// predicate, so what sizes the settle window is exactly what convergence does
// not judge.
func TestGoneLiveComplement(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("..", "testdata", "*.txt.gz"))
	if err != nil || len(names) == 0 {
		t.Fatalf("glob testdata: %v (%d traces)", err, len(names))
	}
	for _, name := range names {
		r := Check(load(t, path.Base(name)), Config{Servers: 5})
		if r.Stats.Gone != 5-r.Stats.Live {
			t.Errorf("%s: gone=%d live=%d, want gone=5-live: %s", path.Base(name), r.Stats.Gone, r.Stats.Live, r.Summary())
		}
	}
}
