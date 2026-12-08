package disk

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// EffectiveTornProfile is the torn rule New applies, over every FSProfile x
// TornProfileMode x Torn. The want table is written out, not derived from
// fsProfiles, and it must name every profile, so a new FS profile fails
// here until its torn rule is stated.
func TestEffectiveTornProfile(t *testing.T) {
	// posixTo is the rule a torn crash under TornPosix becomes, per FS.
	posixTo := map[FSProfile]TornProfileMode{
		FSPosix: TornPosix,
		FSExt4:  TornOrdered,
		FSXFS:   TornOrdered,
	}
	if len(posixTo) != len(fsProfiles) {
		t.Fatalf("want table names %d FS profiles, fsProfiles has %d", len(posixTo), len(fsProfiles))
	}
	var profiles []TornProfileMode
	for p := TornProfileMode(0); !strings.HasPrefix(p.String(), "TornProfileMode("); p++ {
		profiles = append(profiles, p)
	}
	if len(profiles) != 4 {
		t.Fatalf("torn profiles %v, want posix, ordered, writeback and ordered512", profiles)
	}
	cells := 0
	for fs := range FSProfile(len(fsProfiles)) {
		for _, tp := range profiles {
			for _, torn := range []bool{false, true} {
				m := Mode{FS: fs, TornProfile: tp, Torn: torn}
				want := tp
				if torn && tp == TornPosix {
					want = posixTo[fs]
				}
				if got := m.EffectiveTornProfile(); got != want {
					t.Errorf("fs=%v torn=%v tornprofile=%v: effective %v, want %v", fs, torn, tp, got, want)
				}
				if m.Check() != nil {
					continue // New refuses it (Torn false with a non-posix profile)
				}
				cells++
				if got := New(m, rand.New(rand.NewPCG(1, 2))).Mode().TornProfile; got != want {
					t.Errorf("fs=%v torn=%v tornprofile=%v: New applied %v, want %v", fs, torn, tp, got, want)
				}
			}
		}
	}
	if want := len(fsProfiles) * (len(profiles) + 1); cells != want {
		t.Errorf("New checked on %d cells, want %d", cells, want)
	}
	// An FS Check refuses keeps the profile as set (no index past fsProfiles).
	bad := Mode{FS: FSProfile(len(fsProfiles)), Torn: true}
	if got := bad.EffectiveTornProfile(); got != TornPosix {
		t.Errorf("unknown FS: effective %v, want posix (as set)", got)
	}
}
