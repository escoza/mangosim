package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// sqliteModule is the go-sqlite3 module the sqlitelock fixture pins; its vfs
// package holds the two functions the hint's detection reads.
const sqliteModule = "github.com/ncruces/go-sqlite3"

// TestExecSQLiteHintLegs checks execHint's go-sqlite3 leg on synthetic
// records: both detection legs (the binary's lockless driver, the record's
// SQLite disk I/O error), the passing-record rule, first-record naming over
// every record of every test (the deciding record first, last and between
// other records; in the first, a later and the middle test), the hint's
// clauses, and priority under the missing-exec-set and clock-epoch hints. The
// end-to-end run is TestExecSQLiteLockHint.
func TestExecSQLiteHintLegs(t *testing.T) {
	withExecSet := map[string]bool{host.ImportModule + ".proc_spawn": true}
	defStart := host.DefaultEpoch()
	notBefore := defStart.Add(host.ClockPhaseMax).Add(16 * 24 * time.Hour)
	certLine := "x509: certificate has expired or is not yet valid: current time " + defStart.Format(clockEpochForm) + " is before " + notBefore.Format(clockEpochForm)
	epochWant := epochHint([]string{certLine}, nil)
	if epochWant == "" {
		t.Fatal("the sample certificate line gives no epoch hint")
	}
	ioRec := execRecord{Test: "TestIO", Seed: 1, Class: clsFail, out: []string{"    sqlitelock_test.go:58: pragma wal: sqlite3: disk I/O error"}}
	ioHint := fmt.Sprintf(sqliteLockHint, "TestIO")
	passRec := execRecord{Test: "TestIO", Seed: 1, Class: clsPass, out: []string{"sqlite3: disk I/O error"}}
	skipRec := execRecord{Test: "TestS", Seed: 1, Class: clsInconclusive, Skipped: true, Reason: "t.Skip: no database", out: []string{"    x_test.go:5: sqlite3: disk I/O error", "    x_test.go:6: no database"}}
	noExecRec := execRecord{Test: "TestE", Seed: 1, Class: clsFail, out: []string{`    exec_test.go:12: exec: "echo": executable file not found in $PATH`}}
	certRec := execRecord{Test: "TestC", Seed: 1, Class: clsFail, out: []string{certLine}}
	bothRec := execRecord{Test: "TestB", Seed: 1, Class: clsFail, out: []string{`exec: "echo": executable file not found in $PATH`, "sqlite3: disk I/O error"}}
	fail := func(test string, out ...string) execRecord {
		return execRecord{Test: test, Seed: 1, Class: clsFail, out: out}
	}
	zRec := fail("TestZ", ioRec.out...)

	for _, tc := range []struct {
		name     string          // subtest label
		imp      map[string]bool // the binary's import names; nil = no exec set
		lockless bool            // the binary's go-sqlite3 has no file locking
		recs     [][]execRecord  // records per test, in report order
		want     string          // expected hint; "" = none
	}{
		{"lockless_io_error", withExecSet, true, [][]execRecord{{ioRec}}, ioHint},
		{"lockless_pass_record_ignored", withExecSet, true, [][]execRecord{{passRec}}, ""},
		{"lockless_other_failure", withExecSet, true, [][]execRecord{{fail("TestP", "    x_test.go:9: expected 1, got 2")}}, ""},
		{"dotlk_io_error", withExecSet, false, [][]execRecord{{ioRec}}, ""},
		{"dotlk_pass_record", withExecSet, false, [][]execRecord{{passRec}}, ""},
		{"lockless_skipped_record", withExecSet, true, [][]execRecord{{skipRec}}, fmt.Sprintf(sqliteLockHint, "TestS")},
		{"error_text_without_driver_prefix", withExecSet, true, [][]execRecord{{fail("TestIO", "some disk I/O error")}}, ioHint},
		{"error_text_second_line", withExecSet, true, [][]execRecord{{fail("TestIO", "open failed", "sqlite3: disk I/O error")}}, ioHint},
		{"other_sqlite_error", withExecSet, true, [][]execRecord{{fail("TestIO", "sqlite3: database is locked")}}, ""},
		{"no_output", withExecSet, true, [][]execRecord{{fail("TestIO")}, {{Test: "TestIO2", Class: clsInconclusive}}}, ""},
		{"first_record_named", withExecSet, true, [][]execRecord{{ioRec, zRec}}, ioHint},
		{"record_order_not_name_order", withExecSet, true, [][]execRecord{{zRec, ioRec}}, fmt.Sprintf(sqliteLockHint, "TestZ")},
		{"first_test_named", withExecSet, true, [][]execRecord{{ioRec}, {zRec}}, ioHint},
		{"later_test_named", withExecSet, true, [][]execRecord{{fail("TestP", "expected 1, got 2")}, {ioRec}}, ioHint},
		{"middle_test_named", withExecSet, true, [][]execRecord{{fail("TestA", "expected 1, got 2")}, {ioRec}, {fail("TestB", "expected 1, got 2")}}, ioHint},
		{"earlier_record_named", withExecSet, true, [][]execRecord{{ioRec, fail("TestIO2", "expected 1, got 2")}}, ioHint},
		{"later_record_named", withExecSet, true, [][]execRecord{{fail("TestP", "expected 1, got 2"), ioRec}}, ioHint},
		{"middle_record_named", withExecSet, true, [][]execRecord{{fail("TestA", "expected 1, got 2"), ioRec, fail("TestB", "expected 1, got 2")}}, ioHint},
		{"pass_record_does_not_stop_the_hint", withExecSet, true, [][]execRecord{{passRec, ioRec}}, ioHint},
		{"no_exec_wins_same_record", nil, true, [][]execRecord{{bothRec}}, noExecHint},
		{"no_exec_wins_across_records", nil, true, [][]execRecord{{ioRec}, {noExecRec}}, noExecHint},
		{"no_exec_wins_without_lockless", nil, false, [][]execRecord{{bothRec}}, noExecHint},
		{"epoch_wins_cert_first", withExecSet, true, [][]execRecord{{certRec}, {ioRec}}, epochWant},
		{"epoch_wins_io_first", withExecSet, true, [][]execRecord{{ioRec}, {certRec}}, epochWant},
		{"epoch_wins_same_record", withExecSet, true, [][]execRecord{{fail("TestC", certLine, "sqlite3: disk I/O error")}}, epochWant},
		{"no_exec_wins_all_three", nil, true, [][]execRecord{{certRec}, {ioRec}, {noExecRec}}, noExecHint},
		{"nothing_failing", withExecSet, true, [][]execRecord{{{Test: "TestOK", Class: clsPass}}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := execHint(tc.imp, tc.lockless, nil, tc.recs); got != tc.want {
				t.Errorf("execHint = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("clauses", func(t *testing.T) {
		hint := fmt.Sprintf(sqliteLockHint, "TestIO")
		for _, clause := range []string{"TestIO prints sqlite3's disk I/O error", "github.com/ncruces/go-sqlite3 was built without file locking", "vfs/lock_other.go fails the first lock of every file database",
			"rebuild with -tags sqlite3_dotlk", "?nolock is no fix", "silently turns journal_mode=wal into delete", "-tags sqlite3_flock does not compile"} {
			if !strings.Contains(hint, clause) {
				t.Errorf("hint %q lacks %q", hint, clause)
			}
		}
		if strings.ContainsAny(hint, "\n") || strings.Count(sqliteLockHint, "%") != 1 {
			t.Errorf("hint must be one line with one %%s: %q", hint)
		}
		if !hasSQLiteIOError([]string{"x", "sqlite3: disk I/O error: read failed"}) || hasSQLiteIOError(nil) || hasSQLiteIOError([]string{"sqlite3: database is locked"}) {
			t.Errorf("hasSQLiteIOError does not read SQLite's disk I/O error alone")
		}
	})
}

// TestGuestSQLiteLockless checks the binary leg of the detection on the two
// real builds of the sqlitelock fixture: their Go function tables name
// go-sqlite3's Lock both, and osGetSharedLock only in the dotlk build. A
// binary without the driver, a wasm with no function table and no bytes are
// not lockless.
func TestGuestSQLiteLockless(t *testing.T) {
	sqliteFixtureEnv(t)
	plain, dotlk := sqliteWasms(t)
	for _, tc := range []struct {
		name   string // the build
		wasm   string // its binary
		shared bool   // its function table names osGetSharedLock
		want   bool   // guestSQLiteLockless
	}{
		{"no_tags", plain, false, true},
		{"sqlite3_dotlk", dotlk, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := os.ReadFile(tc.wasm)
			if err != nil {
				t.Fatal(err)
			}
			names, err := host.FuncTableNames(b)
			if err != nil {
				t.Fatal(err)
			}
			has := map[string]bool{}
			for _, n := range names {
				has[n] = true
			}
			if !has[sqliteLockFunc] || has[sqliteSharedLockFunc] != tc.shared {
				t.Errorf("function table: Lock %v, osGetSharedLock %v; want true and %v", has[sqliteLockFunc], has[sqliteSharedLockFunc], tc.shared)
			}
			if got := guestSQLiteLockless(b); got != tc.want {
				t.Errorf("guestSQLiteLockless = %v, want %v", got, tc.want)
			}
		})
	}
	noDriver, err := os.ReadFile(buildTestWasm(t, filepath.Join(testWd, classifyDir)))
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{noDriver, []byte("\x00asm\x01\x00\x00\x00"), nil} {
		if guestSQLiteLockless(b) {
			t.Errorf("a binary of %d bytes without go-sqlite3's Lock is lockless", len(b))
		}
	}
}

// TestSQLiteMarkersMatchSource ties the marker constants to the driver's
// source, the module cache's copy at the version the fixture pins. It reads
// the build constraints the way the go command does for GOOS=wasip1: with no
// build tag, vfs/lock_other.go is compiled and vfs/lock.go is not, and its
// (*vfsFile).Lock returns _IOERR_LOCK; with -tags sqlite3_dotlk, vfs/lock.go
// is compiled and its Lock calls osGetSharedLock, the function vfs/os_dotlk.go
// declares. The constants are those three functions' names in the function
// table, so renaming one, in the driver or here, fails here.
func TestSQLiteMarkersMatchSource(t *testing.T) {
	sqliteFixtureEnv(t)
	vfs := sqliteVFS(t)
	pkg := sqliteModule + "/vfs"
	if !sqliteCompiled(t, vfs, "lock_other.go", false) || sqliteCompiled(t, vfs, "lock.go", false) || sqliteCompiled(t, vfs, "os_dotlk.go", false) {
		t.Errorf("the default wasip1 build must compile vfs/lock_other.go and neither vfs/lock.go nor vfs/os_dotlk.go")
	}
	if sqliteCompiled(t, vfs, "lock_other.go", true) || !sqliteCompiled(t, vfs, "lock.go", true) || !sqliteCompiled(t, vfs, "os_dotlk.go", true) {
		t.Errorf("-tags sqlite3_dotlk must compile vfs/lock.go and vfs/os_dotlk.go, not vfs/lock_other.go")
	}
	var failing, locking, shared string
	for _, d := range sqliteDecls(t, vfs, "lock_other.go") {
		if d.Name.Name == "Lock" && d.Body != nil && sqliteReturns(d.Body, "_IOERR_LOCK") {
			failing = sqliteSymbolOf(pkg, d)
		}
	}
	for _, d := range sqliteDecls(t, vfs, "lock.go") {
		if d.Name.Name == "Lock" && d.Body != nil && sqliteCalls(d.Body, "osGetSharedLock") {
			locking = sqliteSymbolOf(pkg, d)
		}
	}
	for _, d := range sqliteDecls(t, vfs, "os_dotlk.go") {
		if d.Name.Name == "osGetSharedLock" {
			shared = sqliteSymbolOf(pkg, d)
		}
	}
	if failing != sqliteLockFunc || locking != sqliteLockFunc {
		t.Errorf("sqliteLockFunc = %q; the Lock that returns _IOERR_LOCK is %q and the Lock that calls osGetSharedLock is %q", sqliteLockFunc, failing, locking)
	}
	if shared != sqliteSharedLockFunc {
		t.Errorf("sqliteSharedLockFunc = %q; vfs/os_dotlk.go declares %q", sqliteSharedLockFunc, shared)
	}
}

// sqliteVFS is the go-sqlite3 module's vfs directory in the module cache, or
// skips: its source is not there offline (go-sqlite3 v0.36.0, the version the
// sqlitelock fixture pins).
func sqliteVFS(t *testing.T) string {
	t.Helper()
	modDir, err := goWasmIn(filepath.Join(testWd, sqliteLockDir), "list", "-m", "-f", "{{.Dir}}", sqliteModule)
	if err != nil {
		t.Skipf("go-sqlite3's source is not in the module cache (offline): %v\n%s", err, modDir)
	}
	return filepath.Join(strings.TrimSpace(modDir), "vfs")
}

// TestSQLiteFlockTagDoesNotCompile proves, from the driver's source, the two
// claims the hint makes about its locking builds for wasip1, so that a driver
// version that changes them fails here when the fixture's pin moves:
// -tags sqlite3_flock does not compile, and -tags sqlite3_dotlk is then the
// only locking build that does. (*vfsFile).Lock is declared in vfs/lock.go,
// whose build constraint names eight platforms and the two sqlite tags, and
// in vfs/lock_other.go alone (everything else), so a locking build on wasip1
// is one of the two tags; and the test binary does not build with
// sqlite3_flock, because the driver's own vfs package names symbols wasip1
// has no source for.
func TestSQLiteFlockTagDoesNotCompile(t *testing.T) {
	sqliteFixtureEnv(t)
	dir := filepath.Join(testWd, sqliteLockDir)
	vfs := sqliteVFS(t)
	pkg := sqliteModule + "/vfs"
	files, err := filepath.Glob(filepath.Join(vfs, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var lockFiles []string
	for _, path := range files {
		file := filepath.Base(path)
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		for _, d := range sqliteDecls(t, vfs, file) {
			if d.Name.Name == "Lock" && sqliteSymbolOf(pkg, d) == sqliteLockFunc {
				lockFiles = append(lockFiles, file)
			}
		}
	}
	slices.Sort(lockFiles)
	if want := []string{"lock.go", "lock_other.go"}; !slices.Equal(lockFiles, want) {
		t.Errorf("(*vfsFile).Lock is declared in %v, want %v: the hint's claim that sqlite3_dotlk is the only locking build rests on those two files", lockFiles, want)
	}
	tags := sqliteTagAtoms(t, vfs, "lock.go")
	if want := []string{"darwin", "dragonfly", "freebsd", "illumos", "linux", "netbsd", "openbsd", "sqlite3_dotlk", "sqlite3_flock", "windows"}; !slices.Equal(tags, want) {
		t.Errorf("vfs/lock.go's build constraint names %v, want %v: on wasip1 only the two sqlite tags turn it on, and the hint rests on one of them not compiling", tags, want)
	}
	out, err := goWasmIn(dir, "test", "-c", "-tags", "sqlite3_flock", "-o", filepath.Join(t.TempDir(), "flock.test"))
	if err == nil {
		t.Fatalf("-tags sqlite3_flock built the sqlitelock fixture for wasip1: the hint's claim that it does not compile is stale\n%s", out)
	}
	if !vfsUndefined(out) {
		t.Fatalf("the sqlite3_flock build failed with no undefined symbol at a line of the driver's vfs package, which does not show that the driver does not compile:\n%s", out)
	}
}

// vfsUndefinedLine matches a compile error at a line of go-sqlite3's vfs
// package: an undefined symbol, as the go command prints it for the
// sqlite3_flock build (the module cache's path, a vendor directory or a
// trimpath one).
var vfsUndefinedLine = regexp.MustCompile(`go-sqlite3(@[^/\\]*)?[/\\]vfs[/\\][A-Za-z0-9_]+\.go:[0-9]+:[0-9]+: undefined: `)

// vfsUndefined reports whether any line of out, the go command's output for a
// failed build, is such a line.
func vfsUndefined(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if vfsUndefinedLine.MatchString(line) {
			return true
		}
	}
	return false
}

// sqliteCompiled reports whether the go command compiles vfs/file for
// GOOS=wasip1: with no build tag, or with -tags sqlite3_dotlk. A file with
// no build constraint is always compiled.
func sqliteCompiled(t *testing.T, vfs, file string, dotlk bool) bool {
	t.Helper()
	expr := sqliteConstraint(t, vfs, file)
	if expr == nil {
		return true
	}
	return expr.Eval(func(tag string) bool { return tag == "wasip1" || tag == "wasm" || dotlk && tag == "sqlite3_dotlk" })
}

// sqliteConstraint is vfs/file's //go:build expression, or nil when the file
// has none.
func sqliteConstraint(t *testing.T, vfs, file string) constraint.Expr {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(vfs, file))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return expr
	}
	return nil
}

// sqliteTagAtoms returns every tag vfs/file's build constraint names, platform
// names and driver tags alike, sorted and without repeats.
func sqliteTagAtoms(t *testing.T, vfs, file string) []string {
	t.Helper()
	expr := sqliteConstraint(t, vfs, file)
	if expr == nil {
		t.Fatalf("%s has no //go:build line", file)
	}
	var tags []string
	var add func(constraint.Expr)
	add = func(e constraint.Expr) {
		switch e := e.(type) {
		case *constraint.TagExpr:
			tags = append(tags, e.Tag)
		case *constraint.NotExpr:
			add(e.X)
		case *constraint.AndExpr:
			add(e.X)
			add(e.Y)
		case *constraint.OrExpr:
			add(e.X)
			add(e.Y)
		}
	}
	add(expr)
	slices.Sort(tags)
	return slices.Compact(tags)
}

// sqliteDecls parses vfs/file and returns its function declarations.
func sqliteDecls(t *testing.T, vfs, file string) []*ast.FuncDecl {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(vfs, file), nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var ds []*ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			ds = append(ds, fd)
		}
	}
	return ds
}

// sqliteSymbolOf is d's name in the Go function table (the form
// host.FuncTableNames gives): "<pkg>.(*T).M" for a method on *T, "<pkg>.M" for
// a function; "" for anything else.
func sqliteSymbolOf(pkg string, d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return pkg + "." + d.Name.Name
	}
	if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok {
		if id, ok := star.X.(*ast.Ident); ok {
			return pkg + ".(*" + id.Name + ")." + d.Name.Name
		}
	}
	return ""
}

// sqliteReturns reports whether every return statement of body returns the
// identifier name, and there is one.
func sqliteReturns(body *ast.BlockStmt, name string) bool {
	seen, ok := false, true
	ast.Inspect(body, func(n ast.Node) bool {
		r, is := n.(*ast.ReturnStmt)
		if !is {
			return true
		}
		seen = true
		if len(r.Results) != 1 {
			ok = false
			return true
		}
		id, is := r.Results[0].(*ast.Ident)
		if !is || id.Name != name {
			ok = false
		}
		return true
	})
	return seen && ok
}

// sqliteCalls reports whether body calls the function name.
func sqliteCalls(body *ast.BlockStmt, name string) bool {
	calls := false
	ast.Inspect(body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == name {
				calls = true
			}
		}
		return !calls
	})
	return calls
}
