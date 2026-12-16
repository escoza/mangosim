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

// reachEntry is one reach fix entry under test: the module path and version,
// and whether the census repo builds the module from a vendor tree.
type reachEntry struct {
	path, ver string
	vendored  bool
}

// reachFixB is the 0.2.0 reach fix B: the bbolt releases bleve and easegress
// pin, pebble v1 (two releases over one overlay directory), pebble/v2 v2.1.4
// (over v2.1.7's) and prometheus v0.309.1. vendored is whether the census
// repo builds the module from a vendor tree (inngest, cortex).
var reachFixB = []reachEntry{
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

// reachFixC is the reach fix C entries: etcd client/pkg/v3 v3.5.27 (easegress),
// v3.5.17 (cortex vendors it) and v3.5.33 (tidb), bbolt v1.3.10 (tidb), cheggaaa/pb v3.0.8
// (tidb), blevesearch/mmap-go v1.2.0 (bleve), goleveldb at the release
// crossplane pins and moby/sys/user v0.4.0 (lakeFS).
var reachFixC = []reachEntry{
	{"go.etcd.io/etcd/client/pkg/v3", "v3.5.27", false},
	{"go.etcd.io/etcd/client/pkg/v3", "v3.5.17", true},
	{"go.etcd.io/etcd/client/pkg/v3", "v3.5.33", false},
	{"go.etcd.io/bbolt", "v1.3.10", false},
	{"github.com/cheggaaa/pb/v3", "v3.0.8", false},
	{"github.com/blevesearch/mmap-go", "v1.2.0", false},
	{"github.com/syndtr/goleveldb", "v1.0.1-0.20220721030215-126854af5e6d", false},
	{"github.com/moby/sys/user", "v0.4.0", false},
}

// reachFixD is the round-2 version lines for modules that already have an
// overlay: goleveldb at the release seaweedfs pins, and moby/sys/user at
// v0.4.1, which moby/go-archive v0.3.0 requires.
var reachFixD = []reachEntry{
	{"github.com/syndtr/goleveldb", "v1.0.1-0.20190318030020-c3a204f8e965", false},
	{"github.com/moby/sys/user", "v0.4.1", false},
}

// reachFixE is the reach fix E entries (syscall coverage round 2): azblob at the four
// releases the census repos pin (dolt and juicefs v1.6.4, velero v1.7.0,
// redpanda-connect v1.8.2, keda v1.8.3), which share one overlay directory.
var reachFixE = []reachEntry{
	{"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob", "v1.6.4", false},
	{"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob", "v1.7.0", false},
	{"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob", "v1.8.2", false},
	{"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob", "v1.8.3", false},
}

// reachFixF is the reach fix F entries (syscall coverage round 2, PR 3):
// go-secure-stdlib/mlock v0.1.3 (openbao), adrg/xdg v0.4.0 (pachyderm) and
// prometheus/client_golang v1.21.0 (temporal, whose prometheus package the
// entry patches).
var reachFixF = []reachEntry{
	{"github.com/hashicorp/go-secure-stdlib/mlock", "v0.1.3", false},
	{"github.com/adrg/xdg", "v0.4.0", false},
	{"github.com/prometheus/client_golang", "v1.21.0", false},
}

// reachFixG is the reach fix G entries (syscall coverage round 2, PR 7):
// cloudfoundry/gosigar v1.3.6 (tidb) and Yiling-J/theine-go v0.6.2 (openfga).
var reachFixG = []reachEntry{
	{"github.com/cloudfoundry/gosigar", "v1.3.6", false},
	{"github.com/Yiling-J/theine-go", "v0.6.2", false},
}

// compatVersions is the tier-2 round of 2026-12-15: upstream versions the
// census repos moved to or sit between, each mirroring its nearest entry's
// overlay because upstream's pinned files did not change. etcd client/pkg
// v3.7.3 is what hashicorp/raft-wal at upstream HEAD (8f01f25) resolves to
// (lock_flock.go byte-identical to v3.6.4's); go-systemd v22.7.0 and bbolt
// v1.5.1 are what etcd at upstream HEAD (f889d44fa) resolves to
// (journal_windows.go byte-identical to v22.5.0's; bbolt's three retagged
// files byte-identical to v1.5.0's); bbolt v1.4.1, v1.4.2 and v1.4.3 are the
// line between bleve's v1.4.0 and etcd's v1.5.0 (openGemini's build list
// resolves v1.4.2 and liftbridge's v1.4.3; no census repo pins v1.4.1), the
// same three retagged files byte-identical from v1.4.1 on.
var compatVersions = []reachEntry{
	{"go.etcd.io/etcd/client/pkg/v3", "v3.7.3", false},
	{"github.com/coreos/go-systemd/v22", "v22.7.0", false},
	{"go.etcd.io/bbolt", "v1.5.1", false},
	{"go.etcd.io/bbolt", "v1.4.1", false},
	{"go.etcd.io/bbolt", "v1.4.2", false},
	{"go.etcd.io/bbolt", "v1.4.3", false},
}

// mmapGoEntries is both mmap-go modules (edsrzf's and blevesearch's fork of
// it) at the releases public projects pin, besides blevesearch v1.2.0
// (reachFixC).
var mmapGoEntries = []reachEntry{
	{"github.com/blevesearch/mmap-go", "v1.0.4", false},
	{"github.com/blevesearch/mmap-go", "v1.0.3", false},
	{"github.com/blevesearch/mmap-go", "v1.0.2", false},
	{"github.com/edsrzf/mmap-go", "v0.0.0-20170320065105-0bce6a688712", false},
	{"github.com/edsrzf/mmap-go", "v1.0.0", false},
	{"github.com/edsrzf/mmap-go", "v1.1.0", false},
	{"github.com/edsrzf/mmap-go", "v1.2.0", false},
	{"github.com/edsrzf/mmap-go", "v1.2.1-0.20241212181136-fad1cd13edbd", false},
}

// Each entry applies to a module requiring it, in both layouts, mapping every
// file it adds or retags to ours exactly once; a wrong sha on any pin, replace
// or retag (each in turn) refuses the whole entry and the note names the file;
// and a vendor tree of the module, which is how inngest and cortex build it,
// gets the entry in place: the vendored package builds with the overlay and
// not without.
func TestReachFixBEntries(t *testing.T) { reachEntries(t, reachFixB) }

func TestReachFixCEntries(t *testing.T) { reachEntries(t, reachFixC) }

func TestReachFixDEntries(t *testing.T) { reachEntries(t, reachFixD) }

func TestReachFixEEntries(t *testing.T) { reachEntries(t, reachFixE) }

func TestReachFixFEntries(t *testing.T) { reachEntries(t, reachFixF) }

func TestReachFixGEntries(t *testing.T) { reachEntries(t, reachFixG) }

func TestCompatVersionsEntries(t *testing.T) { reachEntries(t, compatVersions) }

func TestMmapGoEntries(t *testing.T) { reachEntries(t, mmapGoEntries) }

func reachEntries(t *testing.T, entries []reachEntry) {
	for _, tc := range entries {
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
			for k := range saved.Replace {
				pins = append(pins, "replace "+k)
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
					bad.Replace = maps.Clone(saved.Replace)
					kind, k, _ := strings.Cut(which, " ")
					switch kind {
					case "pin":
						bad.Pin[k] = strings.Repeat("0", 64)
					case "replace":
						bad.Replace[k] = strings.Repeat("0", 64)
					default:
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
