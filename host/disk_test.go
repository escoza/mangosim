package host

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/internal/goenv"
)

func buildWasm(t *testing.T, pkg string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "g.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-o", out, pkg)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	reAck     = regexp.MustCompile(`(?m)^(\d+)\.(\d+) n0\.0 +\| ACK (\d+)$`)
	reCfgAck  = regexp.MustCompile(`(?m)^\S+ n0\.0 +\| CFGACK (\d+)$`)
	reRecover = regexp.MustCompile(`(?m)^\S+ n0\.1 +\| RECOVER (\d+) torn=(\d+) cfg="(?:cfg )?(\d*)"`)
)

func lastInt(re *regexp.Regexp, tr []byte, g int) int {
	ms := re.FindAllSubmatch(tr, -1)
	if len(ms) == 0 {
		return -1
	}
	v, _ := strconv.Atoi(string(ms[len(ms)-1][g]))
	return v
}

// The disk probe guest (stock os package) survives a power loss with every
// fsynced, acknowledged record and the last atomically renamed config; with
// -nosync the acknowledged records are lost. Same seed, same trace.
func TestDiskPowerLoss(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	for _, tc := range []struct {
		name   string
		mode   disk.Mode
		nosync bool
		osync  bool // O_SYNC writes instead of fsync calls (nats-server's writeAtomically)
	}{
		{"drop", disk.Mode{}, false, false},
		{"torn", disk.Mode{Torn: true}, false, false},
		{"torn-nosync", disk.Mode{Torn: true}, true, false},
		{"torn-osync", disk.Mode{Torn: true}, false, true},
		{"drop-osync", disk.Mode{}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lostSeeds := 0
			for seed := uint64(1); seed <= 5; seed++ {
				c := Config{
					RunSpec: RunSpec{
						Seed:   seed,
						Nodes:  1,
						StopAt: 900 * time.Millisecond,
						Net:    DefaultNet(),
						Disk:   tc.mode,
						Kills:  []Kill{{Node: 0, At: 500*time.Millisecond + time.Duration(seed)*7*time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true}},
						Args: func(int) []string {
							if tc.nosync {
								return []string{"-nosync"}
							}
							if tc.osync {
								return []string{"-osync"}
							}
							return nil
						},
					},
				}
				r, err := Run(wasm, c)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(r.Trace, []byte("| ERR")) {
					t.Fatalf("guest error:\n%s", r.Trace)
				}
				acked := lastInt(reAck, r.Trace, 3)
				cfgAck := lastInt(reCfgAck, r.Trace, 1)
				m := reRecover.FindSubmatch(r.Trace)
				rec := -1
				cfg := -1
				if m != nil {
					rec, _ = strconv.Atoi(string(m[1]))
					cfg, _ = strconv.Atoi(string(m[3]))
				}
				if !bytes.Contains(r.Trace, []byte("RECOVER")) {
					t.Fatalf("no recovery line:\n%s", r.Trace)
				}
				t.Logf("seed %d: acked 0..%d, cfg %d; recovered %d records, cfg %d", seed, acked, cfgAck, rec, cfg)
				if acked < 10 {
					t.Fatalf("too few acks: %d", acked)
				}
				if tc.nosync {
					if rec > acked+1 {
						t.Fatalf("recovered more than written")
					}
					if rec < acked+1 {
						lostSeeds++
					}
					continue
				}
				if rec < acked+1 {
					t.Fatalf("lost fsynced records: acked 0..%d, recovered %d", acked, rec)
				}
				if cfg < cfgAck {
					t.Fatalf("lost renamed config: acked %d, recovered %d", cfgAck, cfg)
				}
				r2, _ := Run(wasm, c)
				if !bytes.Equal(r.Trace, r2.Trace) {
					t.Fatal("not deterministic")
				}
			}
			if tc.nosync && lostSeeds == 0 {
				t.Fatal("nosync: acked records always survived power loss")
			}
		})
	}
}

func TestDiskProcessKillKeepsPageCache(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	c := Config{
		RunSpec: RunSpec{
			Seed:   3,
			Nodes:  1,
			StopAt: 900 * time.Millisecond,
			Net:    DefaultNet(),
			Disk:   disk.Mode{Torn: true},
			Kills:  []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond}},
			Args:   func(int) []string { return []string{"-nosync"} },
		},
	}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	acked := lastInt(reAck, r.Trace, 3)
	m := reRecover.FindSubmatch(r.Trace)
	if m == nil || string(m[1]) != fmt.Sprint(acked+1) {
		t.Fatalf("kill -9 should keep un-fsynced data: acked %d, %q", acked, m)
	}
}

// probe runs the disk probe guest alone for dur with the given disk mode.
func probe(t *testing.T, wasm []byte, seed uint64, mode disk.Mode, dur time.Duration, kills []Kill, args ...string) *Result {
	t.Helper()
	c := Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  1,
			StopAt: dur,
			Net:    DefaultNet(),
			Disk:   mode,
			Kills:  kills,
			Args:   func(int) []string { return args },
		},
	}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// An injected EIO reaches the stock os package as "input/output error"
// through the WASI errno, is traced, and is a pure function of the seed.
func TestDiskEIO(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	seen := 0
	for seed := uint64(1); seed <= 6; seed++ {
		m := disk.Mode{EIOProb: 0.03}
		r := probe(t, wasm, seed, m, 900*time.Millisecond, nil)
		if !bytes.Contains(r.Trace, []byte("disk: EIO ")) {
			continue
		}
		seen++
		if !bytes.Contains(bytes.ToLower(r.Trace), []byte("i/o error")) {
			t.Fatalf("seed %d: EIO not surfaced to the guest:\n%s", seed, r.Trace)
		}
		if r2 := probe(t, wasm, seed, m, 900*time.Millisecond, nil); !bytes.Equal(r.Trace, r2.Trace) {
			t.Fatalf("seed %d: EIO run not deterministic", seed)
		}
		if st := r.Disks[0].Stats; st.EIOs == 0 {
			t.Fatal("Stats.EIOs not counted")
		}
	}
	if seen < 3 {
		t.Fatalf("EIO fired on only %d of 6 seeds", seen)
	}
	// zero rate: no injected errors at all
	if r := probe(t, wasm, 1, disk.Mode{}, 900*time.Millisecond, nil); bytes.Contains(r.Trace, []byte("disk: E")) {
		t.Fatal("errors injected with zero probability")
	}
}

// ENOSPC lands a prefix of the failed write, surfaces as "no space left on
// device", and is deterministic.
func TestDiskENOSPC(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	seen, partial := 0, 0
	for seed := uint64(1); seed <= 6; seed++ {
		m := disk.Mode{ENOSPCProb: 0.03}
		r := probe(t, wasm, seed, m, 900*time.Millisecond, nil)
		if !bytes.Contains(r.Trace, []byte("disk: ENOSPC ")) {
			continue
		}
		seen++
		if !bytes.Contains(bytes.ToLower(r.Trace), []byte("no space left on device")) {
			t.Fatalf("seed %d: ENOSPC not surfaced to the guest:\n%s", seed, r.Trace)
		}
		if bytes.Contains(r.Trace, []byte("disk: ENOSPC write")) && !bytes.Contains(r.Trace, []byte("landed=0")) {
			partial++
		}
		if r2 := probe(t, wasm, seed, m, 900*time.Millisecond, nil); !bytes.Equal(r.Trace, r2.Trace) {
			t.Fatalf("seed %d: ENOSPC run not deterministic", seed)
		}
	}
	if seen < 3 {
		t.Fatalf("ENOSPC fired on only %d of 6 seeds", seen)
	}
	t.Logf("ENOSPC on %d/6 seeds, %d with a non-empty landed prefix", seen, partial)
}

// fsync takes virtual time: with a 20 ms latency the probe (which fsyncs
// each record) acknowledges far fewer records in the same window. A power
// loss that lands while an fsync is in flight leaves that record unacked, so
// every acknowledged record is still recovered.
func TestDiskFsyncLatency(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	fast := probe(t, wasm, 1, disk.Mode{Torn: true}, 900*time.Millisecond, nil)
	slow := probe(t, wasm, 1, disk.Mode{Torn: true, FsyncLat: 20 * time.Millisecond}, 900*time.Millisecond, nil)
	nf, ns := lastInt(reAck, fast.Trace, 3), lastInt(reAck, slow.Trace, 3)
	t.Logf("acks in 0.9s: no latency %d, 20ms latency %d", nf, ns)
	if ns < 5 || ns >= nf/2 {
		t.Fatalf("fsync latency had no effect: %d vs %d acks", nf, ns)
	}
	if r2 := probe(t, wasm, 1, disk.Mode{Torn: true, FsyncLat: 20 * time.Millisecond}, 900*time.Millisecond, nil); !bytes.Equal(slow.Trace, r2.Trace) {
		t.Fatal("latency run not deterministic")
	}
	for seed := uint64(1); seed <= 8; seed++ {
		m := disk.Mode{Torn: true, FsyncLat: 25 * time.Millisecond}
		k := []Kill{{Node: 0, At: 400*time.Millisecond + time.Duration(seed)*3*time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true}}
		r := probe(t, wasm, seed, m, 900*time.Millisecond, k)
		acked := lastInt(reAck, r.Trace, 3)
		rec := -1
		if mm := reRecover.FindSubmatch(r.Trace); mm != nil {
			rec, _ = strconv.Atoi(string(mm[1]))
		}
		if rec < acked+1 {
			t.Fatalf("seed %d: lost an acknowledged record under fsync latency: acked 0..%d, recovered %d", seed, acked, rec)
		}
	}
}

// A slow-disk fault multiplies fsync latency in its window and is traced.
func TestDiskSlowFault(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	c := Config{
		RunSpec: RunSpec{
			Seed:      2,
			Nodes:     1,
			StopAt:    900 * time.Millisecond,
			Net:       DefaultNet(),
			Disk:      disk.Mode{FsyncLat: 2 * time.Millisecond},
			SlowDisks: []SlowDisk{{Node: 0, At: 300 * time.Millisecond, Dur: 400 * time.Millisecond, Factor: 50}},
		},
	}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(r.Trace, []byte("SLOW DISK x50")) {
		t.Fatal("slow disk fault not traced")
	}
	inWin, before := 0, 0
	for _, m := range reAck.FindAllSubmatch(r.Trace, -1) {
		sec, _ := strconv.Atoi(string(m[1]))
		ns, _ := strconv.Atoi(string(m[2]))
		at := time.Duration(sec)*time.Second + time.Duration(ns)
		switch {
		case at < 300*time.Millisecond:
			before++
		case at < 700*time.Millisecond:
			inWin++
		}
	}
	t.Logf("acks before the fault window %d (300ms), inside it %d (400ms)", before, inWin)
	// the window is 4/3 as long; a slow disk must ack far fewer records
	if inWin*2 >= before {
		t.Fatalf("slow-disk window did not slow fsync: %d acks in window vs %d before", inWin, before)
	}
}

// An O_SYNC write that a full disk cuts short leaves its landed prefix in
// the page cache and reports (landed, ENOSPC), so fileWrite must run the
// O_SYNC fsync of what landed before it returns the error: Linux syncs a
// short write's bytes (ext4_buffered_write_iter and
// xfs_file_buffered_write call generic_write_sync(iocb, ret) whenever
// generic_perform_write wrote ret > 0 bytes; the write returns the short
// count and only the next call gets ENOSPC — grounding D10 measured this
// exact pwrite, 16384 at offset 1000 of a 1000-byte file on a full ext4
// and XFS: a short success of 3096). Without the sync a power loss drops
// the landed bytes. testdata/osyncshort is the guest: it writes at 200 ms
// with the disk full since 100 ms, loses power at 500 ms and restarts.
func TestOSyncShortWriteSyncsPrefix(t *testing.T) {
	wasm := buildWasm(t, "./testdata/osyncshort")
	re := regexp.MustCompile(`(?m)\| (WROTE .*|FOUND SIZE \d+)$`)
	for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
		t.Run(fs.String(), func(t *testing.T) {
			c := Config{
				RunSpec: RunSpec{
					Seed:       1,
					Nodes:      1,
					StopAt:     900 * time.Millisecond,
					Net:        DefaultNet(),
					Disk:       disk.Mode{FS: fs},
					DiskFaults: []DiskFault{{Node: 0, Kind: FDiskFull, At: 100 * time.Millisecond}},
					Kills:      []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true}},
				},
			}
			r, err := Run(wasm, c)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, m := range re.FindAllSubmatch(r.Trace, -1) {
				lines = append(lines, string(m[1]))
			}
			if len(lines) != 2 {
				t.Fatalf("guest lines %q\n%s", lines, r.Trace)
			}
			t.Logf("guest: %q", lines)
			if lines[1] != "FOUND SIZE 4096" {
				t.Fatalf("after power loss: %q, want FOUND SIZE 4096 (the O_SYNC write's landed 3096 bytes durable); guest saw %q", lines[1], lines[0])
			}
		})
	}
}

// The same O_SYNC rule for a write that lands bytes and still fails with
// EIO: the second iovec of one fd_write fails after the first landed. Go's
// wasip1 syscall layer writes one iovec per call (syscall.Write and Pwrite
// each build a single iovec), so this shape reaches fileWrite only from a
// non-Go wasi guest; the test drives fileWrite itself, with the second
// iovec's write picked to EIO (SetPicks; the write-path EIO injection has
// no cache gate, so a rate would fail the first iovec too). The landed
// first iovec must be durable after a power loss, as generic_write_sync
// makes it on Linux.
func TestOSyncShortWriteEIOAlsoSyncs(t *testing.T) {
	fs := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 2)))
	in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true, Write: true})
	if e != disk.OK {
		t.Fatal(e)
	}
	old := bytes.Repeat([]byte("O"), 4096)
	if _, e := fs.WriteAt(in, old, 0); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(in); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != disk.OK {
		t.Fatal(e)
	}
	// The next op is the first iovec's write; the one after it, the second
	// iovec's, is picked to fail with EIO.
	fs.SetPicks(map[int]disk.Errno{fs.Ops() + 1: disk.EIO})
	s := &Sim{}
	n := &node{sim: s, id: 0, name: "n0.0", fs: fs}
	fresh := bytes.Repeat([]byte("N"), 4096)
	total, we := s.fileWrite(n, &fileFD{in: in, sync: true}, [][]byte{fresh, bytes.Repeat([]byte("X"), 16)}, 0, false)
	if total != 4096 || disk.Errno(we) != disk.EIO {
		t.Fatalf("fileWrite = (%d, %d), want (4096, EIO): the first iovec lands, the second fails", total, we)
	}
	fs.Crash()
	in, _ = fs.Lookup(fs.Root(), "f")
	got := make([]byte, 4096)
	if _, e := fs.ReadAt(in, got, 0); e != disk.OK {
		t.Fatal(e)
	}
	if !bytes.Equal(got, fresh) {
		t.Fatalf("after power loss the O_SYNC write's landed bytes are gone: got %q", got[:8])
	}
}

// When the O_SYNC fsync of a short write itself fails, the sync's errno is
// what the write returns: generic_write_sync returns vfs_fsync_range's
// error (include/linux/fs.h) and ext4_buffered_write_iter /
// xfs_file_buffered_write return it in turn, so the call fails with EIO,
// reports no bytes and leaves the file position alone (ksys_write advances
// it only when ret >= 0). The landed prefix stays in the page cache; under
// a Linux FsyncErr model the failed writeback drops the dirty pages
// (failWriteback), so a power loss loses them and the guest, warned by the
// EIO, must not trust them. The fsync fails through a bad range over one
// dirty sector of the landed prefix; the write is cut short by a full disk.
func TestOSyncShortWriteSyncErrorReturnsEIO(t *testing.T) {
	fs := disk.New(disk.Mode{FsyncErr: disk.FsyncErrLinux}, rand.New(rand.NewPCG(3, 4)))
	in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true, Write: true})
	if e != disk.OK {
		t.Fatal(e)
	}
	old := bytes.Repeat([]byte("O"), 512)
	if _, e := fs.WriteAt(in, old, 0); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(in); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != disk.OK {
		t.Fatal(e)
	}
	fs.AddBadRange(in, 512, 1024) // the fsync of the landed prefix fails EIO
	fs.SetFull(true)              // the write lands 4096 of 16384, returns ENOSPC
	s := &Sim{}
	n := &node{sim: s, id: 0, name: "n0.0", fs: fs}
	f := &fileFD{in: in, sync: true}
	total, we := s.fileWrite(n, f, [][]byte{bytes.Repeat([]byte("N"), 16384)}, f.pos, true)
	if total != 0 || disk.Errno(we) != disk.EIO {
		t.Fatalf("fileWrite = (%d, %d), want (0, EIO): the sync's errno wins, no bytes reported", total, we)
	}
	if f.pos != 0 {
		t.Fatalf("f.pos = %d after the failed sync, want 0: ksys_write advances the position only when ret >= 0", f.pos)
	}
	fs.Crash() // power loss: the landed bytes were never durable
	in, _ = fs.Lookup(fs.Root(), "f")
	if fs.Size(in) != int64(len(old)) {
		t.Fatalf("after power loss size = %d, want %d: the landed prefix is gone", fs.Size(in), len(old))
	}
	got := make([]byte, len(old))
	if _, e := fs.ReadAt(in, got, 0); e != disk.OK {
		t.Fatal(e)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("after power loss the file holds %q, want the old %q", got[:8], old[:8])
	}
}

// An O_SYNC write that lands nothing must not fsync: generic_write_sync
// runs only when the write returned positive (ret <= 0 returns at once,
// include/linux/fs.h), so a write that failed with EIO before landing a
// byte leaves the inode's dirty data — here another fd's write — volatile.
// The write is driven through fileWrite with its one write picked to EIO
// (SetPicks; the write-path EIO injection has no cache gate, so a rate
// would fail the dirtying write too), as TestOSyncShortWriteEIOAlsoSyncs
// drives its shape: direct, with real disk state and a crash read-back.
func TestOSyncZeroLandedWriteSyncsNothing(t *testing.T) {
	fs := disk.New(disk.Mode{}, rand.New(rand.NewPCG(5, 6)))
	in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true, Write: true})
	if e != disk.OK {
		t.Fatal(e)
	}
	old := bytes.Repeat([]byte("O"), 4096)
	if _, e := fs.WriteAt(in, old, 0); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(in); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != disk.OK {
		t.Fatal(e)
	}
	s := &Sim{}
	n := &node{sim: s, id: 0, name: "n0.0", fs: fs}
	// Another fd's write leaves the inode dirty (page cache, not durable).
	dirty := bytes.Repeat([]byte("D"), 4096)
	if total, we := s.fileWrite(n, &fileFD{in: in}, [][]byte{dirty}, 0, false); total != 4096 || we != 0 {
		t.Fatalf("dirtying write = (%d, %d), want (4096, 0)", total, we)
	}
	fs.SetPicks(map[int]disk.Errno{fs.Ops(): disk.EIO}) // the next write fails, landing nothing
	total, we := s.fileWrite(n, &fileFD{in: in, sync: true}, [][]byte{bytes.Repeat([]byte("X"), 16)}, 0, false)
	if total != 0 || disk.Errno(we) != disk.EIO {
		t.Fatalf("fileWrite = (%d, %d), want (0, EIO)", total, we)
	}
	fs.Crash() // power loss: nothing was synced, so the dirty write is gone
	in, _ = fs.Lookup(fs.Root(), "f")
	got := make([]byte, 4096)
	if _, e := fs.ReadAt(in, got, 0); e != disk.OK {
		t.Fatal(e)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("after power loss the file holds %q, want the old %q: a zero-landed write must not sync the inode", got[:8], old[:8])
	}
}

// A short write on a plain (non-O_SYNC) fd is not durable: the sync after a
// write is O_SYNC's (generic_write_sync runs from a write's own flags), so
// the landed prefix of a full-disk short write stays in the page cache and
// a power loss drops it.
func TestOSyncOffShortWriteNotDurable(t *testing.T) {
	fs := disk.New(disk.Mode{}, rand.New(rand.NewPCG(7, 8)))
	in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true, Write: true})
	if e != disk.OK {
		t.Fatal(e)
	}
	old := bytes.Repeat([]byte("O"), 512)
	if _, e := fs.WriteAt(in, old, 0); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(in); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != disk.OK {
		t.Fatal(e)
	}
	fs.SetFull(true) // the write lands 4096 of 16384, returns ENOSPC
	s := &Sim{}
	n := &node{sim: s, id: 0, name: "n0.0", fs: fs}
	total, we := s.fileWrite(n, &fileFD{in: in}, [][]byte{bytes.Repeat([]byte("N"), 16384)}, 0, false)
	if total != 4096 || disk.Errno(we) != disk.ENOSPC {
		t.Fatalf("fileWrite = (%d, %d), want (4096, ENOSPC)", total, we)
	}
	fs.Crash() // power loss: no fsync ran, so the landed prefix is gone
	in, _ = fs.Lookup(fs.Root(), "f")
	if fs.Size(in) != int64(len(old)) {
		t.Fatalf("after power loss size = %d, want %d: a plain fd's short write must not be durable", fs.Size(in), len(old))
	}
	got := make([]byte, len(old))
	if _, e := fs.ReadAt(in, got, 0); e != disk.OK {
		t.Fatal(e)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("after power loss the file holds %q, want the old %q", got[:8], old[:8])
	}
}
