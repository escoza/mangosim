package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/internal/gitignore"
	"go.escoza.com/mangosim/internal/goflags"
	"go.escoza.com/mangosim/stdoverlay"
)

// envCompatFormat is the version of the compat directory layout mangosim env
// writes (part of its key, with compat.KeyFormat).
const envCompatFormat = "env-compat-3"

// compatSubdir is the directory, in the module root, that holds mangosim env's
// compat directories. The go command skips it in ./... (a dot directory),
// and the module copies in it have their own go.mod, so they are not part
// of the main module; its .gitignore keeps it out of git status.
const compatSubdir = ".mangosim"

// compatResult is what compatEnv did: the compat overlay to build with (a
// zero prep if none), the overlay file that merges it with the others, the
// module its -modfile is for, any go.work set aside, and what to tell the user.
type compatResult struct {
	prep           compat.Prep     // only its Build (Overlay, Modfile) and Workspace are set
	merged         string          // the one -overlay file, or "" if prep's alone
	dir            string          // the compat directory
	gomod          string          // the go.mod of the module the -modfile is for (GOMOD, absolute); "" when prep has no -modfile. Exported as envGomodVar
	workspace      string          // absolute path of the go.work set aside with GOWORK=off; "" = none
	workspaceFiles []workspaceFile // workspace files hashed into the compat key when workspace is set; nil = none
	notes          []string        // for stderr, one "# mangosim env: " line each: why no overlay, a caveat, a go.work set-aside, or what was (not) done to the module under test; nil = none
	comments       []string        // for stdout, as shell comments (eval ignores them)
}

// compatSource is <compat dir>/source.json: what the directory was made
// from, so that a later mangosim env can reuse it and mangosim exec can tell that
// a shell's GOFLAGS predate an edit of the base modfile.
type compatSource struct {
	Key           string   `json:"key"`                    // the build's compatKey; a binary's compat-<key> dir must name it for the staleness check
	Modfile       string   `json:"modfile"`                // the base modfile, absolute
	ModfileSHA256 string   `json:"modfile_sha256"`         // sha256 of the base modfile when the dir was made; a different value now says the overlay is stale
	SumSHA256     string   `json:"sum_sha256,omitempty"`   // of its .sum, if there is one
	Applied       []string `json:"applied"`                // path@version of every patched module
	Overlay       string   `json:"overlay"`                // as in the Prep's flags
	MangosimMod   string   `json:"mangosim_mod,omitempty"` // the -modfile, "" for a vendor tree
	// Replaced are the directories the base modfile's replace directives
	// swap modules for (replacedDirs): their go.mod is part of the build
	// list, so an edit of it makes the overlay stale too.
	Replaced []replacedDir `json:"replaced,omitempty"`
	// DirOverlays are the compat overlays the env applied in place to
	// replaced directories whose files are a version an entry covers
	// (Prep.DirOverlays): like MainOverlay, the build info of a binary does
	// not record them, so mangosim exec takes them from here, and a pinned
	// file of one edited since makes the env stale. nil = none.
	DirOverlays []compat.DirOverlay `json:"dir_overlays,omitempty"`
	// Workspace is the absolute path of the go.work set aside with GOWORK=off
	// when the directory was made (Prep.Workspace); "" = none.
	Workspace string `json:"workspace,omitempty"`
	// WorkspaceWarn is the Prep.Warn line for Workspace, printed on stderr on
	// every run including cache hits; "" = none.
	WorkspaceWarn string `json:"workspace_warn,omitempty"`
	// ListNote is why the build list was read from the packages the build
	// needs (compat.Prep.List), printed on stderr on every run including
	// cache hits; "" = `go list -m all` read it.
	ListNote string `json:"list_note,omitempty"`
	// WorkspaceFiles are the workspace's build-deciding files hashed into Key
	// (compat.WorkspaceFiles) when Workspace was set aside; nil = none.
	WorkspaceFiles []workspaceFile `json:"workspace_files,omitempty"`
	// MainOverlay is the compat overlay the directory's build applies to the
	// module under test, which the build info of a binary does not record
	// (-overlay leaves nothing there): mangosim exec takes it from here.
	// nil = none applied.
	MainOverlay *compat.MainOverlay `json:"main_overlay,omitempty"`
	// MainSkipped is the module under test when compat has entries for it
	// and none matched: Supported and Note say which versions have an entry
	// and why the structural check refused the tree. mangosim env says so on
	// every run, and a cache hit does not run the check again. nil = none.
	MainSkipped *compat.Skipped `json:"main_skipped,omitempty"`
}

// workspaceFile is one file of a go.work workspace that decides the build
// (compat.WorkspaceFiles: go.work, go.work.sum when present, and each used
// module's go.mod and go.sum when present). Path is relative to modRoot so
// compatKey stays independent of the checkout path; File is absolute for
// staleness checks.
type workspaceFile struct {
	Path   string `json:"path"`             // relative to modRoot, slash-separated (or absolute if Rel fails)
	File   string `json:"file"`             // absolute path on disk
	SHA256 string `json:"sha256,omitempty"` // hex sha256 of File; "" if the file is missing
}

// replacedDir is a directory that a replace directive of the base modfile
// swaps a module for (`replace lib => ../lib`), with what of it the build
// reads: its go.mod (whose requirements are in the build list) and its
// go.sum. A missing file has an empty hash.
type replacedDir struct {
	Path      string `json:"path"`                 // as written, cleaned and slash-separated: relative to the module root, or absolute
	Module    string `json:"module,omitempty"`     // module path the directive swaps Dir for, as the go command reads the modfile
	Dir       string `json:"dir"`                  // absolute
	ModSHA256 string `json:"mod_sha256,omitempty"` // hex sha256 of Dir/go.mod; "" if the file is missing
	SumSHA256 string `json:"sum_sha256,omitempty"` // hex sha256 of Dir/go.sum; "" if the file is missing
	fp        string // what compat's structural check reads in Dir when compat has an entry for Module (compat.MainFingerprint; "" otherwise), hashed into the key by compatKey
}

// fileSHA256 is the sha256 of the file f, "" if there is none. Any other
// read error is returned.
func fileSHA256(f string) (string, error) {
	b, err := os.ReadFile(f)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return sha256Hex(b), nil
}

// hashReplacedDir is r with the hashes of its go.mod and go.sum as they
// are now.
func hashReplacedDir(r replacedDir) (replacedDir, error) {
	var err error
	if r.ModSHA256, err = fileSHA256(filepath.Join(r.Dir, "go.mod")); err != nil {
		return r, err
	}
	r.SumSHA256, err = fileSHA256(filepath.Join(r.Dir, "go.sum"))
	return r, err
}

// replacedDirs are the directories that the replace directives of the base
// modfile (`go mod edit -json`) swap modules for, sorted by Path, one entry
// per directory, with their hashes (hashReplacedDir). Only the main
// module's replace directives take effect, so these are every directory
// whose go.mod is part of the build list (and possibly some that are not:
// a replace of a module the build does not need costs only a new key). The
// go command resolves a relative one against the module root, whatever
// directory -modfile is in.
//
// It also returns the module path the modfile declares, as the go command
// reads it (`module "x"//pinned`, a `module (` block, a backquoted path: a
// hand-written reader of the module line got these wrong, and with the wrong
// path the structural check's fingerprint of the module under test was never
// part of the key, so an edit of a pinned file reused the cached overlay).
//
// It fails closed: when `go mod edit -json` fails (the modfile does not
// parse, or the go command does not run), that is an error, not an empty
// list, because a key that leaves the replaced directories out could reuse
// a stale compat directory.
func replacedDirs(goCmd, modRoot, base string) (dirs []replacedDir, module string, err error) {
	c := exec.Command(goCmd, "mod", "edit", "-json", base)
	c.Dir = modRoot
	c.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	var se strings.Builder
	c.Stderr = &se
	out, cerr := c.Output()
	if cerr != nil {
		return nil, "", fmt.Errorf("go mod edit -json %s (to list its replace directives): %v\n%s", base, cerr, strings.TrimSpace(se.String()))
	}
	var mf struct {
		// Module is the module directive; Path its module path.
		Module struct {
			Path string // module path, "" when the modfile has no module line
		}
		// Replace holds the replace directives, in modfile order.
		Replace []struct {
			// Old is the left-hand side of the directive, the module path
			// (and version, if any) being replaced.
			Old struct {
				Path string // the module path being replaced
			}
			// New is the right-hand side of the directive.
			New struct {
				Path    string // a directory (Version empty) or a module path
				Version string // "" for a directory replacement
			}
		}
	}
	if err := json.Unmarshal(out, &mf); err != nil {
		return nil, "", fmt.Errorf("go mod edit -json %s: bad output: %v", base, err)
	}
	module = mf.Module.Path
	seen := map[string]bool{}
	for _, r := range mf.Replace {
		if r.New.Version != "" { // a module, not a directory
			continue
		}
		p := filepath.Clean(filepath.FromSlash(r.New.Path))
		d := p
		if !filepath.IsAbs(d) {
			d = filepath.Join(modRoot, d)
		}
		key := filepath.ToSlash(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		rd, err := hashReplacedDir(replacedDir{Path: key, Module: r.Old.Path, Dir: d})
		if err != nil {
			return nil, "", err
		}
		dirs = append(dirs, rd)
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Path < dirs[j].Path })
	return dirs, module, nil
}

// goModEnv is what `go env` says in a directory.
type goModEnv struct {
	gomod   string // GOMOD: absolute path of the go.mod nearest above cwd, "/dev/null" or "" outside a module
	gowork  string // GOWORK: absolute go.work, "" when no go.work was found (compatEnv treats "" like "off"), "off" when workspace mode is off
	goflags string // GOFLAGS as the go command sees it (the environment or go env -w)
	version string // GOVERSION: the toolchain version string, part of the compat key
}

// goModuleEnv runs `go env GOMOD GOWORK GOFLAGS GOVERSION` in cwd. GOMOD is
// the go.mod nearest above cwd ("/dev/null" or "" outside a module), whatever
// -modfile says.
func goModuleEnv(goCmd, cwd string) (goModEnv, error) {
	c := exec.Command(goCmd, "env", "GOMOD", "GOWORK", "GOFLAGS", "GOVERSION")
	c.Dir = cwd
	var se strings.Builder
	c.Stderr = &se
	b, err := c.Output()
	if err != nil {
		return goModEnv{}, fmt.Errorf("go env in %s: %v\n%s", cwd, err, se.String())
	}
	ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for len(ls) < 4 {
		ls = append(ls, "")
	}
	return goModEnv{strings.TrimSpace(ls[0]), strings.TrimSpace(ls[1]), strings.TrimSpace(ls[2]), strings.TrimSpace(ls[3])}, nil
}

// hashWorkspaceFiles lists the workspace's build-deciding files
// (compat.WorkspaceFiles) and hashes each, sorted by path relative to modRoot.
// Returns nil outside workspace mode and fails closed on any error.
func hashWorkspaceFiles(goCmd, modRoot string) ([]workspaceFile, error) {
	paths, err := compat.WorkspaceFiles(goCmd, modRoot)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	out := make([]workspaceFile, 0, len(paths))
	for _, f := range paths {
		sum, err := fileSHA256(f)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(modRoot, f)
		if err != nil {
			rel = f
		}
		out = append(out, workspaceFile{Path: filepath.ToSlash(rel), File: f, SHA256: sum})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// compatKey names the compat directory of a build: it covers the layout
// (envCompatFormat, compat.KeyFormat), the toolchain, what the overlays are
// made of (compat.SourcesHash), the base modfile (its path relative to the
// module root and its bytes), its .sum, the build's -tags and -mod
// (settings, the parts of the command line compat reads), the vendor tree's
// modules.txt, the go.mod and go.sum of every directory that a replace
// directive swaps a module for (repl, as replacedDirs lists them), what
// the structural check reads in the module under test when compat has an
// entry for it (main, compat.MainFingerprint; "" otherwise), (in workspace
// mode only) the workspace files' paths and hashes (ws, hashWorkspaceFiles),
// and, when the build list was read from the packages the build needs (which
// `go list -m all` could not read), the modules that way found (mods: their
// paths, versions and replacements, no directory): the two ways can cover
// different modules, and which modules the second way finds follows the
// build's imports, which no other input here covers, so an eval where the
// code imports another module is another key though go.mod did not change.
// Everything compat.Prepare reads is here. Outside workspace mode
// (len(ws) == 0) no workspace input is added, so existing cache keys stay
// unchanged. The -tags must be here even when the module under test has no
// entry, because an AnyVersion guard of a dependency reads them (mmap-go's
// overlay applies only where the x/sys guard holds). It holds no absolute
// path but those the modfile itself holds (settings.GOFLAGS is not hashed as
// it stands: a user's -overlay or -modfile may be absolute, and the parts
// compat reads, -tags and -mod, are), so the same checkout has the same key
// on every machine (the key is in the replace directives a test binary
// records).
func compatKey(version, modRel string, modfile, sum []byte, settings compat.Settings, vendor []byte, repl []replacedDir, main string, ws []workspaceFile, mods []compat.PkgMod) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00main %s\x00", envCompatFormat, compat.KeyFormat, version, compat.SourcesHash(), filepath.ToSlash(modRel), settings.Tags, settings.Mod, main)
	for _, b := range [][]byte{modfile, sum, vendor} {
		fmt.Fprintf(h, "%d\x00", len(b))
		h.Write(b)
	}
	fmt.Fprintf(h, "replaced %d\x00", len(repl))
	for _, r := range repl {
		fmt.Fprintf(h, "%q %q %q\x00", r.Path, r.ModSHA256, r.SumSHA256)
	}
	// Only a replaced directory compat has an entry for adds a line: the
	// others' keys stay what they were (replacedFingerprints).
	for _, r := range repl {
		if r.fp != "" {
			fmt.Fprintf(h, "replaced files %q %s\x00", r.Path, r.fp)
		}
	}
	if len(ws) > 0 {
		fmt.Fprintf(h, "workspace %d\x00", len(ws))
		for _, w := range ws {
			fmt.Fprintf(h, "%q %q\x00", w.Path, w.SHA256)
		}
	}
	if mods != nil {
		fmt.Fprintf(h, "build list from the packages %d\x00", len(mods))
		for _, m := range mods {
			fmt.Fprintf(h, "%q %q %q %q\x00", m.Path, m.Version, m.ReplacePath, m.ReplaceVersion)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// compatDirs names the directories of one compat overlay: cache holds the
// modfile, our files, the overlay JSONs and source.json, whose paths are the
// checkout's (so cache's name covers the module root); mod, if not "",
// holds the module copies, <modroot>/.mangosim/compat-<key>, whose contents
// are the same for every checkout. With mod "", the copies are in cache.
type compatDirs struct {
	cache string // the overlay's files and source.json; its paths are the checkout's, so its name covers the module root
	mod   string // the module copies, <modroot>/.mangosim/compat-<key>; "" keeps them in cache
}

// renameOrUse renames tmp to final, or, if final exists (another process
// renamed its own first; same name, same contents), removes tmp.
func renameOrUse(tmp, final string) error {
	if err := os.Rename(tmp, final); err != nil {
		os.RemoveAll(tmp)
		if fi, serr := os.Stat(final); serr == nil && fi.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

// compatSourceOK reports whether dir has a source.json that names dir as
// where its overlay is (not a directory mangosim env did not finish, or made
// at another path).
func compatSourceOK(dir string) bool {
	_, ok := compatSourceAt(dir)
	return ok
}

// compatSourceAt is dir's source.json when the directory is whole (the
// condition of compatSourceOK).
func compatSourceAt(dir string) (compatSource, bool) {
	var s compatSource
	b, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil || json.Unmarshal(b, &s) != nil || !strings.HasPrefix(s.Overlay, dir+string(filepath.Separator)) {
		return s, false
	}
	return s, true
}

// compatEnvDirs makes the directories of d that do not exist yet: build
// writes into fresh temporary directories next to them (tmp.mod "" when
// d.mod is), naming the final ones in what it writes, and they are renamed
// into place, the copies first, when build reports that there is something
// (ok). A directory that exists is whole, as it appears by a rename; when
// another process renames its own first, that one is used (it has the same
// contents, its name being their key). It reports false when there was
// nothing.
func compatEnvDirs(d compatDirs, build func(tmp, final compatDirs) (ok bool, err error)) (bool, error) {
	_, merr := os.Stat(d.mod)
	if compatSourceOK(d.cache) && (d.mod == "" || merr == nil) {
		return true, nil
	}
	if _, err := os.Stat(d.cache); err == nil && !compatSourceOK(d.cache) {
		if err := os.RemoveAll(d.cache); err != nil {
			return false, err
		}
	}
	var tmp compatDirs
	var err error
	defer func() {
		os.RemoveAll(tmp.cache) // after a rename, these are gone already
		if tmp.mod != "" {
			os.RemoveAll(tmp.mod)
		}
	}()
	if tmp.cache, err = os.MkdirTemp(filepath.Dir(d.cache), filepath.Base(d.cache)+".tmp-"); err != nil {
		return false, err
	}
	if d.mod != "" {
		if tmp.mod, err = os.MkdirTemp(filepath.Dir(d.mod), filepath.Base(d.mod)+".tmp-"); err != nil {
			return false, err
		}
	}
	ok, err := build(tmp, d)
	if err != nil || !ok {
		return false, err
	}
	if d.mod != "" {
		if err := renameOrUse(tmp.mod, d.mod); err != nil {
			return false, err
		}
	}
	return true, renameOrUse(tmp.cache, d.cache)
}

// prunedCompatDirs prunes gdir of the compat directories this eval does not
// keep and reports how many compat directories went: this eval's key always,
// and the first way's key beside it when this eval read the build list the
// second way (that key covers no module list, so it is known here). The
// second way's key is not: it is the modules its own offline listing found,
// which an eval that read the list the first way cannot know, so that eval
// keeps only its own, and the caller's note tells the shells of the pruned
// directory.
func prunedCompatDirs(gdir string, b compatEnvBase) int {
	keeps := []string{"compat-" + b.key}
	if b.mods != nil {
		keeps = append(keeps, "compat-"+compatKeyOf(b, nil))
	}
	return pruneCompatDirs(gdir, keeps...)
}

// pruneCompatDirs removes the compat directories in gdir other than the
// keeps' (prunedCompatDirs names what an eval keeps),
// and the temporary ones of runs that ended an hour ago or more (a newer one
// may be another mangosim env's at work). It returns how many compat
// directories (not temporary ones) it removed.
func pruneCompatDirs(gdir string, keep ...string) int {
	ents, err := os.ReadDir(gdir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || !strings.HasPrefix(n, "compat-") || slices.Contains(keep, n) {
			continue
		}
		tmp := strings.Contains(n, ".tmp-")
		if tmp {
			if fi, err := e.Info(); err != nil || time.Since(fi.ModTime()) < time.Hour {
				continue
			}
		}
		if os.RemoveAll(filepath.Join(gdir, n)) == nil && !tmp {
			removed++
		}
	}
	return removed
}

// envPrunedNote is mangosim env's stderr note when it removed the module copies
// of an earlier base modfile: a shell whose GOFLAGS were evaluated before the
// edit names them, and its go test now ends [setup failed] with "module
// ./.mangosim/compat-<key>/mod/<path>@<version>: reading .../go.mod: open ...:
// no such file or directory" (its overlay still names files there, so the
// go command does not say the directory is missing), before mangosim exec
// (which would warn that the env is stale) runs. The quoted part is what
// TestExecWarnsStaleEnv matches the go command's output with.
const envPrunedNote = `removed the compat overlay of an earlier %s from %s: in a shell evaluated before that edit, go test fails ("module ./.mangosim/compat-... no such file or directory"); rerun eval "$(mangosim env)" there`

// moduleCompatDir makes <modroot>/.mangosim if it is not there, gives it a
// .gitignore of "*" when it has none (gitignore.Write), and returns it, and
// whether this call made it.
func moduleCompatDir(modRoot string) (string, bool, error) {
	gdir := filepath.Join(modRoot, compatSubdir)
	made := false
	if err := os.Mkdir(gdir, 0o755); err == nil {
		made = true
	} else if !errors.Is(err, fs.ErrExist) {
		return "", false, err
	}
	return gdir, made, gitignore.Write(gdir)
}

// compatEnv applies the module compat overlay for mangosim env (cwd is where it
// runs): compat.PrepareAt of the module around cwd, with the module copies
// in <modroot>/.mangosim/compat-<key> (see compatKey), which the modfile
// replaces by a path relative to the module root, and the rest in
// <user cache dir>/mangosim/compat-<key'> (key' also covering the module
// root). A test binary built with the flags is then the same for every
// checkout path and cache directory, so its guest_sha256 is too. If the
// module root cannot be written, the copies go to the cache directory too,
// replaced by absolute paths, and the note says that guests then depend on
// that path.
//
// The base modfile is modfile (relative to cwd), else GOFLAGS' -modfile
// (likewise), else go.mod; GOFLAGS' -overlay, and std's, are merged with
// compat's into one overlay file in the cache directory. In workspace mode,
// compat sets the go.work aside with GOWORK=off when the module builds the
// same without it, and otherwise applies no overlay and reports why. Outside
// a module and with nothing to patch the result has no overlay.
//
// The module under test is overlaid in place (compat's MainOverlay), when
// compat has an entry for it whose structural check passes; that overlay
// alone needs no module copies, so the module root gets no .mangosim
// directory for it. What was done to it, or why nothing was, is in notes on
// every run.
func compatEnv(goCmd, cwd, modfile, user string, std stdoverlay.Build, settings compat.Settings) (compatResult, error) {
	var r compatResult
	b, err := compatEnvBaseOf(goCmd, cwd, modfile, settings)
	if err != nil {
		return r, err
	}
	if b.base == "" { // outside a module: nothing to patch
		return r, nil
	}
	if b.work {
		// Re-run the workspace proof on every eval, cache hit included: workOff
		// depends on ./... imports and replace-target go.mod files that the
		// cache key does not hash, so a cached set-aside must never skip it.
		scope := compat.Scope{Tags: b.settings.Tags, Pkgs: []string{"./..."}}
		if note := scope.CheckWorkspace(goCmd, b.modRoot, b.base); note != "" {
			r.notes = append(r.notes, "compat overlay not applied: "+note)
			return r, nil
		}
	}
	var note string
	if b.mods, note, err = compatEnvKey(goCmd, b); err != nil {
		return r, err
	}
	if note != "" { // the build goes on without the overlay
		r.notes = append(r.notes, "compat overlay not applied: "+note)
		return r, nil
	}
	b.key = compatKeyOf(b, b.mods)
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	cacheParent := filepath.Join(cache, "mangosim")
	if err := os.MkdirAll(cacheParent, 0o755); err != nil {
		return r, err
	}

	w := &compatEnvBuild{goCmd: goCmd, modRoot: b.modRoot, base: b.base, vendor: !b.work && len(b.vendor) > 0 && (b.settings.Mod == "" || b.settings.Mod == "vendor"), settings: b.settings,
		src: compatSource{Key: b.key, Modfile: b.base, ModfileSHA256: sha256Hex(b.modBytes), Replaced: b.repl, WorkspaceFiles: b.wsFiles}}
	if b.sumBytes != nil {
		w.src.SumSHA256 = sha256Hex(b.sumBytes)
	}
	d := compatDirs{cache: filepath.Join(cacheParent, "compat-"+sha256Hex([]byte(b.key + "\x00" + b.modRoot))[:16])}
	gdir, made, gerr := moduleCompatDir(b.modRoot)
	leaveModule := func() { // what this call made of .mangosim, when nothing is kept in it
		os.Remove(filepath.Join(gdir, ".gitignore"))
		os.Remove(gdir)
	}
	var ok bool
	if gerr == nil {
		d.mod = filepath.Join(gdir, "compat-"+b.key)
		if src, hit := compatSourceAt(d.cache); hit && !w.vendor && src.MangosimMod == "" {
			d.mod = "" // an overlay of the module under test alone: there are no module copies to keep a place for
		}
		ok, err = compatEnvDirs(d, w.build)
		if err == nil && !ok && made {
			// nothing to patch: leave the module as it was
			leaveModule()
		}
		if err == nil && ok && d.mod != "" && prunedCompatDirs(gdir, b) > 0 {
			r.notes = append(r.notes, fmt.Sprintf(envPrunedNote, filepath.Base(b.base), gdir))
		}
	}
	if gerr != nil || err != nil {
		why := gerr
		if why == nil {
			why = err
		}
		d = compatDirs{cache: d.cache + "-cache"}
		if ok, err = compatEnvDirs(d, w.build); err != nil {
			return r, err
		}
		if ok {
			r.notes = append(r.notes, fmt.Sprintf("compat overlay in %s, not in the module (%v): test binaries then depend on that path", d.cache, why))
		}
	}
	if !ok {
		if w.note != "" {
			r.notes = append(r.notes, "compat overlay not applied: "+w.note)
		}
		if w.list != "" {
			r.notes = append(r.notes, "compat "+w.list)
		}
		r.notes = append(r.notes, mainOverlayNotes(w.wrote)...)
		return r, nil
	}
	dir := d.cache
	srcBytes, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil {
		return r, err
	}
	var got compatSource
	if err := json.Unmarshal(srcBytes, &got); err != nil {
		return r, fmt.Errorf("%s: %v", filepath.Join(dir, "source.json"), err)
	}
	r.dir = dir
	r.prep.Build = compat.Build{Overlay: got.Overlay, Modfile: got.MangosimMod}
	r.prep.Workspace = got.Workspace
	r.workspace, r.workspaceFiles = got.Workspace, got.WorkspaceFiles
	if d.mod != "" && got.MangosimMod == "" && !w.vendor {
		os.Remove(d.mod) // empty: the overlay is the module under test's alone
		d.mod = ""
	}
	if made && d.mod == "" {
		leaveModule() // nothing is kept in the module: not on the first run, nor on a cached one
	}
	if got.WorkspaceWarn != "" {
		r.notes = append(r.notes, got.WorkspaceWarn)
	}
	if got.ListNote != "" {
		r.notes = append(r.notes, "compat "+got.ListNote)
	}
	r.notes = append(r.notes, mainOverlayNotes(got)...)
	where := dir
	if d.mod != "" {
		where = d.mod
	}
	r.comments = append(r.comments, "compat overlay for "+strings.Join(got.Applied, ", ")+" (module copies in "+where+")")
	if got.MangosimMod != "" {
		r.comments = append(r.comments, "go get and go mod tidy in this shell edit the overlay's modfile; run them in a fresh shell")
	}

	// one -overlay: compat's, std's and the caller's
	var more []string
	if std.Overlay != "" {
		more = append(more, std.Overlay)
	}
	if uo := userOverlay(b.me.goflags, cwd); uo != "" {
		more = append(more, uo)
	}
	if len(more) > 0 {
		if r.merged, err = writeMergedOverlay(dir, got.Overlay, more...); err != nil {
			return r, err
		}
	}
	// The module compat's overlay is for, whatever the base modfile was,
	// whenever GOFLAGS carry a file of this env (its -modfile, or, when it
	// wrote none, its -overlay: the module under test alone, or a vendor
	// tree): its keys name that module's files, so in another checkout of the
	// same module go test would miss every one and build without it. With
	// neither (nothing to patch), the shell keeps no artifact of this env,
	// and the variable stays unset.
	if got.Overlay != "" || got.MangosimMod != "" {
		r.gomod = b.me.gomod
	}
	return r, nil
}

// compatEnvBase is what compatEnv gathers before it looks at the compat
// directories: the go env of cwd, the base modfile with its bytes, the build's
// settings (-tags, -mod and GOFLAGS), the replaced directories, the
// structural check's fingerprint of the module under test, and (in workspace
// mode) the workspace files. base "" is outside a module (nothing to patch).
// The key is not here: it covers the way the build list was read, which the
// workspace set-aside decides, so compatEnv computes it.
type compatEnvBase struct {
	me                 goModEnv        // the go env of cwd: GOMOD, GOWORK, GOFLAGS as the go command sees them, GOVERSION
	work               bool            // workspace mode is active (me.gowork is neither "" nor "off"); false = not in workspace mode
	modRoot, base      string          // modRoot: the directory of the base modfile, absolute; base: the modfile the structural check reads — the caller's -modfile or me.gomod, absolute, "" outside a module
	modRel, key        string          // modRel: base relative to modRoot, the -modfile spelling that goes into the key (base itself when it is not under modRoot); key: the compat cache key, computed in compatEnv over these inputs and the way the build list was read
	settings           compat.Settings // the build's -tags, -mod and GOFLAGS: the caller's -tags if it has one, else GOFLAGS', and GOFLAGS as the go command sees it
	repl               []replacedDir   // the base modfile's replace directives, in modfile order (replacedDirs)
	main               string          // what the structural check reads in the module under test (compat.MainFingerprint); "" when compat has no entry for it
	wsFiles            []workspaceFile // the workspace's build-deciding files (hashWorkspaceFiles); nil outside workspace mode
	mods               []compat.PkgMod // the modules the second way found (compatEnvKey, compat.PkgsMods); nil = `go list -m all` read the build list. Set in compatEnv after the way is probed: the key covers them, because which modules the second way finds follows the build's imports
	modBytes, sumBytes []byte          // the bytes of the base modfile and of its .sum, hashed into source.json; sumBytes is nil when the .sum does not exist
	vendor             []byte          // the bytes of vendor/modules.txt, nil when there is none or in workspace mode; vendor mode is decided from it together with settings.Mod
}

// compatEnvBaseOf gathers a compatEnvBase at cwd. It fails closed: an error
// of `go env`, of reading the base modfile, of `go mod edit -json`, or of
// listing workspace files is returned, not an empty base.
func compatEnvBaseOf(goCmd, cwd, modfile string, settings compat.Settings) (compatEnvBase, error) {
	var b compatEnvBase
	me, err := goModuleEnv(goCmd, cwd)
	if err != nil {
		return b, err
	}
	b.me = me
	if me.gomod == "" || me.gomod == os.DevNull {
		return b, nil
	}
	modRoot := filepath.Dir(me.gomod)
	work := me.gowork != "" && me.gowork != "off"
	gf := me.goflags // as the go command sees them (environment or go env -w)
	if modfile == "" {
		modfile, _ = goflags.Value(gf, "modfile")
	}
	base := me.gomod
	if modfile != "" {
		base = modfile
		if !filepath.IsAbs(base) {
			base = filepath.Join(cwd, base)
		}
	}
	modBytes, err := os.ReadFile(base)
	if err != nil {
		return b, err
	}
	sumBytes, err := os.ReadFile(strings.TrimSuffix(base, ".mod") + ".sum")
	if err != nil && !os.IsNotExist(err) {
		return b, err
	}
	var vendor []byte
	if !work {
		vendor, _ = os.ReadFile(filepath.Join(modRoot, "vendor", "modules.txt"))
	}
	settings.GOFLAGS = gf
	settings.Mod, _ = goflags.Value(gf, "mod")
	modRel, err := filepath.Rel(modRoot, base)
	if err != nil {
		modRel = base
	}
	repl, modPath, err := replacedDirs(goCmd, modRoot, base)
	if err != nil {
		return b, err
	}
	var wsFiles []workspaceFile
	if work {
		if wsFiles, err = hashWorkspaceFiles(goCmd, modRoot); err != nil {
			return b, err
		}
	}
	if settings.Tags == "" { // the caller's own -tags win over GOFLAGS', as the go command's command line does
		settings.Tags, _ = goflags.Value(gf, "tags")
	}
	replacedFingerprints(repl, settings)
	b = compatEnvBase{me: me, work: work, modRoot: modRoot, base: base, modRel: modRel, settings: settings, repl: repl,
		main: mainFingerprint(modRoot, modPath, settings), wsFiles: wsFiles, modBytes: modBytes, sumBytes: sumBytes, vendor: vendor}
	return b, nil
}

// compatEnvKey probes the way the build list will be read, and, when it is
// the second one, lists the modules that way finds: they are part of the
// key, so a directory one eval wrote is never reused for a build whose
// imports name other modules. The probe and the listing run on one copy of
// the base modfile, which -mod=mod may rewrite, in the same environment
// (GOWORK=off only when the workspace is set aside, which the caller has
// decided just above). The returned slice is nil when `go list -m all` reads
// the build list, and for a vendored build, which reads none: there both
// commands can fail (no module cache) while the overlay applies. note says
// why neither way reads the build list; there is no key then, and no overlay.
func compatEnvKey(goCmd string, b compatEnvBase) (mods []compat.PkgMod, note string, err error) {
	if b.vendor != nil && (b.settings.Mod == "" || b.settings.Mod == "vendor") {
		return nil, "", nil
	}
	tmp, err := os.MkdirTemp("", "mangosim-listway-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmp)
	base := filepath.Join(tmp, "base.mod")
	if err := os.WriteFile(base, b.modBytes, 0o644); err != nil {
		return nil, "", err
	}
	if b.sumBytes != nil {
		if err := os.WriteFile(strings.TrimSuffix(base, ".mod")+".sum", b.sumBytes, 0o644); err != nil {
			return nil, "", err
		}
	}
	var listEnv []string
	if b.work {
		listEnv = []string{"GOWORK=off"}
	}
	sc := compat.Scope{Tags: b.settings.Tags, Pkgs: []string{"./..."}}
	if mods, err = compat.PkgsMods(goCmd, b.modRoot, base, sc, listEnv...); err != nil {
		return nil, err.Error(), nil
	}
	return mods, "", nil
}

// compatKeyOf is the compat key of a gathered base, with mods saying what the
// second way found (nil: the build list was read the first way). It is
// computed once per way: the key of the way this eval builds with, and, for
// the prune, the key of the first way, which covers no module list.
func compatKeyOf(b compatEnvBase, mods []compat.PkgMod) string {
	return compatKey(b.me.version, b.modRel, b.modBytes, b.sumBytes, b.settings, b.vendor, b.repl, b.main, b.wsFiles, mods)
}

// compatEnvBuild is the one overlay mangosim env writes for a compat
// directory pair (compatEnvDirs's build): PrepareAt of the module into the
// temporary directories, naming the final ones, and the source.json that
// records it. A second build (the cache fallback) reuses it.
type compatEnvBuild struct {
	goCmd    string          // the go command
	modRoot  string          // the module root
	base     string          // the base modfile, absolute
	vendor   bool            // the go command builds the module from its vendor directory
	settings compat.Settings // the build's -tags, -mod and GOFLAGS, which the structural check of the module under test and a dependency's AnyVersion guard read
	src      compatSource    // the fixed part of source.json: the key, the modfile and its hashes, the replaced directories, and any workspace files
	wrote    compatSource    // src as last built, with what PrepareAt found (Applied, MainOverlay, MainSkipped, Workspace; Overlay and MangosimMod when one was written)
	note     string          // why PrepareAt made no overlay, the last time; "" = it made one
	list     string          // why PrepareAt read the build list from the packages the build needs, the last time; "" = `go list -m all` read it
}

// build is compatEnvDirs's build (see compatEnvBuild).
func (w *compatEnvBuild) build(tmp, final compatDirs) (bool, error) {
	at := compat.Place{Out: tmp.cache, Final: final.cache}
	if final.mod != "" {
		at.ModOut, at.ModFinal = tmp.mod, final.mod
	}
	// The workspace proof's scope is ./... of the module the -modfile is for,
	// not every package of every workspace module (compat.Scope, as in build.go).
	scope := compat.Scope{Tags: w.settings.Tags, Pkgs: []string{"./..."}}
	p := scope.PrepareAt(w.goCmd, w.modRoot, w.base, at)
	w.note, w.list, w.wrote = p.Note, p.List, w.src
	w.wrote.MainOverlay, w.wrote.MainSkipped = p.MainOverlay, mainSkippedOf(p)
	w.wrote.DirOverlays = p.DirOverlays
	w.wrote.ListNote = p.List
	if p.Build.Overlay == "" {
		return false, nil
	}
	w.wrote.Overlay, w.wrote.MangosimMod = p.Build.Overlay, p.Build.Modfile
	w.wrote.Workspace = p.Workspace
	w.wrote.WorkspaceWarn = workspaceWarnOf(p)
	if p.Workspace == "" {
		w.wrote.WorkspaceFiles = nil
	}
	for _, m := range p.Applied {
		w.wrote.Applied = append(w.wrote.Applied, m.Path+"@"+m.Version)
	}
	js, err := json.MarshalIndent(w.wrote, "", "  ")
	if err != nil {
		return false, err
	}
	return true, os.WriteFile(filepath.Join(tmp.cache, "source.json"), append(js, '\n'), 0o644)
}

// workspaceWarnOf is the Prep.Warn line stating that Prep.Workspace was set
// aside with GOWORK=off, or "" when no workspace was set aside.
func workspaceWarnOf(p compat.Prep) string {
	if p.Workspace == "" {
		return ""
	}
	for _, w := range p.Warn {
		if strings.Contains(w, p.Workspace) && strings.Contains(w, "set aside (GOWORK=off)") {
			return w
		}
	}
	return ""
}

// mainFingerprint is compat.MainFingerprint of the module under test at
// modPath (the module line of its modfile, as the go command reads it), for
// a build with these -tags; "" when compat has no entry for it. The
// structural check reads the module's own files, which go.mod does not show:
// an edit of one is another key.
func mainFingerprint(modRoot, modPath string, settings compat.Settings) string {
	if modPath != "" && compat.Known(modPath) {
		return compat.MainFingerprint(modRoot, modPath, settings)
	}
	return ""
}

// replacedFingerprints sets the fp of every replaced directory that compat has
// an entry for (r.Module, as mainFingerprint does for the module under test):
// an overlay may then be applied to the directory in place, by what its files
// are, so an edit of one is another key; the fp of the others stays "".
func replacedFingerprints(repl []replacedDir, settings compat.Settings) {
	for i := range repl {
		if repl[i].Module != "" && compat.Known(repl[i].Module) {
			repl[i].fp = compat.MainFingerprint(repl[i].Dir, repl[i].Module, settings)
		}
	}
}

// mainSkippedOf is the module under test in p.Skipped (compat has entries for
// it and its structural check refused the tree), or nil.
func mainSkippedOf(p compat.Prep) *compat.Skipped {
	for _, s := range p.Skipped {
		if s.Main {
			return &s
		}
	}
	return nil
}

// mainOverlayNotes are mangosim env's stderr lines on the overlays applied in
// place, from what a compat directory's source.json records: on the module
// under test, the overlay applied to it or why none was though compat has
// entries for it; and on each replaced directory overlaid in place
// (DirOverlays), the overlay. nil when there is none, the common case: nothing
// is said.
func mainOverlayNotes(src compatSource) []string {
	var notes []string
	if src.MainOverlay != nil {
		notes = append(notes, fmt.Sprintf("compat overlay on main module %s (matched %s; disk unchanged): %s", src.MainOverlay.Path, src.MainOverlay.Matched, compat.FormatOverlayFiles(src.MainOverlay.Files)))
	}
	if src.MainSkipped != nil {
		notes = append(notes, fmt.Sprintf("compat overlay skipped for main module %s (supported: %s): %s", src.MainSkipped.Path, src.MainSkipped.Supported, src.MainSkipped.Note))
	}
	for _, d := range src.DirOverlays {
		notes = append(notes, fmt.Sprintf("compat overlay on %s, replaced by %s (matched %s; disk unchanged): %s", d.Path, d.Target, d.Matched, compat.FormatOverlayFiles(d.Files)))
	}
	return notes
}

// userOverlay is the -overlay of gf (the caller's GOFLAGS), made
// absolute from cwd as the go command would, or "".
func userOverlay(gf, cwd string) string {
	uo, _ := goflags.Value(gf, "overlay")
	if uo != "" && !filepath.IsAbs(uo) {
		uo = filepath.Join(cwd, uo)
	}
	return uo
}

// writeMergedOverlay writes the one overlay file that unites base's (if not
// "") and those of more (compat.MergeOverlays: an entry that two of them
// replace differently is an error) as dir/merged-<hash>.json, and returns
// its path. The hash covers more's paths and bytes; base, if any, is dir's
// own (a compat directory's overlay, fixed by the directory's key). It is
// written to a temporary file and renamed into place, so that a go command
// in another shell never reads half of it.
func writeMergedOverlay(dir, base string, more ...string) (string, error) {
	h := sha256.New()
	for _, f := range more {
		fb, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f, len(fb))
		h.Write(fb)
	}
	merged := filepath.Join(dir, "merged-"+hex.EncodeToString(h.Sum(nil))[:16]+".json")
	tf, err := os.CreateTemp(dir, "merged-*.tmp")
	if err != nil {
		return "", err
	}
	tf.Close()
	inputs := more
	if base != "" {
		inputs = append([]string{base}, more...)
	}
	if err := compat.MergeOverlays(tf.Name(), inputs...); err != nil {
		os.Remove(tf.Name())
		return "", err
	}
	if err := os.Rename(tf.Name(), merged); err != nil {
		os.Remove(tf.Name())
		return "", err
	}
	return merged, nil
}
