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
// The tool is built, not installed: `go build` in a scratch module that
// requires the pinned version. The first build runs with GOPROXY=off and
// needs only the module cache; only when that fails does a second build run
// with the caller's GOPROXY. A box with a warm cache needs no network.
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
	// deadcodeSum is the hash `go version -m` prints on the binary's mod
	// line, the pin of the built tool.
	deadcodeSum = "h1:T3bIVp3zjHG9/aEiFk6BXxFh5/Vcbk7JA5hRq1cG8IU="
	// deadcodePath is the tool's package path, and what the binary's path
	// line must say. It is built in a scratch module for each test run;
	// nothing is added to a go.mod of the tree.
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

// goFlagsWithoutMod splits GOFLAGS into its fields and drops every -mod and
// -modfile flag, in either form: the build sets its own.
func goFlagsWithoutMod(goflags string) []string {
	var out []string
	fields := strings.Fields(goflags)
	for i := 0; i < len(fields); i++ {
		switch {
		case fields[i] == "-mod", fields[i] == "-modfile":
			i++ // its value is the next field
		case strings.HasPrefix(fields[i], "-mod="), strings.HasPrefix(fields[i], "-modfile="):
		default:
			out = append(out, fields[i])
		}
	}
	return out
}

// lastVar returns the value of the last entry of env named name, the one
// the go command uses, or "" when env has none.
func lastVar(env []string, name string) string {
	v := ""
	for _, kv := range env {
		if k, value, _ := strings.Cut(kv, "="); k == name {
			v = value
		}
	}
	return v
}

// buildEnv returns env made ready for the build: GOFLAGS is the last GOFLAGS
// of env without any -mod or -modfile flag and with -mod=mod, so the go
// command may write the scratch module's go.sum; GOBIN is dropped (the build's
// -o names the binary); GOWORK is dropped and GOWORK=off appended, so the
// scratch module is built outside any workspace of the caller; GOPROXY is
// goproxy, one entry at the end, none when goproxy is "" (the go command's
// default). Every other variable is kept, in order.
func buildEnv(env []string, goproxy string) []string {
	out := make([]string, 0, len(env)+3)
	for _, kv := range env {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case "GOFLAGS", "GOBIN", "GOWORK", "GOPROXY":
		default:
			out = append(out, kv)
		}
	}
	out = append(out, "GOFLAGS="+strings.Join(append(goFlagsWithoutMod(lastVar(env, "GOFLAGS")), "-mod=mod"), " "))
	out = append(out, "GOWORK=off")
	if goproxy != "" {
		out = append(out, "GOPROXY="+goproxy)
	}
	return out
}

// offlineEnv returns env for the build from the module cache alone: GOPROXY=off,
// so the go command fails unless the cache holds the tool and its modules.
func offlineEnv(env []string) []string {
	return buildEnv(env, "off")
}

// networkEnv returns env for the build that may reach a module proxy: the
// caller's GOPROXY, and none when the caller set none.
func networkEnv(env []string) []string {
	return buildEnv(env, lastVar(env, "GOPROXY"))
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

// versionLine returns the tab-separated fields of the first line of out, the
// output of `go version -m`, whose first field is key, and the line after it
// ("" when it is the last). found is false when out has no such line.
func versionLine(out, key string) (fields []string, next string, found bool) {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if fields = strings.Split(strings.TrimLeft(l, " \t"), "\t"); fields[0] == key {
			if i+1 < len(lines) {
				next = lines[i+1]
			}
			return fields, next, true
		}
	}
	return nil, "", false
}

// versionPinError returns nil when out, the output of `go version -m` on a
// built tool, shows the pinned tool and nothing in its place: the path line
// is deadcodePath alone, the mod line is deadcodeModule at deadcodeVersion
// with the hash sum (findModLine, pinError), and no replacement line (`=>`)
// follows the mod line.
func versionPinError(out, sum string) error {
	path, _, found := versionLine(out, "path")
	if !found {
		return fmt.Errorf("the installed binary is not the pinned tool: no path line in the output of go version -m:\n%s", out)
	}
	if len(path) != 2 || path[1] != deadcodePath {
		return fmt.Errorf("the installed binary is not the pinned tool: its path line is %q, want %q", strings.Join(path, " "), deadcodePath)
	}
	fields, err := findModLine(out)
	if err != nil {
		return err
	}
	if err := pinError(fields, sum); err != nil {
		return err
	}
	if _, next, _ := versionLine(out, "mod"); strings.HasPrefix(strings.TrimLeft(next, " \t"), "=>") {
		return fmt.Errorf("the installed binary is not the pinned tool: its mod line is replaced: %q", next)
	}
	return nil
}

// cmdRunner runs name with args in dir under env and returns what the command
// printed on stdout and stderr with its error (nil: it exited 0). It is the
// seam of the build and of the pin check: production runs the commands
// (execRunner), a test answers from a script.
type cmdRunner func(dir string, env []string, name string, args ...string) (string, error)

// execRunner is cmdRunner over os/exec: the command runs once, in dir under
// env, and its combined output comes back.
func execRunner(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// deadcodeGoMod is the go.mod of the scratch module the tool is built in: it
// requires the pinned version and nothing else. With -mod=mod the go command
// raises the go line and writes the go.sum itself.
const deadcodeGoMod = "module example.invalid/dctool\n\ngo 1.21\n\nrequire " + deadcodeModule + " " + deadcodeVersion + "\n"

// buildDeadcode builds the pinned tool with run in dir, a scratch directory,
// and returns the binary. The first build runs with GOPROXY=off and needs
// nothing but the module cache; only when it fails does a second build run
// with the caller's GOPROXY. env is the caller's environment; each build gets
// its own made from it (offlineEnv, networkEnv). When both fail so does
// buildDeadcode, with each attempt's error and output.
func buildDeadcode(run cmdRunner, dir string, env []string) (string, error) {
	gomod := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(gomod, []byte(deadcodeGoMod), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", gomod, err)
	}
	bin := filepath.Join(dir, "deadcode")
	offlineOut, offlineErr := run(dir, offlineEnv(env), "go", "build", "-o", bin, deadcodePath)
	if offlineErr == nil {
		return bin, nil
	}
	netOut, netErr := run(dir, networkEnv(env), "go", "build", "-o", bin, deadcodePath)
	if netErr == nil {
		return bin, nil
	}
	return "", errors.Join(
		fmt.Errorf("go build %s with GOPROXY=off (the module cache): %w\n%s", deadcodePath, offlineErr, offlineOut),
		fmt.Errorf("go build %s with the caller's GOPROXY: %w\n%s", deadcodePath, netErr, netOut))
}

// installDeadcode builds the pinned tool with run in a scratch directory and
// fails the test unless `go version -m` gives the binary the lines that sum
// pins (versionPinError). It returns the binary.
func installDeadcode(t testing.TB, run cmdRunner, sum string) string {
	t.Helper()
	env := os.Environ()
	bin, err := buildDeadcode(run, t.TempDir(), env)
	if err != nil {
		t.Fatalf("building the pinned tool: %v", err)
	}
	out, err := run(filepath.Dir(bin), env, "go", "version", "-m", bin)
	if err != nil {
		t.Fatalf("go version -m %s: %v\n%s", bin, err, out)
	}
	if err := versionPinError(out, sum); err != nil {
		t.Fatal(err)
	}
	return bin
}

// deadcodeTool builds the pinned tool in a scratch directory and returns the
// binary.
func deadcodeTool(t testing.TB) string {
	t.Helper()
	return installDeadcode(t, execRunner, deadcodeSum)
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

// TestDeadcodePinLines checks versionPinError, the reader of the whole output
// of `go version -m` on a built tool, on top of the mod line TestDeadcodePin
// covers: the path line must be the tool's alone, and no replacement may
// follow the mod line.
func TestDeadcodePinLines(t *testing.T) {
	const (
		path  = "\tpath\tgolang.org/x/tools/cmd/deadcode\n"
		good  = "\tmod\tgolang.org/x/tools\tv0.53.0\t" + deadcodeSum + "\n"
		other = "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
		notP  = "is not the pinned tool"
	)
	for _, c := range []struct {
		name string
		out  string
		sum  string
		okay bool
		// text is a fragment the error must hold; "" asks for none.
		text string
	}{
		{"the pinned tool", "/x/bin/deadcode: go1.27.3\n" + path + good + "\tdeps\n", deadcodeSum, true, ""},
		{"the path line after the mod line", good + path, deadcodeSum, true, ""},
		{"a replacement after another line", path + "\tdep\tgolang.org/x/mod\tv0.43.0\th1:x=\n\t=>\t./mod\t(devel)\n" + good, deadcodeSum, true, ""},
		{"no path line", good, deadcodeSum, false, notP},
		{"an empty output", "", deadcodeSum, false, notP},
		{"another path", "\tpath\tgolang.org/x/tools/cmd/gopls\n" + good, deadcodeSum, false, notP},
		{"a path that extends the tool's", "\tpath\tgolang.org/x/tools/cmd/deadcode/testdata\n" + good, deadcodeSum, false, notP},
		{"a path of three fields", "\tpath\tgolang.org/x/tools/cmd/deadcode\textra\n" + good, deadcodeSum, false, notP},
		{"another version", path + "\tmod\tgolang.org/x/tools\tv0.54.0\t" + deadcodeSum + "\n", deadcodeSum, false, notP},
		{"another hash", path + "\tmod\tgolang.org/x/tools\tv0.53.0\t" + other + "\n", deadcodeSum, false, notP},
		{"another sum asked for", path + good, other, false, notP},
		{"a replacement after the mod line", path + good + "\t=>\t./rep\t(devel)\n", deadcodeSum, false, notP},
		{"no mod line", path + "\tdeps\n", deadcodeSum, false, ""},
	} {
		err := versionPinError(c.out, c.sum)
		if (err == nil) != c.okay {
			t.Errorf("%s: err = %v, want okay = %v", c.name, err, c.okay)
			continue
		}
		if c.text != "" && !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: err = %q, want it to hold %q", c.name, err, c.text)
		}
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
	installDeadcode(t, execRunner, "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
}

// TestDeadcodeEnv checks the environments of the build: GOFLAGS without a
// -mod or -modfile flag, in either form, and with -mod=mod; GOPROXY=off alone
// for the offline build and the caller's last GOPROXY for the other; GOBIN
// and GOWORK dropped, one GOWORK=off appended; every other variable kept in
// order.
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
		{"-modx=1 -modfile=x.mod -p 2", []string{"-modx=1", "-p", "2"}, "a longer name and other flags stay, -modfile is dropped"},
		{"-modfile=/x/go.mod -v", []string{"-v"}, "-modfile=value is dropped, other flags stay"},
		{"-modfile /x/go.mod -v", []string{"-v"}, "-modfile and its value in two fields are dropped"},
		{"-modcacherw -mod=vendor", []string{"-modcacherw"}, "-modcacherw is not a -mod flag"},
		{"-modfile", nil, "a -modfile with no value, the last field"},
		{"-mo", []string{"-mo"}, "a prefix of the name is another flag"},
		{"-p=2\t-mod=vendor\n-trimpath", []string{"-p=2", "-trimpath"}, "tabs and newlines separate fields"},
	} {
		if got := goFlagsWithoutMod(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("goFlagsWithoutMod(%q) = %q, want %q (%s)", c.in, got, c.want, c.why)
		}
	}
	const proxy, other = "GOPROXY=https://proxy.example.invalid", "GOPROXY=https://other.example.invalid"
	for _, c := range []struct {
		name string
		in   []string
		off  []string
		net  []string
		why  string
	}{
		{"the CI flags and a proxy",
			[]string{"PATH=/bin", "GOFLAGS=-p=2 -mod=vendor", proxy, "HOME=/h"},
			[]string{"PATH=/bin", "HOME=/h", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"PATH=/bin", "HOME=/h", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off", proxy},
			"-mod=vendor is dropped and -mod=mod added"},
		{"-mod and its value in two fields",
			[]string{"GOFLAGS=-mod mod -p=2", proxy},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off", proxy},
			"the two-field form is dropped in both"},
		{"two GOFLAGS, the last wins",
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOFLAGS=-trimpath", proxy},
			[]string{"GOFLAGS=-trimpath -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"GOFLAGS=-trimpath -mod=mod", "GOWORK=off", proxy},
			"as for the go command"},
		{"GOPROXY given twice",
			[]string{other, "GOFLAGS=-p=2", proxy},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off", proxy},
			"one entry, the last one for the network build"},
		{"GOPROXY absent",
			[]string{"PATH=/bin", "GOFLAGS=-p=2"},
			[]string{"PATH=/bin", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"PATH=/bin", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off"},
			"off is added; the network build gets none (the go command's default)"},
		{"GOBIN is dropped, the other variables keep their order",
			[]string{"Z=1", "GOBIN=/old", "A=2", proxy, "GOFLAGS=-p=2 -mod=vendor", "GOBIN=/newer"},
			[]string{"Z=1", "A=2", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"Z=1", "A=2", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off", proxy},
			"the build's -o names the binary"},
		{"no flags, no proxy, nothing else",
			nil,
			[]string{"GOFLAGS=-mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"GOFLAGS=-mod=mod", "GOWORK=off"},
			"the empty environment"},
		{"GOWORK is dropped, one off entry",
			[]string{"GOWORK=/w/go.work", "GOFLAGS=-p=2"},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off"},
			"the scratch module is built outside any workspace"},
		{"GOWORK absent",
			[]string{"PATH=/bin", "GOFLAGS=-p=2"},
			[]string{"PATH=/bin", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"PATH=/bin", "GOFLAGS=-p=2 -mod=mod", "GOWORK=off"},
			"off is added even when the caller has none"},
		{"GOWORK given twice",
			[]string{"GOWORK=/a/go.work", "GOWORK=/b/go.work", "GOFLAGS=-p=2"},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off", "GOPROXY=off"},
			[]string{"GOFLAGS=-p=2 -mod=mod", "GOWORK=off"},
			"one entry, off, whatever the caller had"},
	} {
		if got := offlineEnv(c.in); !reflect.DeepEqual(got, c.off) {
			t.Errorf("%s: offlineEnv = %q, want %q", c.name, got, c.off)
		}
		if got := networkEnv(c.in); !reflect.DeepEqual(got, c.net) {
			t.Errorf("%s: networkEnv = %q, want %q (%s)", c.name, got, c.net, c.why)
		}
	}
}

// runStep is one scripted answer of runScript.
type runStep struct {
	// Out is what the command printed.
	Out string
	// Err is the command's error; nil is success.
	Err error
}

// runScript is a cmdRunner that answers each call with its next step and
// records the call: a call past the last step fails the test at once, so a
// build that asks for more than the script says cannot pass.
type runScript struct {
	// t fails the test on a call past steps.
	t testing.TB
	// steps are the answers, one per call, in order.
	steps []runStep
	// dirs holds the working directory of every call so far, in order.
	dirs []string
	// envs holds the environment of every call so far, in order.
	envs [][]string
	// args holds the command and its arguments of every call so far, in order.
	args [][]string
}

// run is cmdRunner: it answers with the next step and records the call.
func (s *runScript) run(dir string, env []string, name string, args ...string) (string, error) {
	s.t.Helper()
	s.dirs = append(s.dirs, dir)
	s.envs = append(s.envs, env)
	s.args = append(s.args, append([]string{name}, args...))
	if len(s.dirs) > len(s.steps) {
		s.t.Fatalf("call %d (%s %s) has no step: the build ran once more than scripted", len(s.dirs), name, strings.Join(args, " "))
	}
	st := s.steps[len(s.dirs)-1]
	return st.Out, st.Err
}

// buildArgs are the command buildDeadcode runs: go build -o <dir>/deadcode
// <deadcodePath>, as one script's args row shows it.
func buildArgs(dir string) []string {
	return []string{"go", "build", "-o", filepath.Join(dir, "deadcode"), deadcodePath}
}

// checkBuildCall fails the test unless call i of s (from 0) was the build of
// the tool, with its go.mod written in its directory, and returns the
// environment it ran under.
func checkBuildCall(t testing.TB, s *runScript, i int) []string {
	t.Helper()
	if i >= len(s.dirs) {
		t.Fatalf("call %d was never made (%d calls)", i, len(s.dirs))
	}
	if want := buildArgs(s.dirs[i]); !reflect.DeepEqual(s.args[i], want) {
		t.Errorf("call %d: args = %q, want %q", i, s.args[i], want)
	}
	gomod, err := os.ReadFile(filepath.Join(s.dirs[i], "go.mod"))
	if err != nil {
		t.Fatalf("call %d: the scratch module's go.mod: %v", i, err)
	}
	if string(gomod) != deadcodeGoMod {
		t.Errorf("call %d: go.mod = %q, want %q", i, gomod, deadcodeGoMod)
	}
	return s.envs[i]
}

// hasVar reports whether env holds the entry kv.
func hasVar(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

// TestDeadcodeBuild checks buildDeadcode against a script, with no go and no
// network: one offline build when it works, the network build only after an
// offline failure, and both attempts' output in the error when both fail.
func TestDeadcodeBuild(t *testing.T) {
	const proxy = "GOPROXY=https://proxy.example.invalid"
	env := []string{"PATH=/bin", "GOFLAGS=-p=2 -mod=vendor", proxy}

	t.Run("offline", func(t *testing.T) {
		s := &runScript{t: t, steps: []runStep{{}}}
		bin, err := buildDeadcode(s.run, t.TempDir(), env)
		if len(s.dirs) != 1 {
			t.Fatalf("the runner was called %d times, want once (offline success): %q", len(s.dirs), s.args)
		}
		if err != nil || bin != filepath.Join(s.dirs[0], "deadcode") {
			t.Fatalf("buildDeadcode = %q, %v; want the binary and no error", bin, err)
		}
		if got := checkBuildCall(t, s, 0); !hasVar(got, "GOPROXY=off") || !hasVar(got, "GOFLAGS=-p=2 -mod=mod") || hasVar(got, proxy) {
			t.Errorf("the offline build ran with %q; want GOPROXY=off, GOFLAGS=-p=2 -mod=mod and no other GOPROXY", got)
		}
	})

	t.Run("fallback", func(t *testing.T) {
		offlineErr := errors.New("exit status 1")
		s := &runScript{t: t, steps: []runStep{{Out: "go: module lookup disabled by GOPROXY=off", Err: offlineErr}, {}}}
		bin, err := buildDeadcode(s.run, t.TempDir(), env)
		if len(s.dirs) != 2 {
			t.Fatalf("the runner was called %d times, want twice (offline failure, then the network): %q", len(s.dirs), s.args)
		}
		if err != nil || bin != filepath.Join(s.dirs[0], "deadcode") {
			t.Fatalf("buildDeadcode = %q, %v; want the binary and no error", bin, err)
		}
		checkBuildCall(t, s, 0)
		if got := checkBuildCall(t, s, 1); !hasVar(got, proxy) || hasVar(got, "GOPROXY=off") || !hasVar(got, "GOFLAGS=-p=2 -mod=mod") {
			t.Errorf("the second build ran with %q; want the caller's %s, no GOPROXY=off, GOFLAGS=-p=2 -mod=mod", got, proxy)
		}
		if s.dirs[0] != s.dirs[1] {
			t.Errorf("the two builds ran in different directories %q and %q", s.dirs[0], s.dirs[1])
		}
	})

	t.Run("both fail", func(t *testing.T) {
		offlineErr, netErr := errors.New("exit status 1"), errors.New("exit status 2")
		const offlineOut, netOut = "go: module lookup disabled by GOPROXY=off", "go: dial tcp: lookup proxy.example.invalid: no such host"
		s := &runScript{t: t, steps: []runStep{{Out: offlineOut, Err: offlineErr}, {Out: netOut, Err: netErr}}}
		bin, err := buildDeadcode(s.run, t.TempDir(), env)
		if err == nil || bin != "" {
			t.Fatalf("buildDeadcode = %q, %v; want no binary and an error", bin, err)
		}
		if len(s.dirs) != 2 {
			t.Fatalf("the runner was called %d times, want twice", len(s.dirs))
		}
		for _, want := range []struct{ name, line string }{
			{"offline", "go build " + deadcodePath + " with GOPROXY=off (the module cache): " + offlineErr.Error() + "\n" + offlineOut},
			{"network", "go build " + deadcodePath + " with the caller's GOPROXY: " + netErr.Error() + "\n" + netOut},
		} {
			if !strings.Contains(err.Error(), want.line) {
				t.Errorf("the error lacks the %s attempt's label, error and output; want %q in:\n%s", want.name, want.line, err)
			}
		}
		if !errors.Is(err, offlineErr) || !errors.Is(err, netErr) {
			t.Errorf("the error does not wrap both attempts' errors (%%w):\n%s", err)
		}
	})
}

// TestDeadcodeBuildOffline proves a warm module cache needs no network: the
// first build, with the real runner, warms the cache of a cold box; the
// second runs through a runner that fails the test on a second build attempt,
// and still succeeds and passes the pin.
func TestDeadcodeBuildOffline(t *testing.T) {
	installDeadcode(t, execRunner, deadcodeSum)
	builds := 0
	guarded := func(dir string, env []string, name string, args ...string) (string, error) {
		t.Helper()
		if name == "go" && len(args) > 0 && args[0] == "build" {
			builds++
			if builds > 1 {
				t.Fatalf("the second build needed attempt %d (a network fallback), with env %q", builds, env)
			}
			if !hasVar(env, "GOPROXY=off") {
				t.Fatalf("the first attempt of the second build ran with %q; want GOPROXY=off", env)
			}
		}
		return execRunner(dir, env, name, args...)
	}
	installDeadcode(t, guarded, deadcodeSum)
	if builds != 1 {
		t.Errorf("the second build made %d builds, want 1", builds)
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
