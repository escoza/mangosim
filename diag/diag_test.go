package diag

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const fx = "./testdata/fixtures/"

func diagnose(t *testing.T, dir string, pkgs ...string) *Report {
	t.Helper()
	rep, err := Diagnose(Options{Dir: dir}, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func find(fs []Finding, class Class, pkgSuffix string) *Finding {
	for i := range fs {
		if fs[i].Class == class && strings.HasSuffix(fs[i].Package, pkgSuffix) {
			return &fs[i]
		}
	}
	return nil
}

// Each failure class has a fixture package, and the report names the class,
// the package, the file and a line number, a fix and the docs anchor.
func TestFailureClasses(t *testing.T) {
	for _, c := range []struct {
		pkg   string
		class Class
		file  string
		fix   string // in the fix line; "" = only that there is one
		note  string // in the first message; "" = not checked
	}{
		{"mmap", Mmap, "mmap/mmap.go:10", "", ""},
		{"flock", Flock, "flock/flock.go:10", "", ""},
		{"cgoonly", CGO, "cgoonly/cgoonly.go:7", " needs cgo, which wasip1 lacks", CgoNote},    // load error: no file left once cgo is off
		{"cgomixed", CGO, "cgomixed/cgomixed.go:5", " needs cgo, which wasip1 lacks", CgoNote}, // compile error in the file that needs the dropped cgo file
	} {
		t.Run(c.pkg, func(t *testing.T) {
			rep := diagnose(t, "", fx+c.pkg)
			f := find(rep.Failures, c.class, "fixtures/"+c.pkg)
			if f == nil || len(rep.Failures) != 1 || rep.Ok() {
				t.Fatalf("want one %s failure in %s, got %+v", c.class, c.pkg, rep.Failures)
			}
			if !strings.Contains(f.Pos, c.file) || f.Fix == "" || c.fix != "" && !strings.Contains(f.Fix, c.fix) {
				t.Errorf("pos %q fix %q, want pos containing %q and a fix with %q", f.Pos, f.Fix, c.file, c.fix)
			}
			if c.note != "" && !strings.Contains(f.Msgs[0], c.note) {
				t.Errorf("msg %q, want the dropped-files note (the build ran with cgo off here)", f.Msgs[0])
			}
			out := rep.Format(false)
			if !strings.Contains(out, "["+string(c.class)+"] ") || !strings.Contains(out, Doc(c.class)) {
				t.Errorf("report misses the class or the docs link:\n%s", out)
			}
		})
	}
}

// UDP and exec build for wasip1 and fail when they run, so they are found by
// reading the code: the build is Ok, and the report warns.
func TestRuntimeClasses(t *testing.T) {
	rep := diagnose(t, "", fx+"udp", fx+"exec")
	if !rep.Ok() || len(rep.Failures) != 0 {
		t.Fatalf("udp and exec compile, but: %+v", rep.Failures)
	}
	u, e := find(rep.Warnings, UDP, "fixtures/udp"), find(rep.Warnings, Exec, "fixtures/exec")
	if u == nil || e == nil {
		t.Fatalf("warnings: %+v", rep.Warnings)
	}
	// ListenPacket, DialUDP and ListenUDP are all found, each at its line.
	if len(u.Msgs) != 3 || !strings.Contains(u.Pos, "udp/udp.go:6") || !strings.Contains(e.Pos, "exec/exec.go:4") {
		t.Errorf("udp %+v exec %+v", u, e)
	}
}

// Every failing package is listed, not just the first the compiler stops at,
// and the import chain says who pulled it in.
func TestAllPackagesListed(t *testing.T) {
	rep := diagnose(t, "", fx+"multi")
	for _, w := range []struct {
		c Class
		p string
	}{{Mmap, "mmap"}, {Flock, "flock"}, {CGO, "cgoonly"}} {
		f := find(rep.Failures, w.c, "fixtures/"+w.p)
		if f == nil {
			t.Fatalf("no %s failure for %s in %+v", w.c, w.p, rep.Failures)
		}
		if len(f.Via) != 1 || !strings.HasSuffix(f.Via[0], "fixtures/multi") {
			t.Errorf("%s: via %v", w.p, f.Via)
		}
	}
	if len(rep.Failures) != 3 {
		t.Errorf("%d failures: %+v", len(rep.Failures), rep.Failures)
	}
}

func TestCleanBuilds(t *testing.T) {
	rep := diagnose(t, "", fx+"clean")
	if !rep.Ok() || len(rep.Warnings) != 0 || rep.Format(false) != "" {
		t.Fatalf("%+v", rep)
	}
}

// -v keeps the raw compiler output.
func TestVerboseKeepsRaw(t *testing.T) {
	rep := diagnose(t, "", fx+"mmap")
	if strings.Contains(rep.Format(false), "undefined: syscall.Mmap\n--- raw") || strings.Contains(rep.Format(false), "--- raw") {
		t.Error("raw output without -v")
	}
	if v := rep.Format(true); !strings.Contains(v, "--- raw go build output ---\n# go.escoza.com/mangosim/diag/testdata/fixtures/mmap\n") {
		t.Errorf("-v output:\n%s", v)
	}
}

// bbolt v1.5.0, raft-wal v0.5.0 and modernc.org/sqlite v1.61.1, in the
// separate module testdata/extmod so that mangosim's go.mod stays clean. They
// need the module cache or the network, so they run only with
// MANGOSIM_EXT_FIXTURES=1.
func TestExternalLibraries(t *testing.T) {
	if os.Getenv("MANGOSIM_EXT_FIXTURES") == "" {
		t.Skip("set MANGOSIM_EXT_FIXTURES=1 (fetches bbolt, raft-wal and modernc sqlite)")
	}
	const dir = "testdata/extmod"
	for _, c := range []struct {
		pkg   string
		wants []struct {
			c Class
			p string
		}
	}{
		{"./bbolt", []struct {
			c Class
			p string
		}{{Mmap, "go.etcd.io/bbolt/internal/common"}}},
		{"./raftwal", []struct {
			c Class
			p string
		}{{Mmap, "go.etcd.io/bbolt/internal/common"}, {Flock, "go.etcd.io/etcd/client/pkg/v3/fileutil"}}},
		{"./sqlite", []struct {
			c Class
			p string
		}{{NoPort, "modernc.org/libc/errno"}, {NoPort, "modernc.org/libc/time"}, {NoPort, "modernc.org/memory"}}},
	} {
		t.Run(c.pkg, func(t *testing.T) {
			rep := diagnose(t, dir, c.pkg)
			for _, w := range c.wants {
				if f := find(rep.Failures, w.c, w.p); f == nil || !strings.Contains(f.Pos, ".go:") {
					t.Errorf("no %s failure for %s with a file:line in %+v", w.c, w.p, rep.Failures)
				}
			}
			for _, f := range rep.Failures {
				if f.Class == Other || f.Class == CGO && strings.HasPrefix(f.Package, "modernc.org") {
					t.Errorf("unclassified: %+v", f)
				}
			}
			if rep.Ok() {
				t.Error("build reported as ok")
			}
		})
	}
}

// go list prints "go: downloading ..." on stderr when the module cache is
// cold. That must not end up in the JSON (it once did: exit 2, "invalid
// character 'g'"), and cgo detection, which needs a second go list, must still
// work. The wrapper below is a go tool that prints such noise before every
// command, so this runs offline.
func TestStderrNoiseIsNotJSON(t *testing.T) {
	real, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	wrap := filepath.Join(t.TempDir(), "go")
	script := "#!/bin/sh\necho 'go: downloading example.com/x v1.0.0' >&2\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(wrap, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := Diagnose(Options{Go: wrap}, []string{fx + "cgomixed", fx + "mmap"})
	if err != nil {
		t.Fatal(err)
	}
	if find(rep.Failures, CGO, "fixtures/cgomixed") == nil || find(rep.Failures, Mmap, "fixtures/mmap") == nil {
		t.Fatalf("cgo detection or the build broke on stderr noise: %+v", rep.Failures)
	}
	if !strings.Contains(rep.Stderr, "go: downloading") || !strings.Contains(rep.Format(true), "--- go list stderr ---") {
		t.Errorf("stderr not kept for -v: %q", rep.Stderr)
	}
	if strings.Contains(rep.Format(false), "downloading") {
		t.Error("stderr shown without -v")
	}
}

// fakeGo writes a go tool that runs only script and returns its path for
// Options.Go (goShim runs the real go after its part; this one never does).
func fakeGo(t *testing.T, script string) string {
	t.Helper()
	shim := filepath.Join(t.TempDir(), "go")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return shim
}

// TestListExitStatus: list returns packages only when go exited 0. A go list
// that exits non-zero is an error whatever it printed, so a load the exit cut
// short is never taken for a complete one; the error says the output was
// partial when packages were read, wraps the exit error and keeps go's
// stderr, and the decode error still comes first when the output is not JSON.
func TestListExitStatus(t *testing.T) {
	const a = `{"ImportPath":"example.com/a","Name":"a"}`
	const b = `{"ImportPath":"example.com/b","Name":"b"}`
	for _, c := range []struct {
		name   string
		stdout string // what the go tool prints
		rc     int    // and how it exits
		n      int    // packages returned when it exited 0
		want   string // in the error otherwise; "" = nothing to check
		decode bool   // the error is the decode one, which does not wrap the exit error
	}{
		{name: "exit 0, one package", stdout: a, rc: 0, n: 1},
		{name: "exit 0, two packages", stdout: a + "\n" + b, rc: 0, n: 2},
		{name: "exit 0, no package", rc: 0},
		{name: "exit 0, cut JSON", stdout: `{"ImportPath":`, rc: 0, want: "unexpected EOF", decode: true},
		{name: "exit 0, a non-JSON line after a package", stdout: a + "\ngo: not json", rc: 0, want: "invalid character 'g' looking for beginning of value", decode: true},
		{name: "exit 1, no package", rc: 1, want: "go list: exit status 1\ngo: downloading"},
		{name: "exit 1, one package", stdout: a, rc: 1, want: "partial output: 1 package(s) read before it exited"},
		{name: "exit 1, two packages", stdout: a + "\n" + b, rc: 1, want: "partial output: 2 package(s) read before it exited"},
		{name: "exit 2, one package", stdout: a, rc: 2, want: "partial output: 1 package(s) read before it exited"},
		{name: "exit 1, cut JSON", stdout: `{"ImportPath":`, rc: 1, want: "unexpected EOF", decode: true},
	} {
		shim := fakeGo(t, "printf '%s\\n' '"+c.stdout+"'\necho 'go: downloading example.com/x v1.0.0' >&2\nexit "+strconv.Itoa(c.rc))
		ps, stderr, err := Options{Go: shim}.list(nil, listFields, []string{"./..."})
		if c.rc == 0 && !c.decode {
			if err != nil || len(ps) != c.n || stderr != "go: downloading example.com/x v1.0.0\n" {
				t.Errorf("%s: list = %d packages, stderr %q, err %v; want %d packages, go's stderr and no error", c.name, len(ps), stderr, err, c.n)
			}
			continue
		}
		if err == nil || ps != nil {
			t.Errorf("%s: list = %d packages, err %v; want no packages and an error", c.name, len(ps), err)
			continue
		}
		if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "go: downloading") {
			t.Errorf("%s: err %q; want it to hold %q and go's stderr", c.name, err, c.want)
		}
		var ee *exec.ExitError
		switch has := errors.As(err, &ee); {
		case has && c.decode:
			t.Errorf("%s: the exit error won over the decode error: %v", c.name, err)
		case has && ee.ExitCode() != c.rc:
			t.Errorf("%s: the wrapped exit error is %v; want exit status %d", c.name, ee, c.rc)
		case !has && !c.decode:
			t.Errorf("%s: err does not wrap the exit error: %v", c.name, err)
		}
	}
}

// A typo or a bad pattern is not a wasip1 port gap: it is reported as a
// pattern error, with go's own message and without wasip1 advice.
func TestPatternErrors(t *testing.T) {
	for _, pat := range []string{"./testdata/nosuch", "./testdata/nosuch/...", "example.com/nosuch/pkg"} {
		rep := diagnose(t, "", pat)
		if rep.Ok() || len(rep.Failures) == 0 {
			t.Errorf("%s: reported ok", pat)
			continue
		}
		for _, f := range rep.Failures {
			if f.Class != Pattern || strings.Contains(f.Fix, "no wasip1 support") {
				t.Errorf("%s: %+v", pat, f)
			}
		}
		if out := rep.Format(false); !strings.Contains(out, "[pattern]") || strings.Contains(out, "  at:  \n") {
			t.Errorf("%s:\n%s", pat, out)
		}
	}
	// A real load error in a root is still a port problem.
	if rep := diagnose(t, "", fx+"cgoonly"); find(rep.Failures, CGO, "cgoonly") == nil {
		t.Errorf("cgoonly: %+v", rep.Failures)
	}
}

// UDP in the guest's own module is marked Own; UDP only in a dependency
// (the statsd case) is not.
func TestUDPOwnVersusDependency(t *testing.T) {
	own, err := Scan(Options{}, []string{fx + "udp"})
	if err != nil {
		t.Fatal(err)
	}
	if f := find(own, UDP, "fixtures/udp"); f == nil || !f.Own {
		t.Errorf("own module: %+v", own)
	}
	dep, err := Scan(Options{Dir: "testdata/udpapp"}, []string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if f := find(dep, UDP, "udpdep"); f == nil || f.Own || len(dep) != 1 {
		t.Errorf("dependency: %+v", dep)
	}
}

// A failure is Own when go list places its package in the main module, as a
// warning is: mmap in the app is the caller's code, the same mmap in a
// module the app requires (a local replace, so the test stays offline) is a
// dependency's. Before, Own was set on warnings only, and every failure read
// as a dependency's.
func TestFailureOwnVersusDependency(t *testing.T) {
	root := t.TempDir()
	mmap := "import \"syscall\"\n\nvar M = syscall.Mmap\n"
	for rel, s := range map[string]string{
		"dep/go.mod":   "module dep\n\ngo 1.24\n",
		"dep/d.go":     "package dep\n\n" + mmap,
		"app/go.mod":   "module app\n\ngo 1.24\n\nrequire dep v0.0.0\n\nreplace dep => ../dep\n",
		"app/a.go":     "package app\n\n" + mmap,
		"app/use/u.go": "package use\n\nimport _ \"dep\"\n", // dep compiles on its own; app does not wait for it
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	rep, err := Diagnose(Options{Dir: filepath.Join(root, "app")}, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	app, dep := find(rep.Failures, Mmap, "app"), find(rep.Failures, Mmap, "dep")
	if app == nil || !app.Own || dep == nil || dep.Own {
		t.Errorf("app %+v, dep %+v; want app Own, dep not:\n%s", app, dep, rep.Format(true))
	}
}

// With an empty module cache the first run downloads modules; it must
// produce the same diagnosis as a warm run. Needs the network.
func TestExternalColdCache(t *testing.T) {
	if os.Getenv("MANGOSIM_EXT_FIXTURES") == "" {
		t.Skip("set MANGOSIM_EXT_FIXTURES=1 (downloads modules into an empty GOMODCACHE)")
	}
	cache := t.TempDir()
	env := []string{"GOMODCACHE=" + cache, "GOFLAGS=-modcacherw"}
	rep, err := Diagnose(Options{Dir: "testdata/extmod", Env: env}, []string{"./raftwal", "./sqlite"})
	if err != nil {
		t.Fatalf("cold cache: %v", err)
	}
	if find(rep.Failures, Mmap, "go.etcd.io/bbolt/internal/common") == nil ||
		find(rep.Failures, Flock, "fileutil") == nil ||
		find(rep.Failures, NoPort, "modernc.org/libc/errno") == nil {
		t.Errorf("diagnosis differs on a cold cache: %+v", rep.Failures)
	}
	if !strings.Contains(rep.Stderr, "downloading") {
		t.Logf("note: no download seen on stderr: %q", rep.Stderr)
	}
}
