package checker

import (
	"slices"
	"strings"
	"testing"
)

// TestRetryCutoffLegMatrix flips each leg of legs.isRetryCutoff alone (review
// #2023 r3 B1 and B2) and reads the verdict through lastNonCutoffIncarnations,
// the path CheckKit and RestartFailedIncarnations use: node 0's last
// incarnation is 0 when the trailing n0.1 is a mid-retry cutoff and 1 when it
// is not. Each row is the control chain (spawn, two disk-backed RETRY lines
// 500 ms apart, exit 137 at StopAt) or the no-RETRY control (spawn, one disk
// error, exit 137 at StopAt) with one leg changed; the boundary rows pair the
// exact bound (cutoff) with 1 ns past it (not).
func TestRetryCutoffLegMatrix(t *testing.T) {
	const (
		spawn = " n0.1  spawn"
		eio   = " n0.1  disk: EIO open /data/bucket.Meta"
		retry = " n0.1  | RETRY open try 1 after open /data: I/O error"
		x137  = " n0.1  exit 137"
	)
	// chain is n0.1's lines; an empty instant drops that line.
	chain := func(sp, d1, r1, d2, r2, ex string) []string {
		var out []string
		for _, l := range [][2]string{{sp, spawn}, {d1, eio}, {r1, retry}, {d2, eio}, {r2, retry}, {ex, x137}} {
			if l[0] != "" {
				out = append(out, l[0]+l[1])
			}
		}
		return out
	}
	ctl := chain("19.000000000", "19.000000000", "19.000000000", "19.500000000", "19.500000000", "20.000000000")
	noRetry := func(sp, d, ex string) []string { return chain(sp, d, "", "", "", ex) }
	plus := func(base []string, extra ...string) []string { return append(slices.Clone(base), extra...) }
	for _, tc := range []struct {
		name   string   // the leg flipped
		lines  []string // n0.1's trace lines
		end    string   // instant of the run's last line (StopAt)
		cutoff bool     // true when n0.1 must read as a mid-retry cutoff
	}{
		{"control: backed RETRY chain at StopAt", ctl, "20.000000000", true},
		{"control: no RETRY, disk error at StopAt", noRetry("19.500000000", "19.700000000", "20.000000000"), "20.000000000", true},
		{"control: host kill before StopAt", plus(ctl, "20.000000000 n0.1  KILL"), "21.000000000", true},
		{"served", plus(ctl, "19.600000000 n0.1  | SERVER up sync true seg 65536"), "20.000000000", false},
		{"EV line", plus(ctl, "19.600000000 n0.1  | EV note note=x"), "20.000000000", false},
		{"FATAL", plus(ctl, "19.999000000 n0.1  | FATAL open /data: I/O error"), "20.000000000", false},
		{"FAILSTOP", plus(ctl, "19.999000000 n0.1  | FAILSTOP open /data: I/O error"), "20.000000000", false},
		// The other exit comes before the exit 137 in trace order, or at
		// StopAt after it, so the 137's own instant leg cannot reject it.
		{"exit 2 before exit 137", plus(ctl[:len(ctl)-1], "19.800000000 n0.1  exit 2", ctl[len(ctl)-1]), "20.000000000", false},
		{"exit 0 before exit 137", plus(ctl[:len(ctl)-1], "19.800000000 n0.1  exit 0", ctl[len(ctl)-1]), "20.000000000", false},
		{"exit 2 at StopAt after exit 137", plus(ctl, "20.000000000 n0.1  exit 2"), "20.000000000", false},
		{"no exit", ctl[:len(ctl)-1], "20.000000000", false},
		{"137 neither at StopAt nor at a kill", ctl, "21.000000000", false},
		{"137 with a kill at another instant", plus(ctl, "19.900000000 n0.1  KILL"), "21.000000000", false},
		{"no spawn line", ctl[1:], "20.000000000", false},
		{"no spawn line, chain within 1s of t=0", chain("", "0.000000000", "0.000000000", "0.500000000", "0.500000000", "1.000000000"), "1.000000000", false},
		{"control: chain within 1s of t=0", chain("0.000000000", "0.000000000", "0.000000000", "0.500000000", "0.500000000", "1.000000000"), "1.000000000", true},
		{"spawn to first RETRY exactly 1s", chain("18.000000000", "19.000000000", "19.000000000", "19.500000000", "19.500000000", "20.000000000"), "20.000000000", true},
		{"spawn to first RETRY 1s+1ns (hung)", chain("17.999999999", "19.000000000", "19.000000000", "19.500000000", "19.500000000", "20.000000000"), "20.000000000", false},
		{"RETRY to RETRY exactly 1s", chain("18.500000000", "18.500000000", "18.500000000", "19.500000000", "19.500000000", "20.000000000"), "20.000000000", true},
		{"RETRY to RETRY 1s+1ns", chain("18.499999999", "18.499999999", "18.499999999", "19.500000000", "19.500000000", "20.000000000"), "20.000000000", false},
		{"last RETRY to exit exactly 1s", chain("19.000000000", "19.000000000", "19.000000000", "19.500000000", "19.500000000", "20.500000000"), "20.500000000", true},
		{"last RETRY to exit 1s+1ns", chain("19.000000000", "19.000000000", "19.000000000", "19.500000000", "19.500000000", "20.500000001"), "20.500000001", false},
		{"disk exactly 300ms before RETRY", chain("19.000000000", "19.000000000", "19.000000000", "19.200000000", "19.500000000", "20.000000000"), "20.000000000", true},
		{"disk 300ms+1ns before RETRY", chain("19.000000000", "19.000000000", "19.000000000", "19.199999999", "19.500000000", "20.000000000"), "20.000000000", false},
		// RETRYs 200 ms apart, so only the strict "after the previous
		// RETRY" leg rejects a disk error at the previous RETRY's instant.
		{"RETRYs 200ms apart, each backed", chain("19.000000000", "19.000000000", "19.000000000", "19.100000000", "19.200000000", "20.000000000"), "20.000000000", true},
		{"RETRY's disk at the previous RETRY's instant", chain("19.000000000", "19.000000000", "19.000000000", "19.000000000", "19.200000000", "20.000000000"), "20.000000000", false},
		{"first RETRY's disk 1ns before spawn", chain("19.000000000", "18.999999999", "19.000000000", "19.500000000", "19.500000000", "20.000000000"), "20.000000000", false},
		{"RETRY's disk 1ns after it", chain("19.000000000", "19.000000000", "19.000000000", "19.500000001", "19.500000000", "20.000000000"), "20.000000000", false},
		{"second RETRY unbacked", chain("19.000000000", "19.000000000", "19.000000000", "", "19.500000000", "20.000000000"), "20.000000000", false},
		{"first RETRY unbacked", chain("19.000000000", "", "19.000000000", "19.500000000", "19.500000000", "20.000000000"), "20.000000000", false},
		{"no disk error at all", chain("19.000000000", "", "19.000000000", "", "19.500000000", "20.000000000"), "20.000000000", false},
		// Pins the strict rt > exit leg: a RETRY at the exit's instant still belongs to the chain.
		{"second RETRY at the exit's instant", chain("19.000000000", "19.000000000", "19.000000000", "19.800000000", "20.000000000", "20.000000000"), "20.000000000", true},
		{"RETRY after the exit", plus(ctl, "20.000000000 n0.1  KILL", "20.100000000"+eio, "20.100000000"+retry), "21.000000000", false},
		{"no RETRY: disk exactly 300ms before exit", noRetry("19.500000000", "19.700000000", "20.000000000"), "20.000000000", true},
		{"no RETRY: disk 300ms+1ns before exit", noRetry("19.500000000", "19.699999999", "20.000000000"), "20.000000000", false},
		{"no RETRY: disk 1ns before spawn", noRetry("19.800000000", "19.799999999", "20.000000000"), "20.000000000", false},
		{"no RETRY: disk after exit", plus(noRetry("19.800000000", "", "20.000000000"), "20.000000000 n0.1  KILL", "20.000000001"+eio), "21.000000000", false},
		{"no RETRY: spawn to exit exactly 1s", noRetry("19.000000000", "19.900000000", "20.000000000"), "20.000000000", true},
		{"no RETRY: spawn to exit 1s+1ns (hung then EIO)", noRetry("18.999999999", "19.900000000", "20.000000000"), "20.000000000", false},
		{"no RETRY: no disk error", noRetry("19.500000000", "", "20.000000000"), "20.000000000", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString("0.000000000 n0.0  spawn\n")
			for _, l := range tc.lines {
				b.WriteString(l + "\n")
			}
			b.WriteString(tc.end + " n1.0  exit 0\n")
			want := 1
			if tc.cutoff {
				want = 0
			}
			if got := lastNonCutoffIncarnations([]byte(b.String()))[0]; got != want {
				t.Errorf("last incarnation of node 0 = %d, want %d (cutoff %v)\n%s", got, want, tc.cutoff, b.String())
			}
		})
	}
}
