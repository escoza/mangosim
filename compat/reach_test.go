package compat_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// reachFixB is the 0.2.0 reach fix B: the bbolt releases bleve and easegress
// pin, pebble v1 (two releases over one overlay directory), pebble/v2 v2.1.4
// (over v2.1.7's) and prometheus v0.309.1. vendored is whether the census
// repo builds the module from a vendor tree (inngest, cortex).
var reachFixB = []struct {
	path, ver string
	vendored  bool
}{
	{"go.etcd.io/bbolt", "v1.4.0", false},
	{"go.etcd.io/bbolt", "v1.3.12", false},
	{"github.com/cockroachdb/pebble", "v1.1.5", false},
	{"github.com/cockroachdb/pebble", "v1.1.4-0.20250120151818-5dd133a1e6fb", false},
	{"github.com/cockroachdb/pebble/v2", "v2.1.4", true},
	{"github.com/prometheus/prometheus", "v0.309.1", true},
}

// appliedOf is p's applied entries for path (pinned ones only: the x/sys
// any-version entry is in every one of these build lists).
func appliedOf(p compat.Prep, path string) (ap []*compat.Module) {
	for _, a := range p.Applied {
		if a.Path == path && !a.AnyVersion {
			ap = append(ap, a)
		}
	}
	return ap
}

// mappedOurs fails if an added or retagged file of m (a _test.go retag is
// Prepare's to skip: `go test` alone reads it) is not mapped exactly once by
// p's overlay, to a file of ours: one that says so, or the retag's
// "&& !wasip1". The overlay names the file where the build sees the module:
// the copy at <path>@<version>/ (Prepare's layouts), or the vendor tree's
// vendor/<path>/ directory, without the version (vendored).
func mappedOurs(t *testing.T, name string, p compat.Prep, m *compat.Module, vendored bool) {
	t.Helper()
	b, err := os.ReadFile(p.Build.Overlay)
	if err != nil {
		t.Fatal(err)
	}
	var ov struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &ov); err != nil {
		t.Fatal(err)
	}
	prefix := m.Path + "@" + m.Version + "/"
	if vendored {
		prefix = "vendor/" + m.Path + "/"
	}
	files := slices.Clone(m.Add)
	for k, rt := range m.Retag {
		if !rt.Test {
			files = append(files, k)
		}
	}
	for _, f := range files {
		n := 0
		for from, to := range ov.Replace {
			if !strings.HasSuffix(filepath.ToSlash(from), prefix+f) {
				continue
			}
			n++
			_, retagged := m.Retag[f]
			got, _ := os.ReadFile(to)
			if retagged && !strings.Contains(string(got), "&& !wasip1\n") || !retagged && !strings.Contains(string(got), "mangosim build overlay") {
				t.Errorf("%s: %s is mapped to %s, which is not ours", name, from, to)
			}
		}
		if n != 1 {
			t.Errorf("%s: %s@%s %s in the overlay %d times", name, m.Path, m.Version, f, n)
		}
	}
}

// Each entry applies to a module requiring it, in both layouts, mapping every
// file it adds or retags to ours exactly once; a wrong sha on any pin or retag
// (each in turn) refuses the whole entry and the note names the file; and a
// vendor tree of the module, which is how inngest and cortex build it, gets the
// entry in place: the vendored package builds with the overlay and not without.
func TestReachFixBEntries(t *testing.T) {
	for _, tc := range reachFixB {
		t.Run(tc.path+"@"+tc.ver, func(t *testing.T) {
			i := pebbleEntry(t, tc.path, tc.ver)
			m := compat.Modules[i]
			pkg := x7Pkg(&m)
			dir := x7Module(t, tc.path, tc.ver, pkg)
			for name, prep := range map[string]func(string, string, string, string) compat.Prep{"Prepare": compat.Prepare, "PrepareGuest": compat.PrepareGuest} {
				p := prep(goCmd, dir, "", t.TempDir())
				if ap := appliedOf(p, tc.path); p.Note != "" || len(ap) != 1 || ap[0] != &compat.Modules[i] || skippedFor(p, tc.path) != 0 {
					t.Fatalf("%s: note %q, applied %d of %s, skipped %v", name, p.Note, len(ap), tc.path, p.Skipped)
				}
				mappedOurs(t, name, p, &m, false)
			}
			saved := compat.Modules[i]
			t.Cleanup(func() { compat.Modules[i] = saved })
			var pins []string
			for k := range saved.Pin {
				pins = append(pins, "pin "+k)
			}
			for k, rt := range saved.Retag {
				if !rt.Test {
					pins = append(pins, "retag "+k)
				}
			}
			for _, which := range pins {
				t.Run(which, func(t *testing.T) {
					bad := saved
					bad.Pin, bad.Retag = maps.Clone(saved.Pin), maps.Clone(saved.Retag)
					kind, k, _ := strings.Cut(which, " ")
					if kind == "pin" {
						bad.Pin[k] = strings.Repeat("0", 64)
					} else {
						r := bad.Retag[k]
						r.SHA256 = strings.Repeat("0", 64)
						bad.Retag[k] = r
					}
					compat.Modules[i] = bad
					defer func() { compat.Modules[i] = saved }()
					p := compat.Prepare(goCmd, dir, "", t.TempDir())
					if len(appliedOf(p, tc.path)) != 0 || !strings.Contains(p.Note, "upstream sha256") || !strings.Contains(p.Note, k) {
						t.Errorf("applied %d with a wrong %s; note %q", len(appliedOf(p, tc.path)), which, p.Note)
					}
				})
			}
			if !tc.vendored {
				return
			}
			goRun(t, dir, "mod", "vendor")
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			ap := appliedOf(p, tc.path)
			if p.Note != "" || len(ap) != 1 || p.Build.Modfile != "" {
				t.Fatalf("vendored Prepare: note %q, applied %d, modfile %q", p.Note, len(ap), p.Build.Modfile)
			}
			// ap[0], the entry as vendoredPart kept it (a copy, when the vendor
			// tree lacks a directory of its files).
			mappedOurs(t, "vendored", p, ap[0], true)
			if out, err := wasip1(dir, p.Flags(), pkg); err != nil {
				t.Fatalf("vendored build with the overlay: %v\n%s", err, out)
			}
			if out, err := wasip1(dir, nil, pkg); err == nil {
				t.Errorf("the vendored module builds without the overlay:\n%s", out)
			}
		})
	}
}
