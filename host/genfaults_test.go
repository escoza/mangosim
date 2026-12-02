package host

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"
)

// genFaultsCases covers every fault kind the mix can draw (the 13 weighted
// kinds of FaultMix; the arm-only op kinds are not drawn here), Servers 3..7
// (4 included: the partition-size draw boundary) and windows unlike each
// other's.
var genFaultsCases = []PlanGen{
	{Faults: 10, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: DefaultMix},
	{Faults: 6, Servers: 5, From: Dur(time.Second), To: Dur(5 * time.Second), Mix: FaultMix{SlowDisk: 1}},
	{Faults: 8, Servers: 4, From: Dur(2 * time.Second), To: Dur(8 * time.Second), Mix: FaultMix{DiskFull: 2, BadRange: 3}},
	{Faults: 12, Servers: 7, From: Dur(100 * time.Millisecond), To: Dur(4 * time.Second), Mix: FaultMix{FSReadonly: 2, FSShutdown: 3, Partition: 2, SlowDisk: 1}},
	{Faults: 16, Servers: 6, From: Dur(300 * time.Millisecond), To: Dur(20 * time.Second),
		Mix: FaultMix{Partition: 1, OneWay: 1, IsolateLeader: 1, Kill: 1, PowerLoss: 1, PowerLossAll: 1,
			Pause: 1, ClockStep: 1, SlowDisk: 1, DiskFull: 1, BadRange: 1, FSReadonly: 1, FSShutdown: 1}},
	// Weights 1..13 in field order: two kinds with equal weights in every
	// case would make swapping their pick labels draw identically. Servers 4
	// with Partition set also covers the srv > 3 partition-size draw at its
	// boundary: the skipped IntN(1) still shifts the stream.
	{Faults: 14, Servers: 4, From: Dur(250 * time.Millisecond), To: Dur(6 * time.Second),
		Mix: FaultMix{Partition: 1, OneWay: 2, IsolateLeader: 3, Kill: 4, PowerLoss: 5, PowerLossAll: 6,
			Pause: 7, ClockStep: 8, SlowDisk: 9, DiskFull: 10, BadRange: 11, FSReadonly: 12, FSShutdown: 13}},
	// Every kind alone at weight 1: a kind whose row moved, or whose gen
	// changed a draw, fails here even when no shared mix above picks it.
	// Between them and the cases above, Faults 4 and 8 and Servers 3 and 5
	// are all covered.
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{Partition: 1}},
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{OneWay: 1}},
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{IsolateLeader: 1}},
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{Kill: 1}},
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{PowerLoss: 1}},
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{PowerLossAll: 1}},
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{Pause: 1}},
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{ClockStep: 1}},
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{SlowDisk: 1}},
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{DiskFull: 1}},
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{BadRange: 1}},
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{FSReadonly: 1}},
	{Faults: 4, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{FSShutdown: 1}},
	// The disk kinds at 0 with SlowDisk at 2: the fall-through band is
	// empty (FSShutdown 0), so the kind walk must end at SlowDisk without
	// touching a disk row.
	{Faults: 8, Servers: 3, From: Dur(time.Second), To: Dur(6 * time.Second),
		Mix: FaultMix{Partition: 3, OneWay: 2, IsolateLeader: 3, Kill: 2, PowerLoss: 3, PowerLossAll: 1,
			Pause: 2, ClockStep: 2, SlowDisk: 2}},
	// Appended with the slow-io row (PR-A2), after every case above so the
	// golden only gains blocks: the kind alone, and weights 1..14 in field
	// order (pairwise distinct across all 14, checked below).
	{Faults: 8, Servers: 5, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{SlowIO: 1}},
	{Faults: 16, Servers: 4, From: Dur(250 * time.Millisecond), To: Dur(6 * time.Second),
		Mix: FaultMix{Partition: 1, OneWay: 2, IsolateLeader: 3, Kill: 4, PowerLoss: 5, PowerLossAll: 6,
			Pause: 7, ClockStep: 8, SlowDisk: 9, DiskFull: 10, BadRange: 11, FSReadonly: 12, FSShutdown: 13, SlowIO: 14}},
	// Appended with the cross-file row (PR-C), after every case above so
	// the golden only gains blocks: the kind alone, and weights 1..15 in
	// field order (pairwise distinct across every row, checked below).
	{Faults: 8, Servers: 3, From: Dur(500 * time.Millisecond), To: Dur(10 * time.Second), Mix: FaultMix{CrossFile: 1}},
	{Faults: 16, Servers: 5, From: Dur(250 * time.Millisecond), To: Dur(6 * time.Second),
		Mix: FaultMix{Partition: 1, OneWay: 2, IsolateLeader: 3, Kill: 4, PowerLoss: 5, PowerLossAll: 6,
			Pause: 7, ClockStep: 8, SlowDisk: 9, DiskFull: 10, BadRange: 11, FSReadonly: 12, FSShutdown: 13, SlowIO: 14, CrossFile: 15}},
}

const (
	genFaultsFirstSeed = 1
	genFaultsLastSeed  = 1000
	// genFaultsGoldenSeeds is the sample whose full event lists are pinned
	// in testdata, so a mismatch can print both lists, block by block.
	genFaultsGoldenSeeds = 8
)

// wantGenFaultsSHA256 pins the whole 1000-seed dump. Regenerate it and the
// golden file together: go test ./host -run TestGenFaultsDrawOrder -update.
const wantGenFaultsSHA256 = "cae2cb88a9fbae9c0aed4c411d8b4374683f98287f7655a5818b7d6701ad9353"

// dumpGenFaults renders one seed's events canonically: every FaultEvent
// field, fixed order, so any moved draw or changed bound shows in the text.
func dumpGenFaults(b *strings.Builder, gi int, seed uint64, evs []FaultEvent) {
	fmt.Fprintf(b, "g%d seed=%d events=%d\n", gi, seed, len(evs))
	for _, e := range evs {
		fmt.Fprintf(b, "  id=%d kind=%s at=%s nodes=%v dur=%s durs=%v oneway=%t mono=%s real=%s factor=%d op=%d path=%q from=%d to=%d\n",
			e.ID, e.Kind, e.At, e.Nodes, e.Dur, e.Durs, e.OneWay, e.Mono, e.Real, e.Factor, e.Op, e.Path, e.From, e.To)
		if e.Path2 != "" { // PR-C: only when set, so every earlier event dumps as before
			fmt.Fprintf(b, "    path2=%q\n", e.Path2)
		}
	}
}

// genFaultsBlock returns the dump block (header plus events) containing line
// i, walking back to the block's header line.
func genFaultsBlock(ls []string, i int) string {
	h := i
	for h > 0 && !strings.HasPrefix(ls[h], "g") {
		h--
	}
	e := h + 1
	for e < len(ls) && !strings.HasPrefix(ls[e], "g") {
		e++
	}
	if h >= len(ls) {
		return ""
	}
	return strings.Join(ls[h:e], "\n")
}

// TestGenFaultsDrawOrder pins genFaults' draw order, which every recorded
// trace depends on (H1): one sha256 over a canonical dump of seeds 1..1000
// across genFaultsCases, plus a golden file of the first seeds' event lists
// for the failure message. genFaults draws from the rand it is given, so
// the order does not depend on the stream; the rand here stays the one the
// golden was recorded with (seed, netStream), a fresh one per seed, while
// Run and GeneratePlan pass planRng (faultPlanStream).
func TestGenFaultsDrawOrder(t *testing.T) {
	// Two kinds with equal weights in every case make swapping their pick
	// labels draw identically; some case must tell every pair apart.
	distinct := false
	for _, g := range genFaultsCases {
		ws := [...]int{g.Mix.Partition, g.Mix.OneWay, g.Mix.IsolateLeader, g.Mix.Kill, g.Mix.PowerLoss,
			g.Mix.PowerLossAll, g.Mix.Pause, g.Mix.ClockStep, g.Mix.SlowDisk, g.Mix.DiskFull,
			g.Mix.BadRange, g.Mix.FSReadonly, g.Mix.FSShutdown}
		d := true
		for i := range ws {
			for j := i + 1; j < len(ws); j++ {
				if ws[i] == ws[j] {
					d = false
				}
			}
		}
		if d {
			distinct = true
		}
	}
	if !distinct {
		t.Fatalf("no genFaultsCases mix gives the 13 kinds pairwise distinct weights: swapping two equal-weight pick labels would draw identically")
	}
	// The same over all 14 weights, slow-io's included.
	distinct14 := false
	for _, g := range genFaultsCases {
		m := g.Mix
		ws := make([]int, 0, len(faultKinds))
		for _, fk := range faultKinds {
			ws = append(ws, *fk.weight(&m))
		}
		ws = ws[:14] // PR-C: the 14 rows before cross-file; distinctAll checks every row
		d := true
		for i := range ws {
			for j := i + 1; j < len(ws); j++ {
				if ws[i] == ws[j] {
					d = false
				}
			}
		}
		if d {
			distinct14 = true
		}
	}
	if !distinct14 {
		t.Fatalf("no genFaultsCases mix gives the 14 kinds pairwise distinct weights")
	}
	// The same over every row of faultKinds, cross-file's included.
	distinctAll := false
	for _, g := range genFaultsCases {
		m := g.Mix
		seen, d := map[int]bool{}, true
		for _, fk := range faultKinds {
			w := *fk.weight(&m)
			d = d && !seen[w]
			seen[w] = true
		}
		distinctAll = distinctAll || d
	}
	if !distinctAll {
		t.Fatalf("no genFaultsCases mix gives all %d kinds pairwise distinct weights", len(faultKinds))
	}
	var all, golden strings.Builder
	kinds := map[string]bool{}
	for seed := uint64(genFaultsFirstSeed); seed <= genFaultsLastSeed; seed++ {
		for gi, g := range genFaultsCases {
			evs := genFaults(rand.New(rand.NewPCG(seed, netStream)), g)
			dumpGenFaults(&all, gi, seed, evs)
			if seed <= genFaultsGoldenSeeds {
				dumpGenFaults(&golden, gi, seed, evs)
			}
			for _, e := range evs {
				kinds[e.Kind] = true
			}
		}
	}
	for _, k := range []string{FPartition, FOneWay, FIsolate, FKill, FPowerLoss, FPowerLossAll, FPause,
		FClockStep, FSlowDisk, FDiskFull, FBadRange, FFSReadonly, FFSShutdown, FSlowIO, FCrossFile} {
		if !kinds[k] {
			t.Fatalf("seeds %d..%d never drew kind %q; genFaultsCases must cover every kind",
				genFaultsFirstSeed, genFaultsLastSeed, k)
		}
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(all.String())))
	const path = "testdata/genfaults-draw.golden"
	if *updateGolden {
		if err := os.WriteFile(path, []byte(golden.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %s; set wantGenFaultsSHA256 = %q", path, sum)
		return
	}
	if sum != wantGenFaultsSHA256 {
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("dump sha256 = %s, want %q, and %s is unreadable: %v", sum, wantGenFaultsSHA256, path, err)
		}
		gl, wl := strings.Split(golden.String(), "\n"), strings.Split(string(want), "\n")
		i := 0
		for ; i < len(gl) && i < len(wl) && gl[i] == wl[i]; i++ {
		}
		if i < len(gl) && i < len(wl) {
			t.Fatalf("genFaults draw moved: dump sha256 = %s, want %q\nfirst differing line %d:\n got %s\nwant %s\ngot block:\n%s\nwant block:\n%s",
				sum, wantGenFaultsSHA256, i+1, gl[i], wl[i], genFaultsBlock(gl, i), genFaultsBlock(wl, i))
		}
		t.Fatalf("genFaults draw moved: dump sha256 = %s, want %q (the %d-seed golden sample matches; seeds past it moved; regenerate with -update)",
			sum, wantGenFaultsSHA256, genFaultsGoldenSeeds)
	}
	gotGolden, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if golden.String() != string(gotGolden) {
		t.Fatalf("dump sha256 matches but %s does not; regenerate both together with -update", path)
	}
}
