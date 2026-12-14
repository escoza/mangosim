package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// prepareRaft refuses (rc 2) a raft replay whose disk model differs from the
// one the trace records, and lets an equal one or an absent one through.
func TestPrepareRaftDiskModel(t *testing.T) {
	dir := t.TempDir()
	wasm := []byte("not a real guest")
	wp := filepath.Join(dir, "raft.wasm")
	if err := os.WriteFile(wp, wasm, 0o644); err != nil {
		t.Fatal(err)
	}
	rec := host.NewHeader(wasm, 1, []string{"-seed", "1"}, disk.Linux)
	var se bytes.Buffer
	if _, _, _, rc := prepareRaft("t.txt", rec, disk.Strict, wp, "", false, &se); rc != 2 || !strings.Contains(se.String(), "disk: trace has ext4+linux, this run has posix+posix") {
		t.Fatalf("recorded ext4+linux, replay posix+posix: rc %d, want 2 with the disk line\n%s", rc, se.String())
	}
	se.Reset()
	if _, _, _, rc := prepareRaft("t.txt", rec, disk.Linux, wp, "", false, &se); rc != 0 {
		t.Fatalf("same model: rc %d, want 0\n%s", rc, se.String())
	}
	old := rec
	old.Disk = ""
	se.Reset()
	if _, _, _, rc := prepareRaft("t.txt", old, disk.Model{FsyncErr: disk.FsyncErrLinux}, wp, "", false, &se); rc != 0 {
		t.Fatalf("absent model (old trace, args select -fsyncerr linux): rc %d, want 0\n%s", rc, se.String())
	}
}

// mangosim exec records its run's model (the run's filesystem profile and the
// profile's failed-fsync model), and a re-run takes the recorded one, or, for a header without one,
// the profile name's model as it was before the header had the field.
func TestExecDiskModel(t *testing.T) {
	for name, p := range execProfiles {
		want := disk.Strict
		if name == "disk-linux" || name == "all-linux" {
			want.FsyncErr = disk.FsyncErrLinux
		}
		for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
			w := disk.Model{FS: fs, FsyncErr: want.FsyncErr}
			if got := execModel(p, fs); got != w {
				t.Errorf("execModel(%s, %v) = %v, want %v", name, fs, got, w)
			}
		}
		if got := execLegacyModel(name); got != want {
			t.Errorf("execLegacyModel(%s) = %v, want %v", name, got, want)
		}
		h := host.Header{Exec: map[string]string{"faults": name}}
		if got, err := execReplayModel(h); err != nil || got != want {
			t.Errorf("absent model, profile %s: execReplayModel = %v, %v; want %v", name, got, err, want)
		}
		h.Disk = "ext4+linux"
		if got, err := execReplayModel(h); err != nil || got != disk.Linux {
			t.Errorf("recorded ext4+linux, profile %s: execReplayModel = %v, %v; want ext4+linux (the header, not the profile)", name, got, err)
		}
	}
	x := &execRun{model: disk.Model{FS: disk.FSXFS}, comp: host.DefaultCompiler()}
	if c := x.hostConfig(context.Background(), host.CrashSeeded, nil, nil, nil); c.Disk.FS != disk.FSXFS {
		t.Errorf("re-run config FS = %v, want the recorded xfs", c.Disk.FS)
	}
	for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
		var o execOpts
		o.profile, o.fs = execProfiles["disk-linux"], fs
		if c := (&execPlan{o: &o, comp: host.DefaultCompiler()}).hostConfig(context.Background(), host.CrashSeeded, 1, nil, nil, nil); c.Disk.FS != fs {
			t.Errorf("exec run config FS = %v, want MANGOSIM_FS's %v", c.Disk.FS, fs)
		}
	}
}
