package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// emulatedGuestTest runs under mangosim exec through the golang.org/x/sys/unix
// overlay (TestExecEmulatedNote): each test reads, or does not read, one of
// the fixed tables the host answers from (host/xsys.go), so the summary
// notes exactly the readers. emulatedGuestTests maps each to the tables its
// guest read. Getrlimit of resource 16 is EINVAL on the host (RLIM_NLIMITS):
// the guest reads no value.
const emulatedGuestTest = `package xsysemul

import (
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func str(b []byte) string { return strings.SplitN(string(b), "\x00", 2)[0] }

// TestGetrlimit reads RLIMIT_NOFILE from the emulated table.
func TestGetrlimit(t *testing.T) {
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	if rl.Cur != rl.Max {
		t.Fatalf("NOFILE soft %d, hard %d: want equal", rl.Cur, rl.Max)
	}
}

// TestRlimitEINVAL asks for a resource outside the table: EINVAL, no value read.
func TestRlimitEINVAL(t *testing.T) {
	var rl unix.Rlimit
	if err := unix.Getrlimit(16, &rl); err != unix.EINVAL {
		t.Fatalf("getrlimit(16): %v, want EINVAL", err)
	}
}

// TestSetrlimit sets RLIMIT_NOFILE within the table's hard limit: accepted
// against the table, never enforced.
func TestSetrlimit(t *testing.T) {
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 1 << 20}); err != nil {
		t.Fatal(err)
	}
}

// TestSetrlimitRange asks for a resource outside the table: EINVAL, nothing read.
func TestSetrlimitRange(t *testing.T) {
	if err := unix.Setrlimit(16, &unix.Rlimit{Cur: 1, Max: 1}); err != unix.EINVAL {
		t.Fatalf("setrlimit(16): %v, want EINVAL", err)
	}
}

// TestSetrlimitCurAboveMax: Cur above Max is EINVAL on the call's own
// words; the host looks at no limit.
func TestSetrlimitCurAboveMax(t *testing.T) {
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 10, Max: 5}); err != unix.EINVAL {
		t.Fatalf("setrlimit NOFILE Cur 10 Max 5: %v, want EINVAL", err)
	}
}

// TestSetrlimitEPERM raises the hard limit above the table's: EPERM, an
// answer the table gives.
func TestSetrlimitEPERM(t *testing.T) {
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1 << 21, Max: 1 << 21}); err != unix.EPERM {
		t.Fatalf("setrlimit NOFILE Cur 1<<21 Max 1<<21: %v, want EPERM", err)
	}
}

// TestRaiseNOFILE is the common pattern: read RLIMIT_NOFILE, then try to
// raise it past the hard limit. The read counts although the set fails.
func TestRaiseNOFILE(t *testing.T) {
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	rl.Max++
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &rl); err != unix.EPERM {
		t.Fatalf("setrlimit NOFILE Cur %d Max %d: %v, want EPERM", rl.Cur, rl.Max, err)
	}
}

// TestReadThenBadSet: a read, then a setrlimit the host rejects on the
// call's own words. The read still counts.
func TestReadThenBadSet(t *testing.T) {
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 10, Max: 5}); err != unix.EINVAL {
		t.Fatalf("setrlimit NOFILE Cur 10 Max 5: %v, want EINVAL", err)
	}
}

// TestReadThenRangeSet: a read, then a setrlimit of a resource outside the
// table. The read still counts.
func TestReadThenRangeSet(t *testing.T) {
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(16, &rl); err != unix.EINVAL {
		t.Fatalf("setrlimit(16): %v, want EINVAL", err)
	}
}

// TestReadThenBadGet: a read, then a getrlimit of a resource outside the
// table. The read still counts.
func TestReadThenBadGet(t *testing.T) {
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil {
		t.Fatal(err)
	}
	if err := unix.Getrlimit(16, &rl); err != unix.EINVAL {
		t.Fatalf("getrlimit(16): %v, want EINVAL", err)
	}
}

// TestUname reads the emulated utsname.
func TestUname(t *testing.T) {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		t.Fatal(err)
	}
	if rel := str(uts.Release[:]); !strings.HasPrefix(rel, "6.8.0-") || str(uts.Machine[:]) != "x86_64" {
		t.Fatalf("uname: release %q machine %q", rel, str(uts.Machine[:]))
	}
}

// TestBoth reads the uname table, then the rlimit table.
func TestBoth(t *testing.T) {
	TestUname(t)
	TestGetrlimit(t)
}

// TestPlain reads no emulated table.
func TestPlain(t *testing.T) {}
`

// emulatedGuestTests: each test of emulatedGuestTest and the tables its
// guest read (host.Result.Emulated, in the host's order); nil = it read
// none, so the summary lists no row for it.
var emulatedGuestTests = map[string][]string{
	"TestGetrlimit":            {"rlimit"},
	"TestRlimitEINVAL":         nil,
	"TestSetrlimit":            {"rlimit"},
	"TestSetrlimitRange":       nil,
	"TestSetrlimitCurAboveMax": nil,
	"TestSetrlimitEPERM":       {"rlimit"},
	"TestRaiseNOFILE":          {"rlimit"},
	"TestReadThenBadSet":       {"rlimit"},
	"TestReadThenRangeSet":     {"rlimit"},
	"TestReadThenBadGet":       {"rlimit"},
	"TestUname":                {"uname"},
	"TestBoth":                 {"rlimit", "uname"},
	"TestPlain":                nil,
}

// buildXsysGuest builds a one-file guest test module that imports
// golang.org/x/sys/unix through the any-version overlay, and returns its
// wasip1 test binary. It skips when x/sys v0.49.0 is not in the module cache.
func buildXsysGuest(t *testing.T, src string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	const ver = "v0.49.0"
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(strings.TrimSpace(string(out)), "cache", "download", "golang.org", "x", "sys", "@v", ver+".info")
	if _, err := os.Stat(info); err != nil {
		t.Skipf("golang.org/x/sys@%s is not in the module cache", ver)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":       "module xsysprobe\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"xsys_test.go": src,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	p := compat.Prepare("go", dir, "", t.TempDir())
	if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != "golang.org/x/sys" {
		t.Fatalf("compat.Prepare: %+v", p)
	}
	wasm := filepath.Join(t.TempDir(), "pkg.test.wasm")
	args := append(append([]string{"test", "-c", "-o", wasm}, p.Flags()...), ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %v\n%s", err, b)
	}
	return wasm
}

// emulatedNote is the summary's note row for test, read from out.
func emulatedNote(out, test string) (string, bool) {
	row := "mangosim exec:   stable-pass   " + test + "\n"
	i := strings.Index(out, row)
	if i < 0 {
		return "", false
	}
	rest := out[i+len(row):]
	if !strings.HasPrefix(rest, "mangosim exec:     note: emulated ") {
		return "", false
	}
	return rest[:strings.IndexByte(rest, '\n')+1], true
}

// TestExecEmulatedNote: a test whose guest read an emulated table has a
// note row under its summary row (a stable pass included), naming the tables
// the host's order gives; a test that read none has no row at all; and
// report.json carries the tables per test and per seed.
func TestExecEmulatedNote(t *testing.T) {
	wasm := buildXsysGuest(t, emulatedGuestTest)
	env := map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2", "MANGOSIM_OUT": t.TempDir()}
	rc, out, rep := runExec(t, syscallStubDir, wasm, env)
	got := classes(rep)
	const doc = " (fixed values; see https://github.com/escoza/mangosim/blob/main/docs/exec.md#limits-of-exec-mode)\n"
	notes := 0
	for test, tables := range emulatedGuestTests {
		if got[test] != rollStablePass {
			t.Errorf("%s: %q, want %q\n%s", test, got[test], rollStablePass, out)
		}
		if len(tables) == 0 {
			if strings.Contains(out, "mangosim exec:   stable-pass   "+test+"\n") {
				t.Errorf("%s read no emulated table but has a summary row:\n%s", test, out)
			}
			continue
		}
		notes++
		want := "mangosim exec:     note: emulated " + strings.Join(tables, ", ") + doc
		if note, ok := emulatedNote(out, test); !ok || note != want {
			t.Errorf("%s: note row %q (found %v), want %q\n%s", test, note, ok, want, out)
		}
	}
	if rc != 0 {
		t.Errorf("exit %d, want 0\n%s", rc, out)
	}
	if n := strings.Count(out, "mangosim exec:     note: emulated "); n != notes {
		t.Errorf("%d note rows, want %d:\n%s", n, notes, out)
	}

	// report.json, read as data: the fields exist whatever this package's
	// own struct says.
	b, err := os.ReadFile(filepath.Join(execPkgOut(t, env["MANGOSIM_OUT"], syscallStubDir), "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc2 struct {
		Tests []struct {
			Name     string   `json:"name"`
			Emulated []string `json:"emulated"`
			Seeds    []struct {
				Seed     uint64   `json:"seed"`
				Emulated []string `json:"emulated"`
			} `json:"seeds"`
		} `json:"tests"`
	}
	if err := json.Unmarshal(b, &doc2); err != nil {
		t.Fatal(err)
	}
	if len(doc2.Tests) != len(emulatedGuestTests) {
		t.Errorf("report.json lists %d tests, want the %d of emulatedGuestTests", len(doc2.Tests), len(emulatedGuestTests))
	}
	for _, tt := range doc2.Tests {
		want := emulatedGuestTests[tt.Name]
		if strings.Join(tt.Emulated, ",") != strings.Join(want, ",") {
			t.Errorf("%s: report.json emulated %q, want %q", tt.Name, tt.Emulated, want)
		}
		for _, s := range tt.Seeds {
			if len(tt.Seeds) != 2 || s.Seed < 1 || s.Seed > 2 {
				t.Errorf("%s: seeds %d (%d), want seeds 1 and 2", tt.Name, s.Seed, len(tt.Seeds))
			}
			if strings.Join(s.Emulated, ",") != strings.Join(want, ",") {
				t.Errorf("%s seed %d: report.json emulated %q, want %q", tt.Name, s.Seed, s.Emulated, want)
			}
		}
	}
}
