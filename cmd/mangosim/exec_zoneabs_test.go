package main

import (
	"os"
	"path/filepath"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestExecZoneinfoAbs: execZoneinfo's host path is absolute whatever form
// $GOROOT takes. go accepts a relative one (`GOROOT=../sdk/go go env GOROOT`
// prints it back), and without $ZONEINFO its database is the source: it is
// the report's zoneinfo_src, printed after a cd on the replay line
// (replayZoneinfo), so a relative one names a missing file there (review
// 3826 on #1696). An absolute $GOROOT is unchanged, and a GOROOT without a
// database still mounts none.
func TestExecZoneinfoAbs(t *testing.T) {
	base := t.TempDir()
	goroot := filepath.Join(base, "goroot")
	zip := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	if err := os.MkdirAll(filepath.Dir(zip), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zip, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	getenv := func(root string) func(string) string {
		return func(k string) string {
			if k == "GOROOT" {
				return root
			}
			return ""
		}
	}
	for _, c := range []struct {
		name string
		root string // $GOROOT
		want string // src; "" = none
	}{
		{"relative GOROOT", "goroot", zip},
		{"relative GOROOT, with ..", "sub/../goroot", zip},
		{"absolute GOROOT", goroot, zip},
		{"no database", filepath.Join(base, "empty"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			src, _, warn, err := execZoneinfo(getenv(c.root))
			if err != nil || warn != "" {
				t.Fatalf("execZoneinfo = %q, %q, %v; want no error and no warning", src, warn, err)
			}
			if src != c.want {
				t.Errorf("src = %q, want %q", src, c.want)
			}
		})
	}
}

// TestResolveExecMountZoneAbs: the time zone database path
// resolveExecMountZone returns is absolute whatever source it was chosen
// from. A candidate is relative whenever its source is: the current
// $GOROOT's database (go accepts a relative GOROOT; the first candidate of a
// -trimpath trace without $ZONEINFO), the recorded zoneinfo_src (a trace
// recorded with a relative GOROOT, before execZoneinfo made it absolute),
// replay <dir>'s zoneFirst (relative for a relative dir, bundle.go) and
// execZoneBeside's file (as relative as the trace path). shrink prints the
// matched path after its cd (exec_shrink.go, replayZoneinfo), so a relative
// one names a missing file, or a different one (review 3826 on #1696: the
// first three rows printed the relative candidate before the fix; the
// fourth passed on execZoneBeside's own Abs, dropped since). The edges of
// the rule: no database stays "", an absolute candidate is unchanged.
func TestResolveExecMountZoneAbs(t *testing.T) {
	base := t.TempDir()
	pkg := filepath.Join(base, "pkg")
	goroot := filepath.Join(base, "goroot")
	zip := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	bundle := filepath.Join(base, "bundle")
	btrace, bzone := filepath.Join(bundle, bundleName(roleTrace)), filepath.Join(bundle, bundleName(roleZone))
	for _, d := range []string{pkg, filepath.Dir(zip), bundle} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{zip, bzone, btrace} {
		if err := os.WriteFile(p, testZoneZip(t), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const guestDir, zoneGuest = "/mangosim/pkg", execVirtualZoneinfo
	mount, err := snapshotDir(pkg, guestDir, false, pkg, zip, zoneGuest)
	if err != nil {
		t.Fatal(err)
	}
	bmount, err := snapshotDir(pkg, guestDir, false, pkg, bzone, zoneGuest)
	if err != nil {
		t.Fatal(err)
	}
	nomount, err := snapshotDir(pkg, guestDir, false, pkg, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// exec is a -trimpath trace's exec header recorded from pkg: with the
	// recorded database and mount given per row.
	exec := func(src string, m *execMount) host.Header {
		return host.Header{Exec: map[string]string{"dir": pkg, "guest_dir": guestDir, "zoneinfo_guest": zoneGuest, "mount_sha256": m.sha, "zoneinfo_sha256": m.zoneSHA, "zoneinfo_src": src}}
	}
	none := func(string) string { return "" } // no $ZONEINFO, no $GOROOT
	gorootEnv := func(root string) func(string) string {
		return func(k string) string {
			if k == "GOROOT" {
				return root
			}
			return ""
		}
	}
	trace := filepath.Join(base, "trace.txt")
	if err := os.WriteFile(trace, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	bundled := exec("", bmount) // a bundle's header: zoneinfo_src blanked (hostPathKeys)
	for _, c := range []struct {
		name            string
		h               host.Header
		getenv          func(string) string
		file, zoneFirst string // the trace path and zoneFirst as the caller gives them
		want            string // the database path; "" = none
	}{
		{"current $GOROOT relative", exec(zip, mount), gorootEnv("goroot"), trace, "", zip},
		{"current $GOROOT absolute", exec(zip, mount), gorootEnv(goroot), trace, "", zip},
		{"recorded zoneinfo_src relative", exec(filepath.Join("goroot", "lib", "time", "zoneinfo.zip"), mount), none, trace, "", zip},
		{"replay <dir> zoneFirst relative", bundled, none, filepath.Join("bundle", bundleName(roleTrace)), filepath.Join("bundle", bundleName(roleZone)), bzone},
		{"bundle beside, relative trace path", bundled, none, filepath.Join("bundle", bundleName(roleTrace)), "", bzone},
		{"no database", exec("", nomount), none, trace, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Chdir(base)
			_, z, _, err := resolveExecMountZone(c.file, c.h, c.getenv, c.zoneFirst, "")
			if err != nil {
				t.Fatalf("resolveExecMountZone(%q): %v", c.file, err)
			}
			if z != c.want || (c.want != "" && !filepath.IsAbs(z)) {
				t.Errorf("zoneinfo = %q, want the absolute %q", z, c.want)
			}
		})
	}
}
