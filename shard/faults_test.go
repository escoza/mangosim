package shard

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/coverage"
)

// A client that starts at 3 s; a kill at 0.38 s and a partition that held a
// segment at 0.5 s are before it, another kill at 4 s is during it.
const faultTrace = `0.000000000 sim   plan partition [1] 285ms..1.3s
0.000000000 sim   plan kill n2 at 1s restart 1.2s
0.380000000 n2    KILL
0.500000000 net   held seg n1->n0 by partition until 1.3s
3.000000000 n0.0  | listening
3.400000000 n3.0  | ACK k0
4.000000000 n1    KILL
4.100000000 n1    disk: EIO write
4.200000000 n0.0  | KILL
5.000000000 n3.0  | DONE
5.500000000 n2    KILL
`

// kinds runs FaultKinds over a hand-written trace. Every line must be in
// the exact shape host/sim.go tracef prints ("%d.%09d %-5s "), which the
// fixtures below keep: the reader refuses any other width.
func kinds(trace string) string { return strings.Join(FaultKinds([]byte(trace)), ",") }

func TestFaultKindsCountOnlyTheWorkloadWindow(t *testing.T) {
	c := Analyze([]byte(faultTrace))
	if !c.Window || c.From != 3*time.Second || c.To != 5*time.Second {
		t.Fatalf("window %v..%v %v", c.From, c.To, c.Window)
	}
	// Inside: the kill at 4 s and the disk error. Outside: the kill at 0.38 s
	// and 5.5 s, and the held segment (so the partition does not count). The
	// guest line that says KILL is not a fault.
	want := "destructive,disk-error,kill,outside:kill,outside:partition-held"
	if got := strings.Join(c.Kinds, ","); got != want {
		t.Fatalf("kinds %s, want %s", got, want)
	}
	// A planned partition that held or dropped nothing is not exercised.
	if got := kinds("0.000000000 sim   plan partition [1] 0s..1s\n1.000000000 n0.0  | x\n"); got != "" {
		t.Fatalf("planned only: %q", got)
	}
	// Held traffic in the window makes the partition count; it is not a loss.
	if got := kinds("1.000000000 n0.0  | x\n1.500000000 net   held seg n1->n0 by partition until 2s\n2.000000000 n0.0  | y\n"); got != "partition,partition-held" {
		t.Fatalf("held: %q", got)
	}
	// A PartitionDrops drop (at send or in flight) is resent after RTO
	// (host partDrop): the partition counts, a message is lost only when the
	// resend gives up.
	drop := "1.000000000 n0.0  | x\n1.500000000 net   conn=3 DROP 10B n1->n0 (partition)\n" +
		"1.500000000 net   conn=3 resend 10B n1->n0 due 1.7s (RTO)\n1.700000000 net   conn=3 deliver 10B 0a0b0c0d to n0.0\n2.000000000 n0.0  | y\n"
	if got := kinds(drop); got != "partition,partition-dropped" {
		t.Fatalf("drop, resent: %s", got)
	}
	inflight := "1.000000000 n0.0  | x\n1.500000000 net   conn=3 DROP 10B n1->n0 (partition, in flight)\n2.000000000 n0.0  | y\n"
	if got := kinds(inflight); got != "partition,partition-dropped" {
		t.Fatalf("drop in flight: %s", got)
	}
	gaveUp := "1.000000000 n0.0  | x\n1.500000000 net   conn=3 DROP 10B n1->n0 (partition)\n" +
		"1.700000000 net   conn=3 DROP 10B n1->n0 (RTO resend across partition: n1.0 gives up)\n2.000000000 n0.0  | y\n"
	if got := kinds(gaveUp); got != "destructive,msg-lost,partition,partition-dropped" {
		t.Fatalf("drop, resend gave up: %s", got)
	}
	// Only a give-up line is a loss: a guest line or another DROP reason is not.
	if got := kinds("1.000000000 n0.0  | x\n1.700000000 net   conn=3 DROP 10B n1->n0 (RTO resend of a gone socket: n1.0)\n2.000000000 n0.0  | y\n"); got != "" {
		t.Fatalf("purged resend: %q", got)
	}
	if got := kinds("1.000000000 n0.0  | x\n1.200000000 n1    KILL (power loss)\n1.300000000 net   conn=4 LOST 3B n0->n1 (reset after 200ms)\n2.000000000 n0.0  | y\n"); got != "destructive,msg-lost,power-loss" {
		t.Fatalf("power loss/LOST: %s", got)
	}
	// ResetProb throws the segment away: a lost message.
	if got := kinds("1.000000000 n0.0  | x\n1.200000000 net   conn=4 RESET fault\n2.000000000 n0.0  | y\n"); got != "destructive,msg-lost" {
		t.Fatalf("reset: %s", got)
	}
	// No guest output: the window is unknown, faults count, and it says so.
	if got := kinds("1.200000000 n1    KILL\n"); got != "destructive,kill,no-window" {
		t.Fatalf("no window: %s", got)
	}
	if k := FaultKinds([]byte("")); k == nil {
		t.Fatal("nil kinds")
	}
}

func TestFaultCoverageWarnsOnVacuousCleanSweep(t *testing.T) {
	m := &Meta{FaultRuns: 100, FaultSeeds: map[string]int{
		FaultPartition: 100, FaultHeld: 40, FaultOutsidePrefix + FaultKill: 100,
	}, Work: &WorkWindow{Seeds: 100, StartMin: 3400 * time.Millisecond, StartMax: 3500 * time.Millisecond, EndMin: 5 * time.Second, EndMax: 6 * time.Second}}
	line, warn := m.FaultCoverage()
	for _, want := range []string{"hit during the workload (of 100): partition 100 (held traffic 40, dropped traffic 0), message lost 0, kill 0",
		"fired only outside the workload, not counted: kill 100", "starts 3.4s..3.5s, ends 5s..6s"} {
		if !strings.Contains(line, want) {
			t.Errorf("line lacks %q: %s", want, line)
		}
	}
	for _, want := range []string{"WARNING: clean, but only 0/100 seeds lost any message or crashed any node during the workload", "PartitionDrops", "Kills", "faults placed during the workload"} {
		if !strings.Contains(warn, want) {
			t.Errorf("warning lacks %q: %s", want, warn)
		}
	}
	// Enough destructive seeds: no warning. With a violation: no warning.
	m.FaultSeeds[FaultDestructive] = 50
	if _, warn := m.FaultCoverage(); warn != "" {
		t.Errorf("warned at 50/100: %s", warn)
	}
	// Errored seeds: the verdict is not called clean.
	m.FaultSeeds[FaultDestructive] = 3
	m.Errors = []uint64{9}
	if _, warn := m.FaultCoverage(); !strings.HasPrefix(warn, "WARNING: no violation among the 100 seeds with a verdict (1 errored), but only 3/100") {
		t.Errorf("errored: %s", warn)
	}
	// An unknown window warns even when the faults are plentiful.
	m.Errors = nil
	m.FaultSeeds[FaultDestructive], m.FaultSeeds[FaultNoWindow] = 100, 7
	line, warn = m.FaultCoverage()
	if !strings.Contains(warn, "workload window is unknown in 7 seeds") || !strings.Contains(line, "workload window unknown in 7 seeds") {
		t.Errorf("no window: %q / %q", line, warn)
	}
	m.FaultSeeds[FaultNoWindow] = 0
	m.FaultSeeds[FaultDestructive] = 3
	m.Bad = []uint64{4}
	if _, warn := m.FaultCoverage(); warn != "" {
		t.Errorf("warned on a sweep with a violation: %s", warn)
	}
	// A target that reports nothing (raft) prints nothing.
	if l, w := (&Meta{}).FaultCoverage(); l != "" || w != "" {
		t.Errorf("untracked target: %q %q", l, w)
	}
}

type faultTarget struct{ kinds func(seed uint64) []string }

func (faultTarget) Name() string             { return "ft" }
func (faultTarget) Options() json.RawMessage { return json.RawMessage(`{}`) }
func (f faultTarget) Run(seed uint64) (*Outcome, error) {
	return &Outcome{TraceSHA256: "x", Faults: f.kinds(seed), HasWork: f.kinds(seed) != nil,
		WorkFrom: time.Duration(seed) * time.Second, WorkTo: 20 * time.Second}, nil
}
func (faultTarget) Artifacts(uint64, *Outcome) map[string][]byte { return nil }

// The runner counts, per kind, the seeds that exercised it, and leaves
// shard.json alone for a target that reports nothing.
func TestRunCountsFaultSeeds(t *testing.T) {
	spec := func(tg Target) Spec {
		return Spec{Target: tg, Jobs: 3, A: 1, B: 10, Identity: Identity{Image: "i", GuestSHA256: "g"}}
	}
	m, err := Run(context.Background(), spec(faultTarget{func(s uint64) []string {
		if s%2 == 0 {
			return []string{FaultKill, FaultDestructive}
		}
		return []string{}
	}}), DirBackend{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if m.FaultRuns != 10 || m.FaultSeeds[FaultKill] != 5 || m.FaultSeeds[FaultDestructive] != 5 {
		t.Fatalf("meta: %+v", m)
	}
	if w := m.Work; w == nil || w.Seeds != 10 || w.StartMin != time.Second || w.StartMax != 10*time.Second || w.EndMax != 20*time.Second {
		t.Fatalf("work window: %+v", m.Work)
	}
	m, err = Run(context.Background(), spec(faultTarget{func(uint64) []string { return nil }}), DirBackend{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	if m.FaultRuns != 0 || strings.Contains(string(b), "fault_") || strings.Contains(string(b), "work_") {
		t.Fatalf("untracked target wrote fault fields: %s", b)
	}
}

// TestFaultKindsCountPendingErrseqEIO: the pending-errseq fsync EIO that
// host/fs.go traces (disk.TraceFsyncPendingEIO) is a disk error. The old
// prefix predicate ("disk: EIO"/"disk: ENOSPC"/...) missed it.
func TestFaultKindsCountPendingErrseqEIO(t *testing.T) {
	pending := "1.000000000 n0.0  | x\n1.500000000 n1    disk: fsync ino=7 EIO (pending errseq)\n2.000000000 n0.0  | y\n"
	if got := kinds(pending); got != "disk-error" {
		t.Fatalf("pending errseq EIO: kinds %q, want disk-error", got)
	}
	// negatives: an unknown "disk:" line and an EIO without an op are not faults
	for _, l := range []string{"disk: fsync ino=7 OK", "disk: EIO", "disk: remount"} {
		if got := kinds("1.000000000 n0.0  | x\n1.500000000 n1    " + l + "\n2.000000000 n0.0  | y\n"); got != "" {
			t.Errorf("%q: kinds %q, want none", l, got)
		}
	}
}

// TestFaultKindsCountDeferredKillOnce: a kill that found the process in an
// fsync ("KILL (deferred: fsync in progress)" at its instant, "KILL (after
// fsync)" at the death, host/sim.go kill and dieKilled) is one kill, here
// and in coverage, where the node is up until the death line.
func TestFaultKindsCountDeferredKillOnce(t *testing.T) {
	tr := []byte("1.000000000 n0.0  | x\n1.200000000 n1.0  KILL (deferred: fsync in progress)\n1.210000000 n1.0  KILL (after fsync)\n1.210000000 n1.0  exit 137\n2.000000000 n0.0  | y\n")
	if got := kinds(string(tr)); got != "destructive,kill" {
		t.Fatalf("deferred kill: kinds %q, want destructive,kill", got)
	}
	var fts []string
	for _, k := range coverage.Analyze(tr).Keys() {
		if strings.HasPrefix(k, "ft:n1:") {
			fts = append(fts, k)
		}
	}
	if len(fts) != 1 || fts[0] != "ft:n1:kill:init" {
		t.Fatalf("coverage fault keys %q, want [ft:n1:kill:init]", fts)
	}
	// The death line is not a second kill in the fault sequence either.
	if ks := coverage.Analyze(tr).Keys(); hasKey(ks, "sq:kill>kill") {
		t.Fatalf("coverage keys %q: the death line counted as a second kill (sq:kill>kill)", ks)
	}
	// The node is down from the death line on: a fault after it meets the
	// down role, one between the two lines the node's role before the kill.
	down := append(append([]byte{}, tr...), "1.500000000 n1.0  KILL (power loss, process down)\n"...)
	if !hasKey(coverage.Analyze(down).Keys(), "ft:n1:power-loss:down") {
		t.Fatalf("after the death line: keys %q, want ft:n1:power-loss:down", coverage.Analyze(down).Keys())
	}
	up := []byte("1.000000000 n0.0  | x\n1.200000000 n1.0  KILL (deferred: fsync in progress)\n1.205000000 n1.0  SLOW DISK x20 until 2s\n1.210000000 n1.0  KILL (after fsync)\n2.000000000 n0.0  | y\n")
	if !hasKey(coverage.Analyze(up).Keys(), "ft:n1:slow-disk:init") {
		t.Fatalf("between the lines: keys %q, want ft:n1:slow-disk:init", coverage.Analyze(up).Keys())
	}
}

// TestFaultKindsDeferredKillAcrossWindowEdge: the deferred kill counts at
// its "KILL (deferred: fsync in progress)" line, against the workload window
// (shard/faults.go Analyze), and its "KILL (after fsync)" death line counts
// nowhere. A kill set (kinds) hides a second count except across a window
// edge, so each case puts the two lines on opposite sides of one (review #851
// round 1, mutant B4: the death line counted as a kill).
func TestFaultKindsDeferredKillAcrossWindowEdge(t *testing.T) {
	for _, tc := range []struct {
		name, trace, want string
	}{{
		name: "deferred inside, death after To",
		trace: "1.000000000 n0.0  | x\n1.200000000 n1.0  KILL (deferred: fsync in progress)\n2.000000000 n0.0  | y\n" +
			"2.100000000 n1.0  KILL (after fsync)\n2.100000000 n1.0  exit 137\n",
		want: "destructive,kill",
	}, {
		name: "deferred before From, death inside",
		trace: "0.500000000 n1.0  KILL (deferred: fsync in progress)\n1.000000000 n0.0  | x\n" +
			"1.200000000 n1.0  KILL (after fsync)\n1.200000000 n1.0  exit 137\n2.000000000 n0.0  | y\n",
		want: "outside:kill",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			if got := kinds(tc.trace); got != tc.want {
				t.Fatalf("kinds %q, want %q", got, tc.want)
			}
			// coverage has no window: the pair is one kill there too.
			var fts []string
			for _, k := range coverage.Analyze([]byte(tc.trace)).Keys() {
				if strings.HasPrefix(k, "ft:n1:") {
					fts = append(fts, k)
				}
			}
			if len(fts) != 1 || fts[0] != "ft:n1:kill:init" {
				t.Fatalf("coverage fault keys %q, want [ft:n1:kill:init]", fts)
			}
		})
	}
}

// TestFaultKindsCountWindowEdges: a fault traced at the exact instant of the
// first or the last guest line is inside the workload window (shard/faults.go
// Analyze: h.at >= c.From && h.at <= c.To), so it counts and is not prefixed
// "outside:". A set of kinds can only tell an edge from its neighbourhood at
// the edge itself, so each case puts the kill exactly on one (mutants
// h.at <= c.To -> < and h.at >= c.From -> >).
func TestFaultKindsCountWindowEdges(t *testing.T) {
	for _, tc := range []struct {
		name, trace string
	}{{
		name:  "kill at the first guest line (From)",
		trace: "1.200000000 n1    KILL\n1.200000000 n0.0  | x\n2.000000000 n0.0  | y\n",
	}, {
		name:  "kill at the last guest line (To)",
		trace: "1.000000000 n0.0  | x\n2.000000000 n0.0  | y\n2.000000000 n1    KILL\n",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			if got := kinds(tc.trace); got != "destructive,kill" {
				t.Fatalf("kinds %q, want destructive,kill", got)
			}
		})
	}
}

func hasKey(ks []string, k string) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}

// TestFaultKindsCountDeadProcessPowerLoss: a power loss on an already-down
// process ("KILL (power loss, process down)", host/sim.go kill's dead path)
// crashes the disk, so it counts like a power loss here, exactly as
// coverage.hostKind already classifies it (review #580 round 1: the two
// readers of the line agree).
func TestFaultKindsCountDeadProcessPowerLoss(t *testing.T) {
	tr := []byte("1.000000000 n0.0  | x\n1.200000000 n1.0  KILL (power loss, process down)\n2.000000000 n0.0  | y\n")
	if got := kinds(string(tr)); got != "destructive,power-loss" {
		t.Fatalf("process-down power loss: kinds %q, want destructive,power-loss", got)
	}
	var ft string
	for _, k := range coverage.Analyze(tr).Keys() {
		if strings.HasPrefix(k, "ft:n1:") {
			ft = k
		}
	}
	if ft != "ft:n1:power-loss:init" {
		t.Fatalf("coverage counts the line as %q, want ft:n1:power-loss:init", ft)
	}
	// A plain kill of a dead process stays a no-op: no line, no kind (the
	// host traces nothing for it).
	if got := kinds("1.000000000 n0.0  | x\n2.000000000 n0.0  | y\n"); got != "" {
		t.Fatalf("kinds %q, want none", got)
	}
}

// TestFaultKindsCountPauseClockSlowDisk: the pause, clock-step and slow-disk
// host lines (host/faults.go pause, stepClock, slowDisk) count as coverage
// kinds, so the prefixes here must match the host's exact spelling.
func TestFaultKindsCountPauseClockSlowDisk(t *testing.T) {
	for _, tc := range []struct{ msg, want string }{
		{"PAUSE until 2s", "pause"},
		{"CLOCK STEP mono+1s real+1s", "clock-step"},
		{"SLOW DISK x20 until 3s", "slow-disk"},
		// host/faults.go fireSlowIO's window open (PR-A2), and near misses.
		{"SLOW IO x20 until 3s", "slow-io"},
		{"SLOW IOx20 until 3s", ""},
		{"SLOW I/O x20 until 3s", ""},
		{"slow io x20 until 3s", ""},
		// host/sim.go traceCrossFile (PR-C): only the applied line counts.
		{`CROSS-FILE "wal","m1": keep 0->1, b data none`, "cross-file"},
		{`CROSS-FILE "wal","m1": keep 1->1, b data kept`, "cross-file"},
		{`CROSS-FILE "wal","m1" armed`, ""},
		{`CROSS-FILE "wal","m1": not torn, ignored`, ""},
		{`CROSS-FILE "wal","m1": keep 2->1, b data kept`, ""},
		{`CROSS-FILE wal,m1: keep 0->1, b data none`, ""},
		{`CROSS-FILE "wal","m1": keep 0->1, b data none `, ""},
	} {
		if got := kinds("1.000000000 n0.0  | x\n1.500000000 n1    " + tc.msg + "\n2.000000000 n0.0  | y\n"); got != tc.want {
			t.Errorf("%q: kinds %q, want %q", tc.msg, got, tc.want)
		}
	}
}

// TestFaultKindsCountDiskStateWindows: the persistent disk-state windows
// (host/faults.go's FDiskFull, FFSReadonly, FFSShutdown and FBadRange arms)
// count at the window's start, like SLOW DISK. The start lines are the host's
// exact spellings: the DISK FULL and FS READ-ONLY lines are real ones from
// the recorded corpus (testdata/corpus/traces/etcdraft-s26973.trace.gz and
// etcdraft-s83807.trace.gz), the others the host's format strings quoted
// below (no recorded trace has an FS SHUTDOWN or a BAD RANGE yet).
func TestFaultKindsCountDiskStateWindows(t *testing.T) {
	for _, tc := range []struct{ msg, want string }{
		{"DISK FULL until 11.014494244s", "disk-full"},                 // host/faults.go:266 fireDisk; etcdraft-s26973.trace.gz line
		{"FS READ-ONLY until 11.673201821s", "fs-readonly"},            // host/faults.go:274 fireDisk; etcdraft-s83807.trace.gz line
		{"FS SHUTDOWN until 3.822531894s", "fs-shutdown"},              // host/faults.go:282 fireDisk (trace.FmtFSShutdownUntil)
		{"BAD RANGE ino=42 [512,end) until 9.568078600s", "bad-range"}, // host/faults.go:312 fireDisk (trace.FmtBADRangeUntil)
	} {
		if got := kinds("1.000000000 n0.0  | x\n1.500000000 n1    " + tc.msg + "\n2.000000000 n0.0  | y\n"); got != tc.want {
			t.Errorf("%q: kinds %q, want %q", tc.msg, got, tc.want)
		}
	}
	// A window's close and the BAD RANGE refusal carry no "until": they close
	// or refuse the window and count not.
	for _, msg := range []string{
		"DISK FULL cleared",                                // host/faults.go:268 fireDisk (trace.FmtDiskFullCleared)
		"FS READ-ONLY cleared",                             // host/faults.go:276 fireDisk (trace.FmtFSReadOnlyCleared)
		"FS SHUTDOWN cleared",                              // host/faults.go:284 fireDisk (trace.FmtFSShutdownCleared)
		"BAD RANGE ino=42 cleared",                         // host/faults.go:301 fireDisk (trace.FmtBADRangeCleared)
		"BAD RANGE path=/x: no such regular file, ignored", // host/faults.go:307 fireDisk (trace.FmtBADRangeNoFile)
	} {
		if got := kinds("1.000000000 n0.0  | x\n1.500000000 n1    " + msg + "\n2.000000000 n0.0  | y\n"); got != "" {
			t.Errorf("%q: kinds %q, want none", msg, got)
		}
	}
	// A window that opened before the workload is an outside kind, like any
	// other fault.
	if got := kinds("0.500000000 n1    DISK FULL until 2s\n1.000000000 n0.0  | x\n2.000000000 n0.0  | y\n"); got != "outside:disk-full" {
		t.Errorf("window open before the workload: kinds %q, want outside:disk-full", got)
	}
}

// TestFaultKindsCountCorpusDiskState: Analyze over a real recorded trace
// (testdata/corpus/traces/etcdraft-s26973.trace.gz, a DISK FULL window inside
// the workload) reports the disk-full kind through the real path, not just
// the hand-built lines above.
func TestFaultKindsCountCorpusDiskState(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "testdata", "corpus", "traces", "etcdraft-s26973.trace.gz"))
	if err != nil {
		t.Skipf("corpus trace not readable here: %v", err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(FaultKinds(raw), FaultDiskFull) {
		t.Fatalf("kinds %v, want %s", FaultKinds(raw), FaultDiskFull)
	}
}

// TestFaultKindsRejectMalformedTimes: a line whose timestamp does not parse
// is not a fault, in any malformed shape of trace.ParseTime's dotted read
// (the reader before it, parseAt, shared the dotted split): a bad second, a
// bad or empty fraction (a field without a dot is already refused by the
// Cut), and none of them counts or widens the window (fails closed). The
// strict read also refuses a fraction of any width but nine
// (TestAnalyzeLineShapes in faults_diff_test.go).
func TestFaultKindsRejectMalformedTimes(t *testing.T) {
	for _, at := range []string{"not.5", "12x.5", "1.z", "1."} {
		if got := kinds("1.000000000 n0.0  | x\n" + at + " n1    KILL\n2.000000000 n0.0  | y\n"); got != "" {
			t.Errorf("%q: kinds %q, want none", at, got)
		}
	}
}

// TestFaultCoverageSaysOnlyWhatTheSeedsShow: the summary prints exactly what
// the seeds show, no more (shard/faults.go FaultCoverage): no zero-count
// kinds, no "outside" list when nothing fired outside, no unknown-window
// clause when the window is known or when Work has no data, the placement
// hint only when faults really fired outside the window, the default hint
// only when no specific one applies, and no warning for an inconclusive
// sweep.
func TestFaultCoverageSaysOnlyWhatTheSeedsShow(t *testing.T) {
	m := &Meta{FaultRuns: 100, FaultSeeds: map[string]int{
		FaultPartition: 90, FaultHeld: 40, FaultDropped: 30, FaultKill: 60, FaultDestructive: 40, FaultDiskFull: 7,
	}, Work: &WorkWindow{Seeds: 100, StartMin: 3 * time.Second, StartMax: 3500 * time.Millisecond, EndMin: 5 * time.Second, EndMax: 6 * time.Second}}
	line, warn := m.FaultCoverage()
	if !strings.Contains(line, "partition 90 (held traffic 40, dropped traffic 30), message lost 0, kill 60") {
		t.Errorf("line lacks the counts: %s", line)
	}
	if !strings.Contains(line, "disk full 7") {
		t.Errorf("line lacks the disk-full count: %s", line)
	}
	for _, noise := range []string{"pause 0", "clock step 0", "slow disk 0", "disk full 0", "fs shutdown 0", "fired only outside", "unknown in 0 seeds", "workload window unknown"} {
		if strings.Contains(line, noise) {
			t.Errorf("line says %q without data: %s", noise, line)
		}
	}
	for _, noise := range []string{"faults placed during the workload", "workload window is unknown"} {
		if strings.Contains(warn, noise) {
			t.Errorf("warning says %q without data: %s", noise, warn)
		}
	}
	if !strings.Contains(warn, "only 40/100 seeds lost any message or crashed any node") ||
		!strings.Contains(warn, "Consider more Kills or PartitionDrops, or Faults: true") {
		t.Errorf("warning lacks the default hint: %s", warn)
	}
	// An inconclusive seed is not a clean sweep to warn about.
	m2 := &Meta{FaultRuns: 10, Inconclusive: []uint64{7}, FaultSeeds: map[string]int{FaultKill: 5}}
	if _, warn := m2.FaultCoverage(); warn != "" {
		t.Errorf("inconclusive sweep: %s", warn)
	}
	// A WorkWindow with no seeds is no data: no window clause, no warning.
	m3 := &Meta{FaultRuns: 10, FaultSeeds: map[string]int{FaultKill: 10, FaultDestructive: 10}, Work: &WorkWindow{}}
	if line, warn = m3.FaultCoverage(); strings.Contains(line, "workload window (") || warn != "" {
		t.Errorf("empty WorkWindow: %q / %q", line, warn)
	}
}

// TestFaultCoveragePrintsEveryKindRow pins FaultCoverage's kind table
// (faultKindNames, the one table both of its loops range over) row by row.
// The table must be exactly the list below — a kind dropped from it, a renamed
// display name or a kind moved between the fixed prefix and the tail fails
// here — and every row must print: a Meta with only kind k hitting prints
// "<name> n" in the line (the tail for the rows the prefix does not print,
// the prefix itself for the six it always prints), and a Meta with only k
// firing outside lists "<name> n" under "fired only outside the workload".
// A kind Analyze counts that is missing from the table would be invisible in
// the summary — the positive control a negative sweep result relies on.
func TestFaultCoveragePrintsEveryKindRow(t *testing.T) {
	want := []faultKindName{
		{FaultHeld, "held traffic", true},
		{FaultDropped, "dropped traffic", true},
		{FaultMsgLost, "message lost", true},
		{FaultKill, "kill", true},
		{FaultPowerLoss, "power loss", true},
		{FaultDiskErr, "disk error", true},
		{FaultPause, "pause", false},
		{FaultClock, "clock step", false},
		{FaultSlowDisk, "slow disk", false},
		{FaultDiskFull, "disk full", false},
		{FaultBadRange, "bad range", false},
		{FaultFSRO, "fs read-only", false},
		{FaultFSShut, "fs shutdown", false},
		{FaultSlowIO, "slow io", false},
		{FaultCrossFile, "cross-file pick", false},
	}
	if len(faultKindNames) != len(want) {
		t.Fatalf("faultKindNames has %d rows, want %d (%v)", len(faultKindNames), len(want), faultKindNames)
	}
	for i, e := range want {
		if faultKindNames[i] != e {
			t.Errorf("faultKindNames[%d] = %+v, want %+v", i, faultKindNames[i], e)
		}
	}
	const zeroLine = "seeds where each fault hit during the workload (of 1): partition 0 (held traffic 0, dropped traffic 0), message lost 0, kill 0, power loss 0, disk error 0"
	for _, e := range want {
		// Only the kind fired outside: the outside list names it.
		m := &Meta{FaultRuns: 1, FaultSeeds: map[string]int{FaultOutsidePrefix + e.k: 3}}
		if line, _ := m.FaultCoverage(); line != zeroLine+"; fired only outside the workload, not counted: "+e.name+" 3" {
			t.Errorf("%s outside: line %q", e.k, line)
		}
		// Only the kind hit inside: the line names it, in the prefix or the tail.
		m = &Meta{FaultRuns: 1, FaultSeeds: map[string]int{e.k: 3}}
		line, _ := m.FaultCoverage()
		if e.inPrefix {
			if !strings.Contains(line, e.name+" 3") {
				t.Errorf("%s: line lacks %q: %s", e.k, e.name+" 3", line)
			}
			continue
		}
		if line != zeroLine+", "+e.name+" 3" {
			t.Errorf("%s: line %q", e.k, line)
		}
	}
}

// The disk-op spelling (a kill that found the process in a ReadLat/WriteLat/
// OpLat wait, host/sim.go kill): one kill, counted at its deferred line, the
// death line ("KILL (after disk op)") not a second one; coverage keeps the
// node up until the death.
func TestFaultKindsCountDiskOpDeferredKillOnce(t *testing.T) {
	tr := []byte("1.000000000 n0.0  | x\n1.200000000 n1.0  KILL (deferred: disk op)\n1.210000000 n1.0  KILL (after disk op)\n1.210000000 n1.0  exit 137\n2.000000000 n0.0  | y\n")
	if got := kinds(string(tr)); got != "destructive,kill" {
		t.Fatalf("disk-op deferred kill: kinds %q, want destructive,kill", got)
	}
	var fts []string
	for _, k := range coverage.Analyze(tr).Keys() {
		if strings.HasPrefix(k, "ft:n1:") {
			fts = append(fts, k)
		}
	}
	if len(fts) != 1 || fts[0] != "ft:n1:kill:init" {
		t.Fatalf("coverage fault keys %q, want [ft:n1:kill:init]", fts)
	}
	if ks := coverage.Analyze(tr).Keys(); hasKey(ks, "sq:kill>kill") {
		t.Fatalf("coverage keys %q: the death line counted as a second kill (sq:kill>kill)", ks)
	}
	down := append(append([]byte{}, tr...), "1.500000000 n1.0  KILL (power loss, process down)\n"...)
	if !hasKey(coverage.Analyze(down).Keys(), "ft:n1:power-loss:down") {
		t.Fatalf("after the death line: keys %q, want ft:n1:power-loss:down", coverage.Analyze(down).Keys())
	}
	up := []byte("1.000000000 n0.0  | x\n1.200000000 n1.0  KILL (deferred: disk op)\n1.205000000 n1.0  SLOW DISK x20 until 2s\n1.210000000 n1.0  KILL (after disk op)\n2.000000000 n0.0  | y\n")
	if !hasKey(coverage.Analyze(up).Keys(), "ft:n1:slow-disk:init") {
		t.Fatalf("between the lines: keys %q, want ft:n1:slow-disk:init", coverage.Analyze(up).Keys())
	}
}
