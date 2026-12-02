package host

import (
	"math/rand/v2"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// armDisk is one armed disk of profile fsp wired to a Sim's real diskHook
// (no guest): the Arm a, the forced fault's kind minKind (odd: ENOSPC
// where the op can take both), and picks. The disk draws on every op but
// practically never fails (EIOProb 1e-9, as MANGOSIM_FAULT_RATE near 0).
func armDisk(t *testing.T, fsp disk.FSProfile, a *Arm, minKind uint64, picks map[int]disk.Errno) (*Sim, *disk.FS) {
	t.Helper()
	fs := disk.New(disk.Mode{FS: fsp, EIOProb: 1e-9}, rand.New(rand.NewPCG(1, 2)))
	fs.SetPicks(picks)
	s := &Sim{cfg: Config{RunSpec: RunSpec{Arm: a}}, disks: []*disk.FS{fs}}
	if err := s.armInit(); err != nil {
		t.Fatal(err)
	}
	s.arm.armed, s.arm.minKind = true, minKind
	fs.Hook = s.diskHook(0)
	return s, fs
}

func armCreate(fs *disk.FS, name string) disk.Errno {
	_, e := fs.Open(fs.Root(), name, disk.OpenFlags{Create: true})
	return e
}

func armKinds(evs []FaultEvent) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

// Plan code step 9 (a), the forced Min fault (MANGOSIM_FAULTS_MIN=1) and the
// canSpace hand-off: on an op whose -fs profile cannot give ENOSPC (an ext4
// create with room, an xfs rename) the forced fault is EIO for every
// minKind; where the op can take ENOSPC (posix create, ext4 mkdir) an odd
// minKind still forces ENOSPC; an op that takes neither (a cached read)
// gets no fault and leaves the forced fault to the next op.
func TestArmMinDiskNameOp(t *testing.T) {
	for _, c := range []struct {
		name    string
		fs      disk.FSProfile
		minKind uint64
		op      func(*disk.FS) disk.Errno
		want    string
	}{
		{"ext4 create odd", disk.FSExt4, 1, func(fs *disk.FS) disk.Errno { return armCreate(fs, "n") }, FDiskEIO},
		{"ext4 create even", disk.FSExt4, 2, func(fs *disk.FS) disk.Errno { return armCreate(fs, "n") }, FDiskEIO},
		{"posix create odd", disk.FSPosix, 1, func(fs *disk.FS) disk.Errno { return armCreate(fs, "n") }, FDiskENOSPC},
		{"posix create even", disk.FSPosix, 2, func(fs *disk.FS) disk.Errno { return armCreate(fs, "n") }, FDiskEIO},
		{"ext4 mkdir odd", disk.FSExt4, 1, func(fs *disk.FS) disk.Errno { return fs.Mkdir(fs.Root(), "m") }, FDiskENOSPC},
		{"xfs create odd", disk.FSXFS, 1, func(fs *disk.FS) disk.Errno { return armCreate(fs, "n") }, FDiskENOSPC},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, fs := armDisk(t, c.fs, &Arm{MinDisk: true}, c.minKind, nil)
			want := map[string]disk.Errno{FDiskEIO: disk.EIO, FDiskENOSPC: disk.ENOSPC}[c.want]
			if e := c.op(fs); e != want {
				t.Fatalf("errno %v, want %v", e, want)
			}
			if got := armKinds(s.arm.injected); len(got) != 1 || got[0] != c.want {
				t.Fatalf("forced fault %v, want [%s]", got, c.want)
			}
		})
	}
	t.Run("xfs rename odd", func(t *testing.T) {
		s, fs := armDisk(t, disk.FSXFS, &Arm{MinDisk: true}, 1, nil)
		s.arm.armed = false
		if e := armCreate(fs, "a"); e != disk.OK {
			t.Fatal(e)
		}
		s.arm.armed = true
		if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != disk.EIO {
			t.Fatalf("xfs rename under Min, odd: %v, want EIO", e)
		}
	})
	t.Run("cached read: no fault", func(t *testing.T) {
		s, fs := armDisk(t, disk.FSExt4, &Arm{MinDisk: true}, 1, nil)
		s.arm.armed = false
		f, _ := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true})
		if _, e := fs.WriteAt(f, []byte("x"), 0); e != disk.OK {
			t.Fatal(e)
		}
		s.arm.armed = true
		if _, e := fs.ReadAt(f, make([]byte, 1), 0); e != disk.OK {
			t.Fatalf("cached read under Min: %v, want ok (canEIO and canSpace false)", e)
		}
		if len(s.arm.injected) != 0 || s.arm.minDone {
			t.Fatalf("a cached read took the forced fault: %v", s.arm.injected)
		}
		if e := fs.Mkdir(fs.Root(), "m"); e != disk.ENOSPC || len(s.arm.injected) != 1 {
			t.Fatalf("the next op: %v %v, want the forced ENOSPC", e, s.arm.injected)
		}
	})
}

// Plan code step 9 through Run: an Arm plan with disk-enospc on each of the
// first 60 disk ops after READY, under ext4, hits the guest's creates with
// room, and Result.PlanUntaken carries those plan events (their IDs) to
// the caller that refuses the run.
func TestArmPlanUntakenResult(t *testing.T) {
	wasm := diskStateGuest(t)
	var ops []FaultEvent
	for i := range 60 {
		ops = append(ops, FaultEvent{ID: 100 + i, Kind: FDiskENOSPC, Op: i, Nodes: []int{0}})
	}
	cfg := diskStateCfg(disk.Mode{FS: disk.FSExt4}, nil)
	cfg.Arm = &Arm{On: "READY", Ops: ops, OpsVersion: PlanVersion}
	r, err := Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.PlanUntaken) == 0 {
		t.Fatalf("no untaken plan event; injected %v", r.OpFaults)
	}
	for _, e := range r.PlanUntaken {
		if e.ID != 100+e.Op || e.Kind != FDiskENOSPC {
			t.Fatalf("untaken %+v: not the plan's event", e)
		}
	}
}

// Plan code step 9 (b) and (c): an Arm plan's disk-enospc on an op that
// cannot take ENOSPC (an ext4 create with room) is not injected and is
// listed in PlanUntaken with its plan ID, never silently dropped; under
// posix the same plan injects it. A disk pick of ENOSPC on that op keeps
// the SetPicks contract: OK, no fault, nothing untaken.
func TestArmPlanENOSPCUntaken(t *testing.T) {
	plan := func() *Arm {
		return &Arm{Ops: []FaultEvent{{ID: 7, Kind: FDiskENOSPC, Op: 0, Nodes: []int{0}}}, OpsVersion: PlanVersion}
	}
	s, fs := armDisk(t, disk.FSExt4, plan(), 1, nil)
	if e := armCreate(fs, "n"); e != disk.OK {
		t.Fatalf("ext4 create with room under a planned ENOSPC: %v, want ok", e)
	}
	if len(s.arm.injected) != 0 || len(s.arm.untaken) != 1 || s.arm.untaken[0].ID != 7 || s.arm.untaken[0].Op != 0 {
		t.Fatalf("ext4: injected %v, untaken %v; want none injected, plan event 7 untaken", s.arm.injected, s.arm.untaken)
	}
	s, fs = armDisk(t, disk.FSPosix, plan(), 1, nil)
	if e := armCreate(fs, "n"); e != disk.ENOSPC {
		t.Fatalf("posix create under a planned ENOSPC: %v", e)
	}
	if got := armKinds(s.arm.injected); len(got) != 1 || got[0] != FDiskENOSPC || s.arm.untaken != nil {
		t.Fatalf("posix: injected %v untaken %v", got, s.arm.untaken)
	}
	// The pick: a plan exists (empty), so only !picked keeps it out of untaken.
	s, fs = armDisk(t, disk.FSExt4, &Arm{Ops: []FaultEvent{}, OpsVersion: PlanVersion}, 1, map[int]disk.Errno{0: disk.ENOSPC})
	if e := armCreate(fs, "n"); e != disk.OK {
		t.Fatalf("ext4 create picked ENOSPC: %v, want ok (SetPicks: dropped)", e)
	}
	if s.arm.injected != nil || s.arm.untaken != nil || fs.Stats.ENOSPCs != 0 {
		t.Fatalf("pick: injected %v untaken %v stats %+v", s.arm.injected, s.arm.untaken, fs.Stats)
	}
}
