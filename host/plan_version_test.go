package host

import (
	"bytes"
	"fmt"
	"testing"
)

// TestParsePlanVersionRows pins ParsePlan's answer for every form the version
// key takes: absent, 0, null, negative, one, PlanVersion (3), maxPlanVersion
// (4, with MANGOSIM_FS) and one above it, and a newer or null version with no
// format key. A version this host does not read is refused by the whole error
// string, so a changed message fails here. JSON null decoded into an int leaves
// it 0, so null is refused exactly as absent and 0 are.
func TestParsePlanVersionRows(t *testing.T) {
	const body = `"seed":1,"faults":[]`
	const fsBody = `"seed":1,"args":["MANGOSIM_FS=ext4"],"faults":[]`
	rangeErr := func(v int) string {
		return fmt.Sprintf("fault plan: version %d, this host reads versions 1 to %d", v, maxPlanVersion)
	}
	formatErr := fmt.Sprintf("fault plan: format %q, want %q", "", PlanFormat)
	for _, tc := range []struct {
		name        string
		in          string
		wantErr     string // "" accepted, else the whole error string
		wantVersion int
	}{
		{
			name:    "absent",
			in:      fmt.Sprintf(`{"format":%q,%s}`, PlanFormat, body),
			wantErr: rangeErr(0),
		},
		{
			name:    "zero",
			in:      fmt.Sprintf(`{"format":%q,"version":0,%s}`, PlanFormat, body),
			wantErr: rangeErr(0),
		},
		{
			name:    "null",
			in:      fmt.Sprintf(`{"format":%q,"version":null,%s}`, PlanFormat, body),
			wantErr: rangeErr(0),
		},
		{
			name:    "minus one",
			in:      fmt.Sprintf(`{"format":%q,"version":-1,%s}`, PlanFormat, body),
			wantErr: rangeErr(-1),
		},
		{
			name:        "one",
			in:          fmt.Sprintf(`{"format":%q,"version":1,%s}`, PlanFormat, body),
			wantVersion: 1,
		},
		{
			name:        "default",
			in:          fmt.Sprintf(`{"format":%q,"version":%d,%s}`, PlanFormat, PlanVersion, body),
			wantVersion: PlanVersion,
		},
		{
			name:        "max",
			in:          fmt.Sprintf(`{"format":%q,"version":%d,%s}`, PlanFormat, maxPlanVersion, fsBody),
			wantVersion: maxPlanVersion,
		},
		{
			name:    "newer",
			in:      fmt.Sprintf(`{"format":%q,"version":%d,%s}`, PlanFormat, maxPlanVersion+1, body),
			wantErr: fmt.Sprintf("fault plan: written by a newer mangosim (plan version %d, this one reads up to %d); run it with the release that wrote it", maxPlanVersion+1, maxPlanVersion),
		},
		{
			name:    "newer, no format",
			in:      fmt.Sprintf(`{"version":%d,%s}`, maxPlanVersion+1, body),
			wantErr: formatErr,
		},
		{
			name:    "null, no format",
			in:      fmt.Sprintf(`{"version":null,%s}`, body),
			wantErr: formatErr,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, err := ParsePlan([]byte(tc.in))
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("ParsePlan(%s) = %+v, nil; want error %q", tc.in, p, tc.wantErr)
				}
				if got := err.Error(); got != tc.wantErr {
					t.Fatalf("ParsePlan(%s) error = %q, want %q", tc.in, got, tc.wantErr)
				}
				if p != nil {
					t.Fatalf("ParsePlan(%s) returned plan %+v with an error", tc.in, p)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParsePlan(%s) error = %v, want accepted", tc.in, err)
			}
			if p == nil || p.Version != tc.wantVersion {
				t.Fatalf("ParsePlan(%s) = %+v, want version %d", tc.in, p, tc.wantVersion)
			}
		})
	}
}

// TestParsePlanFSVersion pins the plan-version 4 contract for MANGOSIM_FS:
//   - ext4, xfs and posix plans at version 4 round-trip byte for byte with no
//     note (posix is a recorded profile too, since the default is ext4);
//   - a plan claiming version 5 is refused with the higher-version message;
//   - version 4 without MANGOSIM_FS, with only near-miss args, with an unknown
//     or empty FS (first or last entry), or with two entries (one of them
//     posix) is refused with the exact error string;
//   - versions 1, 2 and 3 carrying MANGOSIM_FS (at any position, any value) are
//     refused with the exact error string;
//   - a reader limited to version 3 (parsePlan with maxVer=3, the reader of the
//     releases whose default was posix) refuses the marshaled ext4, xfs and
//     posix plans with the "higher version" message and still accepts a
//     version 3 plan.
func TestParsePlanFSVersion(t *testing.T) {
	if PlanVersion != 3 || FSPlanVersion != 4 || maxPlanVersion != 4 {
		t.Fatalf("PlanVersion=%d FSPlanVersion=%d maxPlanVersion=%d, want 3, 4, 4", PlanVersion, FSPlanVersion, maxPlanVersion)
	}
	planBytes := func(ver int, args []string) []byte {
		return (&Plan{Format: PlanFormat, Version: ver, Target: "exec:TestX", Seed: 7, Args: args}).Marshal()
	}

	// Version 4 ext4, xfs and posix plans round-trip byte for byte.
	for _, fs := range []string{"ext4", "xfs", "posix"} {
		t.Run("roundtrip_"+fs, func(t *testing.T) {
			raw := planBytes(4, []string{"MANGOSIM_FAULTS=disk", PlanFSEnv + "=" + fs})
			p, note, err := ParsePlan(raw)
			if err != nil {
				t.Fatalf("ParsePlan(%s) error = %v, want accepted", fs, err)
			}
			if note != "" {
				t.Fatalf("ParsePlan(%s) note = %q, want empty", fs, note)
			}
			if p.Version != 4 {
				t.Fatalf("ParsePlan(%s) version = %d, want 4", fs, p.Version)
			}
			if !bytes.Equal(p.Marshal(), raw) {
				t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", p.Marshal(), raw)
			}
		})
	}

	// Refusal matrix: exact error string per input class.
	for _, tc := range []struct {
		name    string
		ver     int
		args    []string
		wantErr string
	}{
		{
			name:    "version_5_default",
			ver:     5,
			args:    []string{"MANGOSIM_FAULTS=disk"},
			wantErr: "fault plan: written by a newer mangosim (plan version 5, this one reads up to 4); run it with the release that wrote it",
		},
		{
			name:    "version_5_with_fs",
			ver:     5,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=ext4"},
			wantErr: "fault plan: written by a newer mangosim (plan version 5, this one reads up to 4); run it with the release that wrote it",
		},
		{
			name:    "v4_no_args",
			ver:     4,
			args:    nil,
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 0",
		},
		{
			name:    "v4_no_fs_arg",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 0",
		},
		{
			name:    "v4_near_miss_args",
			ver:     4,
			args:    []string{"MANGOSIM_FS", "MANGOSIM_FSX=ext4", "X=MANGOSIM_FS=ext4"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 0",
		},
		{
			name:    "v4_unknown_fs",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=btrfs"},
			wantErr: `fault plan: version 4 MANGOSIM_FS="btrfs": unknown filesystem profile "btrfs" (want posix, ext4 or xfs)`,
		},
		{
			name:    "v4_empty_fs",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS="},
			wantErr: `fault plan: version 4 MANGOSIM_FS="": unknown filesystem profile "" (want posix, ext4 or xfs)`,
		},
		{
			name:    "v4_bad_first_good_last",
			ver:     4,
			args:    []string{"MANGOSIM_FS=btrfs", "MANGOSIM_FS=ext4"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 2",
		},
		{
			name:    "v4_good_first_bad_last",
			ver:     4,
			args:    []string{"MANGOSIM_FS=ext4", "MANGOSIM_FS=nope"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 2",
		},
		{
			name:    "v4_two_valid_fs",
			ver:     4,
			args:    []string{"MANGOSIM_FS=ext4", "MANGOSIM_FS=xfs"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 2",
		},
		{
			name:    "v4_ext4_then_posix",
			ver:     4,
			args:    []string{"MANGOSIM_FS=ext4", "MANGOSIM_FS=posix"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 2",
		},
		{
			name:    "v4_posix_twice",
			ver:     4,
			args:    []string{"MANGOSIM_FS=posix", "MANGOSIM_FS=posix"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 2",
		},
		{
			name:    "v4_posix_then_unknown",
			ver:     4,
			args:    []string{"MANGOSIM_FS=posix", "MANGOSIM_FS=btrfs"},
			wantErr: "fault plan: version 4 requires MANGOSIM_FS in args, have 2",
		},
		{
			name:    "v4_POSIX_case",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=POSIX"},
			wantErr: `fault plan: version 4 MANGOSIM_FS="POSIX": unknown filesystem profile "POSIX" (want posix, ext4 or xfs)`,
		},
		{
			name:    "v4_posix_space",
			ver:     4,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=posix "},
			wantErr: `fault plan: version 4 MANGOSIM_FS="posix ": unknown filesystem profile "posix " (want posix, ext4 or xfs)`,
		},
		{
			name:    "v3_with_ext4_last",
			ver:     3,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=ext4"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "v3_with_ext4_first",
			ver:     3,
			args:    []string{"MANGOSIM_FS=ext4", "MANGOSIM_FAULTS=disk"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "v3_with_xfs_middle",
			ver:     3,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=xfs", "MANGOSIM_SCHED=fifo"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "v3_with_posix",
			ver:     3,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=posix"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "v3_with_unknown_fs",
			ver:     3,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=btrfs"},
			wantErr: "fault plan: version 3 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "v2_with_ext4",
			ver:     2,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=ext4"},
			wantErr: "fault plan: version 2 carries MANGOSIM_FS; filesystem plans require version 4",
		},
		{
			name:    "v1_with_ext4",
			ver:     1,
			args:    []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS=ext4"},
			wantErr: "fault plan: version 1 carries MANGOSIM_FS; filesystem plans require version 4",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, note, err := ParsePlan(planBytes(tc.ver, tc.args))
			if err == nil {
				t.Fatalf("ParsePlan(v%d, %q) = %+v, nil; want error %q", tc.ver, tc.args, p, tc.wantErr)
			}
			if got := err.Error(); got != tc.wantErr {
				t.Fatalf("ParsePlan(v%d, %q) error = %q, want %q", tc.ver, tc.args, got, tc.wantErr)
			}
			if p != nil || note != "" {
				t.Fatalf("ParsePlan(v%d, %q) returned plan=%+v note=%q with an error", tc.ver, tc.args, p, note)
			}
		})
	}

	// Near-miss args on a version 3 plan are not MANGOSIM_FS= and stay accepted.
	t.Run("v3_near_miss_accepted", func(t *testing.T) {
		p, note, err := ParsePlan(planBytes(3, []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_FS", "MANGOSIM_FSX=ext4", "X=MANGOSIM_FS=ext4"}))
		if err != nil || note != "" || p == nil || p.Version != 3 {
			t.Fatalf("v3 near-miss args: plan=%+v note=%q err=%v; want accepted v3", p, note, err)
		}
	})

	// Old-reader check: a reader limited to version 3 (parsePlan with maxVer=3)
	// refuses ext4, xfs and posix version-4 plans with the higher-version
	// message and still accepts a default version-3 plan. The release that
	// read version 4 but paired it with a non-posix entry alone refused a
	// posix one by its own rule: either way an older release refuses the
	// plan, and never runs it under another filesystem.
	t.Run("old_reader_v3", func(t *testing.T) {
		const wantHigher = "fault plan: written by a newer mangosim (plan version 4, this one reads up to 3); run it with the release that wrote it"
		for _, fs := range []string{"ext4", "xfs", "posix"} {
			raw := planBytes(4, []string{"MANGOSIM_FAULTS=disk", PlanFSEnv + "=" + fs})
			p, note, err := parsePlan(raw, 3)
			if err == nil {
				t.Fatalf("v3 reader accepted %s plan: %+v", fs, p)
			}
			if got := err.Error(); got != wantHigher {
				t.Fatalf("v3 reader(%s) error = %q, want %q", fs, got, wantHigher)
			}
			if p != nil || note != "" {
				t.Fatalf("v3 reader(%s) returned plan=%+v note=%q with error", fs, p, note)
			}
		}
		def := planBytes(3, []string{"MANGOSIM_FAULTS=disk"})
		p, note, err := parsePlan(def, 3)
		if err != nil || note != "" || p == nil || p.Version != 3 {
			t.Fatalf("v3 reader on default plan: plan=%+v note=%q err=%v; want accepted v3", p, note, err)
		}
	})
}
