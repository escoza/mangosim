package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// TestReplayBundleFileForm: replay -wasm <bundle>/test.wasm <bundle>/trace.txt
// on a bundle's own files reproduces, as replay <dir> does: the bundle's
// header has zoneinfo_src blanked, so the zoneinfo next to the trace is the
// first time zone database candidate. A zoneinfo that was edited, removed or
// replaced by a directory is still refused (exit 2), whatever $ZONEINFO holds.
func TestReplayBundleFileForm(t *testing.T) {
	dir, _ := rrBundle(t)
	other := filepath.Join(t.TempDir(), "other.zip")
	if err := os.WriteFile(other, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	edit := func(f func(p string) error) func(t *testing.T, b string) {
		return func(t *testing.T, b string) {
			if err := f(filepath.Join(b, bundleName(roleZone))); err != nil {
				t.Fatal(err)
			}
		}
	}
	appendByte := edit(func(p string) error {
		z, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(p, append(z, 0), 0o644)
	})
	replace := edit(func(p string) error { return os.WriteFile(p, testZoneZip(t), 0o644) })
	remove := edit(os.Remove)
	toDir := edit(func(p string) error {
		if err := os.Remove(p); err != nil {
			return err
		}
		return os.Mkdir(p, 0o755)
	})
	for _, r := range []struct {
		name     string
		edit     func(t *testing.T, b string) // nil = the bundle as written
		zoneinfo string                       // $ZONEINFO
		rc       int
		out, err string
	}{
		{"bundle files", nil, "", 1, "identical trace", ""},
		{"bundle files, $ZONEINFO another database", nil, other, 1, "identical trace", ""},
		{"zoneinfo edited, one byte appended", appendByte, "", 2, "", "the time zone database changed"},
		{"zoneinfo edited, another database", replace, "", 2, "", "the time zone database changed"},
		{"zoneinfo edited, $ZONEINFO another database", appendByte, other, 2, "", "the time zone database changed"},
		{"zoneinfo removed", remove, "", 2, "", "the time zone database changed"},
		{"zoneinfo a directory", toDir, "", 2, "", "the time zone database changed"},
	} {
		t.Run(r.name, func(t *testing.T) {
			b := copyDir(t, dir)
			if r.edit != nil {
				r.edit(t, b)
			}
			t.Setenv("ZONEINFO", r.zoneinfo)
			rc, so, se := runReplay("-wasm", filepath.Join(b, bundleName(roleWasm)), filepath.Join(b, bundleName(roleTrace)))
			if rc != r.rc || !strings.Contains(so, r.out) || !strings.Contains(se, r.err) {
				t.Errorf("exit %d\nstdout %q\nstderr %q\nwant %d, %q, %q", rc, so, se, r.rc, r.out, r.err)
			}
			if rc == 2 && (strings.Contains(so, "identical") || strings.Contains(so, "reproduced")) {
				t.Errorf("a refusal printed a verdict: %q", so)
			}
		})
	}
}

// TestExecZoneBeside: the extra candidate is the bundle's zoneinfo next to the
// trace, only for a header that records a time zone database
// (zoneinfo_sha256) and only when that path is a regular file. A header
// without zoneinfo_sha256 gets none, so its replay behaves as before.
func TestExecZoneBeside(t *testing.T) {
	withZone := host.Header{Exec: map[string]string{"zoneinfo_sha256": strings.Repeat("ab", 32)}}
	noZone := host.Header{Exec: map[string]string{"zoneinfo_src": "/somewhere/zoneinfo.zip"}}
	for _, r := range []struct {
		name  string
		h     host.Header
		make  func(p string) error // makes <dir>/zoneinfo; nil = nothing there
		other string               // a file made instead of zoneinfo ("" = none)
		want  bool                 // want <dir>/zoneinfo, else ""
	}{
		{"recorded, file there", withZone, func(p string) error { return os.WriteFile(p, []byte("z"), 0o644) }, "", true},
		{"recorded, file there, empty", withZone, func(p string) error { return os.WriteFile(p, nil, 0o644) }, "", true},
		{"not recorded, file there", noZone, func(p string) error { return os.WriteFile(p, []byte("z"), 0o644) }, "", false},
		{"no Exec map, file there", host.Header{}, func(p string) error { return os.WriteFile(p, []byte("z"), 0o644) }, "", false},
		{"recorded, nothing there", withZone, nil, "", false},
		{"recorded, a directory there", withZone, func(p string) error { return os.Mkdir(p, 0o755) }, "", false},
		{"recorded, only another name there", withZone, nil, "zoneinfo.zip", false},
	} {
		t.Run(r.name, func(t *testing.T) {
			d := t.TempDir()
			z := filepath.Join(d, bundleName(roleZone))
			if r.make != nil {
				if err := r.make(z); err != nil {
					t.Fatal(err)
				}
			}
			if r.other != "" {
				if err := os.WriteFile(filepath.Join(d, r.other), []byte("z"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if r.want {
				want = z
			}
			if got := execZoneBeside(filepath.Join(d, bundleName(roleTrace)), r.h); got != want {
				t.Errorf("execZoneBeside = %q, want %q", got, want)
			}
		})
	}
	// The trace by a relative path (from inside its directory, and from
	// above it): the candidate follows the path's form; it is the resolver
	// that returns it absolute for the replay line, whose cd moves a
	// relative one (TestResolveExecMountZoneAbs's "bundle beside" row).
	t.Run("recorded, relative trace path", func(t *testing.T) {
		d := t.TempDir()
		sub := filepath.Join(d, "sub")
		z := filepath.Join(sub, bundleName(roleZone))
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(z, []byte("z"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(sub)
		if got := execZoneBeside(bundleName(roleTrace), withZone); got != bundleName(roleZone) {
			t.Errorf("execZoneBeside = %q, want the relative %q", got, bundleName(roleZone))
		}
		t.Chdir(d)
		if got := execZoneBeside(filepath.Join("sub", bundleName(roleTrace)), withZone); got != filepath.Join("sub", bundleName(roleZone)) {
			t.Errorf("execZoneBeside = %q for a path with a directory, want the relative %q", got, filepath.Join("sub", bundleName(roleZone)))
		}
	})
}

// TestShrinkReportBundleFileForm: shrink -exec and report on a report
// bundle's own files refuse with exit 2 and write nothing into the bundle,
// where replay on the same files reproduces (TestReplayBundleFileForm). The
// bundle's header has its host paths blanked (hostPathKeys): shrink's replay
// line would name no test binary, so shrink refuses that header before any
// run; report refuses at the recorded test binary. The run is classify's
// TestFail under MANGOSIM_FAULTS=disk (a fault plan, so shrink gets past its
// no-plan refusal) with a time zone database that is not the current one, so
// only the bundle's zoneinfo can match the mount.
func TestShrinkReportBundleFileForm(t *testing.T) {
	reportFixture(t) // builds the -trimpath test binary
	zone := filepath.Join(t.TempDir(), "zoneinfo.zip")
	if err := os.WriteFile(zone, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": out, "ZONEINFO": zone, "MANGOSIM_FAULTS": "disk"}
	t.Chdir(filepath.Join(testWd, classifyDir))
	var so, se bytes.Buffer
	wasm := filepath.Join(reportFix.dir, "classify.test.wasm")
	if rc := execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.run=^TestFail$"}, func(k string) string { return env[k] }, &so, &se); rc != 1 {
		t.Fatalf("recording: mangosim exec exited %d, want 1\n%s%s", rc, so.String(), se.String())
	}
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, out, classifyDir), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("recording: report %+v has no trace", rep.Tests)
	}
	trace := rep.Tests[0].Seeds[0].Trace
	e := newReportEnv(t, trace, reproduceBundle)
	e.deps.tool = func() viewer.ReportTool {
		return viewer.ReportTool{ModuleVersion: "v0.1.0", OS: runtime.GOOS, Arch: runtime.GOARCH}
	}
	dir := filepath.Join(t.TempDir(), "bundle")
	if rc, so, se := e.run(t, "-o", dir, trace); rc != 0 {
		t.Fatalf("report exited %d\n%s%s", rc, so, se)
	}
	if h, _ := readTrace(t, filepath.Join(dir, bundleName(roleTrace))); h.Plan == nil || h.Exec["wasm"] != "" || h.Exec["zoneinfo_sha256"] == "" || !regularFile(filepath.Join(dir, bundleName(roleZone))) {
		t.Fatalf("the bundle is not the one this test needs: plan %v, wasm %q, zoneinfo_sha256 %q", h.Plan != nil, h.Exec["wasm"], h.Exec["zoneinfo_sha256"])
	}
	shrinkIn := func(b string, args ...string) (int, string, string) {
		var so, se bytes.Buffer
		a := append([]string{"-exec", filepath.Join(b, bundleName(roleTrace)), "-wasm", filepath.Join(b, bundleName(roleWasm)), "-budget", "4", "-q"}, args...)
		rc := shrinkCmd(a, &so, &se)
		return rc, so.String(), se.String()
	}
	reportIn := func(b string, args ...string) (int, string, string) {
		return e.run(t, append(args, filepath.Join(b, bundleName(roleTrace)))...)
	}
	const shrinkErr, reportErr = "records no test binary path", "the recorded test binary"
	for _, r := range []struct {
		name     string
		run      func(b string) (int, string, string)
		zoneinfo string // $ZONEINFO
		err      string
		out      string // a path beside the bundle that must not exist after ("" = none)
	}{
		{"shrink, default -o", func(b string) (int, string, string) { return shrinkIn(b) }, "", shrinkErr, ""},
		{"shrink, $ZONEINFO the recorded database", func(b string) (int, string, string) { return shrinkIn(b) }, zone, shrinkErr, ""},
		{"shrink, -o beside the bundle", func(b string) (int, string, string) { return shrinkIn(b, "-o", b+".shrunk.json") }, "", shrinkErr, ".shrunk.json"},
		{"report, default -o", func(b string) (int, string, string) { return reportIn(b) }, "", reportErr, ""},
		{"report, $ZONEINFO the recorded database", func(b string) (int, string, string) { return reportIn(b) }, zone, reportErr, ""},
		{"report, -o beside the bundle", func(b string) (int, string, string) { return reportIn(b, "-o", b+".report") }, "", reportErr, ".report"},
	} {
		t.Run(r.name, func(t *testing.T) {
			b := copyDir(t, dir)
			before := treeOf(t, b)
			t.Setenv("ZONEINFO", r.zoneinfo)
			rc, so, se := r.run(b)
			if rc != 2 || !strings.Contains(se, r.err) || strings.Contains(so, "replay:") {
				t.Errorf("exit %d\nstdout %q\nstderr %q\nwant 2, %q, no replay line", rc, so, se, r.err)
			}
			if after := treeOf(t, b); after != before {
				t.Errorf("the bundle changed:\nbefore %s\nafter  %s", before, after)
			}
			if r.out != "" {
				if _, err := os.Stat(b + r.out); !os.IsNotExist(err) {
					t.Errorf("%s exists after a refusal (%v)", b+r.out, err)
				}
			}
		})
	}
	// shrink's guard is the header's wasm key, not another blanked key: the
	// recorded trace with only that key blank or gone is refused, and with
	// only dir and zoneinfo_src blank (the binary path kept) it shrinks and
	// its replay line names that binary. Each trace sits in a copy of the
	// bundle, so the bundle's zoneinfo is beside it.
	for _, r := range []struct {
		name string
		edit func(e map[string]string)
		rc   int
	}{
		{"wasm blank, dir and zoneinfo_src kept", func(e map[string]string) { e["wasm"] = "" }, 2},
		{"wasm absent", func(e map[string]string) { delete(e, "wasm") }, 2},
		{"dir and zoneinfo_src blank, wasm kept", func(e map[string]string) { e["dir"], e["zoneinfo_src"] = "", "" }, 0},
	} {
		t.Run("shrink, header "+r.name, func(t *testing.T) {
			b := copyDir(t, dir)
			h, body := readTrace(t, trace)
			bin := h.Exec["wasm"]
			r.edit(h.Exec)
			if err := os.WriteFile(filepath.Join(b, bundleName(roleTrace)), h.Marshal(body), 0o644); err != nil {
				t.Fatal(err)
			}
			before := treeOf(t, b)
			t.Setenv("ZONEINFO", "")
			o := filepath.Join(t.TempDir(), "shrunk.json")
			rc, so, se := shrinkIn(b, "-o", o)
			if after := treeOf(t, b); after != before {
				t.Errorf("the bundle changed:\nbefore %s\nafter  %s", before, after)
			}
			_, oerr := os.Stat(o)
			if r.rc == 2 {
				if rc != 2 || !strings.Contains(se, shrinkErr) || strings.Contains(so, "replay:") || !os.IsNotExist(oerr) {
					t.Errorf("exit %d (-o stat %v)\nstdout %q\nstderr %q\nwant 2, %q, no replay line, no -o file", rc, oerr, so, se, shrinkErr)
				}
				return
			}
			if want := " mangosim exec " + shellQuote(bin) + " "; rc != 0 || !strings.Contains(so, want) || !regularFile(bin) || oerr != nil {
				t.Errorf("exit %d (-o stat %v)\nstdout %q\nstderr %q\nwant 0 and a replay line with %q", rc, oerr, so, se, want)
			}
		})
	}
}

// treeOf lists every path under dir with its size and sha256, so two
// listings compare equal exactly when the trees do.
func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			fmt.Fprintf(&sb, "%q/;", rel)
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(&sb, "%q %d %x;", rel, len(b), sha256.Sum256(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}
