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

// A -trimpath test binary (what mangosim env builds) runs with its package
// directory at execVirtualDir and its time zone database at
// execVirtualZoneinfo, whatever the host paths are.
const (
	execVirtualDir      = "/mangosim/pkg"
	execVirtualZoneinfo = "/mangosim/zoneinfo.zip"
)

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
// directories, and what a symlink inside dir points to, no .git, mangosim-out or
// .mangosim; other symlinks are left out with a warning in warns) plus an empty /tmp, a
// localhost-only /etc/hosts and, if zoneinfo is not "", that file (read from
// zoneinfo, placed at zoneGuest, last) into a preload list. Directory order and
// contents are
// canonical, so the same checkout gives the same runs on any machine.
//
// The files are placed at their host paths, or, when guestDir is not dir,
// under guestDir (a path-independent build, see wasmTrimpath).
func snapshotDir(dir, guestDir, zoneinfo, zoneGuest string) (*execMount, error) {
	m := &execMount{}
	h := sha256.New()
	add := func(f host.File) {
		m.files = append(m.files, f)
		fmt.Fprintf(h, "%s\x00%v\x00%d\x00", f.Path, f.Dir, len(f.Data))
		h.Write(f.Data)
	}
	add(host.File{Path: "/tmp", Dir: true})
	// Go's resolver on wasip1 reads /etc/hosts; without it "localhost" does
	// not resolve and Listen("tcp", "localhost:0") fails.
	add(host.File{Path: "/etc/hosts", Data: []byte("127.0.0.1 localhost\n::1 localhost\n")})
	addFile := func(src, gp string) error {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if m.bytes += int64(len(b)); m.bytes > execMountMax {
			return fmt.Errorf("package directory %s is over %d MiB; mangosim exec copies it onto the simulated disk", dir, execMountMax>>20)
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
				if p != src && snapshotSkips(d.Name()) {
					return filepath.SkipDir
				}
				add(host.File{Path: gp, Dir: true})
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				// A symlink inside the package directory is copied as what it
				// points to (natively the test reads through it); one that
				// leads outside it, leads into .git, mangosim-out or .mangosim, is
				// broken, points at something that is neither a regular file
				// nor a directory, loops back into the tree being copied, or
				// whose target or the directory holding it cannot be read
				// when the walk reaches it is left out, with a warning (BH9).
				name := strings.TrimPrefix(gp, gsrc+"/")
				if rel, rerr := filepath.Rel(guestDir, gp); rerr == nil && !strings.HasPrefix(rel, "..") {
					name = filepath.ToSlash(rel)
				}
				dest, _ := os.Readlink(p)
				skip := func(why string) error {
					m.warns = append(m.warns, fmt.Sprintf("skipped symlink %s -> %s: %s, so it is not on the simulated disk", name, dest, why))
					return nil
				}
				t, terr := filepath.EvalSymlinks(p)
				if terr != nil {
					return skip("broken (" + terr.Error() + ")")
				}
				if !pathWithin(realDir, t) {
					return skip("it leads outside the package directory")
				}
				if !execInSnapshot(realDir, t) {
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
					return addFile(t, gp)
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
			return addFile(p, gp)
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
// that directory is unknown here), and it must not be in dir's snapshot: a
// trace written there would change the next snapshot, and the replay of the
// run's own trace would be refused.
func execOutDir(root, modRoot, dir, pkg string) (string, error) {
	if root == "" {
		root = filepath.Join(modRoot, "mangosim-out", "exec")
	} else if !filepath.IsAbs(root) {
		return "", fmt.Errorf("MANGOSIM_OUT=%q is a relative path: go test runs mangosim exec in the package directory %s, so it would resolve there, not where you ran go test; use an absolute path (MANGOSIM_OUT=\"$PWD/%s\")", root, dir, root)
	}
	root = filepath.Clean(root)
	if execInSnapshot(dir, root) {
		// The default root is accepted from every package directory of the
		// module: a mangosim-out directory is not copied onto the disk
		// (snapshotSkips), and from a subpackage the path leaves dir.
		return "", fmt.Errorf("MANGOSIM_OUT=%q is inside the package directory %s, which mangosim exec copies onto the simulated disk: its traces would change the next run's disk and their replays would be refused; use a directory outside it, or under a mangosim-out directory; MANGOSIM_OUT=%s, the default, would do", root, dir, filepath.Join(modRoot, "mangosim-out", "exec"))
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

// execInSnapshot reports whether snapshotDir(dir, ...) would copy path p: p is
// dir or below it, and not under a directory the snapshot skips.
func execInSnapshot(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	for _, c := range strings.Split(rel, string(filepath.Separator)) {
		if snapshotSkips(c) {
			return false
		}
	}
	return true
}

// snapshotHolds reports whether snapshotDir(dir, ...) would copy the existing
// path p, with the symlinks of both resolved (execInSnapshot over
// filepath.EvalSymlinks of their absolute forms; an unresolvable path is used
// as given).
func snapshotHolds(dir, p string) bool {
	return execInSnapshot(realPath(dir), realPath(p))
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
// (below the package directory itself).
func snapshotSkips(name string) bool {
	// .mangosim holds mangosim env's module copies (compatSubdir), which the guest
	// does not need, and which may change under the walk.
	return name == ".git" || name == "mangosim-out" || name == compatSubdir
}
