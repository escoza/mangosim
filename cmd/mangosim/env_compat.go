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
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/internal/gitignore"
	"go.escoza.com/mangosim/stdoverlay"
)

// envCompatFormat is the version of the compat directory layout mangosim env
// writes (part of its key, with compat.KeyFormat).
const envCompatFormat = "env-compat-2"

// compatSubdir is the directory, in the module root, that holds mangosim env's
// compat directories. The go command skips it in ./... (a dot directory),
// and the module copies in it have their own go.mod, so they are not part
// of the main module; its .gitignore keeps it out of git status.
const compatSubdir = ".mangosim"

// compatResult is what compatEnv did: the compat overlay to build with (a
// zero prep if none), the overlay file that merges it with the others, the
// module its -modfile is for, and what to tell the user.
type compatResult struct {
	prep     compat.Prep // only its Build (Overlay, Modfile) is set
	merged   string      // the one -overlay file, or "" if prep's alone
	dir      string      // the compat directory
	gomod    string      // the go.mod of the module the -modfile is for (GOMOD, absolute); "" when prep has no -modfile. Exported as envGomodVar
	note     string      // for stderr: why no overlay, or a caveat
	comments []string    // for stdout, as shell comments (eval ignores them)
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
}

// replacedDir is a directory that a replace directive of the base modfile
// swaps a module for (`replace lib => ../lib`), with what of it the build
// reads: its go.mod (whose requirements are in the build list) and its
// go.sum. A missing file has an empty hash.
type replacedDir struct {
	Path      string `json:"path"`                 // as written, cleaned and slash-separated: relative to the module root, or absolute
	Dir       string `json:"dir"`                  // absolute
	ModSHA256 string `json:"mod_sha256,omitempty"` // hex sha256 of Dir/go.mod; "" if the file is missing
	SumSHA256 string `json:"sum_sha256,omitempty"` // hex sha256 of Dir/go.sum; "" if the file is missing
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
// It fails closed: when `go mod edit -json` fails (the modfile does not
// parse, or the go command does not run), that is an error, not an empty
// list, because a key that leaves the replaced directories out could reuse
// a stale compat directory.
func replacedDirs(goCmd, modRoot, base string) (dirs []replacedDir, err error) {
	c := exec.Command(goCmd, "mod", "edit", "-json", base)
	c.Dir = modRoot
	c.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
	var se strings.Builder
	c.Stderr = &se
	out, cerr := c.Output()
	if cerr != nil {
		return nil, fmt.Errorf("go mod edit -json %s (to list its replace directives): %v\n%s", base, cerr, strings.TrimSpace(se.String()))
	}
	var mf struct {
		// Replace holds the replace directives, in modfile order.
		Replace []struct {
			// New is the right-hand side of the directive.
			New struct {
				Path    string // a directory (Version empty) or a module path
				Version string // "" for a directory replacement
			}
		}
	}
	if err := json.Unmarshal(out, &mf); err != nil {
		return nil, fmt.Errorf("go mod edit -json %s: bad output: %v", base, err)
	}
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
		rd, err := hashReplacedDir(replacedDir{Path: key, Dir: d})
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, rd)
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Path < dirs[j].Path })
	return dirs, nil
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

// compatKey names the compat directory of a build: it covers the layout
// (envCompatFormat, compat.KeyFormat), the toolchain, what the overlays are
// made of (compat.SourcesHash), the base modfile (its path relative to the
// module root and its bytes), its .sum, the -mod in effect, the vendor
// tree's modules.txt, and the go.mod and go.sum of every directory that a
// replace directive swaps a module for (repl, as replacedDirs lists them):
// everything compat.Prepare reads. It holds no absolute path but those the modfile itself holds, so
// the same checkout has the same key on every machine (the key is in the
// replace directives a test binary records).
func compatKey(version, modRel string, modfile, sum []byte, mod string, vendor []byte, repl []replacedDir) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00", envCompatFormat, compat.KeyFormat, version, compat.SourcesHash(), filepath.ToSlash(modRel), mod)
	for _, b := range [][]byte{modfile, sum, vendor} {
		fmt.Fprintf(h, "%d\x00", len(b))
		h.Write(b)
	}
	fmt.Fprintf(h, "replaced %d\x00", len(repl))
	for _, r := range repl {
		fmt.Fprintf(h, "%q %q %q\x00", r.Path, r.ModSHA256, r.SumSHA256)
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
	var s compatSource
	b, err := os.ReadFile(filepath.Join(dir, "source.json"))
	return err == nil && json.Unmarshal(b, &s) == nil && strings.HasPrefix(s.Overlay, dir+string(filepath.Separator))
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

// pruneCompatDirs removes the compat directories in gdir other than keep's,
// and the temporary ones of runs that ended an hour ago or more (a newer one
// may be another mangosim env's at work). It returns how many compat
// directories (not temporary ones) it removed.
func pruneCompatDirs(gdir, keep string) int {
	ents, err := os.ReadDir(gdir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || !strings.HasPrefix(n, "compat-") || n == keep {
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
// compat's into one overlay file in the cache directory. Outside a module,
// in workspace mode and with nothing to patch the result has no overlay.
func compatEnv(goCmd, cwd, modfile, user string, std stdoverlay.Build) (compatResult, error) {
	var r compatResult
	me, err := goModuleEnv(goCmd, cwd)
	if err != nil {
		return r, err
	}
	if me.gomod == "" || me.gomod == os.DevNull {
		return r, nil
	}
	modRoot := filepath.Dir(me.gomod)
	if me.gowork != "" && me.gowork != "off" {
		r.note = "compat overlay not applied: workspace mode (" + me.gowork + "), which -modfile cannot be combined with"
		return r, nil
	}
	goflags := me.goflags // as the go command sees them (environment or go env -w)
	if modfile == "" {
		modfile, _ = flagValue(goflags, "modfile")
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
		return r, err
	}
	sumBytes, err := os.ReadFile(strings.TrimSuffix(base, ".mod") + ".sum")
	if err != nil && !os.IsNotExist(err) {
		return r, err
	}
	vendor, _ := os.ReadFile(filepath.Join(modRoot, "vendor", "modules.txt"))
	mod, _ := flagValue(goflags, "mod")
	modRel, err := filepath.Rel(modRoot, base)
	if err != nil {
		modRel = base
	}
	repl, err := replacedDirs(goCmd, modRoot, base)
	if err != nil {
		return r, err
	}
	key := compatKey(me.version, modRel, modBytes, sumBytes, mod, vendor, repl)
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	cacheParent := filepath.Join(cache, "mangosim")
	if err := os.MkdirAll(cacheParent, 0o755); err != nil {
		return r, err
	}

	var note string
	build := func(tmp, final compatDirs) (bool, error) {
		at := compat.Place{Out: tmp.cache, Final: final.cache}
		if final.mod != "" {
			at.ModOut, at.ModFinal = tmp.mod, final.mod
		}
		p := compat.PrepareAt(goCmd, modRoot, base, at)
		if p.Build.Overlay == "" {
			note = p.Note
			return false, nil
		}
		src := compatSource{Key: key, Modfile: base, ModfileSHA256: sha256Hex(modBytes), Overlay: p.Build.Overlay, MangosimMod: p.Build.Modfile, Replaced: repl}
		if sumBytes != nil {
			src.SumSHA256 = sha256Hex(sumBytes)
		}
		for _, m := range p.Applied {
			src.Applied = append(src.Applied, m.Path+"@"+m.Version)
		}
		js, err := json.MarshalIndent(src, "", "  ")
		if err != nil {
			return false, err
		}
		return true, os.WriteFile(filepath.Join(tmp.cache, "source.json"), append(js, '\n'), 0o644)
	}
	d := compatDirs{cache: filepath.Join(cacheParent, "compat-"+sha256Hex([]byte(key + "\x00" + modRoot))[:16])}
	gdir, made, gerr := moduleCompatDir(modRoot)
	var ok bool
	if gerr == nil {
		d.mod = filepath.Join(gdir, "compat-"+key)
		ok, err = compatEnvDirs(d, build)
		if err == nil && !ok && made {
			// nothing to patch: leave the module as it was
			os.Remove(filepath.Join(gdir, ".gitignore"))
			os.Remove(gdir)
		}
		if err == nil && ok && pruneCompatDirs(gdir, "compat-"+key) > 0 {
			r.note = fmt.Sprintf(envPrunedNote, filepath.Base(base), gdir)
		}
	}
	if gerr != nil || err != nil {
		why := gerr
		if why == nil {
			why = err
		}
		d = compatDirs{cache: d.cache + "-cache"}
		if ok, err = compatEnvDirs(d, build); err != nil {
			return r, err
		}
		if ok {
			r.note = fmt.Sprintf("compat overlay in %s, not in the module (%v): test binaries then depend on that path", d.cache, why)
		}
	}
	if !ok {
		if note != "" {
			r.note = "compat overlay not applied: " + note
		}
		return r, nil
	}
	dir := d.cache
	b, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil {
		return r, err
	}
	var got compatSource
	if err := json.Unmarshal(b, &got); err != nil {
		return r, fmt.Errorf("%s: %v", filepath.Join(dir, "source.json"), err)
	}
	r.dir = dir
	r.prep.Build = compat.Build{Overlay: got.Overlay, Modfile: got.MangosimMod}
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
	if uo := userOverlay(goflags, cwd); uo != "" {
		more = append(more, uo)
	}
	if len(more) > 0 {
		if r.merged, err = writeMergedOverlay(dir, got.Overlay, more...); err != nil {
			return r, err
		}
	}
	if got.MangosimMod != "" {
		r.gomod = me.gomod // the module the -modfile is for, whatever the base modfile was
	}
	return r, nil
}

// userOverlay is the -overlay of goflags (the caller's GOFLAGS), made
// absolute from cwd as the go command would, or "".
func userOverlay(goflags, cwd string) string {
	uo, _ := flagValue(goflags, "overlay")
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
