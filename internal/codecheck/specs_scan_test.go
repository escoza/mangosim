package codecheck

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fixtureSpec loads testdata/specs/p and its SPEC.md.
func fixtureSpec(t *testing.T) (*pkgInfo, string) {
	t.Helper()
	p := loadTree(t, filepath.Join("testdata", "specs"))["p"]
	if p == nil || p.Specs["SPEC.md"] == "" {
		t.Fatal("testdata/specs/p or its SPEC.md is missing")
	}
	return p, p.Specs["SPEC.md"]
}

// TestCoversEntries checks that only the Covers section is read, in order and
// without duplicates.
func TestCoversEntries(t *testing.T) {
	_, md := fixtureSpec(t)
	want := []string{"T", "T.F", "T.M", "T.Emb", "hidden", "C", "V", "a-name", "fencing",
		"kindRules", "untestedKinds", "Gone", "T.Nope", "U.M", "no-such-name"}
	if got := coversEntries(md); !reflect.DeepEqual(got, want) {
		t.Errorf("entries\n got: %q\nwant: %q", got, want)
	}
}

// TestCheckCoversFixture checks that a name the package does not declare, a
// missing member, a missing type and a missing string literal each fail, and
// that types, fields, embedded fields, methods (qualified and bare), consts,
// vars and registry entry strings pass.
func TestCheckCoversFixture(t *testing.T) {
	p, md := fixtureSpec(t)
	msgs := checkCovers(p, "SPEC.md", coversEntries(md))
	want := []string{"`Gone`, which package p neither declares", "`T.Nope`, but `T` has no method or field `Nope`",
		"`U.M`, but p declares no top-level `U`", "`no-such-name`, which is no string literal"}
	if len(msgs) != len(want) {
		t.Fatalf("msgs = %q, want %d", msgs, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(msgs[i], "p/SPEC.md: Covers names ") || !strings.Contains(msgs[i], w) || !strings.Contains(msgs[i], "fix the spec or the code") {
			t.Errorf("msgs[%d] = %q, want it to contain %q", i, msgs[i], w)
		}
	}
}

// TestUncoveredFixture checks the exported-surface list: exported top-level
// names missing from Covers, not methods or unexported names.
func TestUncoveredFixture(t *testing.T) {
	p, md := fixtureSpec(t)
	if got, want := uncovered(p, coversEntries(md)), []string{"p:Emb", "p:Exported"}; !reflect.DeepEqual(got, want) {
		t.Errorf("uncovered = %q, want %q", got, want)
	}
}

// TestCheckRegistriesFixture checks that a covered registry without a test
// reference fails and one with a reference passes.
func TestCheckRegistriesFixture(t *testing.T) {
	p, md := fixtureSpec(t)
	msgs := checkRegistries(p, "SPEC.md", coversEntries(md))
	if len(msgs) != 1 || !strings.Contains(msgs[0], "registry `untestedKinds` has no table test") {
		t.Errorf("msgs = %q, want one for untestedKinds", msgs)
	}
}

// TestSpecSections checks the D1 heading list of the fixture.
func TestSpecSections(t *testing.T) {
	_, md := fixtureSpec(t)
	want := append(append([]string{}, d1Sections...), "Appendix")
	if got := specSections(md); !reflect.DeepEqual(got, want) {
		t.Errorf("sections = %q, want %q", got, want)
	}
}
