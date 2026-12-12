package host

import (
	"slices"
	"testing"
)

// TestHostRelationMatrix pins Header.HostRelation over the full 6 by 6 matrix
// of recorded against replaying identities (version, revision, rev+dirty,
// exe: digest, unknown, empty), both equal and distinct within each kind, plus
// pseudo-versions, linked BuildRev strings and every malformed shape
// (HostMalformed) and the edges of the accepted forms, and checks Diff, DiffSplit,
// DiffBuild, HostChange and the unverifiable warning and note text whole.
func TestHostRelationMatrix(t *testing.T) {
	relName := func(r HostRelation) string {
		switch r {
		case HostSame:
			return "same"
		case HostDiffers:
			return "differs"
		case HostUnverifiable:
			return "unverifiable"
		case HostMalformed:
			return "malformed"
		default:
			return "invalid"
		}
	}

	const (
		verA   = "v0.3.1"
		verB   = "v0.3.2"
		revA   = "4481b24e88092db771014d4d2d68ba5c9b9b67e9"
		revB   = "9999999999999999999999999999999999999999"
		dirtyA = "4481b24e88092db771014d4d2d68ba5c9b9b67e9+dirty"
		dirtyB = "9999999999999999999999999999999999999999+dirty"
		exeA   = "exe:000000000000"
		exeB   = "exe:111111111111"
		unk    = "unknown"
		unkX   = "unknownX"
		empty  = ""
		bad    = " (not a host identity mangosim writes)"
		pseudo = "v0.0.0-20261124040634-4481b24e8809"
		linked = "release-2026-12"
	)

	// The 6 by 6 matrix: recorded kind (rows) against replaying kind (columns)
	// with distinct values for same-kind cells.
	rows := []struct {
		name string
		rec  string
		rep  string
		want HostRelation
		line string // expected "host: ..." line; "" when HostSame
	}{
		// Row 1: recorded = version
		{"version vs version (same)", verA, verA, HostSame, ""},
		{"version vs version (diff)", verA, verB, HostDiffers, "host: trace has v0.3.1, this build has v0.3.2"},
		{"version vs revision", verA, revB, HostDiffers, "host: trace has v0.3.1, this build has " + revB},
		{"version vs rev+dirty", verA, dirtyB, HostDiffers, "host: trace has v0.3.1, this build has " + dirtyB},
		{"version vs exe", verA, exeB, HostUnverifiable, "host: trace has v0.3.1, this build has exe:111111111111"},
		{"version vs unknown", verA, unk, HostUnverifiable, "host: trace has v0.3.1, this build has unknown"},
		{"version vs empty", verA, empty, HostMalformed, "host: trace has v0.3.1, this build has (empty) (not a host identity mangosim writes)"},

		// Row 2: recorded = revision
		{"revision vs version", revA, verB, HostDiffers, "host: trace has " + revA + ", this build has v0.3.2"},
		{"revision vs revision (same)", revA, revA, HostSame, ""},
		{"revision vs revision (diff)", revA, revB, HostDiffers, "host: trace has " + revA + ", this build has " + revB},
		{"revision vs rev+dirty", revA, dirtyB, HostDiffers, "host: trace has " + revA + ", this build has " + dirtyB},
		{"revision vs same rev+dirty", revA, dirtyA, HostDiffers, "host: trace has " + revA + ", this build has " + dirtyA},
		{"revision vs exe", revA, exeB, HostUnverifiable, "host: trace has " + revA + ", this build has exe:111111111111"},
		{"revision vs unknown", revA, unk, HostUnverifiable, "host: trace has " + revA + ", this build has unknown"},
		{"revision vs empty", revA, empty, HostMalformed, "host: trace has " + revA + ", this build has (empty) (not a host identity mangosim writes)"},

		// Row 3: recorded = rev+dirty
		{"rev+dirty vs version", dirtyA, verB, HostDiffers, "host: trace has " + dirtyA + ", this build has v0.3.2"},
		{"rev+dirty vs revision", dirtyA, revB, HostDiffers, "host: trace has " + dirtyA + ", this build has " + revB},
		{"rev+dirty vs rev+dirty (same)", dirtyA, dirtyA, HostSame, ""},
		{"rev+dirty vs rev+dirty (diff)", dirtyA, dirtyB, HostDiffers, "host: trace has " + dirtyA + ", this build has " + dirtyB},
		{"rev+dirty vs exe", dirtyA, exeB, HostUnverifiable, "host: trace has " + dirtyA + ", this build has exe:111111111111"},
		{"rev+dirty vs unknown", dirtyA, unk, HostUnverifiable, "host: trace has " + dirtyA + ", this build has unknown"},
		{"rev+dirty vs empty", dirtyA, empty, HostMalformed, "host: trace has " + dirtyA + ", this build has (empty) (not a host identity mangosim writes)"},

		// Row 4: recorded = exe: digest
		{"exe vs version", exeA, verB, HostUnverifiable, "host: trace has exe:000000000000, this build has v0.3.2"},
		{"exe vs revision", exeA, revB, HostUnverifiable, "host: trace has exe:000000000000, this build has " + revB},
		{"exe vs rev+dirty", exeA, dirtyB, HostUnverifiable, "host: trace has exe:000000000000, this build has " + dirtyB},
		{"exe vs exe (same)", exeA, exeA, HostSame, ""},
		{"exe vs exe (diff)", exeA, exeB, HostUnverifiable, "host: trace has exe:000000000000, this build has exe:111111111111"},
		{"exe vs unknown", exeA, unk, HostUnverifiable, "host: trace has exe:000000000000, this build has unknown"},
		{"exe vs empty", exeA, empty, HostMalformed, "host: trace has exe:000000000000, this build has (empty) (not a host identity mangosim writes)"},

		// Row 5: recorded = unknown
		{"unknown vs version", unk, verB, HostUnverifiable, "host: trace has unknown, this build has v0.3.2"},
		{"unknown vs revision", unk, revB, HostUnverifiable, "host: trace has unknown, this build has " + revB},
		{"unknown vs rev+dirty", unk, dirtyB, HostUnverifiable, "host: trace has unknown, this build has " + dirtyB},
		{"unknown vs exe", unk, exeB, HostUnverifiable, "host: trace has unknown, this build has exe:111111111111"},
		{"unknown vs unknown", unk, unk, HostUnverifiable, "host: trace has unknown, this build has unknown"},
		{"unknown vs empty", unk, empty, HostMalformed, "host: trace has unknown, this build has (empty) (not a host identity mangosim writes)"},

		// "unknownX" is a well-formed source identity, not the literal
		// "unknown" (parseHostID classes it hostIDSource): a release that
		// replays one is refused (HostDiffers), never warned
		// (HostUnverifiable), and two equal ones are HostSame.
		{"unknownX vs version", unkX, verB, HostDiffers, "host: trace has unknownX, this build has v0.3.2"},
		{"version vs unknownX", verA, unkX, HostDiffers, "host: trace has v0.3.1, this build has unknownX"},
		{"unknownX vs itself", unkX, unkX, HostSame, ""},

		// Row 6: recorded = empty (an absent or null "host" decodes to "" too):
		// malformed, a hard difference for DiffBuild, never unverifiable.
		{"empty vs version", empty, verB, HostMalformed, "host: trace has (empty), this build has v0.3.2 (not a host identity mangosim writes)"},
		{"empty vs revision", empty, revB, HostMalformed, "host: trace has (empty), this build has " + revB + bad},
		{"empty vs rev+dirty", empty, dirtyB, HostMalformed, "host: trace has (empty), this build has " + dirtyB + bad},
		{"empty vs exe", empty, exeB, HostMalformed, "host: trace has (empty), this build has exe:111111111111 (not a host identity mangosim writes)"},
		{"empty vs unknown", empty, unk, HostMalformed, "host: trace has (empty), this build has unknown (not a host identity mangosim writes)"},
		{"empty vs empty", empty, empty, HostMalformed, "host: trace has (empty), this build has (empty) (not a host identity mangosim writes)"},

		// Pseudo-version and linked BuildRev are source identities too.
		{"pseudo vs pseudo (same)", pseudo, pseudo, HostSame, ""},
		{"pseudo vs version", pseudo, verA, HostDiffers, "host: trace has " + pseudo + ", this build has v0.3.1"},
		{"BuildRev vs version", linked, verA, HostDiffers, "host: trace has release-2026-12, this build has v0.3.1"},
		{"BuildRev vs exe", linked, exeA, HostUnverifiable, "host: trace has release-2026-12, this build has exe:000000000000"},

		// Malformed forms no hostVersion writes, on either side: an "exe:"
		// digest is exactly 12 lowercase hex (exeDigest), a source identity
		// has no space, control or invalid byte. Each is HostMalformed, so
		// DiffBuild refuses it (B1 of review 4886).
		{"bare exe vs exe", "exe:", exeB, HostMalformed, `host: trace has "exe:", this build has exe:111111111111` + bad},
		{"exe non-hex vs exe", "exe:zz not a digest", exeB, HostMalformed, `host: trace has "exe:zz not a digest", this build has exe:111111111111` + bad},
		{"exe 11 hex vs exe", "exe:00000000000", exeB, HostMalformed, `host: trace has "exe:00000000000", this build has exe:111111111111` + bad},
		{"exe 13 hex vs exe", "exe:0000000000000", exeB, HostMalformed, `host: trace has "exe:0000000000000", this build has exe:111111111111` + bad},
		{"exe upper hex vs exe", "exe:ABCDEFABCDEF", exeB, HostMalformed, `host: trace has "exe:ABCDEFABCDEF", this build has exe:111111111111` + bad},
		{"exe g vs exe", "exe:00000000000g", exeB, HostMalformed, `host: trace has "exe:00000000000g", this build has exe:111111111111` + bad},
		{"exe last 0x60 vs exe", "exe:00000000000`", exeB, HostMalformed, "host: trace has \"exe:00000000000`\", this build has exe:111111111111" + bad},
		{"exe last slash vs exe", "exe:00000000000/", exeB, HostMalformed, `host: trace has "exe:00000000000/", this build has exe:111111111111` + bad},
		{"exe last colon vs exe", "exe:00000000000:", exeB, HostMalformed, `host: trace has "exe:00000000000:", this build has exe:111111111111` + bad},
		{"exe first g vs exe", "exe:g00000000000", exeB, HostMalformed, `host: trace has "exe:g00000000000", this build has exe:111111111111` + bad},
		{"source with space vs version", "v0.3.1 x", verB, HostMalformed, `host: trace has "v0.3.1 x", this build has v0.3.2` + bad},
		{"source with tab vs version", "v0.3.1\tx", verB, HostMalformed, `host: trace has "v0.3.1\tx", this build has v0.3.2` + bad},
		{"source with invalid utf8 vs version", "v0.3.1\xff", verB, HostMalformed, `host: trace has "v0.3.1\xff", this build has v0.3.2` + bad},
		{"bad first byte vs version", "\x1bv0.3.1", verB, HostMalformed, `host: trace has "\x1bv0.3.1", this build has v0.3.2` + bad},
		{"version vs bare exe", verA, "exe:", HostMalformed, `host: trace has v0.3.1, this build has "exe:"` + bad},
		{"exe vs exe non-hex", exeA, "exe:zz not a digest", HostMalformed, `host: trace has exe:000000000000, this build has "exe:zz not a digest"` + bad},
		{"bare exe vs bare exe", "exe:", "exe:", HostMalformed, `host: trace has "exe:", this build has "exe:"` + bad},
		{"source with space vs itself", "a b", "a b", HostMalformed, `host: trace has "a b", this build has "a b"` + bad},
		// The edges of the accepted forms.
		{"exe all f vs exe", "exe:ffffffffffff", exeB, HostUnverifiable, "host: trace has exe:ffffffffffff, this build has exe:111111111111"},
		{"exe all 9 vs itself", "exe:999999999999", "exe:999999999999", HostSame, ""},
		{"exe all a vs itself", "exe:aaaaaaaaaaaa", "exe:aaaaaaaaaaaa", HostSame, ""},
		{"one-rune source vs itself", "x", "x", HostSame, ""},
		{"every source byte class vs version", "Az09.+_:/-", verB, HostDiffers, "host: trace has Az09.+_:/-, this build has v0.3.2"},
		{"non-ASCII source vs version", "v0.3.1-ü", verB, HostMalformed, `host: trace has "v0.3.1-ü", this build has v0.3.2` + bad},
		{"source with dollar vs version", "$HOSTREV", verB, HostMalformed, `host: trace has "$HOSTREV", this build has v0.3.2` + bad},
		{"source byte after z vs version", "v{", verB, HostMalformed, `host: trace has "v{", this build has v0.3.2` + bad},
		{"source byte before 0 vs version", "v,", verB, HostMalformed, `host: trace has "v,", this build has v0.3.2` + bad},
		{"source byte after Z vs version", "V[", verB, HostMalformed, `host: trace has "V[", this build has v0.3.2` + bad},
		{"source byte before A vs version", "V@", verB, HostMalformed, `host: trace has "V@", this build has v0.3.2` + bad},
		{"source byte before a vs version", "v`", verB, HostMalformed, "host: trace has \"v`\", this build has v0.3.2" + bad},
		{"source byte after 9 vs version", "v;", verB, HostMalformed, `host: trace has "v;", this build has v0.3.2` + bad},
	}

	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			want := Header{GuestSHA256: "g", Host: c.rec, Go: "go1.27.3"}
			got := Header{GuestSHA256: "g", Host: c.rep, Go: "go1.27.3"}
			if rel := want.HostRelation(got); rel != c.want {
				t.Errorf("HostRelation(%q, %q) = %s, want %s", c.rec, c.rep, relName(rel), relName(c.want))
			}

			// Diff, DiffSplit and DiffBuild are views over HostRelation.
			var wantDiff, wantHard, wantSoft, wantBuildHard []string
			var wantUnver string
			switch c.want {
			case HostSame:
			case HostDiffers:
				wantDiff = []string{c.line}
				wantSoft = []string{c.line}
				wantBuildHard = []string{c.line}
			case HostUnverifiable:
				wantDiff = []string{c.line}
				wantSoft = []string{c.line}
				wantUnver = c.line
			case HostMalformed:
				wantDiff = []string{c.line}
				wantSoft = []string{c.line}
				wantBuildHard = []string{c.line}
			default:
				t.Fatalf("row %q has no expected views for %s", c.name, relName(c.want))
			}
			if d := want.Diff(got); !slices.Equal(d, wantDiff) {
				t.Errorf("Diff = %q, want %q", d, wantDiff)
			}
			if h, s := want.DiffSplit(got); !slices.Equal(h, wantHard) || !slices.Equal(s, wantSoft) {
				t.Errorf("DiffSplit = (%q, %q), want (%q, %q)", h, s, wantHard, wantSoft)
			}
			if h, u := want.DiffBuild(got); !slices.Equal(h, wantBuildHard) || u != wantUnver {
				t.Errorf("DiffBuild = (%q, %q), want (%q, %q)", h, u, wantBuildHard, wantUnver)
			}
		})
	}

	// HostChange on equal unverifiable values is non-empty too, while normal
	// differing values keep the exact wording.
	if got := (Header{Host: unk, Go: "go1"}).HostChange(Header{Host: unk, Go: "go1"}); got != "host is unknown on both sides (unverifiable)" {
		t.Errorf("HostChange(unknown, unknown) = %q", got)
	}
	if got := (Header{Host: empty, Go: "go1"}).HostChange(Header{Host: empty, Go: "go1"}); got != "host is (empty) on both sides (not a host identity mangosim writes)" {
		t.Errorf("HostChange(empty, empty) = %q", got)
	}
	if got := (Header{Host: exeA, Go: "go1"}).HostChange(Header{Host: exeB, Go: "go1"}); got != "host changed from exe:000000000000 to exe:111111111111" {
		t.Errorf("HostChange(exeA, exeB) = %q", got)
	}

	// DiffBuild keeps guest, Go, fork and disk hard even when host is unverifiable.
	w := Header{GuestSHA256: "g1", Host: exeA, Go: "go1", Fork: &ForkInfo{Base: 1, At: "1s", Seed: 2}, Disk: "ext4+linux"}
	g := Header{GuestSHA256: "g2", Host: exeB, Go: "go2", Disk: "posix+posix"}
	wantHard := []string{
		"guest_sha256: trace has g1, this build has g2",
		"go: trace has go1, this build has go2",
		"fork: trace has base 1 at 1s seed 2, this run has none",
		"disk: trace has ext4+linux, this run has posix+posix",
	}
	wantUnver := "host: trace has exe:000000000000, this build has exe:111111111111"
	if hard, unver := w.DiffBuild(g); !slices.Equal(hard, wantHard) || unver != wantUnver {
		t.Errorf("DiffBuild mixed = (%q, %q), want (%q, %q)", hard, unver, wantHard, wantUnver)
	}

	// Whole-string checks on the exported unverifiable warning and note.
	wantWarn := "warning: cannot verify that this mangosim matches the one that wrote trace.txt (host: trace has exe:000000000000, this build has exe:111111111111). Replaying anyway; the result says whether the trace still matches. Pass -strict-host to refuse instead."
	if got := ReplayHostUnverifiableWarning("trace.txt", wantUnver); got != wantWarn {
		t.Errorf("ReplayHostUnverifiableWarning = %q, want %q", got, wantWarn)
	}
	if ReplayHostUnverifiableNote != "the mangosim that recorded the trace could not be identified" {
		t.Errorf("ReplayHostUnverifiableNote = %q", ReplayHostUnverifiableNote)
	}
}
