package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shrink"
)

// fsEnv is a getenv over m.
func fsEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// fsEntries is how many of args are MANGOSIM_FS= entries.
func fsEntries(args []string) int {
	n := 0
	for _, a := range args {
		if strings.HasPrefix(a, execFSEnv+"=") {
			n++
		}
	}
	return n
}

// planAtVersion returns p at plan version v, for a test that needs the plan an
// older release wrote. A plan below host.FSPlanVersion records no filesystem
// profile (host.checkPlanFS refuses a version 1 to 3 plan carrying
// MANGOSIM_FS, and no release before FSPlanVersion wrote one), so the entry a
// current exec plan carries is dropped and the plan replays on posix, as such
// a plan does. The result goes back through host.ParsePlan, so a fixture that
// cannot be a valid plan at v fails here rather than in the code under test.
func planAtVersion(t *testing.T, p *host.Plan, v int) *host.Plan {
	t.Helper()
	q := p.Clone()
	q.Version = v
	if v < host.FSPlanVersion {
		q.Args = slices.DeleteFunc(slices.Clone(q.Args), func(a string) bool { return strings.HasPrefix(a, host.PlanFSEnv+"=") })
	}
	if _, _, err := host.ParsePlan(q.Marshal()); err != nil {
		t.Fatalf("planAtVersion(%d): the fixture is not a valid plan: %v\n%s", v, err, q.Marshal())
	}
	return q
}

// TestExecFSOption: MANGOSIM_FS parses to the run's FS profile; unset and
// empty resolve via resolveFS to ext4 for a crash binary (execCrashFSDefault)
// and posix for every other binary; explicit posix, ext4 and xfs override for
// both; a name ParseFSProfile does not know, in any case, is a usage error,
// and mangosim exec exits 2 before any run. The faults label names the
// profile exactly when it differs from the run kind's default.
func TestExecFSOption(t *testing.T) {
	if execCrashFSDefault != disk.FSExt4 {
		t.Fatalf("execCrashFSDefault = %v, want ext4", execCrashFSDefault)
	}
	for _, canCrash := range []bool{false, true} {
		wantDefault := disk.FSPosix
		if canCrash {
			wantDefault = execCrashFSDefault
		}
		for _, c := range []struct {
			v    string
			set  bool
			want disk.FSProfile
			bad  bool
		}{
			{"", false, wantDefault, false},
			{"", true, wantDefault, false},
			{"posix", true, disk.FSPosix, false},
			{"ext4", true, disk.FSExt4, false},
			{"xfs", true, disk.FSXFS, false},
			{"EXT4", true, 0, true},
			{"btrfs", true, 0, true},
			{"ext4 ", true, 0, true},
		} {
			env := map[string]string{}
			if c.set {
				env[execFSEnv] = c.v
			}
			o, err := execOptions(fsEnv(env))
			switch {
			case c.bad && err == nil:
				t.Errorf("canCrash=%v %s=%q: accepted as %v, want an error", canCrash, execFSEnv, c.v, o.fs)
			case c.bad && !strings.Contains(err.Error(), execFSEnv) || c.bad && !strings.Contains(err.Error(), "posix, ext4 or xfs"):
				t.Errorf("canCrash=%v %s=%q: error %q, want it to name the setting and posix, ext4 or xfs", canCrash, execFSEnv, c.v, err)
			case !c.bad && err != nil:
				t.Errorf("canCrash=%v %s=%q: %v", canCrash, execFSEnv, c.v, err)
			case !c.bad:
				o.resolveFS(canCrash)
				if o.fs != c.want {
					t.Errorf("canCrash=%v %s=%q: fs %v, want %v", canCrash, execFSEnv, c.v, o.fs, c.want)
					continue
				}
				label := o.faultsLabel()
				if want := "[" + execFSEnv + "=" + c.want.String() + "]"; strings.Contains(label, "["+execFSEnv+"=") != (c.want != wantDefault) || c.want != wantDefault && !strings.Contains(label, want) {
					t.Errorf("canCrash=%v %s=%q: faults label %q; want %s exactly when the profile is not the run kind's default (%v)", canCrash, execFSEnv, c.v, label, want, wantDefault)
				}
			}
		}
	}
	var so, se bytes.Buffer
	missing := filepath.Join(t.TempDir(), "absent.wasm")
	if rc := execMain([]string{missing}, fsEnv(map[string]string{execFSEnv: "btrfs"}), &so, &se); rc != 2 || !strings.Contains(se.String(), execFSEnv) {
		t.Errorf("%s=btrfs: exit %d, stderr %q; want exit 2 naming the setting, before the binary is read", execFSEnv, rc, se.String())
	}
}

// fsPlanFile writes the plan a run of o records (opPlan) into dir.
func fsPlanFile(t *testing.T, o *execOpts, dir string) (string, *host.Plan) {
	t.Helper()
	p := opPlan(o, "TestX", 1, &host.Result{})
	f, err := writePlanFile(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	return f, p
}

// TestExecFSPlan: a run under each profile, the default and MANGOSIM_FS
// alike, writes a version 4 plan carrying MANGOSIM_FS=<name> exactly once; a
// run of the plan takes its FS; a plan without the entry (version 3, written
// by a release whose default was posix) is posix; the environment may only
// repeat the plan's FS; an unknown name, a missing or duplicate entry in
// version 4, or the entry in version 3 is refused.
func TestExecFSPlan(t *testing.T) {
	for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
		o, err := execOptions(fsEnv(map[string]string{"MANGOSIM_FAULTS": "disk", execFSEnv: fs.String()}))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		f, p := fsPlanFile(t, o, dir)
		if p.Version != host.FSPlanVersion {
			t.Errorf("%v: plan version %d, want %d", fs, p.Version, host.FSPlanVersion)
		}
		entry := execFSEnv + "=" + fs.String()
		if fsEntries(p.Args) != 1 || !slices.Contains(p.Args, entry) {
			t.Errorf("%v: plan args %q; want %s exactly once", fs, p.Args, entry)
		}
		r, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f}))
		if err != nil || r.fs != fs {
			t.Errorf("%v: a run of its plan: fs %v, %v; want %v", fs, r.fs, err, fs)
		}
		if r, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f, execFSEnv: fs.String()})); err != nil || r.fs != fs {
			t.Errorf("%v: the plan with the same %s repeated: %v", fs, execFSEnv, err)
		}
		for _, other := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
			if other == fs {
				continue
			}
			_, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f, execFSEnv: other.String()}))
			if err == nil || !strings.Contains(err.Error(), "drop "+execFSEnv) {
				t.Errorf("%v plan under %s=%v: %v; want it refused (drop %s)", fs, execFSEnv, other, err, execFSEnv)
			}
		}
	}
	// A version 3 plan written before the ext4 default (no entry) is posix;
	// version 4 carries exactly one known entry, posix included; version 4
	// without one, with an unknown or duplicate value, and version 3 carrying
	// MANGOSIM_FS are all refused.
	for _, c := range []struct {
		ver  int
		args []string
		want disk.FSProfile
		bad  bool
	}{
		{host.PlanVersion, []string{"MANGOSIM_FAULTS=disk"}, disk.FSPosix, false},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=xfs"}, disk.FSXFS, false},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=ext4"}, disk.FSExt4, false},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=posix"}, disk.FSPosix, false},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk"}, 0, true},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=btrfs"}, 0, true},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "="}, 0, true},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=posix", execFSEnv + "=posix"}, 0, true},
		{host.FSPlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=ext4", execFSEnv + "=nope"}, 0, true},
		{host.PlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=ext4"}, 0, true},
		{host.PlanVersion, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=posix"}, 0, true},
	} {
		p := &host.Plan{Format: host.PlanFormat, Version: c.ver, Target: "exec:TestX", Seed: 1, Args: c.args}
		f, err := writePlanFile(t.TempDir(), p)
		if err != nil {
			t.Fatal(err)
		}
		o, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f}))
		switch {
		case c.bad && (err == nil || !strings.Contains(err.Error(), execFSEnv)):
			t.Errorf("v%d plan args %q: %v, want refused naming %s", c.ver, c.args, err, execFSEnv)
		case !c.bad && (err != nil || o.fs != c.want):
			t.Errorf("v%d plan args %q: %v; want fs %v", c.ver, c.args, err, c.want)
		}
	}
}

// TestExecFSPlanVersion verifies the plan-version contract end to end through
// opPlan, host.ParsePlan and execOptions:
//   - unset and MANGOSIM_FS=posix, ext4 and xfs plans are version 4 and carry
//     MANGOSIM_FS=<name>; each round-trips through ParsePlan and MANGOSIM_PLAN
//     (including re-recording with opPlan), and the unset plan is byte-equal to
//     the ext4 one;
//   - the fixture recorded from origin/main's writer
//     (testdata/planversion/default-disk-1b95d84e.json), a version 3 plan
//     written under the posix default, still reads byte for byte and replays
//     on posix under an unset MANGOSIM_FS (never on the ext4 default), and its
//     faults re-record as a version 4 plan naming posix;
//   - version 5, version 4 without MANGOSIM_FS, version 4 with an unknown FS,
//     and version 3 with MANGOSIM_FS are each refused with the exact error.
func TestExecFSPlanVersion(t *testing.T) {
	const fixture = "testdata/planversion/default-disk-1b95d84e.json"
	mainFixture, err := os.ReadFile(filepath.Join(testWd, fixture))
	if err != nil {
		t.Fatal(err)
	}
	res := &host.Result{OpFaults: []host.FaultEvent{{Kind: host.FDiskEIO, Nodes: []int{0}, Op: 3}}}
	var posixPlan, ext4Plan []byte

	t.Run("every_profile_v4_roundtrip", func(t *testing.T) {
		for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
			o, err := execOptions(fsEnv(map[string]string{"MANGOSIM_FAULTS": "disk", execFSEnv: fs.String()}))
			if err != nil {
				t.Fatalf("%s: %v", fs, err)
			}
			p := opPlan(o, "TestX", 7, res)
			entry := execFSEnv + "=" + fs.String()
			if p.Version != host.FSPlanVersion || fsEntries(p.Args) != 1 || !slices.Contains(p.Args, entry) {
				t.Fatalf("%s: opPlan version %d args %q; want %d and %s exactly once", fs, p.Version, p.Args, host.FSPlanVersion, entry)
			}
			raw := p.Marshal()
			back, note, err := host.ParsePlan(raw)
			if err != nil || note != "" || back.Version != host.FSPlanVersion || !bytes.Equal(back.Marshal(), raw) {
				t.Fatalf("%s: ParsePlan round-trip: err=%v note=%q plan=%+v", fs, err, note, back)
			}
			f, err := writePlanFile(t.TempDir(), p)
			if err != nil {
				t.Fatal(err)
			}
			for _, canCrash := range []bool{false, true} {
				ro, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f}))
				if err != nil {
					t.Fatalf("%s (canCrash=%v): MANGOSIM_PLAN load: %v", fs, canCrash, err)
				}
				ro.resolveFS(canCrash)
				if ro.fs != fs {
					t.Fatalf("%s (canCrash=%v): MANGOSIM_PLAN resolved fs=%v, want %v", fs, canCrash, ro.fs, fs)
				}
				re := opPlan(ro, "TestX", 7, res)
				if re.Version != host.FSPlanVersion || !bytes.Equal(re.Marshal(), raw) {
					t.Fatalf("%s (canCrash=%v): re-recorded plan version=%d, want %d and byte-equal:\n%s", fs, canCrash, re.Version, host.FSPlanVersion, re.Marshal())
				}
			}
			switch fs {
			case disk.FSPosix:
				posixPlan = raw
			case disk.FSExt4:
				ext4Plan = raw
			}
		}
		// With MANGOSIM_FS unset, a crash binary's plan is byte-equal to ext4
		// and a non-crash binary's plan is byte-equal to posix; both are v4.
		for _, tc := range []struct {
			name     string
			canCrash bool
			want     []byte
		}{
			{"crash_binary_ext4", true, ext4Plan},
			{"non_crash_binary_posix", false, posixPlan},
		} {
			o, err := execOptions(fsEnv(map[string]string{"MANGOSIM_FAULTS": "disk"}))
			if err != nil {
				t.Fatal(err)
			}
			o.resolveFS(tc.canCrash)
			p := opPlan(o, "TestX", 7, res)
			if p.Version != host.FSPlanVersion || fsEntries(p.Args) != 1 || !bytes.Equal(p.Marshal(), tc.want) {
				t.Fatalf("unset %s (%s): plan version %d args %q; want byte-equal:\n%s\nwant:\n%s", execFSEnv, tc.name, p.Version, p.Args, p.Marshal(), tc.want)
			}
		}
	})

	t.Run("main_v3_plan_replays_on_posix", func(t *testing.T) {
		p, note, err := host.ParsePlan(mainFixture)
		if err != nil || note != "" || p.Version != host.PlanVersion {
			t.Fatalf("the origin/main fixture: plan %+v note %q err %v; want a version %d plan and no note", p, note, err, host.PlanVersion)
		}
		if got := p.Marshal(); !bytes.Equal(got, mainFixture) {
			t.Fatalf("the fixture re-written as read moved:\ngot:\n%s\nwant:\n%s", got, mainFixture)
		}
		for _, canCrash := range []bool{false, true} {
			o, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": filepath.Join(testWd, fixture)}))
			if err != nil {
				t.Fatal(err)
			}
			o.resolveFS(canCrash)
			if o.fs != disk.FSPosix || o.fullPlan.Version != host.PlanVersion || !bytes.Equal(o.fullPlan.Marshal(), mainFixture) {
				t.Errorf("canCrash=%v: a run of the fixture: fs %v, plan version %d, plan bytes moved %v; want posix and the plan as written", canCrash, o.fs, o.fullPlan.Version, !bytes.Equal(o.fullPlan.Marshal(), mainFixture))
			}
			if c := (&execPlan{o: o, comp: host.DefaultCompiler()}).hostConfig(context.Background(), host.CrashSeeded, 1, nil, nil, nil); c.Disk.FS != disk.FSPosix {
				t.Errorf("canCrash=%v: the fixture's run config FS %v, want posix", canCrash, c.Disk.FS)
			}
			// Its record is a new plan: version 4 naming posix, with the plan's
			// own arguments, seed and faults and nothing else changed.
			rec := opPlan(o, "TestX", p.Seed, &host.Result{OpFaults: p.Faults})
			want := (&host.Plan{Format: host.PlanFormat, Version: host.FSPlanVersion, Target: "exec:TestX", Seed: p.Seed, Args: append(slices.Clone(p.Args), execFSEnv+"=posix"), Faults: p.Faults}).Marshal()
			if !bytes.Equal(rec.Marshal(), want) {
				t.Errorf("canCrash=%v: the record of the fixture's run:\ngot:\n%s\nwant:\n%s", canCrash, rec.Marshal(), want)
			}
			if back, note, err := host.ParsePlan(rec.Marshal()); err != nil || note != "" || back.Version != host.FSPlanVersion {
				t.Errorf("canCrash=%v: the record does not read back as version %d: %v", canCrash, host.FSPlanVersion, err)
			}
		}
		// The ext4 default does not reach it: under any other profile in the
		// environment the run is refused, and under posix it is the same run.
		for _, other := range []string{"ext4", "xfs"} {
			if _, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": filepath.Join(testWd, fixture), execFSEnv: other})); err == nil || !strings.Contains(err.Error(), "drop "+execFSEnv) {
				t.Errorf("the fixture under %s=%s: %v; want it refused (drop %s)", execFSEnv, other, err, execFSEnv)
			}
		}
		if po, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": filepath.Join(testWd, fixture), execFSEnv: "posix"})); err != nil || po.fs != disk.FSPosix {
			t.Errorf("the fixture under %s=posix: fs %v, %v; want posix", execFSEnv, po.fs, err)
		}
	})

	for _, tc := range []struct {
		name    string
		ver     int
		args    []string
		wantErr string
	}{
		{
			name:    "version_5_refused",
			ver:     5,
			args:    []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=ext4"},
			wantErr: "fault plan: written by a newer mangosim (plan version 5, this one reads up to 4); run it with the release that wrote it",
		},
		{
			name:    "version_5_posix_refused",
			ver:     5,
			args:    []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=posix"},
			wantErr: "fault plan: written by a newer mangosim (plan version 5, this one reads up to 4); run it with the release that wrote it",
		},
		{
			name:    "version_4_without_fs_refused",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 0",
		},
		{
			name:    "version_4_unknown_fs_refused",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=btrfs"},
			wantErr: `fault plan: version 4 MANGOSIM_FS="btrfs": unknown filesystem profile "btrfs" (want posix, ext4 or xfs)`,
		},
		{
			name:    "version_3_with_ext4_refused",
			ver:     3,
			args:    []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=ext4"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "version_3_with_posix_refused",
			ver:     3,
			args:    []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=posix"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &host.Plan{Format: host.PlanFormat, Version: tc.ver, Target: "exec:TestX", Seed: 7, Args: tc.args}
			raw := p.Marshal()
			if _, _, err := host.ParsePlan(raw); err == nil || err.Error() != tc.wantErr {
				t.Fatalf("host.ParsePlan = %v, want %q", err, tc.wantErr)
			}
			f, err := writePlanFile(t.TempDir(), p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f})); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("execOptions(MANGOSIM_PLAN) = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	// A shrink candidate's plan (knobPlan) keeps the version and the filesystem
	// argument: it rewrites only MANGOSIM_KNOBS, so the plan mangosim shrink
	// -exec writes for a trace is still a version 4 plan that reads back.
	t.Run("shrink_candidate_keeps_version_and_fs", func(t *testing.T) {
		for _, fs := range []string{"ext4", "posix"} {
			start := &host.Plan{Format: host.PlanFormat, Version: host.FSPlanVersion, Target: "exec:TestX", Seed: 7,
				Args: []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=" + fs, knobsEnv + "=a=9"}}
			got := knobPlan(shrink.Candidate{Plan: start, Knobs: []shrink.Knob{{Flag: "a", Value: "1"}}})
			if got.Version != host.FSPlanVersion || !slices.Equal(got.Args, []string{"MANGOSIM_FAULTS=disk", execFSEnv + "=" + fs, knobsEnv + "=a=1"}) {
				t.Fatalf("%s: knobPlan: version %d args %q; want version 4 and the filesystem argument kept", fs, got.Version, got.Args)
			}
			if back, _, err := host.ParsePlan(got.Marshal()); err != nil || back == nil || back.Version != host.FSPlanVersion {
				t.Fatalf("%s: the shrunk plan does not read back as version 4: %v", fs, err)
			}
		}
	})
}

// TestExecFSModelMatrix: every way an exec run gets its disk takes the same
// FS: {non-crash, crash} x {unset, posix, ext4, xfs} x {none, disk, disk-linux}
// x {a fresh run's host config, a MANGOSIM_PLAN re-run's, a replay or shrink
// re-run of the header (execReplayModel, which loadExecRun calls for both)},
// with the profile's failed-fsync model; unset is ext4 for a crash binary and
// posix otherwise; and the printed replay line names the FS under every
// profile, the default included.
func TestExecFSModelMatrix(t *testing.T) {
	ctx := context.Background()
	comp := host.DefaultCompiler()
	for _, canCrash := range []bool{false, true} {
		def := disk.FSPosix
		if canCrash {
			def = execCrashFSDefault
		}
		for _, fsv := range []string{"", "posix", "ext4", "xfs"} {
			want := def
			if fsv != "" {
				want, _ = disk.ParseFSProfile(fsv)
			}
			for _, prof := range []string{"none", "disk", "disk-linux"} {
				name := map[bool]string{false: "plain", true: "crash"}[canCrash] + "/" + fsv + "/" + prof
				o, err := execOptions(fsEnv(map[string]string{"MANGOSIM_FAULTS": prof, execFSEnv: fsv}))
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				o.resolveFS(canCrash)
				wm := disk.Model{FS: want, FsyncErr: execProfiles[prof].Disk.FsyncErr}
				if m := execModel(o.profile, o.fs); m != wm {
					t.Errorf("%s: execModel %v, want %v", name, m, wm)
				}
				if c := (&execPlan{o: o, comp: comp}).hostConfig(ctx, host.CrashSeeded, 1, nil, nil, nil); c.Disk.FS != want {
					t.Errorf("%s: fresh run config FS %v, want %v", name, c.Disk.FS, want)
				}
				f, _ := fsPlanFile(t, o, t.TempDir())
				po, err := execOptions(fsEnv(map[string]string{"MANGOSIM_PLAN": f}))
				if err != nil {
					t.Fatalf("%s: plan re-run: %v", name, err)
				}
				po.resolveFS(canCrash)
				if c := (&execPlan{o: po, comp: comp}).hostConfig(ctx, host.CrashSeeded, 1, nil, nil, nil); c.Disk.FS != want || execModel(po.profile, po.fs) != wm {
					t.Errorf("%s: plan re-run config FS %v, model %v; want %v", name, c.Disk.FS, execModel(po.profile, po.fs), wm)
				}
				h := host.Header{Disk: wm.String(), Exec: map[string]string{"faults": prof}}
				rm, err := execReplayModel(h)
				if err != nil || rm != wm {
					t.Errorf("%s: execReplayModel of header disk %q = %v, %v; want %v", name, h.Disk, rm, err, wm)
				}
				if c := (&execRun{model: rm, comp: comp}).hostConfig(ctx, host.CrashSeeded, nil, nil, nil); c.Disk.FS != want {
					t.Errorf("%s: replay/shrink re-run config FS %v, want %v", name, c.Disk.FS, want)
				}
				line := replayEnvPrefix(h, nil) + " "
				if !strings.Contains(line, " "+execFSEnv+"="+want.String()+" ") || strings.Count(line, execFSEnv+"=") != 1 {
					t.Errorf("%s: replay line env %q; want MANGOSIM_FS=%v exactly once", name, line, want)
				}
			}
		}
	}
}

// TestExecReplayLineFS: a plan replay line sets MANGOSIM_FS to the profile
// its header's replay runs, whatever the profile and whatever the shell it is
// pasted into has: the header's disk model when it records one (the default
// included, so the line is exact under any environment), after the knobs; the
// posix legacy model of a header written before the header had the field; and
// nothing when the recorded model is not one this release reads (which
// ReadTraceFile refuses before any line is printed).
func TestExecReplayLineFS(t *testing.T) {
	for _, fs := range []disk.FSProfile{disk.FSPosix, disk.FSExt4, disk.FSXFS} {
		for _, prof := range []string{"none", "disk-linux"} {
			m := disk.Model{FS: fs, FsyncErr: execProfiles[prof].Disk.FsyncErr}
			h := host.Header{Disk: m.String(), Exec: map[string]string{"faults": prof, "timeout": "1m0s"}}
			// no clock_step, write_lat or op_lat key: the recorded off, named
			// 0s because each default is on (a pasted command would run the
			// defaults)
			want := " MANGOSIM_TIMEOUT=1m0s MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s " + execFSEnv + "=" + fs.String()
			if got := replayEnvPrefix(h, nil); got != want {
				t.Errorf("disk %s: prefix %q, want %q", h.Disk, got, want)
			}
		}
	}
	for name := range execProfiles {
		h := host.Header{Exec: map[string]string{"faults": name}}
		if got := replayEnvPrefix(h, nil); got != " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s "+execFSEnv+"=posix" {
			t.Errorf("a header recording no disk model (profile %s): prefix %q, want %q: its replay is the posix legacy model", name, got, " MANGOSIM_CLOCK_STEP=0s MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s "+execFSEnv+"=posix")
		}
	}
	if got := replayEnvPrefix(host.Header{Disk: "zfs+linux"}, nil); got != "" {
		t.Errorf("a header recording an unknown disk model: prefix %q, want \"\"", got)
	}
}

// sizeAheadLateSeeds is TestExecCrashSizeAheadLate's seed range. With the
// commit floor (disk.Inode.floorSize) MANGOSIM_FS=ext4 failed 88 of 200
// seeds of TestSizeAheadLate on the user's path (plan disk-inblock-append,
// spike 5) and the code before it none; the test asks for at least 3 of 30.
const sizeAheadLateSeeds = "1:30"

// TestExecCrashSizeAheadLate: under MANGOSIM_FS=ext4 a power loss more
// than 4 s after another file's fsync keeps the in-block size that fsync's
// commit carried, over zeros (disk's commitFloor, row D16): the crashhunt
// fixture TestSizeAheadLate fails as fault-fail on at least 3 seeds with
// SIZEAHEAD, and passes under MANGOSIM_FS=posix on every seed. Before the
// floor, ext4 passed every seed too: a file out of flight kept its old
// size. The fixture imports the crash helper, so with MANGOSIM_FS unset it
// runs the ext4 crash default and its run is the ext4 run; the posix pass
// row names posix explicitly.
func TestExecCrashSizeAheadLate(t *testing.T) {
	wasm := buildTestWasm(t, crashHuntDir)
	var mu sync.Mutex
	hits := 0
	execRunHook = func(r *host.Result) {
		if r != nil && huntSizeAhead.Match(r.Trace) {
			mu.Lock()
			hits++
			mu.Unlock()
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	run := func(fs string) (int, string, *execTest, int) {
		mu.Lock()
		hits = 0
		mu.Unlock()
		env := map[string]string{"MANGOSIM_SEEDS": sizeAheadLateSeeds, "MANGOSIM_J": "4"}
		if fs != "" {
			env[execFSEnv] = fs
		}
		rc, out, rep := runExec(t, crashHuntDir, wasm, env, "-test.run=^TestSizeAheadLate$")
		mu.Lock()
		defer mu.Unlock()
		return rc, out, testByName(rep, "TestSizeAheadLate"), hits
	}
	failing := func(tt *execTest) []uint64 {
		var seeds []uint64
		if tt != nil {
			for i := range tt.Seeds {
				if r := &tt.Seeds[i]; r.Class == clsFaultFail {
					seeds = append(seeds, r.Seed)
				}
			}
		}
		return seeds
	}
	// posix has no in-flight window, so the floor's size-over-zeros state
	// cannot appear and the fixture passes on every seed.
	rc, out, tt, n := run("posix")
	if rc != 0 || tt == nil || n != 0 {
		t.Fatalf("posix: exit %d, %d SIZEAHEAD runs, want exit 0 and none\n%s", rc, n, out)
	}
	rc, out, tt, n = run("ext4")
	failed := failing(tt)
	t.Logf("ext4 over %s: fault-fail seeds %v (%d SIZEAHEAD runs)", sizeAheadLateSeeds, failed, n)
	if rc != 1 || tt == nil || len(failed) < 3 || n == 0 {
		t.Fatalf("ext4: exit %d, fault-fail seeds %v, %d SIZEAHEAD runs; want exit 1, at least 3 and some\n%s", rc, failed, n, out)
	}
	// Unset MANGOSIM_FS on a crash binary runs the ext4 profile (this PR's
	// default), so the default run is the ext4 run.
	rcD, outD, ttD, nD := run("")
	if rcD != rc || !slices.Equal(failing(ttD), failed) || nD != n {
		t.Errorf("default (unset %s): exit %d, fault-fail seeds %v, %d SIZEAHEAD runs; want the ext4 run's: exit %d, %v, %d\n%s", execFSEnv, rcD, failing(ttD), nD, rc, failed, n, outD)
	}
}

// sizeAheadSeeds is TestExecCrashSizeAhead's seed range, chosen by
// measurement at cc1fe154 (PR #24): over seeds 1:300 MANGOSIM_FS=ext4 failed
// 24 as fault-fail, 6 of them in 1:30 (17 18 23 24 27 28), and posix failed
// none. The test asks for at least 3, so a disk-model change that moves a few
// draws does not break it, and none under posix.
const sizeAheadSeeds = "1:30"

var huntSizeAhead = regexp.MustCompile(`SIZEAHEAD f len=(\d+)`)

// TestExecCrashSizeAhead: the ext4 timing reaches the crash helper's image by
// default. The crashhunt fixture TestSizeAhead appends inside f's mapped
// first block and fsyncs other files (disk/crash.go's write_end size raise);
// under ext4 some seeds come back with f's size over zeros and fail as
// fault-fail with a crash point. With MANGOSIM_FS unset that is what happens
// (the default is ext4, the same failing seeds as MANGOSIM_FS=ext4); under
// MANGOSIM_FS=posix none does, and the summary names that profile. One
// failing seed's trace records ext4 (header disk); its replay, also under an
// environment that says MANGOSIM_FS=xfs, is identical; its plan is version 4
// with MANGOSIM_FS=ext4 and its printed replay line carries it; the plan
// alone re-runs ext4 and fails the same way, and is refused under posix. The
// same crash-point as a version 3 plan (what a release under the posix
// default wrote: no entry) runs on posix with MANGOSIM_FS unset, the byte
// for byte run MANGOSIM_FS=posix gives, and is refused under ext4 and xfs.
func TestExecCrashSizeAhead(t *testing.T) {
	wasm := buildTestWasm(t, crashHuntDir)
	var mu sync.Mutex
	hits, lastHash := 0, ""
	execRunHook = func(r *host.Result) {
		if r == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		lastHash = r.TraceHash
		if huntSizeAhead.Match(r.Trace) {
			hits++
		}
	}
	t.Cleanup(func() { execRunHook = nil })
	run := func(fs string) (int, string, *execTest, int) {
		mu.Lock()
		hits, lastHash = 0, ""
		mu.Unlock()
		env := map[string]string{"MANGOSIM_SEEDS": sizeAheadSeeds, "MANGOSIM_J": "4", "MANGOSIM_OUT": t.TempDir()}
		if fs != "" {
			env[execFSEnv] = fs
		}
		rc, out, rep := runExec(t, crashHuntDir, wasm, env, "-test.run=^TestSizeAhead$")
		mu.Lock()
		defer mu.Unlock()
		return rc, out, testByName(rep, "TestSizeAhead"), hits
	}
	failing := func(tt *execTest) (seeds []uint64, first *execRecord) {
		if tt != nil {
			for i := range tt.Seeds {
				if r := &tt.Seeds[i]; r.Class == clsFaultFail {
					seeds = append(seeds, r.Seed)
					if first == nil {
						first = r
					}
				}
			}
		}
		return seeds, first
	}
	rc, out, tt, n := run("")
	seeds, first := failing(tt)
	t.Logf("default over %s: fault-fail seeds %v (%d SIZEAHEAD runs)", sizeAheadSeeds, seeds, n)
	if rc != 1 || tt == nil || len(seeds) < 3 || n < len(seeds) || first == nil {
		t.Fatalf("default: exit %d, fault-fail seeds %v, %d SIZEAHEAD runs; want exit 1, at least 3 fault-fail seeds and a SIZEAHEAD run for each: ext4 timing is the default\n%s", rc, seeds, n, out)
	}
	if strings.Contains(out, "["+execFSEnv+"=") {
		t.Errorf("the summary names a profile for the default run:\n%s", out)
	}
	rc2, out2, tt2, _ := run("ext4")
	if seeds2, _ := failing(tt2); rc2 != rc || !slices.Equal(seeds2, seeds) {
		t.Errorf("%s=ext4: exit %d, fault-fail seeds %v; want the default's: exit %d, %v\n%s", execFSEnv, rc2, seeds2, rc, seeds, out2)
	}
	rc, out, tt, n = run("posix")
	if seeds, _ := failing(tt); rc != 0 || tt == nil || len(seeds) != 0 || n != 0 {
		t.Errorf("%s=posix: exit %d, fault-fail seeds %v, %d SIZEAHEAD runs; want exit 0 and none: posix never commits a size over zeros\n%s", execFSEnv, rc, seeds, n, out)
	}
	if !strings.Contains(out, "["+execFSEnv+"=posix]") {
		t.Errorf("the summary does not name the non-default profile:\n%s", out)
	}
	raw := readTraceBytes(t, first.Trace)
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if want := execModel(execProfiles["none"], disk.FSExt4).String(); h.Disk != want {
		t.Errorf("header disk %q, want %q", h.Disk, want)
	}
	var so, se bytes.Buffer
	if rc := replayExec(first.Trace, h, body, "", "", execHostWarn, nil, &so, &se, false); rc != 1 || !strings.Contains(so.String(), "identical trace") {
		t.Errorf("replay of the ext4 trace: rc %d, want 1 (identical, failing)\n%s%s", rc, so.String(), se.String())
	}
	// The recorded profile wins over the environment: a replay under an
	// environment that says xfs runs the header's ext4 and is the same trace.
	so.Reset()
	se.Reset()
	if rc := execMain([]string{wasm}, fsEnv(map[string]string{"MANGOSIM_REPLAY": first.Trace, execFSEnv: "xfs"}), &so, &se); rc != 1 || !strings.Contains(so.String(), "identical trace") {
		t.Errorf("replay of the ext4 trace under %s=xfs: rc %d, want 1 (identical, failing): the header's profile is the one replayed\n%s%s", execFSEnv, rc, so.String(), se.String())
	}
	if first.FaultPlan == "" || !strings.Contains(" "+first.PlanReplay+" ", " mangosim exec ") || !strings.Contains(first.PlanReplay+" ", " "+execFSEnv+"=ext4 ") {
		t.Fatalf("plan %q, replay line %q; want a plan and a line holding %s=ext4", first.FaultPlan, first.PlanReplay, execFSEnv)
	}
	pb, err := os.ReadFile(first.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(pb)
	if err != nil {
		t.Fatalf("plan %s: %v", first.FaultPlan, err)
	}
	if p.Version != host.FSPlanVersion || fsEntries(p.Args) != 1 || !slices.Contains(p.Args, execFSEnv+"=ext4") {
		t.Errorf("plan %s: version %d args %v; want version %d and %s=ext4 exactly once", first.FaultPlan, p.Version, p.Args, host.FSPlanVersion, execFSEnv)
	}
	// The plan alone (no MANGOSIM_FS in the environment) re-runs ext4 and
	// fails the same way; under MANGOSIM_FS=posix it is refused.
	// oneSeed is the record of a plan run (the plan's one seed), or nil.
	oneSeed := func(tt *execTest) *execRecord {
		if tt == nil || len(tt.Seeds) != 1 {
			return nil
		}
		return &tt.Seeds[0]
	}
	planRun := func(fs, plan string) (int, string, *execRecord, string) {
		env := map[string]string{"MANGOSIM_PLAN": plan, "MANGOSIM_OUT": t.TempDir()}
		if fs != "" {
			env[execFSEnv] = fs
		}
		rc, out, rep := runExec(t, crashHuntDir, wasm, env, "-test.run=^TestSizeAhead$")
		mu.Lock()
		defer mu.Unlock()
		return rc, out, oneSeed(testByName(rep, "TestSizeAhead")), lastHash
	}
	// A fault-fail record runs twice (the seeded run, then its faults-off
	// baseline), so the run's trace is the report's, not the hook's last.
	// The plan re-run runs CrashPlan (mode=plan vs the recording's mode=seeded),
	// so its trace hash matches an explicit MANGOSIM_FS=ext4 re-run of the
	// same plan and reproduces the SIZEAHEAD failure on ext4.
	rc, out, r, hash := planRun("", first.FaultPlan)
	_ = hash
	if rc != 1 || r == nil || r.Class != clsFaultFail || r.Seed != first.Seed || !huntSizeAhead.Match(readTraceBytes(t, r.Trace)) {
		t.Errorf("the plan's re-run: exit %d, %+v; want 1 and one SIZEAHEAD fault-fail record of seed %d\n%s", rc, r, first.Seed, out)
	}
	if rcE, outE, rE, _ := planRun("ext4", first.FaultPlan); rcE != 1 || rE == nil || rE.TraceSHA256 != r.TraceSHA256 {
		t.Errorf("the ext4 plan under %s=ext4: exit %d, %+v; want identical trace %s\n%s", execFSEnv, rcE, rE, r.TraceSHA256, outE)
	}
	if rc, out, _, _ := planRun("posix", first.FaultPlan); rc != 2 {
		t.Errorf("the ext4 plan under %s=posix: exit %d, want 2 (refused)\n%s", execFSEnv, rc, out)
	}

	// The same crash-point as a version 3 plan, the file a release under the
	// posix default wrote for this run (no profile entry): it replays on
	// posix, the byte for byte run MANGOSIM_FS=posix gives, and is never run
	// on the ext4 default.
	v3 := p.Clone()
	v3.Version = host.PlanVersion
	v3.Args = slices.DeleteFunc(slices.Clone(p.Args), func(a string) bool { return strings.HasPrefix(a, execFSEnv+"=") })
	v3File := filepath.Join(t.TempDir(), "faults-v3.json")
	if err := os.WriteFile(v3File, v3.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	v3b, err := os.ReadFile(v3File)
	if err != nil {
		t.Fatal(err)
	}
	if back, note, err := host.ParsePlan(v3b); err != nil || note != "" || back.Version != host.PlanVersion || fsEntries(back.Args) != 0 || len(back.Faults) != len(p.Faults) {
		t.Fatalf("the version 3 plan does not read as the same faults without a profile: %v (plan %+v)", err, back)
	}
	rc, out, r, hash = planRun("", v3File)
	if rc != 0 || r == nil || r.Class != clsPass || hash == "" {
		t.Errorf("the version 3 plan with %s unset: exit %d, record %+v; want exit 0 and a passing seed: it replays on posix, where no size lands over zeros\n%s", execFSEnv, rc, r, out)
	}
	if rcP, _, _, hashP := planRun("posix", v3File); rcP != 0 || hashP != hash {
		t.Errorf("the version 3 plan under %s=posix: exit %d, trace %s; the unset run gave trace %s; want the same run byte for byte", execFSEnv, rcP, hashP, hash)
	}
	for _, other := range []string{"ext4", "xfs"} {
		if rcO, outO, _, _ := planRun(other, v3File); rcO != 2 {
			t.Errorf("the version 3 plan under %s=%s: exit %d, want 2 (refused)\n%s", execFSEnv, other, rcO, outO)
		}
	}
}

// TestExecFSNonCrashKeepsPosix: a test binary that cannot crash (does not
// import mangosim.crash_arm) keeps posix timing by default across fault
// profiles (none, disk, net), so its virtual time and trace hash match
// MANGOSIM_FS=posix byte for byte; its summary leaves the default unlabelled,
// its fault plan is version 4 carrying MANGOSIM_FS=posix and its plan replay
// line names posix. Setting MANGOSIM_FS=ext4 explicitly moves the same fixture
// by +100 ms (init()'s 100 fsyncs) and prints [MANGOSIM_FS=ext4], proving the
// comparison is non-vacuous.
func TestExecFSNonCrashKeepsPosix(t *testing.T) {
	wasm := faultsFixture(t)
	rawWasm, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	imp, err := fastImportNames(rawWasm)
	if err != nil {
		t.Fatal(err)
	}
	if hasCrashHelper(imp) {
		t.Fatalf("setup: %s imports mangosim.crash_arm; need a non-crash fixture", faultsDir)
	}
	runOne := func(prof, test, fs string, extra map[string]string) (int, string, *execRecord) {
		env := map[string]string{"MANGOSIM_FAULTS": prof, "MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir()}
		if fs != "" {
			env[execFSEnv] = fs
		}
		for k, v := range extra {
			env[k] = v
		}
		rc, out, rep := runExec(t, faultsDir, wasm, env, "-test.run=^"+test+"$")
		tt := testByName(rep, test)
		if tt == nil || len(tt.Seeds) != 1 {
			t.Fatalf("%s/%s (fs=%q): exit %d, %+v\n%s", prof, test, fs, rc, tt, out)
		}
		return rc, out, &tt.Seeds[0]
	}
	for _, tc := range []struct {
		prof, test string
		wantRC     int
	}{
		{"none", "TestNoIO", 0},
		{"disk", "TestWriteFsyncRead", 0},
		{"net", "TestTCPEcho", 1},
	} {
		rcDef, outDef, recDef := runOne(tc.prof, tc.test, "", nil)
		rcPos, outPos, recPos := runOne(tc.prof, tc.test, "posix", nil)
		if rcDef != tc.wantRC || rcPos != tc.wantRC {
			t.Fatalf("%s/%s: unset rc=%d posix rc=%d, want %d\nunset:\n%s\nposix:\n%s", tc.prof, tc.test, rcDef, rcPos, tc.wantRC, outDef, outPos)
		}
		if recDef.Class != recPos.Class || recDef.VirtualNS != recPos.VirtualNS || recDef.TraceSHA256 != recPos.TraceSHA256 {
			t.Errorf("%s/%s: non-crash default differs from MANGOSIM_FS=posix:\nunset: class=%s virt=%d sha=%s\nposix: class=%s virt=%d sha=%s",
				tc.prof, tc.test, recDef.Class, recDef.VirtualNS, recDef.TraceSHA256, recPos.Class, recPos.VirtualNS, recPos.TraceSHA256)
		}
		if strings.Contains(outDef, "["+execFSEnv+"=") {
			t.Errorf("%s/%s: default summary names a profile:\n%s", tc.prof, tc.test, outDef)
		}
		if strings.Contains(outPos, "["+execFSEnv+"=") {
			t.Errorf("%s/%s: explicit posix (the non-crash default) summary names a profile:\n%s", tc.prof, tc.test, outPos)
		}
		if tc.wantRC == 1 {
			h, _, err := host.ReadTraceFile(readTraceBytes(t, recDef.Trace), host.TraceForView)
			if err != nil {
				t.Fatal(err)
			}
			if want := execModel(execProfiles[tc.prof], disk.FSPosix).String(); h.Disk != want {
				t.Errorf("%s/%s: header disk %q, want %q", tc.prof, tc.test, h.Disk, want)
			}
			pb, err := os.ReadFile(recDef.FaultPlan)
			if err != nil {
				t.Fatal(err)
			}
			p, _, err := host.ParsePlan(pb)
			if err != nil {
				t.Fatal(err)
			}
			if p.Version != host.FSPlanVersion || fsEntries(p.Args) != 1 || !slices.Contains(p.Args, execFSEnv+"=posix") {
				t.Errorf("%s/%s: plan version %d args %v; want version %d and %s=posix", tc.prof, tc.test, p.Version, p.Args, host.FSPlanVersion, execFSEnv)
			}
			if !strings.Contains(recDef.PlanReplay+" ", " "+execFSEnv+"=posix ") {
				t.Errorf("%s/%s: plan replay line %q missing %s=posix", tc.prof, tc.test, recDef.PlanReplay, execFSEnv)
			}
		}
	}
	// Non-vacuity: explicit MANGOSIM_FS=ext4 on the same non-crash fixture
	// charges init()'s 100 fsyncs (+100 ms), moves the trace hash, and labels
	// [MANGOSIM_FS=ext4] in the summary. Both runs turn the disk-call
	// latencies off (MANGOSIM_WRITE_LAT, MANGOSIM_OP_LAT; the default call
	// draws nothing at 0), so the diff is exactly the ext4 fsync's device
	// time (the profile's syncCost, 1 ms, drawn for none of the 100 fsyncs;
	// posix charges none): with the defaults on, the ext4 run's writeback
	// timers arm per dirtied file (armWriteback's delay pick among early,
	// data and late, plus the flusher phase draw when the pick is late) and
	// consume the seeded stream the write and metadata-call latencies draw
	// from, so every later draw takes another value and the diff is +100 ms
	// plus up to ~1 ms of shifted draws (+16878 ns at seed 1); the calls
	// themselves are the same set under both profiles.
	latOff := map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}
	rcDef, _, recDef := runOne("none", "TestNoIO", "", latOff)
	rcExt, outExt, recExt := runOne("none", "TestNoIO", "ext4", latOff)
	if rcDef != 0 || rcExt != 0 {
		t.Fatalf("TestNoIO: unset rc=%d ext4 rc=%d, want 0", rcDef, rcExt)
	}
	if recExt.VirtualNS-recDef.VirtualNS != 100_000_000 || recExt.TraceSHA256 == recDef.TraceSHA256 {
		t.Errorf("TestNoIO under explicit ext4: virt=%d (default %d, diff %d), sha=%s (default %s); want +100ms and a different trace",
			recExt.VirtualNS, recDef.VirtualNS, recExt.VirtualNS-recDef.VirtualNS, recExt.TraceSHA256, recDef.TraceSHA256)
	}
	if !strings.Contains(outExt, "["+execFSEnv+"=ext4]") {
		t.Errorf("TestNoIO under explicit ext4: summary does not name non-default profile:\n%s", outExt)
	}
}
