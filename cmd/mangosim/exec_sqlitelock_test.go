package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const sqliteLockDir = "testdata/exec/sqlitelock"

// sqliteFixtureEnv makes the sqlitelock fixture build offline from the module
// cache, or skips: under -short, and when the driver's module graph is not in
// the cache (the test never downloads one). The fixture has its go.sum, so
// the go command stays -mod=readonly and writes nothing into the tree: a
// missing go.sum entry is a failure, not a skip.
func sqliteFixtureEnv(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds go-sqlite3 for wasip1")
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=readonly")
	out, err := goWasmIn(filepath.Join(testWd, sqliteLockDir), "list", "-deps", "-test", ".")
	if err != nil {
		if strings.Contains(out, "missing go.sum entry") {
			t.Fatalf("the sqlitelock fixture's go.sum is incomplete (go mod tidy in %s):\n%s", sqliteLockDir, out)
		}
		t.Skipf("go-sqlite3's module graph is not in the module cache (offline; go mod download github.com/ncruces/go-sqlite3@v0.36.0): %v\n%s", err, out)
	}
}

// goWasmIn runs the go command in dir for wasip1 and returns its combined
// output.
func goWasmIn(dir string, args ...string) (string, error) {
	c := exec.Command("go", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	b, err := c.CombinedOutput()
	return string(b), err
}

// sqliteWasms builds the sqlitelock fixture for wasip1 without tags (the
// driver compiles vfs/lock_other.go: every file database fails its first
// lock) and with -tags sqlite3_dotlk (file locking works).
func sqliteWasms(t *testing.T) (plain, dotlk string) {
	t.Helper()
	plain = buildTestWasm(t, filepath.Join(testWd, sqliteLockDir))
	dotlk = buildTestWasm(t, filepath.Join(testWd, sqliteLockDir), "-tags", "sqlite3_dotlk")
	return plain, dotlk
}

// sqliteRun runs mangosim exec on wasm, a sqlitelock build, in the fixture
// directory: seed 1 under a 30s wall limit, -test.run=run and the guest flags
// more, with cache (one per test) as its compile cache, so each build of the
// fixture compiles once. It returns the exit code, stdout, the report and
// report.md.
func sqliteRun(t *testing.T, cache, wasm, run string, more ...string) (int, string, *execReport, string) {
	t.Helper()
	outDir := t.TempDir()
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "30s", "MANGOSIM_OUT": outDir, "MANGOSIM_CACHE": cache}
	rc, out, rep := runExec(t, sqliteLockDir, wasm, env, append([]string{"-test.run=" + run}, more...)...)
	md, err := os.ReadFile(filepath.Join(execPkgOut(t, outDir, sqliteLockDir), "report.md"))
	if err != nil {
		t.Fatalf("report.md: %v", err)
	}
	return rc, out, rep, string(md)
}

// noSQLiteHint fails when a run that must not hint did: in its report, in
// its summary line or in report.md.
func noSQLiteHint(t *testing.T, name string, rc int, out string, rep *execReport, md string) {
	t.Helper()
	if rep.Hint != "" || strings.Contains(out, "mangosim exec: hint:") || strings.Contains(md, "\nhint: ") {
		t.Errorf("%s: unexpected hint %q (rc %d)\n%s\n%s", name, rep.Hint, rc, out, md)
	}
}

// wantSQLiteHint fails unless hint carries every clause the hint must say:
// what to rebuild with, the two things that do not work instead, and the
// error.
func wantSQLiteHint(t *testing.T, name, test, hint string) {
	t.Helper()
	for _, clause := range []string{test + " ", "disk I/O error", "github.com/ncruces/go-sqlite3", "vfs/lock_other.go", "rebuild with -tags sqlite3_dotlk",
		"?nolock is no fix", "silently turns journal_mode=wal into delete", "-tags sqlite3_flock does not compile"} {
		if !strings.Contains(hint, clause) {
			t.Errorf("%s: hint %q lacks %q", name, hint, clause)
		}
	}
}

// TestExecSQLiteLockHint runs the sqlitelock fixture through mangosim exec on
// the real driver, built both ways (sqliteWasms), and checks the hint:
//   - S1: without tags, TestFileWAL, TestFileWALExclusive and
//     TestFileDefaultJournal fail on their first lock and the hint names the
//     test, the cause and -tags sqlite3_dotlk, in report.json, the summary
//     line and report.md; the class (fail), the roll-up (stable-fail) and the
//     exit code (1) stay the run's own.
//   - S2: without tags, TestMemoryDB passes and there is no hint.
//   - S3: without tags, TestNolockWALIsDelete passes and there is no hint:
//     ?nolock takes no lock, as the hint says.
//   - S4: without tags, TestPlainFail fails with no I/O error text and there
//     is no hint.
//   - S5: without tags, TestLogIOErrorText prints the error text and passes:
//     no hint.
//   - S6: with -tags sqlite3_dotlk the file database tests pass and there is
//     no hint.
//   - S7: with -tags sqlite3_dotlk, TestFailIOErrorText fails with the error
//     text and there is no hint: that build has file locking.
func TestExecSQLiteLockHint(t *testing.T) {
	sqliteFixtureEnv(t)
	plain, dotlk := sqliteWasms(t)
	cache := t.TempDir()

	t.Run("S1_file_database_fails_with_hint", func(t *testing.T) {
		for _, test := range []string{"TestFileWAL", "TestFileWALExclusive", "TestFileDefaultJournal"} {
			rc, out, rep, md := sqliteRun(t, cache, plain, "^"+test+"$")
			tt := testByName(rep, test)
			if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 1 || tt.Seeds[0].Class != clsFail {
				t.Fatalf("%s: rc=%d %+v, want rc=1, %s and one %s seed\n%s", test, rc, tt, rollStableFail, clsFail, out)
			}
			if !strings.Contains(out, "sqlite3: disk I/O error") {
				t.Fatalf("%s: the failure does not print SQLite's disk I/O error:\n%s", test, out)
			}
			if !strings.HasPrefix(rep.Hint, test+" ") {
				t.Fatalf("%s: hint = %q, want a hint naming the test and -tags sqlite3_dotlk\n%s", test, rep.Hint, out)
			}
			wantSQLiteHint(t, test, test, rep.Hint)
			if !strings.Contains(out, "mangosim exec: hint: "+rep.Hint) {
				t.Errorf("%s: the summary lacks the hint line:\n%s", test, out)
			}
			if !strings.Contains(md, "hint: "+rep.Hint) {
				t.Errorf("%s: report.md lacks the hint line:\n%s", test, md)
			}
		}
	})

	t.Run("S2_memory_database_passes", func(t *testing.T) {
		rc, out, rep, md := sqliteRun(t, cache, plain, "^TestMemoryDB$")
		if rc != 0 || classes(rep)["TestMemoryDB"] != rollStablePass {
			t.Fatalf("rc=%d, classes %v, want rc=0 and TestMemoryDB %s\n%s", rc, classes(rep), rollStablePass, out)
		}
		noSQLiteHint(t, "S2", rc, out, rep, md)
	})

	t.Run("S3_nolock_passes", func(t *testing.T) {
		rc, out, rep, md := sqliteRun(t, cache, plain, "^TestNolockWALIsDelete$")
		if rc != 0 || classes(rep)["TestNolockWALIsDelete"] != rollStablePass {
			t.Fatalf("rc=%d, classes %v, want rc=0 and TestNolockWALIsDelete %s\n%s", rc, classes(rep), rollStablePass, out)
		}
		noSQLiteHint(t, "S3", rc, out, rep, md)
	})

	t.Run("S4_other_failure_no_hint", func(t *testing.T) {
		rc, out, rep, md := sqliteRun(t, cache, plain, "^TestPlainFail$")
		if rc != 1 || classes(rep)["TestPlainFail"] != rollStableFail || !strings.Contains(out, "expected 1, got 2") {
			t.Fatalf("rc=%d, classes %v, want rc=1 and TestPlainFail %s\n%s", rc, classes(rep), rollStableFail, out)
		}
		noSQLiteHint(t, "S4", rc, out, rep, md)
	})

	t.Run("S5_passing_output_no_hint", func(t *testing.T) {
		rc, out, rep, md := sqliteRun(t, cache, plain, "^TestLogIOErrorText$", "-test.v")
		if rc != 0 || classes(rep)["TestLogIOErrorText"] != rollStablePass || !strings.Contains(out, "sqlite3: disk I/O error") {
			t.Fatalf("rc=%d, classes %v, want rc=0, TestLogIOErrorText %s and its text printed\n%s", rc, classes(rep), rollStablePass, out)
		}
		noSQLiteHint(t, "S5", rc, out, rep, md)
	})

	t.Run("S6_dotlk_passes", func(t *testing.T) {
		rc, out, rep, md := sqliteRun(t, cache, dotlk, "^(TestFileDefaultJournal|TestFileWALExclusive|TestFileWAL|TestMemoryDB|TestNolockWALIsDelete)$")
		got := classes(rep)
		for _, test := range []string{"TestFileDefaultJournal", "TestFileWALExclusive", "TestFileWAL", "TestMemoryDB", "TestNolockWALIsDelete"} {
			if rc != 0 || got[test] != rollStablePass {
				t.Fatalf("rc=%d, classes %v, want rc=0 and every test %s\n%s", rc, got, rollStablePass, out)
			}
		}
		noSQLiteHint(t, "S6", rc, out, rep, md)
	})

	t.Run("S7_dotlk_error_text_no_hint", func(t *testing.T) {
		rc, out, rep, md := sqliteRun(t, cache, dotlk, "^TestFailIOErrorText$")
		if rc != 1 || classes(rep)["TestFailIOErrorText"] != rollStableFail || !strings.Contains(out, "sqlite3: disk I/O error") {
			t.Fatalf("rc=%d, classes %v, want rc=1, TestFailIOErrorText %s and its text printed\n%s", rc, classes(rep), rollStableFail, out)
		}
		noSQLiteHint(t, "S7", rc, out, rep, md)
	})
}
