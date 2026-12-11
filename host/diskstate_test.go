package host

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

var (
	diskStateOnce sync.Once
	diskStateWasm []byte
)

func diskStateGuest(t *testing.T) []byte {
	t.Helper()
	diskStateOnce.Do(func() { diskStateWasm = buildWasm(t, "./testdata/diskstate") })
	if diskStateWasm == nil {
		t.Fatal("testdata/diskstate did not build")
	}
	return diskStateWasm
}

// diskStateCfg runs the diskstate guest on one node with plan p.
func diskStateCfg(m disk.Mode, p *Plan) Config {
	return Config{RunSpec: RunSpec{Seed: 5, Nodes: 1, StopAt: 1500 * time.Millisecond, Net: DefaultNet(), Disk: m, Plan: p}}
}

func ms(n int) Dur { return Dur(time.Duration(n) * time.Millisecond) }

func onePlan(evs ...FaultEvent) *Plan {
	for i := range evs {
		evs[i].ID = i
	}
	return &Plan{Format: PlanFormat, Version: PlanVersion, Seed: 5, Faults: evs}
}

// steps maps each STEP line of incarnation inc to its results, by step
// number: "w=ok t=ok ...".
func steps(t *testing.T, tr []byte, inc string) map[int]string {
	t.Helper()
	out := map[int]string{}
	for _, l := range guestLines(tr) {
		var i int
		if rest, ok := strings.CutPrefix(l, inc+" STEP "); ok {
			if _, err := fmt.Sscanf(rest, "%d", &i); err != nil {
				t.Fatalf("bad line %q", l)
			}
			out[i] = rest[strings.Index(rest, " ")+1:]
		}
	}
	return out
}

const allOK = "w=ok t=ok s=ok rd=ok st=ok op=ok c=ok m=ok r=ok"

// D8: the errors a guest sees under each persistent disk fault state, in
// its window, match Linux (the plan document D8;
// the research notes memo #3): a full disk fails every
// op that needs new space with ENOSPC — an overwrite, a growing truncate
// (a hole, no block: grounding D9), open, read, stat and fsync still work;
// ext4
// remounted read-only (C14, C136) fails every mutating op and every fsync with
// EROFS, read-write opens included; XFS shut down (C34) fails every op with EIO,
// reads and stats included. Before and after the window every op is ok.
// Steps run at 100 ms, 200 ms, ...; the window is [350 ms, 650 ms), so
// steps 3-5 are inside it. Under a full disk the name ops follow the -fs
// profile's measured rule (grounding D10, the name-op cells): posix fails
// create, mkdir and rename, ext4 only mkdir, xfs create and mkdir.
func TestDiskStatesGuest(t *testing.T) {
	wasm := diskStateGuest(t)
	for _, tc := range []struct {
		kind, want string
		fs         disk.FSProfile
	}{
		{FDiskFull, "w=ok t=ok s=ok rd=ok st=ok op=ok c=ENOSPC m=ENOSPC r=ENOSPC", disk.FSPosix},
		{FDiskFull, "w=ok t=ok s=ok rd=ok st=ok op=ok c=ok m=ENOSPC r=ok", disk.FSExt4},
		{FDiskFull, "w=ok t=ok s=ok rd=ok st=ok op=ok c=ENOSPC m=ENOSPC r=ok", disk.FSXFS},
		{FFSReadonly, "w=EROFS t=EROFS s=EROFS rd=ok st=ok op=EROFS c=EROFS m=EROFS r=EROFS", disk.FSPosix},
		{FFSShutdown, "w=EIO t=EIO s=EIO rd=EIO st=EIO op=EIO c=EIO m=EIO r=EIO", disk.FSPosix},
	} {
		t.Run(tc.kind+"/"+tc.fs.String(), func(t *testing.T) {
			p := onePlan(FaultEvent{At: ms(350), Kind: tc.kind, Nodes: []int{0}, Dur: ms(300)})
			r, err := Run(wasm, diskStateCfg(disk.Mode{FS: tc.fs}, p))
			if err != nil {
				t.Fatal(err)
			}
			st := steps(t, r.Trace, "0")
			for i := 0; i <= 10; i++ {
				want := allOK
				if i >= 3 && i <= 5 {
					want = tc.want
				}
				if st[i] != want {
					t.Fatalf("step %d: %q, want %q\n%s", i, st[i], want, r.Trace)
				}
			}
			tr := string(r.Trace)
			for _, w := range []string{"plan " + tc.kind + " [0] at 350ms for 300ms", "until 650ms", "cleared"} {
				if !strings.Contains(tr, w) {
					t.Fatalf("trace lacks %q", w)
				}
			}
			if r.Disks[0].Stats.EIOs != 0 || r.Disks[0].Stats.ENOSPCs != 0 || r.Disks[0].Stats.StateErrs == 0 {
				t.Fatalf("stats %+v", r.Disks[0].Stats)
			}
		})
	}
}

// A dirty fsync on a read-only filesystem returns EROFS; the remount on
// power loss clears the state (and the unsynced write is gone); a
// shutdown is cleared by power loss too, and a full disk is not.
func TestDiskStatesPowerLoss(t *testing.T) {
	wasm := diskStateGuest(t)
	for _, tc := range []struct {
		kind  string
		after string // results of incarnation 1's steps
	}{
		{FFSReadonly, allOK},
		{FFSShutdown, allOK},
		{FDiskFull, "w=ok t=ok s=ok rd=ok st=ok op=ok c=ENOSPC m=ENOSPC r=ENOSPC"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			p := onePlan(FaultEvent{At: ms(250), Kind: tc.kind, Nodes: []int{0}},
				FaultEvent{At: ms(500), Kind: FPowerLoss, Nodes: []int{0}, Dur: ms(50)})
			r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
			if err != nil {
				t.Fatal(err)
			}
			st := steps(t, r.Trace, "1")
			if len(st) < 5 {
				t.Fatalf("incarnation 1 ran %d steps\n%s", len(st), r.Trace)
			}
			for i, got := range st {
				if got != tc.after {
					t.Fatalf("after power loss, step %d: %q, want %q", i, got, tc.after)
				}
			}
		})
	}
}

// bad-range on /data, from offset 0 to its end, after a power loss emptied
// the page cache: a read of the range fails with EIO (C115: a bad block
// keeps failing), writes land, and an fsync with dirty data in the range
// fails with EIO. Under FsyncErrLinux the failed fsync drops the dirty
// pages, and the next step's write dirties them again, so every fsync in
// the window fails either way; after the window everything is ok.
func TestDiskStatesBadRange(t *testing.T) {
	wasm := diskStateGuest(t)
	for _, fe := range []disk.FsyncErrMode{disk.FsyncErrPosix, disk.FsyncErrLinux} {
		t.Run(fe.String(), func(t *testing.T) {
			p := onePlan(FaultEvent{At: ms(150), Kind: FPowerLoss, Nodes: []int{0}, Dur: ms(50)},
				FaultEvent{At: ms(220), Kind: FBadRange, Nodes: []int{0}, Path: "data", Dur: ms(350)},
				FaultEvent{At: ms(230), Kind: FBadRange, Nodes: []int{0}, Path: "missing", Dur: ms(10)})
			r, err := Run(wasm, diskStateCfg(disk.Mode{FsyncErr: fe}, p))
			if err != nil {
				t.Fatal(err)
			}
			st := steps(t, r.Trace, "1")
			// incarnation 1 boots at 200 ms; its steps run at 300, 400, ... ms
			for i := 0; i <= 8; i++ {
				want := allOK
				if i <= 2 {
					want = "w=ok t=ok s=EIO rd=EIO st=ok op=ok c=ok m=ok r=ok"
				}
				if st[i] != want {
					t.Fatalf("step %d: %q, want %q\n%s", i, st[i], want, r.Trace)
				}
			}
			tr := string(r.Trace)
			for _, w := range []string{"BAD RANGE ino=", "[0,end) until 570ms", "BAD RANGE path=missing: no such regular file, ignored", "cleared"} {
				if !strings.Contains(tr, w) {
					t.Fatalf("trace lacks %q", w)
				}
			}
		})
	}
}

// The four kinds in a plan file: the plan round-trips through JSON, and the
// parsed plan replays to the same trace as the original, twice.
func TestPlanRoundTripDiskKinds(t *testing.T) {
	wasm := diskStateGuest(t)
	p := onePlan(
		FaultEvent{At: ms(150), Kind: FDiskFull, Nodes: []int{0}, Dur: ms(120)},
		FaultEvent{At: ms(320), Kind: FBadRange, Nodes: []int{0}, Path: "data", From: 1024, To: 4096, Dur: ms(150)},
		FaultEvent{At: ms(550), Kind: FFSReadonly, Nodes: []int{0}}, // until the power loss remounts
		FaultEvent{At: ms(750), Kind: FPowerLoss, Nodes: []int{0}, Dur: ms(30)},
		FaultEvent{At: ms(950), Kind: FFSShutdown, Nodes: []int{0}},
	)
	if err := p.Validate(1); err != nil {
		t.Fatal(err)
	}
	file := p.Marshal()
	for _, k := range []string{`"disk-full"`, `"bad-range"`, `"path": "data"`, `"from": 1024`, `"to": 4096`, `"fs-readonly"`, `"fs-shutdown"`} {
		if !bytes.Contains(file, []byte(k)) {
			t.Fatalf("plan file lacks %s:\n%s", k, file)
		}
	}
	q, _, err := ParsePlan(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(q.Marshal(), file) {
		t.Fatalf("plan does not round-trip:\n%s\n%s", file, q.Marshal())
	}
	a, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(wasm, diskStateCfg(disk.Mode{}, q))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Trace, b.Trace) {
		t.Fatalf("parsed plan replays differently: %s vs %s", a.TraceHash, b.TraceHash)
	}
	got := strings.Join(FaultLines(a.Trace), "\n")
	for _, w := range []string{"DISK FULL until 270ms", "DISK FULL cleared", "BAD RANGE ino=2 path=data [1024,4096) until 470ms",
		"FS READ-ONLY until the end", "FS SHUTDOWN until the end"} {
		if !strings.Contains(got, w) {
			t.Fatalf("fault lines lack %q:\n%s", w, got)
		}
	}
	// The read-only state ends at the power loss (remount), not with a trace.
	if strings.Contains(got, "FS READ-ONLY cleared") {
		t.Fatalf("read-only has no end event:\n%s", got)
	}
	t.Logf("4 disk kinds + power loss: sha256=%s, plan file round-trips and replays", a.TraceHash)
}

// The persistent kinds drawn from a FaultMix: a plan generated with their
// weights on reproduces its seed's trace byte for byte (the seeded run and
// the plan run apply the same states), and every kind is drawn.
func TestPlanEqualsSeedDiskKinds(t *testing.T) {
	kinds := map[string]bool{}
	for _, seed := range []uint64{1, 2, 3} {
		c := planCfg(seed)
		c.FaultMix = FaultMix{Kill: 1, PowerLoss: 1, DiskFull: 2, BadRange: 2, FSReadonly: 2, FSShutdown: 2}
		p, err := GeneratePlan(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Validate(3); err != nil {
			t.Fatal(err)
		}
		for _, e := range p.Faults {
			kinds[e.Kind] = true
		}
		q, _, err := ParsePlan(p.Marshal())
		if err != nil {
			t.Fatal(err)
		}
		a := run(t, c)
		c.Plan, c.RandFaults = q, 0
		b := run(t, c)
		if !bytes.Equal(a.Trace, b.Trace) {
			t.Fatalf("seed %d: plan run differs from the seed run (%s vs %s)\n%s", seed, a.TraceHash, b.TraceHash, p.Marshal())
		}
	}
	for _, k := range []string{FDiskFull, FBadRange, FFSReadonly, FFSShutdown} {
		if !kinds[k] {
			t.Fatalf("seeds 1-3 never drew %s: %v", k, kinds)
		}
	}
}

func TestPlanValidateDiskKinds(t *testing.T) {
	for _, tc := range []struct {
		e   FaultEvent
		bad string
	}{
		{FaultEvent{Kind: FDiskFull, Nodes: []int{0, 1}}, ""},
		{FaultEvent{Kind: FDiskFull}, "at least one node"},
		{FaultEvent{Kind: FFSReadonly, Nodes: []int{0}, Dur: -1}, "negative dur"},
		{FaultEvent{Kind: FBadRange, Nodes: []int{0}, From: 512, To: 512}, "from < to"},
		{FaultEvent{Kind: FBadRange, Nodes: []int{0}, From: 512}, ""},
		{FaultEvent{Kind: FFSShutdown, Nodes: []int{0}, Path: "x"}, "bad-range only"},
		{FaultEvent{Kind: FFSShutdown, Nodes: []int{5}}, "not a server"},
	} {
		err := onePlan(tc.e).Validate(3)
		if (err == nil) != (tc.bad == "") || (err != nil && !strings.Contains(err.Error(), tc.bad)) {
			t.Fatalf("%+v: %v, want %q", tc.e, err, tc.bad)
		}
	}
	var m FaultMix
	if err := ParseMix("diskfull=1,badrange=2,fsro=3,fsshutdown=4", &m); err != nil || m.DiskFull != 1 || m.BadRange != 2 || m.FSReadonly != 3 || m.FSShutdown != 4 {
		t.Fatalf("ParseMix: %+v %v", m, err)
	}
}

// The shutdown state is XFS after a forced shutdown: "Every op, reads,
// opens and stats included, returns EIO" (disk/states.go). fd_seek must
// join them: xfs_file_llseek returns -EIO first thing when xfs_is_shutdown
// (fs/xfs/xfs_file.c), before any whence handling, so an invalid whence or
// a SEEK_CUR that would end negative is EIO too, not EINVAL; the fstat
// right after is the control. A read-only ext4 (FFSReadonly) does not
// affect seek: roErr gates mutating ops only, and generic_file_llseek reads
// no metadata, so the same calls there get the whence's own EINVAL.
// testdata/seekshut is the guest.
func TestSeekShutdownEIO(t *testing.T) {
	wasm := buildWasm(t, "./testdata/seekshut")
	cases := []struct {
		kind    string
		fs      disk.FSProfile
		seek    string
		stat    string
		seekneg string
		seekbad string
	}{
		{FFSShutdown, disk.FSXFS, "SEEK 0 seek /f: I/O error", "STAT stat /f: I/O error", "SEEKNEG seek /f: I/O error", "SEEKBAD seek /f: I/O error"},
		{FFSReadonly, disk.FSExt4, "SEEK 5 <nil>", "STAT <nil>", "SEEKNEG seek /f: Invalid argument", "SEEKBAD seek /f: Invalid argument"},
	}
	for _, c := range cases {
		cfg := Config{
			RunSpec: RunSpec{
				Seed:       1,
				Nodes:      1,
				StopAt:     900 * time.Millisecond,
				Net:        DefaultNet(),
				Disk:       disk.Mode{FS: c.fs},
				DiskFaults: []DiskFault{{Node: 0, Kind: c.kind, At: 100 * time.Millisecond}},
			},
		}
		r, err := Run(wasm, cfg)
		if err != nil {
			t.Fatal(c.kind, err)
		}
		var lines []string
		for _, l := range guestLines(r.Trace) {
			if rest, ok := strings.CutPrefix(l, "0 SEEK"); ok {
				lines = append(lines, "SEEK"+rest)
			}
			if rest, ok := strings.CutPrefix(l, "0 STAT "); ok {
				lines = append(lines, "STAT "+rest)
			}
		}
		if len(lines) != 4 {
			t.Fatalf("%s: guest lines %q\n%s", c.kind, lines, r.Trace)
		}
		if lines[0] != c.seek {
			t.Errorf("%s: seek = %q, want %q", c.kind, lines[0], c.seek)
		}
		if lines[1] != c.stat {
			t.Errorf("%s: stat = %q, want %q (the control)", c.kind, lines[1], c.stat)
		}
		if lines[2] != c.seekneg {
			t.Errorf("%s: negative seek = %q, want %q", c.kind, lines[2], c.seekneg)
		}
		if lines[3] != c.seekbad {
			t.Errorf("%s: bad whence = %q, want %q", c.kind, lines[3], c.seekbad)
		}
	}
}
