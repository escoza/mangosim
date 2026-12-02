package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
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
// GOFLAGS whose -modfile mangosim env made (a compat directory's, with its
// source.json) when envGomodVar is unset or empty: the env was evaluated by a
// mangosim older than the variable, or GOFLAGS were copied without it, so the
// module the -modfile is for is not known. It names the -modfile.
const execEnvNoModuleMsg = `the GOFLAGS of this shell carry the -modfile %s of a mangosim env, but not the module it is for (` + envGomodVar + ` is unset or empty): rerun eval "$(mangosim env)"`

// execCompatInfo is the module compat overlay of the test binary's build.
type execCompatInfo struct {
	// applied is the comma-separated path@version of the patched modules,
	// "none", or "unknown" (the binary's build info cannot be read, or it
	// was built from a vendor tree, whose overlay leaves no trace there).
	applied string
	stale   bool   // the base modfile, its .sum or a replaced directory's go.mod or go.sum changed since mangosim env
	changed string // what changed, for the warning ("go.mod", "go.mod and go.sum", "../lib/go.mod")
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
	f, _ := flagValue(g, "modfile")
	if f == "" {
		f, _ = flagValue(g, "overlay")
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

// execEnvModule: nil, or the refusal of a test binary whose package is under
// another go.mod than the one this shell's mangosim env made its -modfile for.
//
// The env names that go.mod in envGomodVar, which it exports exactly with
// compat's -modfile. Unset or empty, the binary is refused all the same when
// GOFLAGS carry a -modfile that mangosim env made (shellModfile): such a
// shell is an older mangosim's eval, or GOFLAGS copied without the variable,
// and the -modfile's module cannot be read back from it. With a -modfile of
// the caller's own, or none, nothing is checked. The module of the package is
// the nearest go.mod above the working directory (modRoot, execPackage); its
// go.mod and the env's must both exist and be the same file, compared as
// files (os.SameFile), so a shell that reaches its module through a symlink
// is not refused. The check is skipped only when the binary's build info says
// its package is outside the build's main module (envModuleApplies). dir, the
// working directory, is named when no go.mod is above it.
func execEnvModule(getenv func(string) string, dir, modRoot string, wasm []byte) error {
	envMod, modfile := getenv(envGomodVar), ""
	if envMod == "" {
		if modfile = shellModfile(getenv); modfile == "" {
			return nil
		}
	}
	if bi, ok := wasmBuildInfo(wasm); !envModuleApplies(bi, ok) {
		return nil
	}
	if envMod == "" {
		return fmt.Errorf(execEnvNoModuleMsg, modfile)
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

// shellModfile is the -modfile of GOFLAGS (getenv) when mangosim env made it,
// a compat directory's with a source.json that records a -modfile
// (shellCompat), or "": a -modfile of the caller's own, or none.
func shellModfile(getenv func(string) string) string {
	f, _ := flagValue(getenv("GOFLAGS"), "modfile")
	if f == "" {
		return ""
	}
	if src, _, ok := shellCompat(getenv); ok && src.MangosimMod != "" {
		return f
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
// binary's copies are that env's, the same compat-<key> directory (or, in
// the cache fallback, the same absolute directory) and modules the env
// patched (subsetOf: the env patches the whole graph, the binary records
// only what it links); otherwise it is skipped rather than guessed. The
// overlay is stale when the bytes of the base modfile, its .sum, or the
// go.mod or go.sum of a directory its replace directives name
// (compatSource.Replaced) differ from the recorded ones.
func execCompat(wasm []byte, getenv func(string) string) execCompatInfo {
	bi, ok := wasmBuildInfo(wasm)
	if !ok {
		return execCompatInfo{applied: "unknown"}
	}
	br := binaryCompat(bi)
	src, sdir, sok := shellCompat(getenv)
	if len(br.applied) == 0 {
		if sok && src.MangosimMod == "" {
			// A vendor tree's overlay edits vendor/ in place, which the
			// build info does not show: this env may have built it, or not.
			return execCompatInfo{applied: "unknown"}
		}
		return execCompatInfo{applied: "none"}
	}
	x := execCompatInfo{applied: strings.Join(br.applied, ",")}
	if !sok || len(br.dirs) != 1 || !subsetOf(br.applied, src.Applied) {
		return x
	}
	var bdir string
	for d := range br.dirs {
		bdir = d
	}
	same := false
	switch {
	case bdir == "":
	case filepath.IsAbs(filepath.FromSlash(bdir)):
		same = filepath.Clean(filepath.FromSlash(bdir)) == sdir
	default:
		same = path.Base(bdir) == "compat-"+src.Key
	}
	if !same {
		return x
	}
	var changed []string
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
	if len(changed) > 0 {
		x.stale, x.changed = true, strings.Join(changed, " and ")
	}
	return x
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
