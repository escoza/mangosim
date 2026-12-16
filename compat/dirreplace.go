package compat

// A dependency that a replace directive swaps for a local directory (etcd's
// server module builds client/pkg/v3 from ../client/pkg) is a tree no go.sum
// vouches for, as the module under test is: it gets the overlay of the entry
// whose structural check passes on it (treeMatch), in place through -overlay.
// Nothing is copied, nothing is fetched and no file of the directory changes.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// dirReplace is the directory a replace directive swapped for a dependency
// whose entry applies to it in place (Module.dir).
type dirReplace struct {
	target string // the replacement as the go command names it: relative to the module root, or absolute
	dir    string // the absolute directory
}

// replacedBy is the entry that applies to module path, which the build list
// selects at version and a replace directive swaps for rpath at rversion
// ("" for a directory), or nil and why none does. Only a replacement by the
// same module at another version is upstream code that an entry can pin (the
// go.sum checks it as any other version), so only that one is looked up, at
// the replacement's version; a fork is never overlaid, and a directory goes
// to dirReplaced.
func replacedBy(path, version, rpath, rversion string) (*Module, string, error) {
	if rversion == "" {
		return nil, "the replacement is a directory, not the upstream module", nil
	}
	if rpath != path {
		return nil, "the replacement is another module (a fork), not the upstream one; overlays apply to upstream only", nil
	}
	m, _, err := lookup(path, rversion)
	if err != nil || m == nil {
		return nil, "compat has an overlay for " + supported(path) + " only, not for the replacement's " + rversion, err
	}
	c := *m
	if c.Version != version {
		c.required = version
	}
	return &c, "", nil
}

// dirReplaced is the entry that applies in place to the directory that the
// replace directive of m (a dependency of the module in dir) swaps it for:
// the entry, that directory (absolute) and "", or nil, "" and why none does.
// The directory gets an overlay only when it is the module at a version an
// entry covers: its go.mod must declare m.Path (the go command lists a
// directory that declares another module without complaint, and builds its
// files under m.Path all the same), and treeMatch must prove, as it does for
// the module under test, that the entry's pinned files are there, byte for
// byte.
func dirReplaced(goCmd, dir string, m *listed, s Settings) (*Module, string, string) {
	rDir := m.Replace.Dir
	if rDir == "" {
		rDir = m.Replace.Path
	}
	if !filepath.IsAbs(rDir) {
		rDir = filepath.Join(dir, rDir)
	}
	mod, err := modModulePath(goCmd, filepath.Join(rDir, "go.mod"))
	switch {
	case err != nil:
		return nil, "", "the replacement is a directory whose go.mod cannot be read (" + err.Error() + ")"
	case mod == noGoMod:
		return nil, "", "the replacement is a directory with no go.mod, so there is no module path to check it by (the go command refuses a directory replacement without one)"
	case mod == "":
		return nil, "", "the replacement is a directory whose go.mod declares no module"
	case mod != m.Path:
		return nil, "", fmt.Sprintf("the replacement is a directory whose go.mod declares the module %s, not %s; an overlay applies to a directory only as the module the replace directive names", mod, m.Path)
	}
	e, why := treeMatch(m.Path, rDir, s)
	if e == nil {
		return nil, "", dirReplaceNote(m.Path, m.Version, m.Replace.Path, supported(m.Path), why)
	}
	c := *e
	if c.AnyVersion {
		c.Version = m.Version // the build list's, as at() names it for a dependency
	}
	c.required, c.dir = m.Version, &dirReplace{target: m.Replace.Path, dir: rDir}
	return &c, rDir, ""
}

// dirReplaceNote is why no overlay applies to the directory a replace directive
// swaps path@version for: why the closest entry (why, from treeMatch) did not
// match, the replace line, and the two ways around it.
func dirReplaceNote(path, version, target, supported, why string) string {
	return fmt.Sprintf("the replacement is a directory whose files are those of no covered version (%s); remove the replace directive (replace %s => %s) to build the upstream %s@%s, or make the directory's files those of a covered version (%s)", why, path, target, path, version, supported)
}

// inPlacePath reports whether found has an entry applied in place to a
// directory a replace directive swaps path for: writeFound maps that
// directory like any dependency's, so the bare replacement needs no mapping
// of its own.
func inPlacePath(found map[*Module]string, path string) bool {
	for m := range found {
		if m.dir != nil && m.Path == path {
			return true
		}
	}
	return false
}

// noGoMod is what modModulePath reports for a directory that has no go.mod.
const noGoMod = "\x00no go.mod"

// modModulePath is the module path that the go command reads in the modfile
// gomod (`go mod edit -json`): "" when the file has no module line, noGoMod
// when there is no such file.
func modModulePath(goCmd, gomod string) (string, error) {
	if _, err := os.Stat(gomod); err != nil {
		if os.IsNotExist(err) {
			return noGoMod, nil
		}
		return "", err
	}
	cmd := exec.Command(goCmd, "mod", "edit", "-json", gomod)
	var mf struct {
		// Module is the module directive; Path its module path.
		Module struct {
			Path string // module path, "" when the modfile has no module line
		}
	}
	var se bytes.Buffer
	cmd.Stderr = &se
	b, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go mod edit -json: %v: %s", err, strings.TrimSpace(se.String()))
	}
	if err := json.Unmarshal(b, &mf); err != nil {
		return "", fmt.Errorf("go mod edit -json: %v", err)
	}
	return mf.Module.Path, nil
}
