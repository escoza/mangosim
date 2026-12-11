package host

import (
	"bytes"
	"regexp"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

var (
	fsyncRetryOnce sync.Once
	fsyncRetryWasm []byte
)

func fsyncRetryGuest(t *testing.T) []byte {
	t.Helper()
	fsyncRetryOnce.Do(func() { fsyncRetryWasm = buildWasm(t, "./testdata/fsyncretry") })
	if fsyncRetryWasm == nil {
		t.Fatal("testdata/fsyncretry did not build")
	}
	return fsyncRetryWasm
}

// fsyncFaultCfg runs the fsyncretry guest in mode on one node, under
// failed-fsync model fe, with a plan that fails the first fsync after the
// guest's ARM line with EIO (op 1: op 0 is the write before it).
func fsyncFaultCfg(seed uint64, mode string, m disk.Mode) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:   seed,
			Nodes:  1,
			StopAt: 900 * time.Millisecond,
			Net:    DefaultNet(),
			Disk:   m,
			Arm:    &Arm{On: "ARM", Disk: disk.Mode{FsyncErr: m.FsyncErr}, Ops: []FaultEvent{{Kind: FDiskEIO, Op: 1}}, OpsVersion: PlanVersion},
			Args:   func(int) []string { return []string{"-mode", mode} },
		},
	}
}

var (
	reGuestLine  = regexp.MustCompile(`(?m)^\S+ n0\.(\d+) +\| (.*)$`)
	reFsyncEIO   = regexp.MustCompile(`(?m) disk: EIO fsync ino=\d+ path=\S+$`)
	reFsyncPend  = regexp.MustCompile(`(?m) disk: fsync ino=\d+ EIO \(pending errseq\) path=\S+$`)
	reOpFaultOne = regexp.MustCompile(`disk-eio`)
)

// guestLines is the guest's stdout, one string per line, prefixed with the
// incarnation ("0 ACK", "1 FOUND 0").
func guestLines(tr []byte) []string {
	var out []string
	for _, m := range reGuestLine.FindAllSubmatch(tr, -1) {
		out = append(out, string(m[1])+" "+string(m[2]))
	}
	return out
}

// D6 acceptance: a guest that
// retries a failed fsync until it returns nil, then acknowledges, keeps the
// record across a power loss under the Posix model and loses it under the
// Linux model (fsyncgate): the retry returned 0 and persisted the size with
// zeros over the record (the research notes:
// noc/crash 8192 AZ), so the file is 9 bytes long and holds no record.
func TestFsyncRetryLosesData(t *testing.T) {
	wasm := fsyncRetryGuest(t)
	for _, tc := range []struct {
		fe   disk.FsyncErrMode
		torn bool
		want []string
	}{
		{disk.FsyncErrPosix, false, []string{"0 ARM", "0 SYNCERR 0 EIO", "0 ACK", "0 READ 1", "1 FOUND 1 SIZE 9"}},
		{disk.FsyncErrPosix, true, []string{"0 ARM", "0 SYNCERR 0 EIO", "0 ACK", "0 READ 1", "1 FOUND 1 SIZE 9"}},
		{disk.FsyncErrLinux, false, []string{"0 ARM", "0 SYNCERR 0 EIO", "0 ACK", "0 READ 1", "1 FOUND 0 SIZE 9"}},
		{disk.FsyncErrLinux, true, []string{"0 ARM", "0 SYNCERR 0 EIO", "0 ACK", "0 READ 1", "1 FOUND 0 SIZE 9"}},
	} {
		name := tc.fe.String()
		if tc.torn {
			name += "-torn"
		}
		t.Run(name, func(t *testing.T) {
			for seed := uint64(1); seed <= 3; seed++ {
				c := fsyncFaultCfg(seed, "retry", disk.Mode{FsyncErr: tc.fe, Torn: tc.torn})
				c.Kills = []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true}}
				r, err := Run(wasm, c)
				if err != nil {
					t.Fatal(err)
				}
				got := guestLines(r.Trace)
				if !equalStrings(got, tc.want) {
					t.Fatalf("seed %d: guest printed %q, want %q\n%s", seed, got, tc.want, r.Trace)
				}
				if n := len(reFsyncEIO.FindAll(r.Trace, -1)); n != 1 {
					t.Fatalf("seed %d: %d 'disk: EIO fsync' lines, want 1 (the retry returned 0)\n%s", seed, n, r.Trace)
				}
				if reFsyncPend.Match(r.Trace) {
					t.Fatalf("seed %d: a pending errseq report on the same fd\n%s", seed, r.Trace)
				}
				if len(r.OpFaults) != 1 || !reOpFaultOne.MatchString(r.OpFaults[0].Kind) {
					t.Fatalf("seed %d: op faults %v", seed, r.OpFaults)
				}
				dropped := r.Disks[0].Stats.FsyncDropped
				if (tc.fe == disk.FsyncErrPosix) != (dropped == 0) {
					t.Fatalf("seed %d: FsyncDropped %d", seed, dropped)
				}
				r2, err := Run(wasm, c)
				if err != nil || !bytes.Equal(r.Trace, r2.Trace) {
					t.Fatalf("seed %d: not deterministic (%v)", seed, err)
				}
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// errseq across file descriptors (Linux 4.17+, vfs.rst; research claims C18,
// C21): fd A's fsync fails and reports EIO, A's retry returns 0; fd B, open
// before the error, sees it once on its next fsync, then 0; fd C, opened
// after A reported the error, sees 0. Under Posix nothing is pending and
// A's retry persists the data.
func TestErrseqNewFDSeesPendingError(t *testing.T) {
	wasm := fsyncRetryGuest(t)
	for _, tc := range []struct {
		fe      disk.FsyncErrMode
		want    string
		pending int
	}{
		{disk.FsyncErrPosix, "0 RESULT A1=EIO A2=ok B1=ok B2=ok C1=ok", 0},
		{disk.FsyncErrLinux, "0 RESULT A1=EIO A2=ok B1=EIO B2=ok C1=ok", 1},
	} {
		t.Run(tc.fe.String(), func(t *testing.T) {
			r, err := Run(wasm, fsyncFaultCfg(1, "errseq", disk.Mode{FsyncErr: tc.fe}))
			if err != nil {
				t.Fatal(err)
			}
			got := guestLines(r.Trace)
			if len(got) != 2 || got[1] != tc.want {
				t.Fatalf("guest printed %q, want %q\n%s", got, tc.want, r.Trace)
			}
			if n := len(reFsyncPend.FindAll(r.Trace, -1)); n != tc.pending {
				t.Fatalf("%d pending reports, want %d\n%s", n, tc.pending, r.Trace)
			}
			if n := len(reFsyncEIO.FindAll(r.Trace, -1)); n != 1 {
				t.Fatalf("%d injected fsync EIOs, want 1\n%s", n, r.Trace)
			}
		})
	}
}

// The host's errseq rules on a disk error no file descriptor has seen yet
// (a writeback failure outside any fsync of an open file): a file opened
// after it reports it once, and a file opened after that report does not;
// a power loss forgets it. Called directly on syncInode, with the cursor
// a new open file gets (newFileFD, as path_open does).
func TestErrseqUnreportedErrorReachesNewFD(t *testing.T) {
	fail := false
	fs := disk.New(disk.Mode{FsyncErr: disk.FsyncErrLinux}, nil)
	fs.Hook = func(drawn disk.Errno, canEIO, canSpace bool) disk.Errno {
		if fail {
			fail = false
			return disk.EIO
		}
		return drawn
	}
	s := &Sim{}
	n := &node{sim: s, fs: fs, name: "n0"}
	in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true})
	if e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != disk.OK {
		t.Fatal(e)
	}
	old := newFileFD(n, in, 0)
	fs.WriteAt(in, []byte("x"), 0)
	fail = true
	if _, e := fs.Sync(in); e != disk.EIO { // nobody reports it
		t.Fatal(e)
	}
	a := newFileFD(n, in, 0)
	if got := s.syncInode(n, in, &a.errCursor); got != uint64(disk.EIO) {
		t.Fatalf("new fd after an unreported error: %d, want EIO", got)
	}
	if got := s.syncInode(n, in, &a.errCursor); got != 0 {
		t.Fatalf("its retry: %d", got)
	}
	b := newFileFD(n, in, 0)
	if got := s.syncInode(n, in, &b.errCursor); got != 0 {
		t.Fatalf("fd opened after the report: %d", got)
	}
	if got := s.syncInode(n, in, &old.errCursor); got != uint64(disk.EIO) {
		t.Fatalf("fd open before the error: %d, want EIO", got)
	}
	fs.WriteAt(in, []byte("y"), 0)
	fail = true
	fs.Sync(in) // a second unreported error
	fs.Crash()
	in, _ = fs.Lookup(fs.Root(), "f")
	c := newFileFD(n, in, 0)
	if got := s.syncInode(n, in, &c.errCursor); got != 0 {
		t.Fatalf("after power loss: %d", got)
	}
	if !bytes.Contains(s.trace.Bytes(), []byte("disk: fsync ino=2 EIO (pending errseq) path=f")) {
		t.Fatalf("trace:\n%s", s.trace.Bytes())
	}
}
