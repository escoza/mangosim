package codecheck

// Dead-code gate (Code of Code B3).
//
// golang.org/x/tools/cmd/deadcode, at the version pinned and hash-checked
// below, reports the functions no root reaches. It runs twice on every module
// of the tree (every directory holding a go.mod, found by walking):
//
//   - D1, deadcode -test ./...: the roots are every main and every test. A
//     function reported here is dead: no main and no test of its module
//     reaches it. Each is a row of deadcode_allow.txt with a reason.
//   - D0, deadcode ./...: the roots are the mains. A function in D0 and not
//     in D1 is reached by tests only, from a file the users of the module
//     compile: code they can never run. Outside the public packages (the
//     package table of docs/compatibility.md, whose roots are the users'
//     tests) each is a key of deadcode_nomain_baseline.txt.
//
// The tool prints "<file>:<line>:<col>: unreachable func: <name>" with the
// file relative to the module. The key kept here is "<directory relative to
// the tree root>:<name as printed>": no line number and no import path, so
// a rename moves neither file.
//
// The test fails on a new key of either layer, a stale row of either file, a
// row without a reason, a module the tool refuses, and a binary that is not
// the pinned tool. It never skips.
//
// To regenerate after a deliberate change (keeps existing reasons; a new dead
// key gets "# why: TODO", which fails until a reason is written):
//
//	go test ./internal/codecheck -run TestDeadcode -update

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/exporttree"
)

const (
	// deadcodeModule, deadcodeVersion and deadcodeSum pin the analysis
	// tool. Another version can report other functions, so a bump is a
	// reviewed change that regenerates both files.
	deadcodeModule  = "golang.org/x/tools"
	deadcodeVersion = "v0.53.0"
	// deadcodeSum is the mod hash `go version -m` gives the binary.
	deadcodeSum = "h1:T3bIVp3zjHG9/aEiFk6BXxFh5/Vcbk7JA5hRq1cG8IU="
	// deadcodePath is the tool's package path. It is installed into a
	// temporary GOBIN for each test run; nothing is added to a go.mod.
	deadcodePath = deadcodeModule + "/cmd/deadcode"

	// deadcodeAllowFile is the dead layer, "key  # why: reason" per line.
	deadcodeAllowFile = "deadcode_allow.txt"
	// deadcodeNoMainFile is the no-main layer, keys only, written by -update.
	deadcodeNoMainFile = "deadcode_nomain_baseline.txt"
)

// noMainModules lists the modules that have neither a main package nor a
// test, each with the reason it is allowed to stay that way. deadcode
// refuses such a module ("no main packages") and reports nothing for it, so
// a function only another module calls, through a replace, is not seen here.
// A listed module must still be refused by both runs; a module of the tree
// that is refused and not listed fails the test.
var noMainModules = map[string]string{
	"adapters/nutsdb/flockstub": "a stand-in for github.com/gofrs/flock that only the nutsdb module builds, through its replace directive",
	"adapters/rosedb/flockstub": "a stand-in for github.com/gofrs/flock that only the rosedb module builds, through its replace directive",
}

// deadReport is what the two runs found in one module.
type deadReport struct {
	// Module is the module's directory relative to the tree root, "" for
	// the root module.
	Module string
	// D1 holds the sorted keys of the functions no main and no test
	// reaches (deadcode -test ./...).
	D1 []string
	// D0 holds the sorted keys of the functions no main reaches
	// (deadcode ./...). D1 is a subset of D0.
	D0 []string
}

// goFlagsWithoutMod splits GOFLAGS into its fields and drops every -mod
// flag, in either form: `go install pkg@version` refuses it.
func goFlagsWithoutMod(goflags string) []string {
	var out []string
	fields := strings.Fields(goflags)
	for i := 0; i < len(fields); i++ {
		switch {
		case fields[i] == "-mod":
			i++ // its value is the next field
		case strings.HasPrefix(fields[i], "-mod="):
		default:
			out = append(out, fields[i])
		}
	}
	return out
}

// deadEnv returns env with GOFLAGS and GOBIN replaced: GOFLAGS without any
// -mod flag (the last GOFLAGS of env wins, as for the go command) and GOBIN
// set to gobin.
func deadEnv(env []string, gobin string) []string {
	goflags := ""
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "GOFLAGS":
			goflags = v
		case "GOBIN":
		default:
			out = append(out, kv)
		}
	}
	return append(out, "GOFLAGS="+strings.Join(goFlagsWithoutMod(goflags), " "), "GOBIN="+gobin)
}

// findModLine returns the tab-separated fields of the mod line of the output
// of `go version -m <binary>`, or an error when there is none.
func findModLine(out string) ([]string, error) {
	for _, l := range strings.Split(out, "\n") {
		if fields := strings.Split(strings.TrimLeft(l, " \t"), "\t"); fields[0] == "mod" {
			return fields, nil
		}
	}
	return nil, fmt.Errorf("no mod line in the output of go version -m:\n%s", out)
}

// pinError returns nil when fields, the mod line of an installed binary,
// is the pinned module, version and hash sum.
func pinError(fields []string, sum string) error {
	want := []string{"mod", deadcodeModule, deadcodeVersion, sum}
	if len(fields) >= 4 && reflect.DeepEqual(fields[:4], want) {
		return nil
	}
	return fmt.Errorf("the installed binary is not the pinned tool: its mod line is %q, want %q", strings.Join(fields, " "), strings.Join(want, " "))
}

// installDeadcode installs the pinned tool into gobin and fails the test
// unless `go version -m` gives the binary the mod line that sum pins.
func installDeadcode(t testing.TB, gobin, sum string) string {
	t.Helper()
	if err := os.MkdirAll(gobin, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "install", deadcodePath+"@"+deadcodeVersion)
	cmd.Dir, cmd.Env = t.TempDir(), deadEnv(os.Environ(), gobin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go install %s@%s: %v\n%s", deadcodePath, deadcodeVersion, err, out)
	}
	bin := filepath.Join(gobin, "deadcode")
	out, err := exec.Command("go", "version", "-m", bin).Output()
	if err != nil {
		t.Fatalf("go version -m %s: %v", bin, err)
	}
	fields, err := findModLine(string(out))
	if err != nil {
		t.Fatal(err)
	}
	if err := pinError(fields, sum); err != nil {
		t.Fatal(err)
	}
	return bin
}

// deadcodeTool installs the pinned tool into a temporary GOBIN and returns
// the binary.
func deadcodeTool(t testing.TB) string {
	t.Helper()
	return installDeadcode(t, t.TempDir(), deadcodeSum)
}

// The tool's two refusals of a module, each printed alone on stderr with
// exit status 1.
var (
	errNoPackages = errors.New("deadcode: no packages")
	errNoMain     = errors.New("deadcode: no main packages")
)

// runDeadcode runs the tool in dir with args and returns its output. The
// tool exits 0 with findings, so any other exit is an error: errNoPackages
// or errNoMain for its two refusals of a module.
func runDeadcode(bin, dir string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		for _, refusal := range []error{errNoPackages, errNoMain} {
			if strings.HasSuffix(strings.TrimSpace(stderr.String()), refusal.Error()) {
				return "", refusal
			}
		}
		return "", fmt.Errorf("deadcode %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// cutPosition splits a position "file:line:column" into its three parts;
// a missing part is "".
func cutPosition(pos string) (file, line, col string) {
	i := strings.LastIndex(pos, ":")
	if i < 0 {
		return pos, "", ""
	}
	j := strings.LastIndex(pos[:i], ":")
	if j < 0 {
		return "", pos[:i], pos[i+1:]
	}
	return pos[:j], pos[j+1 : i], pos[i+1:]
}

// decimal reports whether s is a non-empty run of digits.
func decimal(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// deadMarker separates a report's position from its function name.
const deadMarker = ": unreachable func: "

// deadKey converts one line of the tool's output for a run in the module
// mod (its directory relative to the tree root) to the key "<dir>:<name>":
// dir is the file's directory under the module and name the function as
// printed. A line of another shape is an error.
func deadKey(line, mod string) (string, error) {
	pos, name, ok := strings.Cut(line, deadMarker)
	file, lineNo, col := cutPosition(pos)
	if !ok || file == "" || !decimal(lineNo) || !decimal(col) || name == "" || strings.ContainsAny(name, " \t\r\n:") {
		return "", fmt.Errorf("deadcode line is not a report: %q", line)
	}
	if filepath.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") {
		return "", fmt.Errorf("deadcode reports a file outside the module: %q", line)
	}
	dir := path.Dir(file)
	if dir == "." {
		dir = ""
	}
	return path.Join(mod, dir) + ":" + name, nil
}

// deadKeys parses the whole output of a run in the module mod and returns
// its keys, sorted. An empty line is skipped.
func deadKeys(out, mod string) ([]string, error) {
	var keys []string
	for _, l := range strings.Split(out, "\n") {
		if l == "" {
			continue
		}
		k, err := deadKey(l, mod)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// deadModules returns the module directories under root, relative to it and
// in slash form ("" for root itself), in walk order. It walks the tree and
// never enters testdata/, _overlay/, or a directory starting with ".",
// which the go command's ./... pattern skips too (.mangosim holds a
// generated module cache).
func deadModules(t testing.TB, root string) []string {
	t.Helper()
	var mods []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (d.Name() == "testdata" || d.Name() == "_overlay" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		if rel == "." {
			rel = ""
		}
		mods = append(mods, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) == 0 {
		t.Fatalf("no go.mod under %s", root)
	}
	return mods
}

// goModDirs is the oracle on deadModules: the directory of every go.mod
// under root, in deadModules' form, sorted. It walks the whole tree and
// drops a go.mod afterwards when a directory component of its path is
// testdata or _overlay or starts with ".", so it shares no skip code with
// deadModules.
func goModDirs(t testing.TB, root string) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "go.mod" {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); rel == "." {
			dirs = append(dirs, "")
			return nil
		}
		for _, c := range strings.Split(rel, "/") {
			if c == "testdata" || c == "_overlay" || strings.HasPrefix(c, ".") {
				return nil
			}
		}
		dirs = append(dirs, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(dirs)
	return dirs
}

// moduleSetDiff returns one message per module the scan walked twice, per
// module it walked that the oracle does not list, and per module the oracle
// lists that it did not walk.
func moduleSetDiff(walked, oracle []string) []string {
	w, o, all := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, m := range walked {
		w[m]++
		all[m] = true
	}
	for _, m := range oracle {
		o[m] = true
		all[m] = true
	}
	var msgs []string
	for _, m := range keyList(all) {
		switch {
		case w[m] > 1:
			msgs = append(msgs, fmt.Sprintf("the scan walked module %q %d times", m, w[m]))
		case w[m] == 0:
			msgs = append(msgs, fmt.Sprintf("the scan skipped module %q: its go.mod is outside testdata/, _overlay/ and dot dirs", m))
		case !o[m]:
			msgs = append(msgs, fmt.Sprintf("the scan walked module %q, which no go.mod outside testdata/, _overlay/ and dot dirs holds", m))
		}
	}
	return msgs
}

// moduleRuns is what the tool printed on one module.
type moduleRuns struct {
	// Out1 is the tool's stdout for D1 (deadcode -test ./...), "" unless
	// it exited 0.
	Out1 string
	// Err1 is D1's error: nil when the tool exited 0, errNoPackages or
	// errNoMain when it refused the module, else why it did not run.
	Err1 error
	// Out0 is the stdout for D0 (deadcode ./...), "" unless it exited 0.
	Out0 string
	// Err0 is D0's error, as Err1.
	Err0 error
}

// maxScanWorkers caps the runs of the tool in flight: one holds up to about
// 2 GB (the root module with its tests), whatever GOMAXPROCS says.
const maxScanWorkers = 4

// scanWorkers is how many runs of the tool are in flight at once: GOMAXPROCS,
// at most maxScanWorkers. One run keeps about two threads busy (its
// type-check and SSA build), so a test at GOMAXPROCS=4 runs four at a time.
func scanWorkers() int {
	if n := runtime.GOMAXPROCS(0); n < maxScanWorkers {
		return n
	}
	return maxScanWorkers
}

// limited calls f(i) for every i below n, each in its own goroutine, with at
// most workers of them running at a time (one when workers is below 1), and
// returns once every call returned. f must not use a testing.TB: FailNow
// would end only its own goroutine.
func limited(n, workers int, f func(i int)) {
	if workers < 1 {
		workers = 1
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			f(i)
		}()
	}
	wg.Wait()
}

// scanModules runs D1 and D0 on every module of mods (directories relative
// to root, slash form), scanWorkers() of the runs at a time, and returns what
// the tool printed on each, in the order of mods. Every run writes its own
// field, so the order the runs finish in changes nothing.
func scanModules(bin, root string, mods []string) []moduleRuns {
	runs := make([]moduleRuns, len(mods))
	limited(2*len(mods), scanWorkers(), func(i int) {
		d1 := i%2 == 0
		args := []string{"./..."}
		if d1 {
			args = []string{"-test", "./..."}
		}
		out, err := runDeadcode(bin, filepath.Join(root, filepath.FromSlash(mods[i/2])), args...)
		if d1 {
			runs[i/2].Out1, runs[i/2].Err1 = out, err
			return
		}
		runs[i/2].Out0, runs[i/2].Err0 = out, err
	})
	return runs
}

// deadScan runs D1 and D0 on every module under root. It returns a report
// per module the tool ran on, every module it walked (in walk order), and
// one message per module it refused or that noMain lists wrongly, those of
// the modules in walk order. The runs of every module are started by
// scanModules and classified below in walk order, so the result does not
// depend on the order they finish in. noMain names the modules that have
// neither a main package nor a test, with the reason (see noMainModules).
func deadScan(t testing.TB, bin, root string, noMain map[string]string) (reports []deadReport, walked, msgs []string) {
	mods := deadModules(t, root)
	runs := scanModules(bin, root, mods)
	seen := map[string]bool{}
	for i, mod := range mods {
		seen[mod] = true
		walked = append(walked, mod)
		name := "the root module"
		if mod != "" {
			name = "module " + mod
		}
		out1, out0, err1, err0 := runs[i].Out1, runs[i].Out0, runs[i].Err1, runs[i].Err0
		_, listed := noMain[mod]
		switch {
		case errors.Is(err1, errNoPackages) || errors.Is(err0, errNoPackages):
			msgs = append(msgs, name+" yields no package (deadcode: no packages): a module of the tree holds Go code")
		case errors.Is(err1, errNoMain) && errors.Is(err0, errNoMain):
			// Neither a main nor a test: the tool reports nothing for it.
			if !listed {
				msgs = append(msgs, name+" has no main package and no test, so deadcode reports nothing for it (deadcode: no main packages): give it a main package, or list it in noMainModules (deadcode_test.go) with the reason")
			}
		case listed:
			msgs = append(msgs, "noMainModules lists "+mod+" with the reason \""+noMain[mod]+"\", but deadcode no longer refuses it for want of a main package and a test: delete the row")
		case errors.Is(err0, errNoMain):
			msgs = append(msgs, name+" has tests but no main package, so deadcode cannot tell which of its functions only tests reach: give it a main package")
		case err1 != nil:
			msgs = append(msgs, name+": "+err1.Error())
		case err0 != nil:
			msgs = append(msgs, name+": "+err0.Error())
		default:
			d1, err := deadKeys(out1, mod)
			if err != nil {
				msgs = append(msgs, name+": "+err.Error())
				continue
			}
			d0, err := deadKeys(out0, mod)
			if err != nil {
				msgs = append(msgs, name+": "+err.Error())
				continue
			}
			reports = append(reports, deadReport{Module: mod, D1: d1, D0: d0})
		}
	}
	var stale []string
	for mod, why := range noMain {
		if !seen[mod] {
			stale = append(stale, "noMainModules lists "+mod+" with the reason \""+why+"\", but there is no such module here: delete the row")
		}
	}
	sort.Strings(stale)
	return reports, walked, append(msgs, stale...)
}

// publicPackages returns the package column of the package table of
// docs/compatibility.md under root (the parser TestStablePackagesShapes
// covers): the packages whose roots are the users' tests.
func publicPackages(t testing.TB, root string) map[string]bool {
	t.Helper()
	md, err := os.ReadFile(filepath.Join(root, compatDoc))
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := stablePackages(string(md))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range pkgs {
		out[p] = true
	}
	return out
}

// deadOf returns every D1 key of the reports.
func deadOf(reports []deadReport) map[string]bool {
	out := map[string]bool{}
	for _, r := range reports {
		for _, k := range r.D1 {
			out[k] = true
		}
	}
	return out
}

// noMainOf returns every key of D0 that is not in D1 (reached by tests
// only), outside the public packages.
func noMainOf(reports []deadReport, public map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, r := range reports {
		d1 := map[string]bool{}
		for _, k := range r.D1 {
			d1[k] = true
		}
		for _, k := range r.D0 {
			dir, _, _ := strings.Cut(k, ":")
			if !d1[k] && !public[dir] {
				out[k] = true
			}
		}
	}
	return out
}

// keyList returns the keys of m, sorted.
func keyList(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkDeadcode compares the reports with the two files and returns one
// message per problem, in a fixed order: an allow row that is twice there or
// has no reason, a dead function without a row, an allow row that is no
// longer dead, a test-only function outside the public packages and without
// a baseline key, and a baseline key that is gone or has turned dead.
func checkDeadcode(reports []deadReport, allow []reasonLine, nomain []string, public map[string]bool) []string {
	dead := deadOf(reports)
	found := noMainOf(reports, public)
	var msgs []string
	inAllow := map[string]bool{}
	for _, a := range allow {
		if inAllow[a.Key] {
			msgs = append(msgs, "duplicate line "+itoa(a.Line)+" in "+deadcodeAllowFile+": "+a.Key)
		}
		inAllow[a.Key] = true
		if a.Why == "" || a.Why == "TODO" {
			msgs = append(msgs, "line "+itoa(a.Line)+" of "+deadcodeAllowFile+" needs a reason: \""+a.Key+"  # why: <why it is kept>\"")
		}
	}
	for _, k := range keyList(dead) {
		if !inAllow[k] {
			msgs = append(msgs, "dead function "+k+": no main and no test of its module reaches it; delete it, or add a row with the reason to "+deadcodeAllowFile+": \""+k+"  # why: <reason>\"")
		}
	}
	for _, a := range allow {
		if !dead[a.Key] {
			msgs = append(msgs, "allow row no longer dead; delete line "+itoa(a.Line)+" from "+deadcodeAllowFile+": "+a.Key)
		}
	}

	inNomain := map[string]bool{}
	for _, n := range nomain {
		if inNomain[n] {
			msgs = append(msgs, "duplicate line in "+deadcodeNoMainFile+": "+n)
		}
		inNomain[n] = true
	}
	for _, k := range keyList(found) {
		if !inNomain[k] {
			msgs = append(msgs, "test-only function "+k+": reachable from no main of its module; move it into a _test.go file, or delete it with its test (B3)")
		}
	}
	for _, n := range nomain {
		switch {
		case dead[n]:
			msgs = append(msgs, "baseline key "+n+" of "+deadcodeNoMainFile+" is dead now: delete the function and the key, or move the key to "+deadcodeAllowFile+" with a reason")
		case !found[n]:
			msgs = append(msgs, "baseline key no longer occurs; delete this line from "+deadcodeNoMainFile+": "+n)
		}
	}
	return msgs
}

// writeTree writes files (slash paths relative to dir) under dir.
func writeTree(t testing.TB, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDeadcode checks every module of the tree against deadcode_allow.txt
// and deadcode_nomain_baseline.txt.
func TestDeadcode(t *testing.T) {
	bin := deadcodeTool(t)
	root := filepath.Join("..", "..")
	public := publicPackages(t, root)
	reports, walked, msgs := deadScan(t, bin, root, noMainModules)
	msgs = append(moduleSetDiff(walked, goModDirs(t, root)), msgs...)
	allow := readReasoned(t, deadcodeAllowFile)
	if *update {
		why := map[string]string{}
		for _, a := range allow {
			why[a.Key] = a.Why
		}
		var sb strings.Builder
		sb.WriteString("# Dead functions: no main and no test of the module reaches them (deadcode -test ./...); see deadcode_test.go.\n")
		sb.WriteString("# One \"<directory>:<function>  # why: reason\" per line. Only shrinks.\n")
		dead := keyList(deadOf(reports))
		for _, k := range dead {
			w := why[k]
			if w == "" {
				w = "TODO"
			}
			sb.WriteString(k + "  # why: " + w + "\n")
		}
		if err := os.WriteFile(deadcodeAllowFile, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		nomain := keyList(noMainOf(reports, public))
		sb.Reset()
		sb.WriteString("# Functions no main of their module reaches but a test does (deadcode ./... less deadcode -test ./...),\n")
		sb.WriteString("# outside the public packages; see deadcode_test.go. One \"<directory>:<function>\" per line.\n")
		sb.WriteString("# Generated: go test ./internal/codecheck -run TestDeadcode -update\n")
		for _, k := range nomain {
			sb.WriteString(k + "\n")
		}
		if err := os.WriteFile(deadcodeNoMainFile, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d rows to %s and %d keys to %s", len(dead), deadcodeAllowFile, len(nomain), deadcodeNoMainFile)
		for _, m := range msgs {
			t.Error(m)
		}
		return
	}
	exp := exporttree.Exported(t)
	allow = shippedRows(t, exp, root, allow, func(a reasonLine) string { return keyPath(a.Key) })
	nomain := shippedRows(t, exp, root, readBaseline(t, deadcodeNoMainFile), keyPath)
	for _, m := range append(msgs, checkDeadcode(reports, allow, nomain, public)...) {
		t.Error(m)
	}
}

// TestDeadcodeFixture runs the pinned tool on the fixture module
// testdata/deadcode (a main, a library package and one test): D1 holds
// exactly the function nothing reaches, D0 minus D1 exactly the function
// only the test reaches, and the live one is in neither run.
func TestDeadcodeFixture(t *testing.T) {
	reports, walked, msgs := deadScan(t, deadcodeTool(t), filepath.Join("testdata", "deadcode"), nil)
	want := []deadReport{{Module: "", D1: []string{"deadlib:dead"}, D0: []string{"deadlib:dead", "deadlib:testOnly"}}}
	if len(msgs) != 0 || !reflect.DeepEqual(reports, want) || !reflect.DeepEqual(walked, []string{""}) {
		t.Errorf("fixture: reports = %+v, walked = %q, messages = %q\nwant %+v", reports, walked, msgs, want)
	}
}

// TestDeadcodeModules runs the two runs on scratch trees where every way the
// tool can refuse a module, and every state of a noMainModules row, is
// present once; then a tree with nothing wrong.
func TestDeadcodeModules(t *testing.T) {
	bin := deadcodeTool(t)
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":              "module example.invalid/root\n\ngo 1.21\n",
		"main.go":             "package main\n\nfunc main() {}\n",
		"broken/go.mod":       "module example.invalid/broken\n\ngo 1.21\n",
		"broken/broken.go":    "package broken\n\nfunc F( {}\n",
		"empty/go.mod":        "module example.invalid/empty\n\ngo 1.21\n",
		"lib/go.mod":          "module example.invalid/lib\n\ngo 1.21\n",
		"lib/lib.go":          "package lib\n\nfunc F() {}\n",
		"stale/go.mod":        "module example.invalid/stale\n\ngo 1.21\n",
		"stale/main.go":       "package main\n\nfunc main() {}\n",
		"sub/go.mod":          "module example.invalid/sub\n\ngo 1.21\n",
		"sub/sub.go":          "package sub\n\nfunc F() {}\n",
		"testdata/t/go.mod":   "module example.invalid/t\n\ngo 1.21\n",
		".hidden/go.mod":      "module example.invalid/hidden\n\ngo 1.21\n",
		"_overlay/o/go.mod":   "module example.invalid/o\n\ngo 1.21\n",
		"tests/go.mod":        "module example.invalid/tests\n\ngo 1.21\n",
		"tests/tests.go":      "package tests\n\nfunc F() {}\n",
		"tests/tests_test.go": "package tests\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n",
		// Walked: an _-prefixed dir other than _overlay, the names of
		// the module's probes/ and examples/ dirs, depth 2 and 3, and a module
		// inside a module. Not walked: the three skip rules below the root.
		"_x/go.mod":              "module example.invalid/x\n\ngo 1.21\n",
		"_x/main.go":             "package main\n\nfunc main() {}\n",
		"examples/e/go.mod":      "module example.invalid/e\n\ngo 1.21\n",
		"examples/e/main.go":     "package main\n\nfunc main() {}\n",
		"nest/a/go.mod":          "module example.invalid/a\n\ngo 1.21\n",
		"nest/a/main.go":         "package main\n\nfunc main() {}\n",
		"nest/a/b/go.mod":        "module example.invalid/b\n\ngo 1.21\n",
		"nest/a/b/main.go":       "package main\n\nfunc main() {}\n",
		"probes/p/q/go.mod":      "module example.invalid/q\n\ngo 1.21\n",
		"probes/p/q/main.go":     "package main\n\nfunc main() {}\n",
		"nest/testdata/m/go.mod": "module example.invalid/m1\n\ngo 1.21\n",
		"nest/.cache/m/go.mod":   "module example.invalid/m2\n\ngo 1.21\n",
		"nest/_overlay/m/go.mod": "module example.invalid/m3\n\ngo 1.21\n",
	})
	noMain := map[string]string{
		"sub":   "library only",
		"stale": "listed, but it has a main now",
		"gone":  "not a module of the tree",
	}
	reports, walked, msgs := deadScan(t, bin, root, noMain)
	sort.Slice(reports, func(i, j int) bool { return reports[i].Module < reports[j].Module })
	if want := []deadReport{{Module: ""}, {Module: "_x"}, {Module: "examples/e"}, {Module: "nest/a"}, {Module: "nest/a/b"}, {Module: "probes/p/q"}}; !reflect.DeepEqual(reports, want) {
		t.Errorf("reports = %+v, want %+v", reports, want)
	}
	gotMods := append([]string(nil), walked...)
	sort.Strings(gotMods)
	if want := []string{"", "_x", "broken", "empty", "examples/e", "lib", "nest/a", "nest/a/b", "probes/p/q", "stale", "sub", "tests"}; !reflect.DeepEqual(gotMods, want) {
		t.Errorf("walked modules = %q\nwant %q", gotMods, want)
	}
	if d := moduleSetDiff(walked, goModDirs(t, root)); len(d) != 0 {
		t.Errorf("walked modules differ from the go.mod listing: %q", d)
	}
	want := []string{
		"module broken: deadcode -test ./...: ",
		"module empty yields no package (deadcode: no packages): ",
		"module lib has no main package and no test, so deadcode reports nothing for it (deadcode: no main packages): ",
		"noMainModules lists stale with the reason \"listed, but it has a main now\", but deadcode no longer refuses it",
		"module tests has tests but no main package, so deadcode cannot tell which of its functions only tests reach: ",
		"noMainModules lists gone with the reason \"not a module of the tree\", but there is no such module here: delete the row",
	}
	if len(msgs) != len(want) {
		t.Fatalf("messages = %q\nwant %d messages", msgs, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(msgs[i], w) {
			t.Errorf("msgs[%d] = %q, want prefix %q", i, msgs[i], w)
		}
	}

	clean := t.TempDir()
	writeTree(t, clean, map[string]string{
		"go.mod":     "module example.invalid/clean\n\ngo 1.21\n",
		"main.go":    "package main\n\nfunc main() {}\n",
		"sub/go.mod": "module example.invalid/sub\n\ngo 1.21\n",
		"sub/sub.go": "package sub\n\nfunc F() {}\n",
	})
	reports, walked, msgs = deadScan(t, bin, clean, map[string]string{"sub": "library only"})
	if len(msgs) != 0 || !reflect.DeepEqual(reports, []deadReport{{Module: ""}}) || !reflect.DeepEqual(walked, []string{"", "sub"}) {
		t.Errorf("clean tree: reports = %+v, walked = %q, messages = %q", reports, walked, msgs)
	}
}

// TestModuleSetDiff checks the comparison of the walked modules with the
// go.mod listing: equal sets in any order pass, and a skipped, an extra and
// a twice-walked module each give their message.
func TestModuleSetDiff(t *testing.T) {
	const skip, extra = "its go.mod is outside testdata/, _overlay/ and dot dirs", "which no go.mod outside testdata/, _overlay/ and dot dirs holds"
	for _, c := range []struct {
		name           string
		walked, oracle []string
		want           []string
	}{
		{"equal, other order", []string{"b", "", "a"}, []string{"", "a", "b"}, nil},
		{"both empty", nil, nil, nil},
		{"skipped", []string{"", "a"}, []string{"", "a", "probes/p"}, []string{`the scan skipped module "probes/p": ` + skip}},
		{"skipped root", []string{"a"}, []string{"", "a"}, []string{`the scan skipped module "": ` + skip}},
		{"extra", []string{"", "x/testdata/m"}, []string{""}, []string{`the scan walked module "x/testdata/m", ` + extra}},
		{"twice", []string{"", "a", "a"}, []string{"", "a"}, []string{`the scan walked module "a" 2 times`}},
		{"skipped and extra, sorted", []string{"", "z"}, []string{"", "b"}, []string{
			`the scan skipped module "b": ` + skip,
			`the scan walked module "z", ` + extra,
		}},
	} {
		if got := moduleSetDiff(c.walked, c.oracle); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: moduleSetDiff = %q\nwant %q", c.name, got, c.want)
		}
	}
}

// TestScanWorkers checks the bound on the runs in flight: GOMAXPROCS up to
// maxScanWorkers, the cap above it. The rows at 3, 4 and 5 are literal, so
// the cap's value is this test's too.
func TestScanWorkers(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	for _, c := range []struct{ procs, want int }{
		{1, 1},
		{2, 2},
		{maxScanWorkers - 1, maxScanWorkers - 1},
		{maxScanWorkers, maxScanWorkers},
		{maxScanWorkers + 1, maxScanWorkers},
		{8 * maxScanWorkers, maxScanWorkers},
		{3, 3},
		{4, 4},
		{5, 4},
	} {
		runtime.GOMAXPROCS(c.procs)
		if got := scanWorkers(); got != c.want {
			t.Errorf("scanWorkers() at GOMAXPROCS=%d = %d, want %d", c.procs, got, c.want)
		}
	}
}

// TestLimited checks the pool over n tasks and a worker count: every task
// runs once, never more than the workers run at a time, as many run at once
// as there are workers and tasks, and the pool returns once every task did.
// The first tasks hold a gate until that many are inside and 50 ms more, so
// a pool that runs more at a time is seen, and one that runs fewer fails
// (once the gate opens by itself, after 10 s) instead of hanging.
func TestLimited(t *testing.T) {
	for _, c := range []struct {
		name       string
		n, workers int
	}{
		{"no task, one worker", 0, 1},
		{"no task, more workers than tasks", 0, 4},
		{"one task, one worker", 1, 1},
		{"one task, two workers", 1, 2},
		{"one task, no worker", 1, 0},
		{"three tasks, no worker", 3, 0},
		{"three tasks, a negative count", 3, -1},
		{"two tasks, one worker", 2, 1},
		{"two tasks, two workers", 2, 2},
		{"two tasks, three workers", 2, 3},
		{"five tasks, two workers", 5, 2},
		{"five tasks, five workers", 5, 5},
		{"five tasks, six workers", 5, 6},
		{"seven tasks, three workers", 7, 3},
		{"four tasks, a negative count", 4, -1},
	} {
		want := min(c.workers, c.n)
		if want < 1 && c.n > 0 {
			want = 1
		}
		var mu sync.Mutex
		var inside, top int
		calls := make([]int, c.n)
		arrived := make(chan struct{}, c.n)
		gate := make(chan struct{})
		var once sync.Once
		open := func() {
			once.Do(func() { close(gate) })
		}
		timer := time.AfterFunc(10*time.Second, open)
		go func() {
			for j := 0; j < want; j++ {
				select {
				case <-arrived:
				case <-gate: // the timer opened it: fewer than want run at a time
					return
				}
			}
			time.Sleep(50 * time.Millisecond) // a pool that runs more than want at a time shows it here
			open()
		}()
		limited(c.n, c.workers, func(i int) {
			mu.Lock()
			inside++
			top = max(top, inside)
			calls[i]++
			mu.Unlock()
			arrived <- struct{}{}
			<-gate
			time.Sleep(10 * time.Millisecond) // so a pool that returns early is seen with tasks inside
			mu.Lock()
			inside--
			mu.Unlock()
		})
		timer.Stop()
		mu.Lock()
		insideAfter, topGot := inside, top
		mu.Unlock()
		for i, k := range calls {
			if k != 1 {
				t.Errorf("%s: task %d ran %d times, want once", c.name, i, k)
			}
		}
		if topGot != want || insideAfter != 0 {
			t.Errorf("%s: at most %d tasks were inside at once and %d were inside when the pool returned; want %d and 0", c.name, topGot, insideAfter, want)
		}
	}
}

// TestGoModDirs checks the oracle on a tree with a go.mod under each skip
// rule at depth 1 and 2 and under names that only look like one, and that
// deadModules walks the same set there.
func TestGoModDirs(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{}
	for _, d := range []string{"", "a", "a/b/c", "probes/p", "examples/e", "_x", "testdatax", "x.y", "overlay",
		"testdata", ".git", "_overlay", "a/testdata/m", "a/.cache", "a/_overlay/m"} {
		files[path.Join(d, "go.mod")] = "module example.invalid/m\n"
	}
	writeTree(t, root, files)
	want := []string{"", "_x", "a", "a/b/c", "examples/e", "overlay", "probes/p", "testdatax", "x.y"}
	if got := goModDirs(t, root); !reflect.DeepEqual(got, want) {
		t.Errorf("goModDirs = %q\nwant %q", got, want)
	}
	if got := moduleSetDiff(deadModules(t, root), want); len(got) != 0 {
		t.Errorf("deadModules differs from goModDirs: %q", got)
	}
}

// TestDeadcodeKey checks the line parser: a report becomes "<dir>:<name>"
// and every other line shape is an error.
func TestDeadcodeKey(t *testing.T) {
	for _, c := range []struct {
		line string
		mod  string
		want string
	}{
		{"lib/lib.go:3:6" + deadMarker + "dead", "", "lib:dead"},
		{"check/check.go:78:18" + deadMarker + "Report.OK", "adapters/nats", "adapters/nats/check:Report.OK"},
		{"main.go:162:6" + deadMarker + "main", "cmd/paxisim", "cmd/paxisim:main"},
		{"a.go:1:2" + deadMarker + "F", "", ":F"},
		{"a.go:1:2" + deadMarker + "F", "m", "m:F"},
		{"a/b/c.go:1:2" + deadMarker + "init#1", "m", "m/a/b:init#1"},
		{"a/b/c.go:1:2" + deadMarker + "outer$1", "m", "m/a/b:outer$1"},
		{"leader/leader.go:26:6" + deadMarker + "Of", "adapters/nats", "adapters/nats/leader:Of"},
	} {
		if got, err := deadKey(c.line, c.mod); err != nil || got != c.want {
			t.Errorf("deadKey(%q, %q) = %q, %v; want %q", c.line, c.mod, got, err, c.want)
		}
	}
	for _, c := range []struct{ line, why string }{
		{"", "an empty line"},
		{"lib/lib.go:3:6" + deadMarker, "no name"},
		{"lib/lib.go:3:6" + deadMarker + " ", "a blank name"},
		{"lib/lib.go:3:6" + deadMarker + "F ", "a trailing space"},
		{"lib/lib.go:3:6" + deadMarker + "F\r", "a carriage return"},
		{"lib/lib.go:3:6" + deadMarker + "F:1", "a colon in the name"},
		{"lib/lib.go:3:6" + deadMarker + "F G", "two words"},
		{"lib/lib.go:3" + deadMarker + "F", "no column"},
		{"lib/lib.go" + deadMarker + "F", "no line"},
		{"lib/lib.go:3:6" + deadMarker + "F" + deadMarker + "G", "the marker twice"},
		{deadMarker + "F", "no position"},
		{":1:2" + deadMarker + "F", "no file"},
		{"lib/lib.go:a:2" + deadMarker + "F", "the line is not a number"},
		{"lib/lib.go:1:b" + deadMarker + "F", "the column is not a number"},
		{"lib/lib.go:1:2 unreachable func: F", "no colon before the marker"},
		{"lib/lib.go:1:2: unreachable func", "the marker is cut"},
		{"lib/lib.go:1:2: unreachable funcs: F", "an extension of the marker"},
		{"lib/lib.go:1:2: unreachable fun: F", "a prefix of the marker"},
		{"/abs/lib.go:1:2" + deadMarker + "F", "an absolute file"},
		{"../lib.go:1:2" + deadMarker + "F", "a file outside the module"},
		{"..:1:2" + deadMarker + "F", "the parent directory itself"},
	} {
		if got, err := deadKey(c.line, ""); err == nil {
			t.Errorf("deadKey(%q) = %q, no error (%s)", c.line, got, c.why)
		}
	}
	keys, err := deadKeys("b.go:1:2"+deadMarker+"Z\n\na/x.go:5:3"+deadMarker+"A\n", "")
	if err != nil || !reflect.DeepEqual(keys, []string{":Z", "a:A"}) {
		t.Errorf("deadKeys = %q, %v; want [\":Z\" \"a:A\"]", keys, err)
	}
	if _, err := deadKeys("b.go:1:2"+deadMarker+"Z\nnoise\n", ""); err == nil {
		t.Error("deadKeys accepted a line that is not a report")
	}
}

// TestDeadcodePin checks the reader of `go version -m`: the mod line of the
// pinned tool is accepted and every other line, or none, is refused.
func TestDeadcodePin(t *testing.T) {
	const good = "\tmod\tgolang.org/x/tools\tv0.53.0\t" + deadcodeSum
	for _, c := range []struct {
		name string
		outs string
		okay bool
	}{
		{"the pinned tool", "/x/bin/deadcode: go1.27.3\n\tpath\tgolang.org/x/tools/cmd/deadcode\n" + good + "\n", true},
		{"a mod line of five fields", good + "\tdeps\n", true},
		{"spaces before mod", "  mod\tgolang.org/x/tools\tv0.53.0\t" + deadcodeSum + "\n", true},
		{"another hash", "\tmod\tgolang.org/x/tools\tv0.53.0\th1:T3bIVp3zjHG9/aEiFk6BXxFh5/Vcbk7JA5hRq1cG8IU-\n", false},
		{"another version", "\tmod\tgolang.org/x/tools\tv0.54.0\t" + deadcodeSum + "\n", false},
		{"another module", "\tmod\tgolang.org/x/tools/cmd/deadcode\tv0.53.0\t" + deadcodeSum + "\n", false},
		{"no hash", "\tmod\tgolang.org/x/tools\tv0.53.0\n", false},
		{"no mod line", "\tpath\tgolang.org/x/tools/cmd/deadcode\n\tdep\tgolang.org/x/tools\tv0.53.0\t" + deadcodeSum + "\n", false},
		{"an empty output", "", false},
		{"a carriage return at the end", good + "\r\n", false},
		{"spaces instead of tabs", " mod golang.org/x/tools v0.53.0 " + deadcodeSum + "\n", false},
	} {
		fields, err := findModLine(c.outs)
		if err == nil {
			err = pinError(fields, deadcodeSum)
		}
		if (err == nil) != c.okay {
			t.Errorf("%s: err = %v, want okay = %v", c.name, err, c.okay)
		}
	}
	if err := pinError(nil, deadcodeSum); err == nil {
		t.Error("pinError accepted no fields")
	}
	if err := pinError([]string{"mod", deadcodeModule, deadcodeVersion}, deadcodeSum); err == nil {
		t.Error("pinError accepted a mod line without a hash")
	}
}

// TestDeadcodePinRejected starts this test binary again with
// CODECHECK_DEADCODE_PIN_HELPER=1: the helper installs the pinned tool and
// asks for a hash it does not have, and must fail rather than return.
func TestDeadcodePinRejected(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestDeadcodePinHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CODECHECK_DEADCODE_PIN_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "is not the pinned tool") {
		t.Errorf("a binary with another hash was accepted (err = %v):\n%s", err, out)
	}
}

// TestDeadcodePinHelper is the body TestDeadcodePinRejected runs; on its
// own it does nothing.
func TestDeadcodePinHelper(t *testing.T) {
	if os.Getenv("CODECHECK_DEADCODE_PIN_HELPER") != "1" {
		return
	}
	installDeadcode(t, t.TempDir(), "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
}

// TestDeadcodeEnv checks the environment of the install: GOFLAGS without a
// -mod flag, in either form, and GOBIN replaced.
func TestDeadcodeEnv(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
		why  string
	}{
		{"", nil, "no flags"},
		{"-p=2", []string{"-p=2"}, "the CI flags"},
		{"-p=2 -mod=mod -tags=a", []string{"-p=2", "-tags=a"}, "-mod=value"},
		{"-mod vendor -p=2", []string{"-p=2"}, "-mod and its value in two fields"},
		{"-p=2 -mod", []string{"-p=2"}, "a -mod with no value, the last field"},
		{"-mod=", nil, "an empty value"},
		{"-modx=1 -modfile=x.mod -p 2", []string{"-modx=1", "-modfile=x.mod", "-p", "2"}, "a longer name and other flags stay"},
		{"-mo", []string{"-mo"}, "a prefix of the name is another flag"},
		{"-p=2\t-mod=vendor\n-trimpath", []string{"-p=2", "-trimpath"}, "tabs and newlines separate fields"},
	} {
		if got := goFlagsWithoutMod(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("goFlagsWithoutMod(%q) = %q, want %q (%s)", c.in, got, c.want, c.why)
		}
	}
	got := deadEnv([]string{"PATH=/bin", "GOFLAGS=-p=2 -mod=mod", "GOBIN=/old", "HOME=/h", "GOFLAGS=-p=4 -mod=vendor"}, "/tmp/bin")
	want := []string{"PATH=/bin", "HOME=/h", "GOFLAGS=-p=4", "GOBIN=/tmp/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("deadEnv = %q, want %q", got, want)
	}
}

// TestCheckDeadcode checks the ratchet on paper: every failure of either
// layer has one message that says what to do, and an exact match is clean.
func TestCheckDeadcode(t *testing.T) {
	clean := func() (reps []deadReport, rows []reasonLine, base []string, pubs map[string]bool) {
		return []deadReport{{Module: "", D1: []string{"lab/site:Mut", "sim:orphan", "x:gone"}, D0: []string{"lab/site:Mut", "sim:api", "sim:orphan", "x:gone", "x:testOnly"}}},
			[]reasonLine{{Key: "lab/site:Mut", Why: "planted by a script", Line: 1}, {Key: "sim:orphan", Why: "kept for a later release", Line: 2}, {Key: "x:gone", Why: "planted", Line: 3}},
			[]string{"x:testOnly"},
			map[string]bool{"sim": true}
	}
	run := func(name string, reps []deadReport, rows []reasonLine, base []string, pubs map[string]bool, want ...string) {
		t.Helper()
		msgs := checkDeadcode(reps, rows, base, pubs)
		if len(msgs) != len(want) {
			t.Errorf("%s: %d messages, want %d\n got: %q\nwant: %q", name, len(msgs), len(want), msgs, want)
			return
		}
		for i, w := range want {
			if !strings.HasPrefix(msgs[i], w) {
				t.Errorf("%s: msgs[%d] = %q, want prefix %q", name, i, msgs[i], w)
			}
		}
	}

	reps, rows, base, pubs := clean()
	run("exact match", reps, rows, base, pubs)

	reps, rows, base, pubs = clean()
	reps[0].D1 = append(reps[0].D1, "y:orphan")
	reps[0].D0 = append(reps[0].D0, "y:orphan")
	run("a new dead key", reps, rows, base, pubs,
		`dead function y:orphan: no main and no test of its module reaches it; delete it, or add a row with the reason to deadcode_allow.txt: "y:orphan  # why: <reason>"`)

	reps, rows, base, pubs = clean()
	rows[0].Why, rows[2].Why = "", "TODO"
	run("rows without a reason", reps, rows, base, pubs,
		`line 1 of deadcode_allow.txt needs a reason: "lab/site:Mut  # why: <why it is kept>"`,
		`line 3 of deadcode_allow.txt needs a reason: "x:gone  # why: <why it is kept>"`)

	reps, rows, base, pubs = clean()
	rows = append(rows, reasonLine{Key: "z:old", Why: "was planted", Line: 4})
	run("a stale allow row", reps, rows, base, pubs,
		"allow row no longer dead; delete line 4 from deadcode_allow.txt: z:old")

	reps, rows, base, pubs = clean()
	rows = []reasonLine{{Key: "sim:orphan", Why: "first", Line: 1}, {Key: "lab/site:Mut", Why: "planted", Line: 2}, {Key: "sim:orphan", Why: "second", Line: 3}, {Key: "x:gone", Why: "planted", Line: 4}}
	run("a duplicate allow row", reps, rows, base, pubs,
		"duplicate line 3 in deadcode_allow.txt: sim:orphan")

	reps, rows, base, pubs = clean()
	reps[0].D0 = append(reps[0].D0, "y:testOnly")
	run("a new no-main key", reps, rows, base, pubs,
		"test-only function y:testOnly: reachable from no main of its module; move it into a _test.go file, or delete it with its test (B3)")

	reps, rows, base, pubs = clean()
	base = append(base, "z:old")
	run("a stale baseline key", reps, rows, base, pubs,
		"baseline key no longer occurs; delete this line from deadcode_nomain_baseline.txt: z:old")

	reps, rows, base, pubs = clean()
	base = append(base, "x:testOnly")
	run("a duplicate baseline key", reps, rows, base, pubs,
		"duplicate line in deadcode_nomain_baseline.txt: x:testOnly")

	reps, rows, base, pubs = clean()
	reps[0].D1 = append(reps[0].D1, "x:testOnly")
	run("a baseline key that became dead", reps, rows, base, pubs,
		"dead function x:testOnly: no main and no test of its module reaches it",
		"baseline key x:testOnly of deadcode_nomain_baseline.txt is dead now: delete the function and the key")

	reps, rows, base, pubs = clean()
	reps[0].D0 = append(reps[0].D0, "si:short", "sim/sub:deep", "sim:api2", "simx:wide")
	base = append(base, "si:short", "sim/sub:deep", "simx:wide")
	run("a public package by its exact directory: the keys around it count", reps, rows, base, pubs)
	run("no public packages: every key counts", reps, rows, base, map[string]bool{},
		"test-only function sim:api: reachable from no main of its module",
		"test-only function sim:api2: reachable from no main of its module")
	base = append(base, "sim:api", "sim:api2")
	run("public keys in the baseline are stale rows", reps, rows, base, pubs,
		"baseline key no longer occurs; delete this line from deadcode_nomain_baseline.txt: sim:api",
		"baseline key no longer occurs; delete this line from deadcode_nomain_baseline.txt: sim:api2")

	reps, rows, base, pubs = clean()
	run("a dead function of a public package is still dead", reps, []reasonLine{rows[0], rows[2]}, base, pubs,
		`dead function sim:orphan: no main and no test of its module reaches it; delete it, or add a row with the reason to deadcode_allow.txt: "sim:orphan  # why: <reason>"`)

	_, rows, base, pubs = clean()
	run("nothing found and no rows", nil, nil, nil, nil)
	run("nothing found, rows left", nil, rows, base, pubs,
		"allow row no longer dead; delete line 1 from deadcode_allow.txt: lab/site:Mut",
		"allow row no longer dead; delete line 2 from deadcode_allow.txt: sim:orphan",
		"allow row no longer dead; delete line 3 from deadcode_allow.txt: x:gone",
		"baseline key no longer occurs; delete this line from deadcode_nomain_baseline.txt: x:testOnly")

	run("keys keep their module's directory", []deadReport{{Module: "adapters/nats", D0: []string{"adapters/nats/leader:Of"}}},
		nil, []string{"adapters/nats/leader:Of"}, nil)
}
