package compat

// The overlay writers: the Build the go command is given, the layouts, the
// Write and WriteGuest entries into them, and the writeFound/writeEdits pair
// that turns resolved entries into the overlay JSON, the modfile's replace
// directives and the files/ tree. compat.go holds the module table, its
// lookup and the resolve that feeds them.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Build is what Write produced: pass both to the go command,
//
//	go build -modfile=<Modfile> -overlay=<Overlay> ...
type Build struct {
	Overlay string // overlay JSON
	Modfile string // the build's modfile plus replace directives to the modules the overlay patches (its .sum next to it)
}

// layout is where a build finds the modules that the overlay patches. The go
// command ignores overlays of files in the module cache (it reads them
// through its module index), so the build replaces each such module with a
// directory outside the cache.
type layout int

const (
	// copies: real copies under out (Write, Prepare). Every go command
	// works with them, go test and go vet included, but the go command
	// records a directory replacement's path in the binary's build info
	// (-trimpath leaves it), so the binary depends on out.
	copies layout = iota
	// virtual: directories under VirtualRoot that exist only in the
	// overlay (WriteGuest, PrepareGuest), for a guest's go build.
	virtual
	// vendored: the module directories are the ones the build uses (a
	// vendor tree, which the go command lets an overlay edit).
	vendored
)

// VirtualRoot is the directory, which must not exist on disk, under which
// WriteGuest and PrepareGuest place the modules the build uses through
// replace directives:
//
//   - VirtualRoot/mod/<module>@<version>/: each supported module, its
//     every file mapped by the overlay to the upstream file in the module
//     cache, or to our edited version of it.
//   - VirtualRoot/replace/<module>@<version>/: each module that the build
//     list replaces with a directory given by an absolute path, its files
//     mapped to that directory's.
//
// The go command records a directory replacement's path in the binary's
// build info, and -trimpath leaves it there. A fixed virtual path instead of
// one under out (or wherever the replaced tree lives) keeps a guest the same
// for any out directory, checkout path and module cache location, and so
// the data addresses that a panic stack in its trace prints.
//
// Only go build and go list can use such a build: go test and go vet run vet
// in the directory of every package they build, which for these packages
// does not exist on disk (chdir: no such file or directory). Use Write or
// Prepare for those.
const VirtualRoot = "/mangosim-compat-virtual"

// Write resolves the build list (see Resolve) and writes, under out:
//
//   - mod/<module>@<version>/: a pristine copy of each supported module.
//     The build uses these copies through replace directives; the upstream
//     bytes are not changed, the edits come only through the overlay.
//   - files/...: our versions of the edited files, and overlay.json mapping
//     the copies' paths to them.
//   - mangosim.mod and mangosim.sum: modfile (go.mod if empty) plus the replaces.
//
// tests includes the edits only `go test` of the modules themselves needs.
// The build info of a binary built this way names the copies, so the binary
// depends on out. WriteGuest is the variant for a guest's go build whose
// bytes do not.
func Write(goCmd, dir, modfile, out string, tests bool) (Build, error) {
	return write(goCmd, dir, modfile, out, tests, copies)
}

// WriteGuest is Write for a guest's `go build -trimpath`, whose bytes then do
// not depend on out, on the checkout path or on the module cache location:
// it copies nothing, and replaces the supported modules, and every module
// that the build list replaces with a directory by absolute path, with
// directories under VirtualRoot that exist only in the overlay. go test and
// go vet cannot use the result (see VirtualRoot).
//
// The overlay lists the files of the replaced modules as they are when
// WriteGuest runs: a file added to or removed from a directory that the build
// list replaces with an absolute path needs a new WriteGuest (edits to its
// files do not).
func WriteGuest(goCmd, dir, modfile, out string, tests bool) (Build, error) {
	return write(goCmd, dir, modfile, out, tests, virtual)
}

func write(goCmd, dir, modfile, out string, tests bool, l layout) (Build, error) {
	found, _, dirs, _, err := resolve(goCmd, dir, modfile, true, Settings{}, Scope{})
	if err != nil {
		return Build{}, err
	}
	return writeFound(goCmd, dir, modfile, Place{Out: out}, tests, found, dirs, l)
}

// Place is where PrepareAt writes, and the paths its results name, for a
// caller that renames each directory it writes to its final name once
// PrepareAt returns, so that the final directories appear whole or not at
// all.
type Place struct {
	// Out is where the modfile (mangosim.mod, mangosim.sum), our files (files/)
	// and overlay.json are written; Final is where the results say they
	// are ("" for Out).
	Out, Final string
	// ModOut is where the module copies (mod/<module>@<version>/) are
	// written, ModFinal where the replace directives and the overlay say
	// they are ("" for Out and Final). When ModFinal (or Final) is under the
	// module directory, the replace directives are relative to it.
	ModOut, ModFinal string
}

// resolved is p with every path absolute and every default filled in, and
// whether the replaces are relative to dir (absolute).
func (p Place) resolved(dir string) (Place, bool, error) {
	var err error
	if p.Final == "" {
		p.Final = p.Out
	}
	if p.ModOut == "" {
		p.ModOut, p.ModFinal = p.Out, p.Final
	} else if p.ModFinal == "" {
		p.ModFinal = p.ModOut
	}
	for _, f := range []*string{&p.Out, &p.Final, &p.ModOut, &p.ModFinal} {
		if *f, err = filepath.Abs(*f); err != nil {
			return p, false, err
		}
	}
	return p, within(dir, p.ModFinal), nil
}

// within reports whether p is dir or under it (both absolute and clean).
func within(dir, p string) bool {
	r, err := filepath.Rel(dir, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}

// writeFound writes the overlay for found in layout l. With l virtual it maps
// dirs under VirtualRoot too; the other layouts leave dirs alone. A vendored
// build edits the module directories in place and has no modfile, and so does
// the module under test (Module.main) in every layout: its files are overlaid
// where they are, and it gets no copy, no virtual mapping and no replace
// directive.
//
// at says where (see Place): the results name the final paths of what is
// written, and the copies layout's replace directives are relative to dir
// when the copies are under it (a vendor tree has no replaces).
func writeFound(goCmd, dir, modfile string, at Place, tests bool, found map[*Module]string, dirs []dirRepl, l layout) (Build, error) {
	var bd Build
	var err error
	if dir, err = filepath.Abs(dir); err != nil {
		return bd, err
	}
	at, rel, err := at.resolved(dir)
	if err != nil {
		return bd, err
	}
	rel = rel && l == copies && at.ModOut != at.Out // only PrepareAt's own copies
	out := at.Out
	// named is the path the result gives for p, a path written under from.
	named := func(from, to, p string) string {
		r, _ := filepath.Rel(from, p)
		return filepath.Join(to, r)
	}
	vendoredTree := l == vendored
	vroot := filepath.FromSlash(VirtualRoot)
	if l == virtual {
		if _, err := os.Lstat(vroot); err == nil {
			return bd, fmt.Errorf("compat: %s exists on disk; the overlay's modules would be merged with its files", vroot)
		}
	} else {
		dirs = nil
	}
	for _, sub := range []string{filepath.Join(at.ModOut, "mod"), filepath.Join(out, "files")} {
		if err := os.RemoveAll(sub); err != nil {
			return bd, err
		}
	}
	if modfile == "" {
		modfile = "go.mod"
	}
	if !filepath.IsAbs(modfile) {
		modfile = filepath.Join(dir, modfile)
	}
	// A modfile is written for what the build does not find where it is: a
	// module copied or mapped elsewhere, or (in the guest layout) a directory
	// replace. Only the module under test overlaid needs none of them.
	writeMod := !vendoredTree && len(dirs) > 0
	for m := range found {
		writeMod = writeMod || !vendoredTree && !m.main && !(m.dir != nil && l != virtual)
	}
	modOut := "" // the modfile, as written
	if writeMod {
		modOut = filepath.Join(out, "mangosim.mod")
		bd.Modfile = named(out, at.Final, modOut)
		if err := copyFile(modfile, modOut); err != nil {
			return bd, err
		}
		if err := copyFile(strings.TrimSuffix(modfile, ".mod")+".sum", filepath.Join(out, "mangosim.sum")); err != nil && !os.IsNotExist(err) {
			return bd, err
		}
	}
	repl := map[string]string{}
	// put writes our version of rel in the copy cp and maps it in the overlay.
	put := func(cp, base, rel string, b []byte) error {
		dst := filepath.Join(out, "files", filepath.FromSlash(base), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
		repl[filepath.Join(cp, filepath.FromSlash(rel))] = named(out, at.Final, dst)
		return nil
	}
	mods := make([]*Module, 0, len(found))
	for m := range found {
		mods = append(mods, m)
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Path < mods[j].Path })
	edit := []string{"mod", "edit", "-modfile=" + modOut}
	for _, m := range mods {
		modDir := found[m]
		base := m.Path + "@" + m.Version
		cp := modDir // where the build sees the module (a named path)
		w := modDir  // where its files are written
		if here := vendoredTree || m.main || (m.dir != nil && l != virtual); !here {
			if l == virtual {
				cp = filepath.Join(vroot, "mod", filepath.FromSlash(base))
				if err := mapTree(modDir, cp, repl); err != nil {
					return bd, err
				}
			} else {
				w = filepath.Join(at.ModOut, "mod", filepath.FromSlash(base))
				cp = named(at.ModOut, at.ModFinal, w)
				if err := copyTree(modDir, w); err != nil {
					return bd, err
				}
			}
			if _, err := os.Stat(filepath.Join(modDir, "go.mod")); err != nil {
				// a pre-modules release (boltdb/bolt v1.3.1): a directory
				// replacement needs a go.mod, as the module cache synthesises one
				gomod := []byte("module " + m.Path + "\n")
				if l == virtual {
					err = put(cp, base, "go.mod", gomod)
				} else {
					err = os.WriteFile(filepath.Join(w, "go.mod"), gomod, 0o644)
				}
				if err != nil {
					return bd, err
				}
			}
			target := cp
			if rel {
				r, _ := filepath.Rel(dir, cp)
				target = "./" + filepath.ToSlash(r)
			}
			edit = append(edit, "-replace="+m.Path+"@"+m.req()+"="+target)
		}
		if err := writeEdits(m, modDir, cp, base, tests, put); err != nil {
			return bd, err
		}
	}
	if writeMod {
		for _, r := range dirs {
			v := filepath.Join(vroot, "replace", filepath.FromSlash(r.Path+"@"+r.Version))
			if err := mapTree(r.Dir, v, repl); err != nil {
				return bd, err
			}
			// version-specific, so it outranks the build list's own replace
			// of the module whether that one names a version or not
			edit = append(edit, "-replace="+r.Path+"@"+r.Version+"="+v)
		}
		if len(edit) > 3 { // nothing to replace (no module to patch): go mod edit wants a flag
			cmd := exec.Command(goCmd, edit...)
			cmd.Dir = dir
			if b, err := cmd.CombinedOutput(); err != nil {
				return bd, fmt.Errorf("go mod edit: %v\n%s", err, b)
			}
		}
	}
	js, err := json.MarshalIndent(struct {
		Replace map[string]string // go build -overlay JSON: original file path -> replacement file path
	}{repl}, "", "  ")
	if err != nil {
		return bd, err
	}
	bd.Overlay = named(out, at.Final, filepath.Join(out, "overlay.json"))
	return bd, os.WriteFile(filepath.Join(out, "overlay.json"), js, 0o644)
}

// writeEdits writes, through put, the overlay's version of every file entry
// m edits in the module whose upstream bytes are in modDir, as the build sees
// the module at cp (base names them): the Add files, the Replace files and
// the retagged Retag files, after checking every Pin, Replace and Retag
// against the upstream bytes. A _test.go Retag is written when tests is set
// (go test compiles them) or m is the module under test, whose tests are the
// ones run.
func writeEdits(m *Module, modDir, cp, base string, tests bool, put func(cp, base, rel string, b []byte) error) error {
	for _, rel := range m.Add {
		if _, err := os.Stat(filepath.Join(modDir, filepath.FromSlash(rel))); err == nil {
			return fmt.Errorf("%s/%s: upstream has this file now; the overlay would replace it", base, rel)
		}
		b, err := fs.ReadFile(overlayFiles, path.Join("_overlay", m.src(), rel))
		if err != nil {
			return err
		}
		if err := put(cp, base, rel, b); err != nil {
			return err
		}
	}
	for rel, want := range m.Pin {
		up, err := os.ReadFile(filepath.Join(modDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if sum(up) != want {
			return fmt.Errorf("%s/%s: upstream sha256 %s, want %s", base, rel, sum(up), want)
		}
	}
	for rel, want := range m.Replace {
		up, err := os.ReadFile(filepath.Join(modDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if sum(up) != want {
			return fmt.Errorf("%s/%s: upstream sha256 %s, want %s", base, rel, sum(up), want)
		}
		b, err := fs.ReadFile(overlayFiles, path.Join("_overlay", m.src(), rel))
		if err != nil {
			return err
		}
		if err := put(cp, base, rel, b); err != nil {
			return err
		}
	}
	for rel, rt := range m.Retag {
		if rt.Test && !tests && !m.main {
			continue
		}
		up, err := os.ReadFile(filepath.Join(modDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if sum(up) != rt.SHA256 {
			return fmt.Errorf("%s/%s: upstream sha256 %s, want %s", base, rel, sum(up), rt.SHA256)
		}
		b, err := retag(up, rt)
		if err != nil {
			return fmt.Errorf("%s/%s: %v", base, rel, err)
		}
		if err := put(cp, base, rel, b); err != nil {
			return err
		}
	}
	return nil
}
