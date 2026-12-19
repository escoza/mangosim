package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.escoza.com/mangosim/host"
)

// ---- package snapshot ----

// execMount is the package directory snapshot every run starts from.
type execMount struct {
	files []host.File // the mount's preload files (host paths and contents), snapshot order
	sha   string      // sha256 over (path, kind, data) in order
	bytes int64       // total size of the snapshotted regular files, bytes; over execMountMax is an error
	// zoneSHA is the sha256 of the time zone database file, "" if none.
	zoneSHA string
	// warns are what the snapshot left out that the test may read natively
	// (a symlink that leads outside the package directory, is broken or
	// loops), for mangosim exec to print.
	warns []string
}

const execMountMax = 256 << 20

// A -trimpath test binary (what mangosim env builds) runs with its module
// root at execModuleDir and its time zone database at execVirtualZoneinfo,
// whatever the host paths are; the package directory is
// execModuleDir/<pkgRel> and PWD is that (execMountModule). A -trimpath
// binary whose module is over execMountMax, and every other binary, runs
// with its package directory at execVirtualDir instead (execMountPackage).
const (
	execVirtualDir      = "/mangosim/pkg"
	execVirtualZoneinfo = "/mangosim/zoneinfo.zip"
	execModuleDir       = "/mangosim/mod"
)

// execMountScope is what one mount covered: the whole module root around the
// package, or the package directory alone. A -trimpath binary gets the
// module root (execModuleDir, PWD execModuleDir/<pkgRel>); a module over
// execMountMax falls back to the package snapshot (execVirtualDir, the
// package directory as PWD) with one warning, and any binary without
// -trimpath always gets the package at its real path.
type execMountScope int

const (
	execMountPackage execMountScope = iota // the package directory alone, at its real path or execVirtualDir; no mount key in the trace header
	execMountModule                        // the whole module root, at execModuleDir for a -trimpath binary; header mount=module
)

// headerVal is the value the trace header's mount key holds for the scope:
// "" for the package scope, so a header without the key is a package
// snapshot and headers recorded before the module mount replay as before,
// "module" for the module scope.
func (s execMountScope) headerVal() string {
	if s == execMountModule {
		return "module"
	}
	return ""
}

// parseMountScope is the header's mount key as a scope (R3: the one parse,
// at the edge): "" is the package scope and "module" the module scope; any
// other value is refused by name, so a later mangosim's new value is never
// replayed as if it were a package snapshot.
func parseMountScope(v string) (execMountScope, error) {
	switch v {
	case "":
		return execMountPackage, nil
	case execMountModule.headerVal():
		return execMountModule, nil
	}
	return execMountPackage, fmt.Errorf("unknown mount %q in the trace header", v)
}

// execMountTooBig is snapshotDir's refusal of a tree over execMountMax: what
// it walks does not fit on the simulated disk. A package snapshot hands it to
// the caller (exit 2, as before); a module snapshot's caller falls back to
// the package directory with a warning (execMountFor).
type execMountTooBig struct {
	root string // the tree that went over the limit, named in the message
	kind string // "package directory" or "module root": what root is
}

func (e *execMountTooBig) Error() string {
	return fmt.Sprintf("%s %s is over %d MiB; mangosim exec copies it onto the simulated disk", e.kind, e.root, execMountMax>>20)
}

// execMountFor is the mount a run starts from: the tree at root placed at
// guestRoot, at scope. A module tree over execMountMax falls back to the
// package directory at pkgDir, placed at pkgGuest (the virtual package
// directory for a -trimpath binary, its real path for any other), with one
// warning in the mount's warns (what the snapshot left out: the rest of the
// module); a package tree over it is the caller's error, as before. scope
// comes back: the caller's, or execMountPackage after a fallback.
func execMountFor(scope execMountScope, root, guestRoot, pkgDir, pkgGuest, zoneinfo, zoneGuest string) (*execMount, execMountScope, error) {
	m, err := snapshotDir(root, guestRoot, scope == execMountModule, pkgDir, zoneinfo, zoneGuest)
	if err == nil || scope == execMountPackage {
		return m, scope, err
	}
	var big *execMountTooBig
	if !errors.As(err, &big) {
		return nil, scope, err
	}
	pkg, ferr := snapshotDir(pkgDir, pkgGuest, false, pkgDir, zoneinfo, zoneGuest)
	if ferr != nil {
		return nil, execMountPackage, ferr
	}
	pkg.warns = append(pkg.warns, fmt.Sprintf("the module root %s is over %d MiB; mounting the package directory %s alone, so a file the test reads outside it is still not on the simulated disk", root, execMountMax>>20, pkgDir))
	return pkg, execMountPackage, nil
}

const execNoTrimpathWarning = `mangosim exec: warning: the test binary was not built with -trimpath, so its bytes,
  stack traces and working directory hold this checkout's path and GOROOT, and
  the same seed will not give the same trace from another checkout or machine.
  Build it with eval "$(mangosim env)" (which sets -trimpath), or add -trimpath
  to go test.
`

// execNoEnvWarning is what mangosim exec prints on stderr when the shell
// shows no mangosim env at all (noMangosimEnv): the binary was built with the
// stock go command, so none of the overlays apply, and the run still goes
// ahead, so the step is named rather than refused. A listing run prints none
// (planGuest): it runs no test, so no overlay is missed.
const execNoEnvWarning = `mangosim exec: warning: this shell shows no mangosim env (no eval "$(mangosim env)"), so this binary was built without the standard-library overlays and any module compat overlay, and the run goes ahead without them: run eval "$(mangosim env)" in this shell, then re-run go test`

// execNotFastWarning is printed (with the reason) when the test binary
// cannot take the Fast path (host.FastErr), by execSteps once the module has
// loaded: a module that does not load gets no results, slower or not.
const execNotFastWarning = `mangosim exec: warning: the test binary cannot take the fast path (%v),
  so every seed compiles and instantiates it afresh: the same results, several
  times slower.
`

// wasmMagic opens every wasm module.
const wasmMagic = "\x00asm"

// errNotWasm is what mangosim exec says of a test binary that is not a wasm
// module (a native one: go test ran without GOOS=wasip1 GOARCH=wasm), before
// anything else is said about it.
var errNotWasm = errors.New(`not a wasm module; build with GOOS=wasip1 GOARCH=wasm, for example eval "$(mangosim env)"`)

// readWasm reads the test binary at path. A file that cannot be read keeps its
// own error; one whose first four bytes are not the wasm magic (a shorter file
// has none) is errNotWasm.
func readWasm(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(b, []byte(wasmMagic)) {
		return nil, errNotWasm
	}
	return b, nil
}

// wasmTrimpath reports whether wasm was built with -trimpath, from the build
// settings the go command records in every binary.
func wasmTrimpath(wasm []byte) bool {
	return bytes.Contains(wasm, []byte("build\t-trimpath=true\n"))
}

// snapshotDir copies dir (recursively, lexical order, regular files and
// directories, and what a symlink inside dir points to; other symlinks are
// left out with a warning in warns) plus an empty /tmp, an /etc/hosts that
// names the guest (wasip1 at the node's 10.0.0.1, so its own hostname
// resolves to a non-loopback address) and an /etc/nsswitch.conf with
// `hosts: files` (the resolver answers from files alone, so an unknown name
// is `no such host` without a DNS query), and, if zoneinfo is not "", that
// file (read from zoneinfo, placed at zoneGuest, last) into a preload
// list. Directory order and contents are canonical, so the same checkout
// gives the same runs on any machine.
//
// The files are placed at their host paths, or, when guestDir is not dir,
// under guestDir (a path-independent build, see wasmTrimpath). pkgDir is the
// package directory the walk is for: when it is not dir itself, dir is the
// module root around it (execMountModule, whatever path the files land at),
// module says the walk root is the module root around the package
// (execMountModule): node_modules directories are skipped with the rest of
// snapshotSkips' set, a symlink's "outside" is the module root, and over
// execMountMax the walk fails with execMountTooBig for execMountFor to fall
// back on (a package snapshot's over-limit is the caller's error). pkgDir is
// the package directory the walk is for: a skipped symlink is warned about
// only when it is below pkgDir, the tree this run's test reads — a warning
// for every link of a whole checkout would name other packages' fixtures on
// every run.
func snapshotDir(dir, guestDir string, module bool, pkgDir, zoneinfo, zoneGuest string) (*execMount, error) {
	outsideKind := "the package directory"
	if module {
		outsideKind = "the module root"
	}
	if pkgDir == "" {
		pkgDir = dir
	}
	m := &execMount{}
	h := sha256.New()
	add := func(f host.File) {
		m.files = append(m.files, f)
		fmt.Fprintf(h, "%s\x00%v\x00%d\x00", f.Path, f.Dir, len(f.Data))
		h.Write(f.Data)
	}
	add(host.File{Path: "/tmp", Dir: true})
	// Go's resolver on wasip1 reads /etc/hosts; without it "localhost" does
	// not resolve and Listen("tcp", "localhost:0") fails. The wasip1 lines
	// give os.Hostname() (= "wasip1") the node's own address, 10.0.0.1 first
	// (a framework advertising its address takes the first non-loopback one),
	// and the nsswitch file keeps the resolver files-only: no DNS query is
	// ever opened, so an unknown name is "no such host" (IsNotFound), not the
	// "write udp ...: connection reset by peer" the fallback server answered.
	add(host.File{Path: "/etc/hosts", Data: []byte("127.0.0.1 localhost\n::1 localhost\n10.0.0.1 wasip1\n127.0.0.1 wasip1\n")})
	add(host.File{Path: "/etc/nsswitch.conf", Data: []byte("hosts: files\n")})
	tooBig := func() *execMountTooBig {
		kind := "package directory"
		if module {
			kind = "module root"
		}
		return &execMountTooBig{root: dir, kind: kind}
	}
	addFile := func(src, gp string, size int64) error {
		// The size first (the walk's Stat already has it): a module holding
		// one multi-GiB file must not be read whole to be refused, and go
		// test ./... runs packages in parallel. A file that grows past the
		// limit between the Stat and the read is caught by the check below.
		if m.bytes+size > execMountMax {
			return tooBig()
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if m.bytes += int64(len(b)); m.bytes > execMountMax {
			return tooBig()
		}
		add(host.File{Path: gp, Data: b})
		return nil
	}
	realDir, rerr := filepath.EvalSymlinks(dir)
	if rerr != nil {
		realDir = dir
	}
	// walk copies the tree at src to gsrc; locs are the real directories that
	// hold the directory links being followed (empty at the top).
	var walk func(src, gsrc string, locs []string) error
	walk = func(src, gsrc string, locs []string) error {
		return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			gp := p
			if gsrc != src {
				rel, rerr := filepath.Rel(src, p)
				if rerr != nil {
					return rerr
				}
				gp = path.Join(gsrc, filepath.ToSlash(rel))
			}
			if d.IsDir() {
				if p != src && snapshotSkips(d.Name(), module) {
					return filepath.SkipDir
				}
				add(host.File{Path: gp, Dir: true})
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				// A symlink inside the tree being copied is copied as what it
				// points to (natively the test reads through it); one that
				// leads outside it (the package directory, or the module root in
				// a module snapshot), leads into .git, mangosim-out or
				// .mangosim, is broken, points at something that is neither a
				// regular file nor a directory, loops back into the tree being
				// copied, or whose target or the directory holding it cannot be
				// read when the walk reaches it is left out, with a warning (BH9).
				name := strings.TrimPrefix(gp, gsrc+"/")
				if rel, rerr := filepath.Rel(guestDir, gp); rerr == nil && !strings.HasPrefix(rel, "..") {
					name = filepath.ToSlash(rel)
				}
				dest, _ := os.Readlink(p)
				skip := func(why string) error {
					// A link the package under test could read is warned
					// about (BH9); one elsewhere in the module is not this
					// run's business.
					if pathWithin(pkgDir, p) {
						m.warns = append(m.warns, fmt.Sprintf("skipped symlink %s -> %s: %s, so it is not on the simulated disk", name, dest, why))
					}
					return nil
				}
				t, terr := filepath.EvalSymlinks(p)
				if terr != nil {
					return skip("broken (" + terr.Error() + ")")
				}
				if !pathWithin(realDir, t) {
					return skip("it leads outside " + outsideKind)
				}
				if !execInSnapshot(realDir, t, module) {
					// .git, mangosim-out and .mangosim are not copied; a link into
					// them would copy files that change from run to run, and
					// the run's own replay would be refused.
					return skip("it leads into a directory the snapshot skips (.git, mangosim-out, .mangosim)")
				}
				fi, serr := os.Stat(t)
				switch {
				case serr != nil:
					return skip(serr.Error())
				case fi.Mode().IsRegular():
					return addFile(t, gp, fi.Size())
				case !fi.IsDir():
					return skip("not a regular file or a directory")
				}
				loc, lerr := filepath.EvalSymlinks(filepath.Dir(p))
				if lerr != nil {
					return skip(lerr.Error())
				}
				locs := append(locs[:len(locs):len(locs)], loc)
				if linkLoops(t, locs) {
					return skip("it loops back to a directory being copied")
				}
				return walk(t, gp, locs)
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			return addFile(p, gp, info.Size())
		})
	}
	err := walk(dir, guestDir, nil)
	if err == nil && zoneinfo != "" {
		// After the walk, so the package files keep their inode numbers.
		var b []byte
		if b, err = os.ReadFile(zoneinfo); err == nil {
			add(host.File{Path: zoneGuest, Data: b})
			zs := sha256.Sum256(b)
			m.zoneSHA = hex.EncodeToString(zs[:])
		}
	}
	m.sha = hex.EncodeToString(h.Sum(nil))
	return m, err
}

// execOutDir is the package's report directory: <root>/<pkg>, where root is
// MANGOSIM_OUT (default <modRoot>/mangosim-out/exec), so the packages of one
// go test ./... run with one MANGOSIM_OUT never share a trace or report path.
// root must be absolute, since go test runs mangosim exec in the package
// directory dir, not where the user ran go test (and sets PWD to dir too, so
// that directory is unknown here), and it must not be in the run's snapshot:
// a trace written there would change the next snapshot, and the replay of
// the run's own trace would be refused. module says the run mounts the whole
// module root (execMountModule), so the snapshot the refusal guards is the
// module root's, not the package directory's.
func execOutDir(root, modRoot, dir, pkg string, module bool) (string, error) {
	if root == "" {
		root = filepath.Join(modRoot, "mangosim-out", "exec")
	} else if !filepath.IsAbs(root) {
		return "", fmt.Errorf("MANGOSIM_OUT=%q is a relative path: go test runs mangosim exec in the package directory %s, so it would resolve there, not where you ran go test; use an absolute path (MANGOSIM_OUT=\"$PWD/%s\")", root, dir, root)
	}
	root = filepath.Clean(root)
	hold, kind := dir, "the package directory"
	if module {
		hold, kind = modRoot, "the module root"
	}
	if execInSnapshot(hold, root, module) {
		// The default root is accepted from every package directory of the
		// module: a mangosim-out directory is not copied onto the disk
		// (snapshotSkips), and from a subpackage the path leaves dir.
		return "", fmt.Errorf("MANGOSIM_OUT=%q is inside %s %s, which mangosim exec copies onto the simulated disk: its traces would change the next run's disk and their replays would be refused; use a directory outside it, or under a mangosim-out directory; MANGOSIM_OUT=%s, the default, would do", root, kind, hold, filepath.Join(modRoot, "mangosim-out", "exec"))
	}
	return filepath.Join(root, filepath.FromSlash(pkg)), nil
}

// writeWasmCopy makes p hold wasm, the test binary that the run's replay
// commands point at. A file already there is kept only if it is the binary:
// one that a killed or out-of-space run left truncated would otherwise stay,
// and every replay of the package's traces would be refused (the build
// differs). The copy is written to a temporary file and renamed, so p is
// never a partial binary.
func writeWasmCopy(p string, wasm []byte) error {
	if b, err := os.ReadFile(p); err == nil && bytes.Equal(b, wasm) {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp*")
	if err != nil {
		return err
	}
	_, err = f.Write(wasm)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// pathWithin reports whether p is root or below it.
func pathWithin(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// linkLoops reports whether following a directory link to t would loop: some
// directory in locs (the real directories that hold the links being followed)
// is t or below it, so t contains the link, directly or through a chain of
// links. A link to a strict ancestor (sub/up -> ..) is such a loop; comparing
// for equality only would copy the tree again and again, without end.
func linkLoops(t string, locs []string) bool {
	for _, l := range locs {
		if pathWithin(t, l) {
			return true
		}
	}
	return false
}

// execInSnapshot reports whether snapshotDir(dir, ..., module) would copy
// path p: p is dir or below it, and not under a directory the snapshot
// skips.
func execInSnapshot(dir, p string, module bool) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	for _, c := range strings.Split(rel, string(filepath.Separator)) {
		if snapshotSkips(c, module) {
			return false
		}
	}
	return true
}

// snapshotHolds reports whether snapshotDir(dir, ..., module) would copy the
// existing path p, with the symlinks of both resolved (execInSnapshot over
// filepath.EvalSymlinks of their absolute forms; an unresolvable path is used
// as given).
func snapshotHolds(dir, p string, module bool) bool {
	return execInSnapshot(realPath(dir), realPath(p), module)
}

// realPath is p made absolute with its symlinks resolved, or p as given when
// either fails.
func realPath(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(a); err == nil {
		return r
	}
	return a
}

// snapshotSkips reports whether snapshotDir skips a directory named name
// (below the walk root itself). module adds node_modules to the set: only a
// module snapshot walks far enough to meet one, a Go test never reads it,
// and it is often hundreds of MiB.
func snapshotSkips(name string, module bool) bool {
	// .mangosim holds mangosim env's module copies (compatSubdir), which the guest
	// does not need, and which may change under the walk.
	return name == ".git" || name == "mangosim-out" || name == compatSubdir || (module && name == "node_modules")
}
