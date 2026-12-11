package compat_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"go.escoza.com/mangosim/compat"
)

// The reach fix G entries under the host, the plan's PR 7 guest assertions.
// Both entries give wasip1 an upstream platform answer rather than a mangosim
// number:
//
//   - gosigar: the seven methods the untagged files call return gosigar's own
//     ErrNotImplemented (sigar_windows.go's answer for a platform with no
//     sigar backend), not a panic, a link error or an invented value;
//   - theine-go: xruntime.CacheLineSize is 64 (x86-64's cache line), so the
//     package builds and a cache does a Set/Get round trip.
const (
	gosigarPath = "github.com/cloudfoundry/gosigar"
	theinePath  = "github.com/Yiling-J/theine-go"
)

// theineXruntimeSHA is the sha256 of theine-go v0.6.2's
// internal/xruntime/xruntime.go, the file the entry replaces and the
// wrong-version mutant names.
const theineXruntimeSHA = "819903d589a3ab00bc3c5a332d5eddb9c153c6510c57ae236fb63ff3f062d451"

// TestReachFixGUnderHost runs the two guest tests of testdata/reachlock under
// the host: gosigar's seven methods return ErrNotImplemented, and a theine-go
// cache builds and does a Set/Get round trip.
func TestReachFixGUnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	t.Run("gosigar", func(t *testing.T) {
		dir, p := reachProbe(t, gosigarPath, "v1.3.6", gosigarPath)
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_gosigar_test.go")
		tr := retagRun(t, wasm, `^TestReachGosigar$`)
		passed(t, tr, "TestReachGosigar")
		if l := retagLine(t, tr, "REACH GOSIGAR"); l != "REACH GOSIGAR 7 methods ErrNotImplemented" {
			t.Errorf("guest line %q, want REACH GOSIGAR 7 methods ErrNotImplemented", l)
		}
	})
	t.Run("theine", func(t *testing.T) {
		dir, p := reachProbe(t, theinePath, "v0.6.2", theinePath)
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_theine_test.go")
		tr := retagRun(t, wasm, `^TestReachTheine$`)
		passed(t, tr, "TestReachTheine")
		if l := retagLine(t, tr, "REACH THEINE"); l != "REACH THEINE get=42 ok=true" {
			t.Errorf("guest line %q, want REACH THEINE get=42 ok=true", l)
		}
	})
}

// modDir is path@version's directory in the module cache, from the probe
// module dir (go list resolves it): the path holds an uppercase letter, so
// the cache's escaped directory name is not path@version.
func modDir(t *testing.T, dir, path string) string {
	t.Helper()
	out := goRun(t, dir, "list", "-m", "-f", "{{.Dir}}", path)
	return strings.TrimSpace(string(out))
}

// TestReachFixGPins asserts the theine-go entry's Replace against the tree:
// the entry names exactly the file the row states at the row's sha256, the
// upstream file in the module cache hashes to it, the overlay copy is
// upstream's file below the header and build constraint (the //go:build
// !wasip1 line that takes it out of the wasip1 build), and the added
// xruntime_wasip1.go carries upstream's Parallelism verbatim, as the entry's
// Note and the third_party row claim. gosigar copies nothing, so it has no
// pin to check.
func TestReachFixGPins(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	const upFile = "internal/xruntime/xruntime.go"
	i := pebbleEntry(t, theinePath, "v0.6.2")
	if rep := compat.Modules[i].Replace; !maps.Equal(rep, map[string]string{upFile: theineXruntimeSHA}) {
		t.Fatalf("%s@v0.6.2 Replace = %v, want {%s: %s}", theinePath, rep, upFile, theineXruntimeSHA)
	}
	dir := x7Module(t, theinePath, "v0.6.2", theinePath)
	up, err := os.ReadFile(filepath.Join(modDir(t, dir, theinePath), filepath.FromSlash(upFile)))
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(up); hex.EncodeToString(got[:]) != theineXruntimeSHA {
		t.Fatalf("sha256(%s@v0.6.2/%s) = %x, want %s", theinePath, upFile, got, theineXruntimeSHA)
	}
	ov, err := os.ReadFile(filepath.Join("_overlay", theinePath+"@v0.6.2", filepath.FromSlash(upFile)))
	if err != nil {
		t.Fatal(err)
	}
	if ub, ob := goBody(up), goBody(ov); !bytes.Equal(ub, ob) {
		t.Fatalf("%s is not upstream's file below the header and build constraint:\n--- upstream:\n%s\n--- overlay:\n%s", upFile, ub, ob)
	}
	const wasip1File = "internal/xruntime/xruntime_wasip1.go"
	ovw, err := os.ReadFile(filepath.Join("_overlay", theinePath+"@v0.6.2", filepath.FromSlash(wasip1File)))
	if err != nil {
		t.Fatal(err)
	}
	// The added file's Parallelism against upstream's, not its goBody: the
	// wasip1 file answers CacheLineSize differently on purpose, so the file
	// bodies differ and the function is the part the entry claims verbatim.
	if err := sameFunc(up, ovw, "Parallelism"); err != nil {
		t.Fatalf("%s's Parallelism is not upstream's: %v", wasip1File, err)
	}
}

// goFunc is a named top-level function's text, from its func line through the
// brace that closes it, or nil when the name is not there. A caller must
// refuse nil: two absent functions compare equal as bytes.Equal(nil, nil),
// which is why TestReachFixGPins goes through sameFunc. goBody's cut from the
// package clause on would carry CacheLineSize, which the wasip1 file answers
// differently.
func goFunc(src []byte, name string) []byte {
	var out []byte
	in := false
	for _, l := range strings.SplitAfter(string(src), "\n") {
		if !in {
			in = strings.HasPrefix(l, "func "+name+"(")
			if in {
				out = append(out, l...)
			}
			continue
		}
		out = append(out, l...)
		if l == "}\n" {
			return out
		}
	}
	return nil
}

// gosigarNil is sigar_wasip1.go's methods returning nil instead of
// ErrNotImplemented: the mutant TestReachFixGMutants/gosigar-nil plants. It
// builds, so only the guest assertion catches it.
const gosigarNil = `//go:build wasip1

package sigar

func (self *Cpu) Get() error { return nil }

func (self *LoadAverage) Get() error { return nil }

func (self *Mem) Get() error { return nil }

func (self *Mem) GetIgnoringCGroups() error { return nil }

func (self *Swap) Get() error { return nil }

func (self *FileSystemUsage) Get(path string) error { return nil }

func (self *ProcTime) Get(pid int) error { return nil }
`

// TestReachFixGMutants plants one wrong version of each entry and shows the
// checks catching it: gosigar's methods returning nil build and only the
// guest assertion catches them; theine-go's replaced file without its
// //go:build !wasip1 constraint builds a second CacheLineSize and does not
// compile; and a version pin moved off the pinned release applies nothing,
// so the package falls back to upstream's failing wasip1 build.
func TestReachFixGMutants(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	t.Run("gosigar-nil", func(t *testing.T) {
		compat.WithOverlayFiles(t, fstest.MapFS{
			"_overlay/" + gosigarPath + "@v1.3.6/sigar_wasip1.go": &fstest.MapFile{Data: []byte(gosigarNil)},
		})
		dir, p := reachProbe(t, gosigarPath, "v1.3.6", gosigarPath)
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_gosigar_test.go")
		tr := runGuest(t, wasm, `^TestReachGosigar$`)
		if !bytes.Contains(tr, []byte("--- FAIL: TestReachGosigar")) || !bytes.Contains(tr, []byte("want sigar.ErrNotImplemented")) {
			t.Errorf("the nil-return mutant is not caught by the guest assertion:\n%s", tail(tr, 30))
		}
	})
	t.Run("gosigar-wrong-version", func(t *testing.T) {
		dir := x7Module(t, gosigarPath, "v1.3.6", gosigarPath)
		i := pebbleEntry(t, gosigarPath, "v1.3.6")
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		mut := saved
		mut.Version = "v1.3.5"
		compat.Modules[i] = mut
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(appliedOf(p, gosigarPath)) != 0 {
			t.Fatalf("the wrong-version mutant applied %d entries, note %q", len(appliedOf(p, gosigarPath)), p.Note)
		}
		// Without the add the seven methods have no definition: the census's
		// own error, in the root package the probe builds.
		if out, err := wasip1(dir, p.Flags(), gosigarPath); err == nil || !strings.Contains(string(out), "undefined") {
			t.Errorf("the wrong-version mutant builds for wasip1:\n%s", out)
		}
	})
	t.Run("theine-no-wasip1-constraint", func(t *testing.T) {
		dir := x7Module(t, theinePath, "v0.6.2", theinePath)
		up, err := os.ReadFile(filepath.Join(modDir(t, dir, theinePath), "internal", "xruntime", "xruntime.go"))
		if err != nil {
			t.Fatal(err)
		}
		compat.WithOverlayFiles(t, fstest.MapFS{
			"_overlay/" + theinePath + "@v0.6.2/internal/xruntime/xruntime.go": &fstest.MapFile{Data: up},
		})
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if ap := appliedOf(p, theinePath); len(ap) != 1 {
			t.Fatalf("Prepare applied %d entries, note %q", len(ap), p.Note)
		}
		if out, err := wasip1(dir, p.Flags(), theinePath); err == nil || !strings.Contains(string(out), "CacheLineSize redeclared") {
			t.Errorf("the no-constraint mutant builds for wasip1:\n%s", out)
		}
	})
	t.Run("theine-wrong-version", func(t *testing.T) {
		dir := x7Module(t, theinePath, "v0.6.2", theinePath)
		i := pebbleEntry(t, theinePath, "v0.6.2")
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		mut := saved
		mut.Version = "v0.6.1"
		compat.Modules[i] = mut
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(appliedOf(p, theinePath)) != 0 {
			t.Fatalf("the wrong-version mutant applied %d entries, note %q", len(appliedOf(p, theinePath)), p.Note)
		}
		if out, err := wasip1(dir, p.Flags(), theinePath); err == nil || !strings.Contains(string(out), "overflows uintptr") {
			t.Errorf("the wrong-version mutant builds for wasip1:\n%s", out)
		}
	})
}
