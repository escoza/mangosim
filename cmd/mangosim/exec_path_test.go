package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
)

// copyFixture copies testdata/pathrepro into a fresh directory at
// <base>/<sub> and returns it.
func copyFixture(t *testing.T, base, sub string) string {
	t.Helper()
	dst := filepath.Join(base, filepath.FromSlash(sub))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(testWd, "testdata", "pathrepro")
	ents, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// pathBuild builds dir's test binary the way a user does after
// eval "$(mangosim env)" (trim true), or with plain GOOS/GOARCH (trim false).
func pathBuild(t *testing.T, dir string, trim bool) string {
	t.Helper()
	env := append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if trim {
		kvs, err := stdEnvPairs(nil, t.TempDir(), "", os.Getenv("PATH"))
		if err != nil {
			t.Fatal(err)
		}
		env = append(env, kvs...)
	}
	out := filepath.Join(t.TempDir(), "pkg.test.wasm")
	cmd := exec.Command("go", "test", "-c", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = env
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c in %s: %v\n%s", dir, err, b)
	}
	return out
}

type pathRun struct {
	wasmSHA string
	out     string            // the MANGOSIM_OUT the run wrote (a test removes it to drop the binary copy)
	traces  map[string]string // "Test/seed" -> trace sha256
	files   map[string]string // "Test/seed" -> trace file
	stdout  string
	stderr  string
	rep     execReport
}

// pathExec runs wasm from dir (the working directory is what execMain
// snapshots) for seeds 1:3 and collects the trace hashes.
func pathExec(t *testing.T, dir, wasm string) pathRun {
	t.Helper()
	t.Chdir(dir)
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	out := t.TempDir()
	env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_OUT": out, "MANGOSIM_J": "2"}
	var so, se bytes.Buffer
	execMain([]string{wasm, "-test.paniconexit0", "-test.timeout=10m0s", "-test.v"}, func(k string) string { return env[k] }, &so, &se)
	r := pathRun{wasmSHA: hex.EncodeToString(sum[:]), out: out, traces: map[string]string{}, files: map[string]string{}, stdout: so.String(), stderr: se.String()}
	rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, dir), "report.json"))
	if err != nil {
		t.Fatalf("no report: %v\nstderr: %s", err, r.stderr)
	}
	if err := json.Unmarshal(rb, &r.rep); err != nil {
		t.Fatal(err)
	}
	for _, tt := range r.rep.Tests {
		for _, s := range tt.Seeds {
			if s.TraceSHA256 == "" {
				t.Fatalf("%s seed %d: no trace hash (class %s)", tt.Name, s.Seed, s.Class)
			}
			r.traces[tt.Name+"/"+string(rune('0'+s.Seed))] = s.TraceSHA256
			r.files[tt.Name+"/"+string(rune('0'+s.Seed))] = s.Trace
		}
	}
	return r
}

// withoutNativeLines is stdout without the two lines that name the native
// commands of the fixture's stable-fail tests, TestPanics and TestFails: such a
// command starts with a cd to the package directory dir, which is for the
// reader and not the guest's. Any other count of these lines fails the test.
func withoutNativeLines(t *testing.T, stdout, dir string) string {
	t.Helper()
	var rest []string
	n := 0
	for _, l := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(l, "mangosim exec:     native: cd "+dir+" && ") {
			n++
			continue
		}
		rest = append(rest, l)
	}
	if n != 2 {
		t.Errorf("%d native command lines for %s, want 2:\n%s", n, dir, stdout)
	}
	return strings.Join(rest, "\n")
}

// TestExecCrossPath: the same test built from two checkouts at different
// paths (different lengths too) gives the same wasm and the same trace for
// every seed, when it is built with -trimpath (what mangosim env sets). Without
// -trimpath it does not, and mangosim exec says so.
func TestExecCrossPath(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	base := t.TempDir()
	d1 := copyFixture(t, base, "a")
	d2 := copyFixture(t, base, "much/longer/path/b")
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("trimpath", func(t *testing.T) {
		w1, w2 := pathBuild(t, d1, true), pathBuild(t, d2, true)
		r1, r2 := pathExec(t, d1, w1), pathExec(t, d2, w2)
		if r1.wasmSHA != r2.wasmSHA {
			t.Errorf("wasm differs across checkouts: %s vs %s", r1.wasmSHA, r2.wasmSHA)
		}
		for _, p := range []string{d1, d2, base, goroot} {
			if p == "" {
				continue
			}
			b, _ := os.ReadFile(w1)
			if bytes.Contains(b, []byte(p)) {
				t.Errorf("trimpath wasm still contains %q", p)
			}
		}
		if len(r1.traces) != 4*3 {
			t.Fatalf("got %d traces, want 12: %v", len(r1.traces), r1.traces)
		}
		for k, h := range r1.traces {
			if r2.traces[k] != h {
				t.Errorf("trace %s differs across checkouts: %s vs %s", k, h, r2.traces[k])
			}
		}
		if r1.rep.GuestDir != execModuleDir || r2.rep.GuestDir != execModuleDir {
			// The fixture's package is its module's root package (pkg_rel
			// "."), so the guest path of the package directory is the module
			// mount's own.
			t.Errorf("guest dir = %q, %q; want %q", r1.rep.GuestDir, r2.rep.GuestDir, execModuleDir)
		}
		if strings.Contains(r1.stderr, "not built with -trimpath") {
			t.Errorf("warned about a trimpath build: %s", r1.stderr)
		}
		// The guest sees the module root (the fixture is its own module) as
		// its working directory, and a working LoadLocation, and none of the
		// host paths.
		for _, want := range []string{`wd "/mangosim/mod"`, `pwd "/mangosim/mod"`, `goroot ""`, "zone <nil>"} {
			if !strings.Contains(r1.stdout, want) {
				t.Errorf("TestWhere output lacks %q:\n%s", want, r1.stdout)
			}
		}
		o1, o2 := withoutNativeLines(t, r1.stdout, d1), withoutNativeLines(t, r2.stdout, d2)
		for _, p := range []string{d1, d2, base, goroot} {
			if p != "" && (strings.Contains(o1, p) || strings.Contains(o2, p)) {
				t.Errorf("output holds the host path %q:\n%s\n%s", p, o1, o2)
			}
		}
	})

	t.Run("no-trimpath", func(t *testing.T) {
		w1, w2 := pathBuild(t, d1, false), pathBuild(t, d2, false)
		r1, r2 := pathExec(t, d1, w1), pathExec(t, d2, w2)
		if r1.wasmSHA == r2.wasmSHA {
			t.Errorf("wasm built without -trimpath is equal across checkouts; the premise of the warning is gone")
		}
		if r1.traces["TestPanics/1"] == r2.traces["TestPanics/1"] {
			t.Errorf("TestPanics trace equal across checkouts without -trimpath")
		}
		for _, r := range []pathRun{r1, r2} {
			if !strings.Contains(r.stderr, "not built with -trimpath") {
				t.Errorf("no -trimpath warning on stderr: %q", r.stderr)
			}
			if r.rep.GuestDir != "" {
				t.Errorf("guest dir %q for a binary with host paths", r.rep.GuestDir)
			}
		}
	})
}

func TestWithTrimpath(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", "-trimpath"},
		{"-mod=mod", "-mod=mod -trimpath"},
		{"-trimpath", "-trimpath"},
		{"-a -trimpath=true", "-a -trimpath=true"},
		{" -tags=x ", "-tags=x -trimpath"},
		{"-trimpath=false", "-trimpath=false"},
		{"-a -trimpath=false -mod=mod", "-a -trimpath=false -mod=mod"},
		{"--trimpath=0", "--trimpath=0"},
	} {
		if got := withTrimpath(c.in); got != c.want {
			t.Errorf("withTrimpath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestExecReplayCrossCheckout: a trace recorded in checkout A replays from
// checkout B at another path, with A gone, to an identical trace (mangosim
// replay used to look for A's directory: "lstat <A>"). A directory with no
// checkout is refused naming the package, and a changed checkout by the mount
// hash.
func TestExecReplayCrossCheckout(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	base := t.TempDir()
	a := copyFixture(t, base, "checkoutA")
	b := copyFixture(t, base, "elsewhere/much/longer/checkoutB")
	w := pathBuild(t, a, true)
	r := pathExec(t, a, w)
	trace := r.files["TestPanics/1"]
	if trace == "" {
		t.Fatalf("no trace for TestPanics/1: %v", r.files)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Exec["guest_dir"] == "" || h.Exec["pkg"] == "" || h.Exec["pkg_rel"] == "" {
		t.Fatalf("trimpath trace header lacks guest_dir/pkg/pkg_rel: %v", h.Exec)
	}
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}

	replay := func(t *testing.T, cwd string) (int, string) {
		t.Helper()
		t.Chdir(cwd)
		var so, se bytes.Buffer
		code := replayExec(trace, h, body, "", "", execHostWarn, nil, &so, &se, false)
		return code, so.String() + se.String()
	}
	t.Run("checkout B", func(t *testing.T) {
		code, out := replay(t, b)
		if code != 1 || !strings.Contains(out, "identical trace") {
			t.Fatalf("replay from B = %d, want 1 (reproduced) with an identical trace:\n%s", code, out)
		}
	})
	t.Run("no checkout", func(t *testing.T) {
		code, out := replay(t, t.TempDir())
		if code != 2 || !strings.Contains(out, "not in the current checkout") {
			t.Fatalf("replay with no checkout = %d, want 2 and 'not in the current checkout':\n%s", code, out)
		}
	})
	t.Run("changed checkout", func(t *testing.T) {
		extra := filepath.Join(b, "extra.txt")
		if err := os.WriteFile(extra, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(extra)
		code, out := replay(t, b)
		if code != 2 || !strings.Contains(out, "changed since the run") || !strings.Contains(out, "tried:") || !strings.Contains(out, b) {
			t.Fatalf("replay from a changed B = %d, want 2 and 'changed since the run':\n%s", code, out)
		}
	})
}

// recordTrimpath builds the fixture in a fresh checkout A with -trimpath,
// runs it, and returns A, the TestPanics/1 trace file with its parsed header
// and body.
func recordTrimpath(t *testing.T, base string) (a, trace string, h host.Header, body []byte) {
	t.Helper()
	a = copyFixture(t, base, "checkoutA")
	r := pathExec(t, a, pathBuild(t, a, true))
	trace = r.files["TestPanics/1"]
	if trace == "" {
		t.Fatalf("no trace for TestPanics/1: %v", r.files)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err = host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return
}

// TestExecReplayRecordedStillWorks: what replays on main still replays. The
// current checkout or time zone database being different must not refuse a
// replay whose recorded package directory (or time zone database) is intact:
// the candidates are crossed and the first whose mount hash matches wins.
func TestExecReplayRecordedStillWorks(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	base := t.TempDir()
	a, trace, h, body := recordTrimpath(t, base)
	replay := func(t *testing.T, cwd string, hdr host.Header) (int, string) {
		t.Helper()
		t.Chdir(cwd)
		var so, se bytes.Buffer
		code := replayExec(trace, hdr, body, "", "", execHostWarn, nil, &so, &se, false)
		return code, so.String() + se.String()
	}
	t.Run("modified B, A intact", func(t *testing.T) {
		b := copyFixture(t, base, "checkoutB")
		if err := os.WriteFile(filepath.Join(b, "extra.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out := replay(t, b, h)
		if code != 1 || !strings.Contains(out, "identical trace") {
			t.Fatalf("replay from a modified B with A intact = %d, want 1 with an identical trace:\n%s", code, out)
		}
	})
	t.Run("different ZONEINFO", func(t *testing.T) {
		src := h.Exec["zoneinfo_src"]
		if src == "" {
			t.Skip("trace has no time zone database")
		}
		zb, err := os.ReadFile(src)
		if err != nil {
			t.Skip(err)
		}
		other := filepath.Join(t.TempDir(), "other-zoneinfo.zip")
		if err := os.WriteFile(other, append(zb, 0), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZONEINFO", other)
		code, out := replay(t, a, h)
		if code != 1 || !strings.Contains(out, "identical trace") {
			t.Fatalf("replay with another ZONEINFO = %d, want 1 with an identical trace:\n%s", code, out)
		}
	})
	t.Run("nothing matches", func(t *testing.T) {
		if h.Exec["zoneinfo_src"] == "" {
			t.Skip("trace has no time zone database")
		}
		other := filepath.Join(t.TempDir(), "other-zoneinfo.zip")
		if err := os.WriteFile(other, []byte("not a zip"), 0o644); err != nil {
			t.Fatal(err)
		}
		hh := h
		hh.Exec = map[string]string{}
		for k, v := range h.Exec {
			hh.Exec[k] = v
		}
		hh.Exec["zoneinfo_src"] = other
		t.Setenv("ZONEINFO", other)
		code, out := replay(t, a, hh)
		if code != 2 || !strings.Contains(out, "tried:") || !strings.Contains(out, a) || !strings.Contains(out, other) {
			t.Fatalf("replay with nothing matching = %d, want 2 listing what was tried (%s, %s):\n%s", code, a, other, out)
		}
	})
}

// TestExecDirCandidates: a trimpath trace tries its recorded directory, then
// the recorded module-relative path in the module around the working
// directory, then around the trace file; a binary without -trimpath only the
// recorded one.
func TestExecDirCandidates(t *testing.T) {
	root := t.TempDir()
	pkgDir := filepath.Join(root, "sub", "p")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module ex.com/m\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	gone := filepath.Join(t.TempDir(), "gone", "sub", "p")
	trimmed := host.Header{Exec: map[string]string{"dir": gone, "guest_dir": "/mangosim/pkg", "pkg": "ex.com/m/sub/p", "pkg_rel": "sub/p"}}
	traceIn := func(d string) string { return filepath.Join(d, "mangosim-out", "exec", "t", "1", "trace.txt") }

	for _, c := range []struct {
		name, cwd, trace string
	}{
		{"cwd at module root", root, traceIn(other)},
		{"cwd in the package", pkgDir, traceIn(other)},
		{"trace in the checkout", other, traceIn(root)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Chdir(c.cwd)
			got, _ := execDirCandidates(c.trace, trimmed, "")
			if want := []string{gone, pkgDir}; !reflect.DeepEqual(got, want) {
				t.Errorf("candidates = %q, want %q", got, want)
			}
		})
	}
	t.Run("both modules", func(t *testing.T) {
		// cwd in checkout B, trace in A: B first, then A.
		root2 := t.TempDir()
		pkg2 := filepath.Join(root2, "sub", "p")
		if err := os.MkdirAll(pkg2, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root2, "go.mod"), []byte("module ex.com/m\n\ngo 1.22\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(root2)
		got, _ := execDirCandidates(traceIn(root), trimmed, "")
		if want := []string{gone, pkg2, pkgDir}; !reflect.DeepEqual(got, want) {
			t.Errorf("candidates = %q, want %q", got, want)
		}
	})
	t.Run("no checkout", func(t *testing.T) {
		t.Chdir(other)
		got, _ := execDirCandidates(traceIn(other), trimmed, "")
		if !reflect.DeepEqual(got, []string{gone}) {
			t.Errorf("candidates = %q, want only the recorded %q", got, gone)
		}
		_, _, _, err := resolveExecMount(traceIn(other), trimmed, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), "ex.com/m/sub/p") || !strings.Contains(err.Error(), gone) {
			t.Errorf("got %v; want an error naming the package and what was tried", err)
		}
	})
	t.Run("without trimpath", func(t *testing.T) {
		t.Chdir(root)
		h := host.Header{Exec: map[string]string{"dir": gone, "zoneinfo_src": "/z"}}
		got, _ := execDirCandidates(traceIn(root), h, "")
		zs := execZoneCandidates(h, func(string) string { return "" })
		if !reflect.DeepEqual(got, []string{gone}) || !reflect.DeepEqual(zs, []string{"/z"}) {
			t.Errorf("got %q, %q; want only the recorded %q and /z", got, zs, gone)
		}
	})
}

// A current $ZONEINFO that execZoneinfo refuses (a readable non-zip file, or
// a zip time cannot read) is not a candidate: replay falls back to the
// recorded database like on any other current-environment miss, so it is
// never refused because the environment's $ZONEINFO is broken (#794 review
// 1944).
func TestExecZoneCandidates(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "recorded.zip")
	if err := os.WriteFile(rec, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.zip")
	if err := os.WriteFile(other, testZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	notzip := filepath.Join(dir, "notzip")
	if err := os.WriteFile(notzip, []byte("this is not a zip archive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deflate := filepath.Join(dir, "deflate.zip")
	if err := os.WriteFile(deflate, deflateZoneZip(t), 0o644); err != nil {
		t.Fatal(err)
	}
	h := host.Header{Exec: map[string]string{"guest_dir": "/mangosim/pkg", "zoneinfo_src": rec}}
	getenv := func(z string) func(string) string {
		return func(k string) string {
			switch k {
			case "ZONEINFO":
				return z
			case "GOROOT":
				return dir // no lib/time/zoneinfo.zip inside
			}
			return ""
		}
	}
	for _, c := range []struct {
		name, zone string
		want       []string
	}{
		{"current is the recorded one", rec, []string{rec}},
		{"current is another good zip", other, []string{other, rec}},
		{"current is not a zip", notzip, []string{rec}},
		{"current is a zip time cannot read", deflate, []string{rec}},
		{"no current", "", []string{rec}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := execZoneCandidates(h, getenv(c.zone))
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("ZONEINFO=%q: candidates = %q, want %q", c.zone, got, c.want)
			}
		})
	}
	// A relative $GOROOT (go accepts one) with no $ZONEINFO: the first
	// candidate is $GOROOT's database, absolute (execZoneinfo, zoneAbs), as
	// it reaches the mount match and shrink's replay line (review 3826's
	// probe on #1696 printed it relative).
	t.Run("current GOROOT relative", func(t *testing.T) {
		gz := filepath.Join(dir, "goroot", "lib", "time", "zoneinfo.zip")
		if err := os.MkdirAll(filepath.Dir(gz), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(gz, testZoneZip(t), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		getenv := func(k string) string {
			if k == "GOROOT" {
				return "goroot"
			}
			return ""
		}
		got := execZoneCandidates(h, getenv)
		if want := []string{gz, rec}; !reflect.DeepEqual(got, want) {
			t.Errorf("candidates = %q, want %q", got, want)
		}
	})
}
