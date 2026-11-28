package trace

import "testing"

// TestParseCrossFileRoundTrip: every composer's line parses back to its
// fields, for every reason and b-data outcome, and paths needing quotes.
func TestParseCrossFileRoundTrip(t *testing.T) {
	for _, ab := range [][2]string{{"wal", "m1"}, {"d/wal 1", `m"2`}, {"", "b"}, {"a,b", "c\n"}} {
		a, b := ab[0], ab[1]
		if c, ok := ParseCrossFile(CrossFileWord + " " + CrossFileArmed(a, b)); !ok || c != (CrossFile{A: a, B: b, Armed: true}) {
			t.Errorf("armed %q %q: %+v %v", a, b, c, ok)
		}
		for _, r := range CrossFileReasons {
			if c, ok := ParseCrossFile(CrossFileWord + " " + CrossFileRefused(a, b, r)); !ok || c != (CrossFile{A: a, B: b, Reason: r}) {
				t.Errorf("refused %q %q %q: %+v %v", a, b, r, c, ok)
			}
		}
		for _, bd := range CrossFileBData {
			for _, dk := range [][2]int{{0, 0}, {0, 1}, {3, 7}, {12, 12}} {
				msg := CrossFileWord + " " + CrossFileApplied(a, b, dk[0], dk[1], bd)
				if c, ok := ParseCrossFile(msg); !ok || c != (CrossFile{A: a, B: b, Drawn: dk[0], Kept: dk[1], BData: bd}) {
					t.Errorf("%q: %+v %v", msg, c, ok)
				}
			}
		}
	}
	if len(CrossFileReasons) != 6 || len(CrossFileBData) != 4 {
		t.Fatalf("closed sets: %v %v", CrossFileReasons, CrossFileBData)
	}
}

// TestParseCrossFileMalformed: every shape near a valid line is refused
// (checker/SPEC.md invariant 22), never read as a near match.
func TestParseCrossFileMalformed(t *testing.T) {
	for _, msg := range []string{
		``,
		`CROSS-FILE`,
		`CROSS-FILE `,
		`CROSS-FILE "a","b"`,
		`CROSS-FILE "a" armed`,
		`CROSS-FILE "a","b" armed `,
		`CROSS-FILE "a","b" armed` + "\r",
		` CROSS-FILE "a","b" armed`,
		`CROSS-FILE  "a","b" armed`,
		`CROSS-FILES "a","b" armed`,
		`CROSS-FIL "a","b" armed`,
		`cross-file "a","b" armed`,
		`# CROSS-FILE "a","b" armed`,
		`CROSS-FILE a,b armed`,
		`CROSS-FILE "a",b armed`,
		`CROSS-FILE "a", "b" armed`,
		`CROSS-FILE "a";"b" armed`,
		"CROSS-FILE `a`,\"b\" armed",
		`CROSS-FILE "\x61","b" armed`,
		`CROSS-FILE "a","b" armed armed`,
		`CROSS-FILE "a","b" ARMED`,
		`CROSS-FILE "a","b": not torn`,
		`CROSS-FILE "a","b": not torn, ignored `,
		`CROSS-FILE "a","b": not torn,ignored`,
		`CROSS-FILE "a","b": not torn, ignorEd`, // the suffix's length, not its text
		`CROSS-FILE "a","b": not torn; ignored`,
		`CROSS-FILE "a","b": not tor, ignored`,
		`CROSS-FILE "a","b": not torn x, ignored`,
		`CROSS-FILE "a","b": , ignored`,
		`CROSS-FILE "a","b":not torn, ignored`,
		`CROSS-FILE "a","b": keep 0->1, b data kept `,
		`CROSS-FILE "a","b": keep 0->1, b data kep`,
		`CROSS-FILE "a","b": keep 0->1, b data kept, b data kept`,
		`CROSS-FILE "a","b": keep 0->1, b data`,
		`CROSS-FILE "a","b": keep 0->1`,
		`CROSS-FILE "a","b": keep 2->1, b data kept`,
		`CROSS-FILE "a","b": keep -1->1, b data kept`,
		`CROSS-FILE "a","b": keep +0->1, b data kept`,
		`CROSS-FILE "a","b": keep 00->1, b data kept`,
		`CROSS-FILE "a","b": keep 0->01, b data kept`,
		`CROSS-FILE "a","b": keep 0-> 1, b data kept`,
		`CROSS-FILE "a","b": keep 0->1->2, b data kept`,
		`CROSS-FILE "a","b": keep 1, b data kept`,
		`CROSS-FILE "a","b": keep ->1, b data kept`,
		`CROSS-FILE "a","b": keep 0->99999999999, b data kept`,
		`CROSS-FILE "a","b": keep 0->1, b data kept, ignored`,
		`CROSS-FILE "a","b": not torn, ignored armed`,
		`CROSS-FILE "a","b" armed, ignored`,
	} {
		if c, ok := ParseCrossFile(msg); ok {
			t.Errorf("%q parsed: %+v", msg, c)
		}
	}
}
