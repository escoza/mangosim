package disk

import (
	"errors"
	"testing"
)

// allFSProfiles returns every FSProfile the fsProfiles table names, so a
// new profile joins the round trip by itself.
func allFSProfiles() []FSProfile {
	var out []FSProfile
	for p := range fsProfiles {
		out = append(out, FSProfile(p))
	}
	return out
}

// TestModelRoundTrip strings and re-parses every combination of the
// existing profile and mode names: String and ParseModel share the names
// with the -fs and -fsyncerr flags, so the round trip must hold for every
// pair.
func TestModelRoundTrip(t *testing.T) {
	for _, fs := range allFSProfiles() {
		for m := FsyncErrPosix; m <= FsyncErrLinux; m++ {
			mo := Model{FS: fs, FsyncErr: m}
			s := mo.String()
			got, err := ParseModel(s)
			if err != nil {
				t.Fatalf("ParseModel(%q) = %v", s, err)
			}
			if got != mo {
				t.Errorf("ParseModel(%q) = %+v, want %+v", s, got, mo)
			}
			if got.String() != s {
				t.Errorf("Model%+v.String() = %q, want %q", got, got.String(), s)
			}
		}
	}
}

// TestModelString pins the spelling of the named models and of the zero
// value.
func TestModelString(t *testing.T) {
	for _, tc := range []struct {
		m    Model
		want string
	}{
		{Model{}, "posix+posix"},
		{Strict, "posix+posix"},
		{Linux, "ext4+linux"},
		{Model{FS: FSExt4, FsyncErr: FsyncErrPosix}, "ext4+posix"},
		{Model{FS: FSXFS, FsyncErr: FsyncErrLinux}, "xfs+linux"},
	} {
		if got := tc.m.String(); got != tc.want {
			t.Errorf("Model%+v.String() = %q, want %q", tc.m, got, tc.want)
		}
	}
}

// TestStrictIsZeroValue pins the plan's rule that the strict pair is the
// zero value: reordering either iota would silently reinterpret every
// recorded trace, RunID and golden that never wrote the model down.
func TestStrictIsZeroValue(t *testing.T) {
	if FSPosix != 0 || FsyncErrPosix != 0 {
		t.Fatalf("FSPosix = %d, FsyncErrPosix = %d, want both 0", uint8(FSPosix), uint8(FsyncErrPosix))
	}
	var zero Model
	if zero != Strict {
		t.Errorf("zero Model = %+v, want Strict (%+v)", zero, Strict)
	}
	if got := (&Model{}).String(); got != "posix+posix" {
		t.Errorf("zero Model.String() = %q, want %q", got, "posix+posix")
	}
}

// TestDefaultModelIsLinux pins the one default: DefaultModel is Linux,
// which is ext4's crash rules with Linux's failed-fsync semantics (not
// ext4+posix, not strict).
func TestDefaultModelIsLinux(t *testing.T) {
	if got := DefaultModel(); got != Linux {
		t.Errorf("DefaultModel() = %+v (%s), want Linux (%s)", got, got, Linux)
	}
	if want := (Model{FS: FSExt4, FsyncErr: FsyncErrLinux}); Linux != want {
		t.Errorf("Linux = %+v, want %+v", Linux, want)
	}
}

// TestParseModelRejects fails closed: every malformed, unknown or
// mis-spelled name is an error, and the returned Model is the zero value.
func TestParseModelRejects(t *testing.T) {
	for _, s := range []string{
		"",                // empty
		"ext4",            // no separator
		"+linux",          // no fs name
		"ext4+",           // no fsyncerr name
		"ext4+linux+more", // trailing junk
		"linux+ext4",      // halves swapped
		"vfat+linux",      // unknown fs name
		"ext4+zfs",        // unknown fsyncerr name
		"bogus+bogus",     // both unknown
		"EXT4+linux",      // case-sensitive names
		" ext4+linux",     // leading space
		"ext4 +linux",     // inner space
		"ext4+linux\n",    // trailing newline
	} {
		got, err := ParseModel(s)
		if err == nil {
			t.Errorf("ParseModel(%q) = %+v, want an error", s, got)
			continue
		}
		if got != (Model{}) {
			t.Errorf("ParseModel(%q) = %+v with err %v, want the zero Model", s, got, err)
		}
	}
	// An unknown half wraps the half's own parse error (R20).
	for _, s := range []string{"vfat+linux", "ext4+zfs"} {
		if _, err := ParseModel(s); errors.Unwrap(err) == nil {
			t.Errorf("ParseModel(%q) error %v wraps nothing, want the half's parse error", s, err)
		}
	}
}

// TestDefaultModelNotAliased: DefaultModel does not read the exported var
// Linux, so a stray assignment to it in any package cannot move every
// command's default (R6). Not parallel: it writes the package var and
// restores it before any parallel test resumes.
func TestDefaultModelNotAliased(t *testing.T) {
	saved := Linux
	defer func() { Linux = saved }()
	Linux = Strict
	if got, want := DefaultModel(), (Model{FS: FSExt4, FsyncErr: FsyncErrLinux}); got != want {
		t.Errorf("after Linux = Strict, DefaultModel() = %s, want %s", got, want)
	}
}

// TestParseModelAccepts checks a few shapes ParseModel must take, beyond
// the round trip: the named models parse to their vars.
func TestParseModelAccepts(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want Model
	}{
		{"posix+posix", Strict},
		{"ext4+linux", Linux},
		{"xfs+posix", Model{FS: FSXFS, FsyncErr: FsyncErrPosix}},
		// btrfs is an alias of linux (fsyncErrNames): it parses, and
		// prints back as linux.
		{"posix+btrfs", Model{FS: FSPosix, FsyncErr: FsyncErrLinux}},
		{"xfs+btrfs", Model{FS: FSXFS, FsyncErr: FsyncErrLinux}},
	} {
		got, err := ParseModel(tc.s)
		if err != nil {
			t.Fatalf("ParseModel(%q) = %v", tc.s, err)
		}
		if got != tc.want {
			t.Errorf("ParseModel(%q) = %+v, want %+v", tc.s, got, tc.want)
		}
	}
}
