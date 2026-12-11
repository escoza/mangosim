package host

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// The cross-file fault kind (plan fault-kinds-1120, PR-C): a point event
// that sets its node's next crash's pick (disk.FS.SetCrashPick), resolving
// empty paths when it fires; a FaultMix that leaves CrossFile 0 is the
// pre-C mix byte for byte (JSON and Spec), and a DiskFault with no Path2
// prints its pre-C bytes.

// TestDiskFaultFormatOmitsPath2: an empty Path2 prints as the struct did
// before PR-C under %v and %+v, and a set one prints last, as fmt prints
// the struct.
func TestDiskFaultFormatOmitsPath2(t *testing.T) {
	type v1 struct {
		Node     int
		Kind     string
		At, Dur  time.Duration
		Path     string
		From, To int64
	}
	f := DiskFault{Node: 1, Kind: FBadRange, At: time.Second, Dur: 2 * time.Second, Path: "wal", From: 512, To: 4096}
	old := v1{1, FBadRange, time.Second, 2 * time.Second, "wal", 512, 4096}
	for _, verb := range []string{"%v", "%+v", "%s"} {
		if got, want := fmt.Sprintf(verb, f), fmt.Sprintf(verb, old); got != want {
			t.Errorf("%s: %q, want the pre-Path2 %q", verb, got, want)
		}
		if got, want := fmt.Sprintf(verb, []DiskFault{f, f}), fmt.Sprintf(verb, []v1{old, old}); got != want {
			t.Errorf("%s of a list: %q, want %q", verb, got, want)
		}
	}
	f.Kind, f.Path2 = FCrossFile, "m1"
	if got, want := fmt.Sprintf("%+v", f), "{Node:1 Kind:cross-file At:1s Dur:2s Path:wal From:512 To:4096 Path2:m1}"; got != want {
		t.Errorf("a set Path2: %q, want %q", got, want)
	}
	if got, want := fmt.Sprintf("%v", f), "{1 cross-file 1s 2s wal 512 4096 m1}"; got != want {
		t.Errorf("a set Path2 under %%v: %q, want %q", got, want)
	}
}

// TestParseMixCrossFile: the crossfile name, its weights, and malformed
// shapes.
func TestParseMixCrossFile(t *testing.T) {
	for _, c := range []struct {
		spec string
		want int    // CrossFile after, from 9
		err  string // "" = no error
	}{
		{"crossfile", 0, ""},
		{"crossfile=1", 1, ""},
		{"crossfile=0", 0, ""},
		{"crossfile=4", 4, ""},
		{"crossfile=1,crossfile=3", 3, ""},
		{"crossfile=-1", 0, `bad weight "-1" for fault kind "crossfile"`},
		{"crossfil", 9, `unknown fault kind "crossfil"`},
		{"crossfile2", 9, `unknown fault kind "crossfile2"`},
		{"xcrossfile", 9, `unknown fault kind "xcrossfile"`},
		{"cross-file", 9, `unknown fault kind "cross-file"`},
		{"crossfile=1\r", 0, `bad weight "1\r" for fault kind "crossfile"`},
		{"crossfile\r", 9, `unknown fault kind "crossfile\r"`},
		{"crossfile=1 ", 0, `bad weight "1 " for fault kind "crossfile"`},
		{"crossfile ", 9, `unknown fault kind "crossfile "`},
		{" crossfile", 9, `unknown fault kind " crossfile"`},
		{"# comment", 9, `unknown fault kind "# comment"`},
		{"", 9, `unknown fault kind ""`},
		{"crossfile=1 crossfile=2", 0, `bad weight "1 crossfile=2" for fault kind "crossfile"`},
		{"crossfile=", 0, `bad weight "" for fault kind "crossfile"`},
	} {
		m := FaultMix{CrossFile: 9}
		err := ParseMix(c.spec, &m)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.err || m.CrossFile != c.want {
			t.Errorf("ParseMix(%q): CrossFile %d err %q, want %d %q", c.spec, m.CrossFile, got, c.want, c.err)
		}
		if m.SlowIO != 0 || m.FSShutdown != 0 {
			t.Errorf("ParseMix(%q) moved another weight: %+v", c.spec, m)
		}
	}
}

// TestFaultMixJSONCrossFile: a zero CrossFile is omitted (the mixes of
// TestFaultMixJSONUnchanged keep their bytes), a set one is written last,
// after a set SlowIO, and reads back.
func TestFaultMixJSONCrossFile(t *testing.T) {
	for _, c := range []struct {
		m      FaultMix
		suffix string
	}{
		{FaultMix{}, `"FSShutdown":0}`},
		{FaultMix{SlowIO: 2}, `"FSShutdown":0,"SlowIO":2}`},
		{FaultMix{CrossFile: 4}, `"FSShutdown":0,"CrossFile":4}`},
		{FaultMix{SlowIO: 2, CrossFile: 4}, `"FSShutdown":0,"SlowIO":2,"CrossFile":4}`},
	} {
		b, err := json.Marshal(c.m)
		if err != nil || !strings.HasSuffix(string(b), c.suffix) {
			t.Errorf("json %s (%v), want the suffix %s", b, err, c.suffix)
		}
		var back FaultMix
		if err := json.Unmarshal(b, &back); err != nil || back != c.m {
			t.Errorf("round trip of %+v: %+v %v", c.m, back, err)
		}
	}
	if got := (FaultMix{CrossFile: 4}).Spec(); !strings.HasSuffix(got, ",crossfile=4") || strings.Contains(got, "slowio=") {
		t.Errorf("a set CrossFile: Spec %q", got)
	}
	if got := (FaultMix{Partition: 1}).Spec(); strings.Contains(got, "crossfile") {
		t.Errorf("a zero CrossFile shows in Spec: %q", got)
	}
}

var (
	wmOnce sync.Once
	wmWasm []byte
)

func walMarkerWasm(t *testing.T) []byte {
	t.Helper()
	wmOnce.Do(func() { wmWasm = buildWasm(t, "./testdata/walmarker") })
	if wmWasm == nil {
		t.Fatal("testdata/walmarker did not build")
	}
	return wmWasm
}

// wmArgs are every walmarker run's arguments: 1s rounds, each one record
// of A, 19 scratch creates and its marker, then A fsynced (never the
// directory), so at a crash only the round's record is unsynced and its
// marker is the journal's last op: the drawn keep covers it with chance
// 1/(L+1). The plan's loop with no fsync at all leaves every record
// unsynced and saturates the baseline (p0 49 of 50 seeds).
var wmArgs = []string{"-rounds", "10", "-period", "1s", "-scratch", "19", "-sync", "1"}

// wmConfig is the walmarker run of seed k: one node, torn crashes under
// the posix profile, and the given fault plan, else -mix (RandFaults 6, the
// flag's default).
func wmConfig(ctx context.Context, k uint64, mix string, plan *Plan) (Config, error) {
	c := Config{
		RunSpec: RunSpec{
			Seed:   k,
			Nodes:  1,
			Net:    DefaultNet(),
			StopAt: 6 * time.Second,
			Disk:   disk.Mode{Torn: true},
			Plan:   plan,
			Args:   func(int) []string { return wmArgs },
		},
		Harness: Harness{
			Ctx:  ctx,
			Fast: true,
		},
	}
	if mix != "" {
		c.RandFaults = 6
		if err := ParseMix(mix, &c.FaultMix); err != nil {
			return c, err
		}
	}
	return c, nil
}

var wmState = regexp.MustCompile(`\| state b=(absent|[0-9]+) a=([0-9]+)\n`)

// wmHits counts the trace's recoveries that break "B present => record in
// A": b=<n> with a < n.
func wmHits(tr []byte) (hits, states int) {
	for _, m := range wmState.FindAllSubmatch(tr, -1) {
		states++
		if string(m[1]) == "absent" {
			continue
		}
		b, _ := strconv.Atoi(string(m[1]))
		if a, _ := strconv.Atoi(string(m[2])); a < b {
			hits++
		}
	}
	return hits, states
}

// wmRun is one walmarker Run with a wall deadline of its own: a ctx made
// once for a test's several runs gives the later ones what the earlier ones
// left of it.
func wmRun(t *testing.T, c Config) []byte {
	t.Helper()
	c.Ctx = wallCtx(t, 30*time.Second)
	r, err := Run(walMarkerWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(r.Trace), "| ERR ") {
		t.Fatalf("guest error\n%s", r.Trace)
	}
	return r.Trace
}

func wmPlan(evs ...FaultEvent) *Plan {
	for i := range evs {
		evs[i].ID = i + 1
	}
	return &Plan{Faults: evs}
}

// TestCrossFileFireResolves: an event with empty paths resolves them when
// it fires (a: the largest file with unsynced data; b: the latest journal
// op's file), the node's next power loss applies the pick, and the
// recovery after it breaks the guest's invariant. With the event left
// out (it draws nothing, so the run is otherwise the same) the crash's
// drawn coins decide, and on this seed they keep the invariant: the
// pinned pair. An event before any unsynced data is refused when it
// fires, traced, and changes nothing.
func TestCrossFileFireResolves(t *testing.T) {
	walMarkerWasm(t) // build before the deadline starts (a once-only build)
	power := FaultEvent{At: Dur(1500 * time.Millisecond), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(300 * time.Millisecond)}
	xf := FaultEvent{At: Dur(1200 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}} // round 2: record 2 and marker-2 pending
	c, _ := wmConfig(context.Background(), 3, "", wmPlan(xf, power))
	tr := string(wmRun(t, c))
	armed := regexp.MustCompile(`n0\.0 +CROSS-FILE "data/a","data/marker-([0-9]+)" armed\n`).FindStringSubmatch(tr)
	if armed == nil {
		t.Fatalf("no armed line with the resolved paths\n%s", tr)
	}
	applied := regexp.MustCompile(`n0\.0 +CROSS-FILE "data/a","data/marker-` + armed[1] + `": keep [0-9]+->[0-9]+, b data none\n[^\n]* n0\.0 +disk crash:`).FindString(tr)
	if applied == "" {
		t.Fatalf("no applied line before the crash line\n%s", tr)
	}
	if h, n := wmHits([]byte(tr)); h != 1 || n != 2 {
		t.Fatalf("with the pick: %d hits in %d recoveries, want 1 in 2\n%s", h, n, tr)
	}
	var xl []string // FaultLines keeps both cross-file lines: the event's and the crash's
	for _, l := range FaultLines([]byte(tr)) {
		if strings.Contains(l, trace.CrossFileWord) {
			xl = append(xl, l)
		}
	}
	if len(xl) != 2 || !strings.HasSuffix(xl[0], " armed") || !strings.Contains(xl[1], ": keep ") {
		t.Fatalf("FaultLines' cross-file lines %q, want the armed and the applied line", xl)
	}
	c, _ = wmConfig(context.Background(), 3, "", wmPlan(power))
	bare := string(wmRun(t, c))
	if strings.Contains(bare, trace.CrossFileWord) {
		t.Fatalf("a run without the event traces a cross-file line\n%s", bare)
	}
	if h, n := wmHits([]byte(bare)); h != 0 || n != 2 {
		t.Fatalf("without the event (the drawn coins decide): %d hits in %d recoveries, want 0 in 2\n%s", h, n, bare)
	}
	// While the node is down after the crash nothing is unsynced: a
	// resolves to nothing, refused when the event fires.
	down := xf
	down.At = Dur(1600 * time.Millisecond)
	c, _ = wmConfig(context.Background(), 3, "", wmPlan(down, power))
	tr = string(wmRun(t, c))
	if !regexp.MustCompile(`1\.600000000 n0\.0 +CROSS-FILE "","": ` + trace.CrossANothing + ", ignored\n").MatchString(tr) {
		t.Fatalf("an event with nothing unsynced is not refused at fire time\n%s", tr)
	}
	if strings.Contains(tr, ": keep ") || strings.Contains(tr, " armed\n") {
		t.Fatalf("a refused event armed or applied a pick\n%s", tr)
	}
	// Named paths are not resolved: the event arms, and the crash refuses
	// an a that names no file.
	named := xf
	named.Path, named.Path2 = "data/nosuch", "data/marker-1" // not the latest op's file (marker-2)
	c, _ = wmConfig(context.Background(), 3, "", wmPlan(named, power))
	tr = string(wmRun(t, c))
	if !strings.Contains(tr, `CROSS-FILE "data/nosuch","data/marker-1" armed`+"\n") ||
		!regexp.MustCompile(`CROSS-FILE "data/nosuch","data/marker-1": `+trace.CrossANothing+", ignored\n[^\n]* disk crash:").MatchString(tr) {
		t.Fatalf("a named a with no file is not armed then refused at the crash\n%s", tr)
	}
}

// TestCrossFileDeadNodePowerLoss: a pick armed before a plain kill (the
// page cache stays) is applied by a power loss while the process is down,
// and that crash's cross-file line comes before its "disk crash:" line too.
func TestCrossFileDeadNodePowerLoss(t *testing.T) {
	walMarkerWasm(t) // build before the deadline starts (a once-only build)
	c, _ := wmConfig(context.Background(), 3, "", wmPlan(FaultEvent{At: Dur(1200 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}},
		FaultEvent{At: Dur(1300 * time.Millisecond), Kind: FKill, Nodes: []int{0}},
		FaultEvent{At: Dur(1500 * time.Millisecond), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(300 * time.Millisecond)}))
	tr := string(wmRun(t, c))
	if !regexp.MustCompile(`KILL \(power loss, process down\)\n[^\n]* n0\.0 +CROSS-FILE "data/a","data/marker-[0-9]+": keep [0-9]+->[0-9]+, b data [a-z ]+\n[^\n]* n0\.0 +disk crash:`).MatchString(tr) {
		t.Fatalf("no applied cross-file line between the dead node's power loss and its crash line\n%s", tr)
	}
}

// TestFireCrossFileBare: fireCrossFile on a bare disk, its every outcome:
// an a or b that resolves to nothing and a b whose latest op is an unlink
// refuse at fire time and set no pick (the crash reports none); a named b
// is kept, never resolved; empty paths resolve and arm.
func TestFireCrossFileBare(t *testing.T) {
	file := func(d *disk.FS, name, data string, sync bool) *disk.Inode {
		in, e := d.Open(d.Root(), name, disk.OpenFlags{Create: true, Write: true})
		if e != disk.OK {
			t.Fatal(e)
		}
		d.WriteAt(in, []byte(data), 0)
		if sync {
			d.Sync(in)
			d.Sync(d.Root())
		}
		return in
	}
	for _, tc := range []struct {
		name   string
		setup  func(d *disk.FS)
		a, b   string
		want   string
		picked bool
	}{
		{"nothing unsynced", func(d *disk.FS) { file(d, "a", "A", true) }, "", "", trace.CrossFileRefused("", "", trace.CrossANothing), false},
		{"b resolves to nothing", func(d *disk.FS) { a := file(d, "a", "A", true); d.WriteAt(a, []byte("aa"), 1) }, "", "",
			trace.CrossFileRefused("a", "", trace.CrossBNothing), false},
		{"b's latest op an unlink", func(d *disk.FS) {
			file(d, "x", "X", true)
			a := file(d, "a", "A", true)
			d.WriteAt(a, []byte("aa"), 1)
			d.Unlink(d.Root(), "x")
		}, "", "", trace.CrossFileRefused("a", "x", trace.CrossBUnlink), false},
		{"named b kept", func(d *disk.FS) {
			file(d, "o", "O", true)
			a := file(d, "a", "A", true)
			d.WriteAt(a, []byte("aa"), 1)
			file(d, "n", "", false)
		}, "", "o", trace.CrossFileArmed("a", "o"), true},
		{"both resolved", func(d *disk.FS) {
			a := file(d, "a", "A", true)
			d.WriteAt(a, []byte("aa"), 1)
			file(d, "n", "", false)
		}, "", "", trace.CrossFileArmed("a", "n"), true},
	} {
		d := disk.New(disk.Mode{Torn: true}, rand.New(rand.NewPCG(1, 9)))
		tc.setup(d)
		s := &Sim{}
		s.fireCrossFile(d, "n0.0", DiskFault{Kind: FCrossFile, Path: tc.a, Path2: tc.b})
		if got, want := s.trace.String(), "0.000000000 n0.0  CROSS-FILE "+tc.want+"\n"; got != want {
			t.Errorf("%s: traced %q, want %q", tc.name, got, want)
		}
		if rep := d.Crash(); (rep.CrossFile != "") != tc.picked {
			t.Errorf("%s: the crash's pick %q, want set %v", tc.name, rep.CrossFile, tc.picked)
		}
	}
}

// TestCrossFileForkAfterFault: a snapshot taken after the event armed the
// pick (and one before it fired) forks to the uninterrupted run's trace:
// the pick survives the disk clone.
func TestCrossFileForkAfterFault(t *testing.T) {
	walMarkerWasm(t) // build before the deadline starts (a once-only build)
	c, _ := wmConfig(context.Background(), 3, "", wmPlan(FaultEvent{At: Dur(1200 * time.Millisecond), Kind: FCrossFile, Nodes: []int{0}},
		FaultEvent{At: Dur(1500 * time.Millisecond), Kind: FPowerLoss, Nodes: []int{0}, Dur: Dur(300 * time.Millisecond)}))
	want := wmRun(t, c)
	if !strings.Contains(string(want), ": keep ") {
		t.Fatalf("the straight run applied no pick\n%s", want)
	}
	for _, at := range []time.Duration{1100 * time.Millisecond, 1300 * time.Millisecond} {
		c.Branch = &Branch{At: at, Keep: true}
		c.Ctx = wallCtx(t, 30*time.Second)
		sn, err := TakeSnapshot(walMarkerWasm(t), c)
		if err != nil {
			t.Fatalf("snapshot at %v: %v", at, err)
		}
		got, err := sn.ForkWith(0, nil, func(c *Config) { c.Ctx = wallCtx(t, 30*time.Second) })
		if err != nil {
			t.Fatal(err)
		}
		traceDiff(t, fmt.Sprintf("fork at %v vs straight", at), want, got.Trace)
	}
}

// TestCrossFilePositiveControl is the plan's (c) hit-rate positive control:
// seeds 1..200 of the walmarker guest under -mix power=3,powerall=1 (p0)
// and the same with crossfile=4 added (p1), every other setting the same.
// A seed hits when a recovery breaks "B present => record in A". Pass:
// p1 >= 4*p0 and p1 >= 20. About 400 runs: skipped under -short.
func TestCrossFilePositiveControl(t *testing.T) {
	if testing.Short() {
		t.Skip("400 guest runs")
	}
	const seeds = 200
	count := func(mix string) (seedsHit, crossLines int) {
		walMarkerWasm(t) // build before the deadline starts (a once-only build)
		for k := uint64(1); k <= seeds; k++ {
			c, err := wmConfig(context.Background(), k, mix, nil)
			if err != nil {
				t.Fatal(err)
			}
			tr := wmRun(t, c)
			if h, _ := wmHits(tr); h > 0 {
				seedsHit++
			}
			crossLines += strings.Count(string(tr), ": keep ")
		}
		return seedsHit, crossLines
	}
	p0, x0 := count("power=3,powerall=1")
	p1, x1 := count("power=3,powerall=1,crossfile=4")
	t.Logf("seeds 1..%d: p0 (-mix power=3,powerall=1) %d hits, %d applied picks; p1 (-mix power=3,powerall=1,crossfile=4) %d hits, %d applied picks", seeds, p0, x0, p1, x1)
	if x0 != 0 {
		t.Errorf("p0 applied %d picks, want 0", x0)
	}
	if p1 < 4*p0 || p1 < 20 {
		t.Errorf("pass bar failed: p1 %d, p0 %d (want p1 >= 4*p0 and p1 >= 20)", p1, p0)
	}
}
