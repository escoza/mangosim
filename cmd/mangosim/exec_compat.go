package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goflags"
)

// execStaleWarning is what mangosim exec prints on stderr (and the report
// says) when the mangosim env whose GOFLAGS built the test binary was
// evaluated before an edit of its base modfile (or .sum): the binary was
// built with the old module graph.
const execStaleWarning = `mangosim exec: warning: mangosim env is stale (%s changed since eval); rerun eval "$(mangosim env)"`

// execEnvModuleMsg is the refusal (exit 2) of a test binary whose package is
// under another go.mod than the one this shell's mangosim env made its
// -modfile for: the go.mod of the env, the one found for the package (or the
// directory, with no go.mod above it), and the fix. See execEnvModule.
const execEnvModuleMsg = `the mangosim env of this shell is for %s, not for %s: rerun eval "$(mangosim env)"`

// execEnvNoModuleMsg is the refusal (exit 2) of a test binary run with
// GOFLAGS that carry a file mangosim env made (the -modfile, or, as
// "-overlay=<file>", the -overlay of an env that wrote no modfile: a vendor
// tree, or the module under test alone; a compat directory's, with its
// source.json) when envGomodVar is unset or empty: the env was evaluated by
// a mangosim older than the variable, or GOFLAGS were copied without it, so
// the module the overlay is for is not known, and in another checkout of the
// same module go test would miss every overlay key and build without it. It
// names the file.
const execEnvNoModuleMsg = `the GOFLAGS of this shell carry the %s of a mangosim env, but not the module it is for (` + envGomodVar + ` is unset or empty): rerun eval "$(mangosim env)"`

// execMainOverlayElsewhereMsg is what mangosim exec prints on stderr when the
// shell's mangosim env overlaid the module under test but this test binary
// was not built with that overlay: the env's overlay names the module's files
// under another spelling of its directory than the one go test built from
// (the module reached through a symlink at the eval, then cd "$(pwd -P)"), or
// the binary's compat copies are another env's. The report then names no main
// module overlay: -overlay leaves nothing in the build info, and a claim of
// one that was not applied would be false. %s says which.
const execMainOverlayElsewhereMsg = `mangosim exec: warning: the mangosim env of this shell overlays the module under test, but this test binary was not built with it (%s); rerun eval "$(mangosim env)" here if the overlay is wanted` // execCompatInfo is the module compat overlay of the test binary's build.
type execCompatInfo struct {
	// applied is the comma-separated path@version of the patched modules,
	// "none", or "unknown" (the binary's build info cannot be read, or it
	// was built from a vendor tree, whose overlay leaves no trace there).
	applied string
	stale   bool   // the base modfile, its .sum, a replaced directory's go.mod or go.sum, or (the module under test overlaid) one of its pinned files changed since mangosim env
	changed string // what changed, for the warning ("go.mod", "go.mod and go.sum", "../lib/go.mod", "bolt_unix.go")
	// mainOverlay is the overlay the shell's mangosim env applied to the
	// module under test, when the binary's main module is that module (the
	// env's source.json says so: -overlay leaves nothing in the build info)
	// and the env's overlay names the module's files as this package's go
	// test spelled them. nil = none, not claimed for this binary
	// (mainOverlayWhy), or the shell has no mangosim env of ours.
	mainOverlay *compat.MainOverlay
	// mainOverlayWhy says why the main module overlay of the shell's env is
	// not claimed for this binary, when that env has one and the binary's
	// module is the one it names; "" = nothing to say.
	mainOverlayWhy string
}

// The go command wraps the module part of a binary's build info (what
// runtime/debug.ReadBuildInfo parses) in these 16-byte sentinels
// (cmd/go/internal/modload infoStart, infoEnd). debug/buildinfo cannot read
// a wasm file, and the wasm linker drops the zero padding of the
// buildinfo header (cmd/link/internal/wasm writeDataSec omits runs of 8 or
// more zero bytes, leaving gaps between data segments), so mangosim finds the
// text by its sentinels: they have at most one zero byte (modInfoEnd's
// ninth), so the linker keeps each one whole.
var (
	modInfoStart = []byte("\x30\x77\xaf\x0c\x92\x74\x08\x02\x41\xe1\xc1\x07\xe6\xd6\x18\xe6")
	modInfoEnd   = []byte("\xf9\x32\x43\x31\x86\x18\x20\x72\x00\x82\x42\x10\x41\x16\xd8\xf2")
)

// wasmBuildInfo is the build info the go command recorded in wasm.
func wasmBuildInfo(wasm []byte) (*debug.BuildInfo, bool) {
	for rest := wasm; ; {
		i := bytes.Index(rest, modInfoStart)
		if i < 0 {
			return nil, false
		}
		rest = rest[i+len(modInfoStart):]
		j := bytes.Index(rest, modInfoEnd)
		if j < 0 {
			return nil, false
		}
		bi, err := debug.ParseBuildInfo(string(rest[:j]))
		if err == nil && bi.Path != "" {
			return bi, true
		}
	}
}

// errMarks says whether a guest's testing package marks a t.Error or t.Fatal
// line with ^O under -test.v=test2json (scanVerdict). It is a named type so a
// classify caller passes guestErrMarks (or a test's withErrMarks), and a
// missing argument does not compile.
type errMarks bool

// errMarksFunc is a function only testing packages that write ^O have: Go
// 1.27.0 added testing's escapeMarkers with markErrBegin (go1.26.11's testing
// has neither). cmd/go leaves the Go version out of the build info a wasm
// carries (wasmBuildInfo's GoVersion is ""), so the function table is the
// guest's toolchain signal.
const errMarksFunc = "testing.escapeMarkers"

// guestErrMarks is errMarks of the test binary wasm: its Go function table
// (host.FuncTableNames) names errMarksFunc. No table, a read error or no
// match is false: classify then reads any test log line before the memory
// cap as a failure, which fails closed.
func guestErrMarks(wasm []byte) errMarks {
	names, err := host.FuncTableNames(wasm)
	if err != nil {
		return false
	}
	for _, n := range names {
		if n == errMarksFunc {
			return true
		}
	}
	return false
}

// compatReplace is where a test binary's build found the modules compat
// patched: the copies of a mangosim env compat directory (dir, as the build
// info names it: "./.mangosim/compat-<key>" relative to the module root, or
// an absolute <cache>/mangosim/compat-<hash>-cache), or "" for the virtual
// directories of a mangosim build guest (compat.VirtualRoot).
type compatReplace struct {
	applied []string        // path@version, sorted
	dirs    map[string]bool // replace dirs seen (see type doc); nil = none
}

// binaryCompat reads compatReplace from the build info's replace
// directives: a module m@v replaced by <dir>/mod/m@v' with <dir> a
// compat-* directory or VirtualRoot is one compat patched (v' is the
// version compat's entry was for, which source.json records). Other
// replacements (the module's own) are not compat's.
func binaryCompat(bi *debug.BuildInfo) compatReplace {
	r := compatReplace{dirs: map[string]bool{}}
	for _, d := range bi.Deps {
		// a directory replacement: the go command records its version as
		// "(devel)"
		if d.Replace == nil || (d.Replace.Version != "" && d.Replace.Version != "(devel)") {
			continue
		}
		p := filepath.ToSlash(d.Replace.Path)
		i := strings.LastIndex(p, "/mod/"+d.Path+"@")
		if i < 0 {
			continue
		}
		dir, ver := p[:i], p[i+len("/mod/"+d.Path+"@"):]
		if ver == "" || strings.Contains(ver, "/") {
			continue
		}
		switch {
		case dir == compat.VirtualRoot:
			dir = ""
		case strings.HasPrefix(path.Base(dir), "compat-"):
		default:
			continue
		}
		r.dirs[dir] = true
		r.applied = append(r.applied, d.Path+"@"+ver)
	}
	sort.Strings(r.applied)
	return r
}

// shellCompat is the source.json of the mangosim env whose GOFLAGS mangosim exec
// runs with (getenv) and the directory it is in, or ok false: mangosim env's
// -modfile (or, for a vendor tree, its -overlay) is in its compat
// directory, next to the source.json that records what the directory was
// made from (compatSource). A -modfile or -overlay of the caller's own, or
// none, has no source.json.
func shellCompat(getenv func(string) string) (src compatSource, dir string, ok bool) {
	g := getenv("GOFLAGS")
	f, _ := goflags.Value(g, "modfile")
	if f == "" {
		f, _ = goflags.Value(g, "overlay")
	}
	if f == "" || !filepath.IsAbs(f) {
		return src, "", false
	}
	dir = filepath.Dir(f)
	b, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil {
		return src, "", false
	}
	if json.Unmarshal(b, &src) != nil || src.Key == "" || src.Modfile == "" || !strings.HasPrefix(src.Overlay, dir+string(filepath.Separator)) {
		return src, "", false
	}
	return src, dir, true
}

// noMangosimEnv says whether the shell (getenv) shows no mangosim env at all:
// neither of the variables an eval exports (envGoflagsVar, always non-empty:
// envGoflags adds at least -trimpath, and envGomodVar exactly with its
// -modfile) nor a -modfile or -overlay of one in GOFLAGS (shellCompatFile).
// execEnvModule's nothing-to-check case (which does not read envGoflagsVar)
// narrowed by it: a bare shell, not an eval that applied no overlay. GOFLAGS
// copied from an eval without its MANGOSIM_ENV_* variables show the same;
// what the binary was built with is then unknown, as the docs' GOFLAGS row
// says.
func noMangosimEnv(getenv func(string) string) bool {
	return getenv(envGoflagsVar) == "" && getenv(envGomodVar) == "" && shellCompatFile(getenv) == ""
}

// execEnvModule: nil, or the refusal of a test binary whose package is under
// another go.mod than the one this shell's mangosim env made its -modfile for.
//
// The env names that go.mod in envGomodVar, which it exports exactly with
// compat's -modfile. Unset or empty, the binary is refused all the same when
// GOFLAGS carry a -modfile that mangosim env made (shellModfile): such a
// shell is an older mangosim's eval, or GOFLAGS copied without the variable,
// and the -modfile's module cannot be read back from it. With a -modfile or
// -overlay of the caller's own, or none, nothing is checked. The module of the package is
// the nearest go.mod above the working directory (modRoot, execPackage); its
// go.mod and the env's must both exist and be the same file, compared as
// files (os.SameFile), so a shell that reaches its module through a symlink
// is not refused. The check is skipped only when the binary's build info says
// its package is outside the build's main module (envModuleApplies). dir, the
// working directory, is named when no go.mod is above it.
func execEnvModule(getenv func(string) string, dir, modRoot string, wasm []byte) error {
	envMod, ours := getenv(envGomodVar), ""
	if envMod == "" {
		if ours = shellCompatFile(getenv); ours == "" {
			return nil
		}
	}
	if bi, ok := wasmBuildInfo(wasm); !envModuleApplies(bi, ok) {
		return nil
	}
	if envMod == "" {
		return fmt.Errorf(execEnvNoModuleMsg, ours)
	}
	found := filepath.Join(modRoot, "go.mod")
	a, errEnv := os.Stat(envMod)
	b, errFound := os.Stat(found)
	if errEnv == nil && errFound == nil && os.SameFile(a, b) {
		return nil
	}
	if errFound != nil {
		found = dir + " (no go.mod above it)"
	}
	return fmt.Errorf(execEnvModuleMsg, envMod, found)
}

// shellCompatFile is the file of GOFLAGS (getenv) that mangosim env made: the
// -modfile of a compat directory whose source.json records a -modfile, or
// else its -overlay (shellCompat reads both); "", as "-overlay=<file>" or
// "-modfile=<file>", whichever is there, or "" for a file of the caller's
// own, or none.
func shellCompatFile(getenv func(string) string) string {
	src, _, ok := shellCompat(getenv)
	if !ok {
		return ""
	}
	g := getenv("GOFLAGS")
	if f, _ := goflags.Value(g, "modfile"); f != "" && src.MangosimMod != "" {
		return "-modfile=" + f
	}
	if f, _ := goflags.Value(g, "overlay"); f != "" {
		return "-overlay=" + f
	}
	return ""
}

// envModuleApplies: whether the module check applies to a test binary with
// this build info. Not for a package outside the build's main module.
func envModuleApplies(bi *debug.BuildInfo, ok bool) bool {
	return !ok || !(bi.Main.Path == "" || bi.Main.Replace != nil || bi.Main.Sum != "")
}

// execCompat is the compat overlay of the test binary wasm, from its own
// build info (binaryCompat), so it is right whatever shell runs mangosim exec
// (go test runs its -exec program with its own environment, but a binary
// built earlier, or in another module's shell, is not that environment's).
//
// The staleness check needs the base modfile, which only the shell's mangosim
// env knows (its source.json, shellCompat): it is made only when the
// binary's copies are that env's, the same compat-<key> directory (or, in the
// cache fallback, the same absolute directory) and modules the env
// patched (subsetOf: the env patches the whole graph, the binary records
// only what it links); otherwise it is skipped rather than guessed. The
// overlay is stale when the bytes of the base modfile, its .sum, or the
// go.mod or go.sum of a directory its replace directives name
// (compatSource.Replaced) differ from the recorded ones.
//
// The module under test comes from the shell alone (compatSource.MainOverlay
// when the binary's main module is the one it names), whatever the build info
// shows of the dependencies: the env patches the whole graph and a binary
// records only what it links. With none shown, applied is "none" (the env
// overlaid the module under test alone, or copies the binary does not link)
// or "unknown" (a vendor tree's env with other entries applied, whose overlay
// the build info does not show), and a pinned file of the module edited since
// makes the env stale too.
//
// The build info cannot show that the overlay was applied, so the claim is
// made only where it would not be false (mainOverlayBuilt): the env's
// overlay must name each of the module's files as this package's go test
// spelled the module (modRoot, execPackage: under another spelling of the
// directory go test missed every key), and a binary whose build info shows
// compat copies must show this env's (built under another env, it was built
// however that env said). Else mainOverlay is nil and mainOverlayWhy says why.
func execCompat(wasm []byte, getenv func(string) string, modRoot string) execCompatInfo {
	bi, ok := wasmBuildInfo(wasm)
	if !ok {
		return execCompatInfo{applied: "unknown"}
	}
	br := binaryCompat(bi)
	src, sdir, sok := shellCompat(getenv)
	var main *compat.MainOverlay
	var mainWhy string
	if sok && src.MainOverlay != nil && bi.Main.Path == src.MainOverlay.Path {
		if why := mainOverlayBuilt(src, modRoot); why != "" {
			mainWhy = why
		} else {
			main = src.MainOverlay
		}
	}
	// the binary's compat copies, when it shows any, must be this env's
	same := false
	if sok && len(br.dirs) == 1 && subsetOf(br.applied, src.Applied) {
		var bdir string
		for d := range br.dirs {
			bdir = d
		}
		switch {
		case bdir == "": // a mangosim build guest: its overlays are the build's, not this shell's
		case filepath.IsAbs(filepath.FromSlash(bdir)):
			same = filepath.Clean(filepath.FromSlash(bdir)) == sdir
		default:
			same = path.Base(bdir) == "compat-"+src.Key
		}
	}
	if len(br.applied) > 0 && !same && main != nil {
		main, mainWhy = nil, "its build info names compat copies that are not this env's: it was built by another mangosim env, or before an edit of this module's go.mod"
	}
	if len(br.applied) == 0 {
		if main != nil || mainWhy != "" {
			x := execCompatInfo{applied: "none", mainOverlay: main, mainOverlayWhy: mainWhy}
			if len(src.Applied) > 1 && src.MangosimMod == "" {
				// a vendor tree: the entries applied beside the module under
				// test edited vendor/ in place, which the build info does not show
				x.applied = "unknown"
			}
			if changed := staleChanges(src); len(changed) > 0 {
				x.stale, x.changed = true, strings.Join(changed, " and ")
			}
			return x
		}
		if sok && src.MangosimMod == "" {
			// A vendor tree's overlay edits vendor/ in place, which the
			// build info does not show: this env may have built it, or not.
			return execCompatInfo{applied: "unknown"}
		}
		return execCompatInfo{applied: "none"}
	}
	x := execCompatInfo{applied: strings.Join(br.applied, ","), mainOverlay: main, mainOverlayWhy: mainWhy}
	if !same {
		return x
	}
	if changed := staleChanges(src); len(changed) > 0 {
		x.stale, x.changed = true, strings.Join(changed, " and ")
	}
	return x
}

// mainOverlayBuilt is "" when the overlay of the shell's env (src.Overlay,
// the -overlay of GOFLAGS at the eval: a merged file holds the same entries)
// names every file of the module under test it overlaid (src.MainOverlay)
// under modRoot, the module root as this package's go test spelled it; else
// why it does not. The go command matches an overlay's keys by path spelling,
// so a key under another spelling of the module's directory (a symlink the
// eval reached it through, then cd "$(pwd -P)") matches nothing: the package
// was built without the overlay. An overlay that cannot be read counts as
// not applied.
func mainOverlayBuilt(src compatSource, modRoot string) string {
	if src.MainOverlay == nil {
		return ""
	}
	b, err := os.ReadFile(src.Overlay)
	if err != nil {
		return fmt.Sprintf("the overlay of this env, %s, cannot be read: %v", src.Overlay, err)
	}
	var o struct {
		Replace map[string]string // go build -overlay JSON: original file path -> replacement file path
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return fmt.Sprintf("the overlay of this env, %s: %v", src.Overlay, err)
	}
	for _, f := range src.MainOverlay.Files {
		if o.Replace[filepath.Join(modRoot, filepath.FromSlash(f.Path))] == "" {
			return fmt.Sprintf("the overlay of this env names the module's files under %s, and go test built this package's from %s: another spelling of the directory, a symlink or cd \"$(pwd -P)\", misses every overlay key", filepath.Dir(src.Modfile), modRoot)
		}
	}
	return ""
}

// staleChanges lists what differs in the module from what the shell's
// mangosim env recorded in its source.json: the base modfile, its .sum, the
// go.mod or go.sum of a directory its replace directives name
// (compatSource.Replaced), when the module under test was overlaid, a file of
// it the structural check pinned (compatSource.MainOverlay.Pins; the paths are
// relative to the module root), and the same for a replaced directory that was
// overlaid in place (compatSource.DirOverlays). An unreadable file counts as
// changed.
func staleChanges(src compatSource) (changed []string) {
	if mb, err := os.ReadFile(src.Modfile); err != nil || sha256Hex(mb) != src.ModfileSHA256 {
		changed = append(changed, filepath.Base(src.Modfile))
	}
	sum := strings.TrimSuffix(src.Modfile, ".mod") + ".sum"
	sb, err := os.ReadFile(sum)
	cur := ""
	if err == nil {
		cur = sha256Hex(sb)
	}
	if cur != src.SumSHA256 {
		changed = append(changed, filepath.Base(sum))
	}
	for _, r := range src.Replaced {
		now, err := hashReplacedDir(replacedDir{Path: r.Path, Dir: r.Dir})
		if err != nil || now.ModSHA256 != r.ModSHA256 {
			changed = append(changed, path.Join(r.Path, "go.mod"))
		}
		if err != nil || now.SumSHA256 != r.SumSHA256 {
			changed = append(changed, path.Join(r.Path, "go.sum"))
		}
	}
	for _, w := range src.WorkspaceFiles {
		if w.File == src.Modfile || w.File == sum || slices.Contains(changed, w.Path) {
			continue
		}
		if have, err := fileSHA256(w.File); err != nil || have != w.SHA256 {
			changed = append(changed, w.Path)
		}
	}
	if src.MainOverlay != nil {
		root := filepath.Dir(src.Modfile)
		for _, rel := range slices.Sorted(maps.Keys(src.MainOverlay.Pins)) {
			if have, err := fileSHA256(filepath.Join(root, filepath.FromSlash(rel))); err != nil || have != src.MainOverlay.Pins[rel] {
				changed = append(changed, rel)
			}
		}
	}
	for _, d := range src.DirOverlays {
		for _, rel := range slices.Sorted(maps.Keys(d.Pins)) {
			if have, err := fileSHA256(filepath.Join(d.Dir, filepath.FromSlash(rel))); err != nil || have != d.Pins[rel] {
				changed = append(changed, path.Join(d.Path, rel))
			}
		}
	}
	return changed
}

// subsetOf says whether every element of a is in b. mangosim env patches
// every module of the graph that compat has an entry for (source.json's
// applied), but a binary's build info lists only the modules it links: a
// logrus test binary shows logrus and not the x/sys the env also patched.
func subsetOf(a, b []string) bool {
	in := make(map[string]bool, len(b))
	for _, s := range b {
		in[s] = true
	}
	for _, s := range a {
		if !in[s] {
			return false
		}
	}
	return true
}
