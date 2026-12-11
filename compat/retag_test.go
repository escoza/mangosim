package compat_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
)

// The reach fix F entries under the host, the plan's PR 3 guest assertions.
// The entries are upstream's own wasip1 behaviour at the pinned version (two
// adds of upstream's platform files under their own wasip1 names — retag only
// removes wasip1 from a constraint, so it cannot join wasip1 to them — and
// one add of upstream's own later wasip1 file), so what a guest sees is what
// upstream ships for a platform without the feature:
//
//   - mlock: Supported() is false and LockMemory() nil (mlock_unavail.go for
//     wasip1, as mlock_unavail_wasip1.go);
//   - xdg: ConfigHome follows $XDG_CONFIG_HOME and $HOME (paths_unix.go and
//     internal/pathutil/pathutil_unix.go for wasip1, as paths_wasip1.go and
//     internal/pathutil/pathutil_wasip1.go);
//   - client_golang: a registry with the process collector gathers without
//     error and with no process metrics (v1.21.1's
//     process_collector_not_supported.go for wasip1).
const (
	mlockPath = "github.com/hashicorp/go-secure-stdlib/mlock"
	xdgPath   = "github.com/adrg/xdg"
	cgPath    = "github.com/prometheus/client_golang"
)

// mlockUnixSHA is the sha256 of mlock v0.1.3's mlock_unix.go, the file the
// wrong-file and silent-success mutants name.
const mlockUnixSHA = "042f276628425663d945f2a5ea179fc2b6853ecc059ccb617345c49c6ee1d22b"

// retagRun runs the guest test binary on one node with env (besides TMPDIR=/)
// and -test.run test, failing unless every selected test passed, and returns
// its trace.
func retagRun(t *testing.T, wasm []byte, test string, env ...string) []byte {
	t.Helper()
	r, err := host.Run(wasm, host.Config{
		RunSpec: host.RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: time.Hour,
			Net:    host.DefaultNet(),
			Env:    append([]string{"TMPDIR=/"}, env...),
			Args:   func(int) []string { return []string{"-test.run", test, "-test.v"} },
		},
		Harness: host.Harness{Fast: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(r.Trace, []byte("exit 0")) || !bytes.Contains(r.Trace, []byte("| PASS")) {
		t.Fatalf("tests did not pass:\n%s", tail(r.Trace, 60))
	}
	if m := reBad.FindAll(r.Trace, -1); m != nil {
		t.Fatalf("tests failed or skipped:\n%s", bytes.Join(m, []byte("\n")))
	}
	return r.Trace
}

// retagLine is the guest's one REACH line with the prefix, failing if the
// trace has none.
func retagLine(t *testing.T, tr []byte, prefix string) string {
	t.Helper()
	for _, l := range xsysLines(tr) {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	t.Fatalf("no %q line in the trace:\n%s", prefix, tail(tr, 30))
	return ""
}

func TestRetagUnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	t.Run("mlock", func(t *testing.T) {
		dir, p := reachProbe(t, mlockPath, "v0.1.3", mlockPath)
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_mlock_test.go")
		tr := retagRun(t, wasm, `^TestReachMlock$`)
		passed(t, tr, "TestReachMlock")
		if l := retagLine(t, tr, "REACH MLOCK"); l != "REACH MLOCK supported=false lockerr=<nil>" {
			t.Errorf("guest line %q, want REACH MLOCK supported=false lockerr=<nil>", l)
		}
	})
	t.Run("xdg", func(t *testing.T) {
		dir, p := reachProbe(t, xdgPath, "v0.4.0", xdgPath)
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_xdg_test.go")
		for _, tc := range []struct {
			name, xdgConf, want string
		}{
			// $XDG_CONFIG_HOME wins; without it the default follows $HOME;
			// a $HOME-prefixed value is expanded by pathutil's ExpandHome,
			// through xdgPath (xdg.go's os.Getenv caller). The home is a
			// plainly fake one, the form scripts/scrub-patterns.txt's
			// !path-home exception allows; a real-looking /home/<user> would
			// need a scrub-baseline.tsv row.
			{"xdg-config-home", "XDG_CONFIG_HOME=/conf", "REACH XDG home=/home/you confighome=/conf"},
			{"home-default", "", "REACH XDG home=/home/you confighome=/home/you/.config"},
			{"expandhome", "XDG_CONFIG_HOME=$HOME/.conf", "REACH XDG home=/home/you confighome=/home/you/.conf"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := []string{"HOME=/home/you"}
				if tc.xdgConf != "" {
					env = append(env, tc.xdgConf)
				}
				tr := retagRun(t, wasm, `^TestReachXdg$`, env...)
				passed(t, tr, "TestReachXdg")
				if l := retagLine(t, tr, "REACH XDG"); l != tc.want {
					t.Errorf("guest line %q, want %q", l, tc.want)
				}
			})
		}
	})
	t.Run("client_golang", func(t *testing.T) {
		dir, p := reachProbe(t, cgPath, "v1.21.0", cgPath+"/prometheus")
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_clientgolang_test.go")
		tr := retagRun(t, wasm, `^TestReachClientGolang$`)
		passed(t, tr, "TestReachClientGolang")
		if l := retagLine(t, tr, "REACH CG families="); l != "REACH CG families=0" {
			t.Errorf("guest line %q, want REACH CG families=0", l)
		}
		if l := retagLine(t, tr, "REACH CG report="); !strings.Contains(l, "process metrics not supported on this platform") {
			t.Errorf("guest line %q, want upstream's not-supported answer", l)
		}
	})
}

// reachFixFPins is each reach fix F pin written out as literals,
// independently of compat.Modules: the entry, its whole Pin, the upstream
// file the pin names, that file's sha256 (as proxy.golang.org's zip has it)
// and the overlay copy that mirrors it. TestReachFixFEntries walks
// saved.Pin, so it is vacuous when a pin is missing, and nothing compares an
// overlay body with the upstream file its pin names; this table does both,
// so the claim the X7.md row, the entry comment and the overlay header make
// — upstream's, byte for byte below the header and build-constraint lines —
// is checked against the module cache, not against Modules. The overlay
// copy's constraint lines are compared to the row's build as well: they sit
// above the package clause, so the body compare never sees them.
var reachFixFPins = []struct {
	path, version string
	pin           map[string]string // the entry's whole Pin
	upFile        string            // the pinned upstream file, relative to the module
	sha           string            // its sha256
	overlay       string            // the overlay copy, relative to the module
	build         string            // the overlay copy's whole build-constraint text, each line with its \n
}{
	{
		path: mlockPath, version: "v0.1.3",
		pin:     map[string]string{"mlock_unavail.go": "4d16f82abeca1f97e3fda9c29f07052cb30068ae80dd4961b5612f6678e50b0b"},
		upFile:  "mlock_unavail.go",
		sha:     "4d16f82abeca1f97e3fda9c29f07052cb30068ae80dd4961b5612f6678e50b0b",
		overlay: "mlock_unavail_wasip1.go",
		build:   "//go:build wasip1\n",
	},
	{
		path: xdgPath, version: "v0.4.0",
		pin: map[string]string{
			"paths_unix.go":                      "3f442df0cb70e09d2be8c20ff7f0350c65a1d78948bc67625a8b688de6adc77b",
			"internal/pathutil/pathutil_unix.go": "3a257f9fb21312accfd879a5109141da9f1a725348595e821f7ba50d285cdffa",
		},
		upFile:  "paths_unix.go",
		sha:     "3f442df0cb70e09d2be8c20ff7f0350c65a1d78948bc67625a8b688de6adc77b",
		overlay: "paths_wasip1.go",
		build:   "//go:build wasip1\n",
	},
	{
		path: xdgPath, version: "v0.4.0",
		pin: map[string]string{
			"paths_unix.go":                      "3f442df0cb70e09d2be8c20ff7f0350c65a1d78948bc67625a8b688de6adc77b",
			"internal/pathutil/pathutil_unix.go": "3a257f9fb21312accfd879a5109141da9f1a725348595e821f7ba50d285cdffa",
		},
		upFile:  "internal/pathutil/pathutil_unix.go",
		sha:     "3a257f9fb21312accfd879a5109141da9f1a725348595e821f7ba50d285cdffa",
		overlay: "internal/pathutil/pathutil_wasip1.go",
		build:   "//go:build wasip1\n",
	},
	{
		path: cgPath, version: "v1.21.0",
		pin:     map[string]string{"prometheus/process_collector_wasip1_js.go": "50ee937889697018164411b68822bd206139767e70dab1cbf3fb069dda0438dd"},
		upFile:  "prometheus/process_collector_wasip1_js.go",
		sha:     "50ee937889697018164411b68822bd206139767e70dab1cbf3fb069dda0438dd",
		overlay: "prometheus/process_collector_not_supported.go",
		build:   "//go:build wasip1 || js || ios\n// +build wasip1 js ios\n",
	},
}

// goBody is a Go file from its package clause on: the overlay copies claim
// "upstream's file, byte for byte below the header and build-constraint
// lines", and this is what that names — the licence header, the mangosim
// overlay comment and the build-constraint lines all sit above it.
func goBody(src []byte) []byte {
	lines := strings.SplitAfter(string(src), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "package ") {
			return []byte(strings.Join(lines[i:], ""))
		}
	}
	return nil
}

// goConstraint is a Go file's build-constraint lines: those before its
// package clause that start with `//go:build ` or `// +build ` (with the
// space, so `//go:buildx` is not one), each with its newline. A file with
// no package clause has none: goBody is nil for it too.
func goConstraint(src []byte) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(string(src), "\n") {
		if strings.HasPrefix(l, "package ") {
			return b.String()
		}
		if strings.HasPrefix(l, "//go:build ") || strings.HasPrefix(l, "// +build ") {
			b.WriteString(l)
		}
	}
	return ""
}

// goBodies is goBody of the upstream file and the overlay copy, an error
// naming the side without a package clause: nil == nil would compare equal
// and pass having checked nothing.
func goBodies(up, ov []byte) ([]byte, []byte, error) {
	ub, ob := goBody(up), goBody(ov)
	switch {
	case ub == nil:
		return nil, nil, errors.New("upstream has no package line")
	case ob == nil:
		return nil, nil, errors.New("overlay has no package line")
	}
	return ub, ob, nil
}

// modCacheDirIn is path@version in the module cache, an error when it is
// not there as a directory: x7Module has just put it there, so a miss is a
// broken setup and must fail, not skip. It fails instead of using the
// package's cacheMiss skip (anyversion_test.go) because this test fetches the
// module itself. The module paths of reach fix F hold no uppercase letter, so
// the cache needs no escaping.
func modCacheDirIn(cache, path, version string) (string, error) {
	d := filepath.Join(cache, filepath.FromSlash(path)+"@"+version)
	fi, err := os.Stat(d)
	if err != nil {
		return "", fmt.Errorf("%s@%s is not in the module cache %s after x7Module (go mod download %s@%s)", path, version, cache, path, version)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s@%s in the module cache %s is not a directory", path, version, cache)
	}
	return d, nil
}

// modCacheDir is path@version in the module cache, failing the test when it
// is not there.
func modCacheDir(t *testing.T, path, version string) string {
	t.Helper()
	b, err := exec.Command(goCmd, "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	d, err := modCacheDirIn(strings.TrimSpace(string(b)), path, version)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// checkFPin is TestReachFixFPins' per-row overlay check on bytes: ov (the
// overlay copy, named overlay) is up (the upstream file, named upFile) below
// the header and build-constraint lines, and ov's constraint lines are exactly
// build. The body check runs first, so an overlay wrong in both reports its
// body.
func checkFPin(up, ov []byte, upFile, overlay, build string) error {
	ub, ob, err := goBodies(up, ov)
	if err != nil {
		return fmt.Errorf("%s is not %s: %v", overlay, upFile, err)
	}
	if !bytes.Equal(ub, ob) {
		return fmt.Errorf("%s is not %s below the header and build-constraint lines:\n--- upstream:\n%s\n--- overlay:\n%s", overlay, upFile, ub, ob)
	}
	if got := goConstraint(ov); got != build {
		return fmt.Errorf("%s build constraint = %q, want %q", overlay, got, build)
	}
	return nil
}

// TestReachFixFPins asserts each row of reachFixFPins against the tree: the
// entry in compat.Modules carries exactly the pin the row states, the pinned
// upstream file in the module cache hashes to the row's sha256, the overlay
// copy is that file below the header and build-constraint lines, and its
// constraint lines are the row's build. A dropped pin fails the first check,
// an edited overlay body the body check, an edited overlay constraint the
// build check, and an upstream change to a pinned file the sha. The overlay's
// last three checks are checkFPin's, which TestCheckFPin pins without the
// module cache or the network.
func TestReachFixFPins(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	for _, tc := range reachFixFPins {
		t.Run(tc.upFile, func(t *testing.T) {
			i := pebbleEntry(t, tc.path, tc.version)
			if pin := compat.Modules[i].Pin; !maps.Equal(pin, tc.pin) {
				t.Fatalf("%s@%s Pin = %v, want %v", tc.path, tc.version, pin, tc.pin)
			}
			x7Module(t, tc.path, tc.version, x7Pkg(&compat.Modules[i])) // the module cache, for upstream's bytes
			up, err := os.ReadFile(filepath.Join(modCacheDir(t, tc.path, tc.version), filepath.FromSlash(tc.upFile)))
			if err != nil {
				t.Fatal(err)
			}
			if got := sha256.Sum256(up); hex.EncodeToString(got[:]) != tc.sha {
				t.Fatalf("sha256(%s@%s/%s) = %x, want %s", tc.path, tc.version, tc.upFile, got, tc.sha)
			}
			ov, err := os.ReadFile(filepath.Join("_overlay", tc.path+"@"+tc.version, filepath.FromSlash(tc.overlay)))
			if err != nil {
				t.Fatal(err)
			}
			if err := checkFPin(up, ov, tc.upFile, tc.overlay, tc.build); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestCheckFPin pins checkFPin's four answers on bytes, without the module
// cache or the network: the body and constraint checks and the goBodies error,
// each compared whole. Every row uses the same upstream file, names and build,
// so a message names only the overlay. The body rows' upstream text is goBody's
// output from the package clause on.
func TestCheckFPin(t *testing.T) {
	const (
		up    = "// Copyright x\n\npackage p\n\nfunc F() {}\n"
		build = "//go:build wasip1\n"
	)
	for _, tc := range []struct {
		name, up, ov, want string
	}{
		{name: "ok", up: up, ov: "// overlay\n//go:build wasip1\n\npackage p\n\nfunc F() {}\n"},
		{name: "wrong-constraint", up: up, ov: "//go:build linux\n\npackage p\n\nfunc F() {}\n", want: "o.go build constraint = \"//go:build linux\\n\", want \"//go:build wasip1\\n\""},
		{name: "no-constraint", up: up, ov: "package p\n\nfunc F() {}\n", want: "o.go build constraint = \"\", want \"//go:build wasip1\\n\""},
		{name: "extra-plus-build", up: up, ov: "//go:build wasip1\n// +build wasip1\n\npackage p\n\nfunc F() {}\n", want: "o.go build constraint = \"//go:build wasip1\\n// +build wasip1\\n\", want \"//go:build wasip1\\n\""},
		{name: "lookalike", up: up, ov: "//go:buildx wasip1\n\npackage p\n\nfunc F() {}\n", want: "o.go build constraint = \"\", want \"//go:build wasip1\\n\""},
		{name: "body-differs", up: up, ov: "//go:build wasip1\n\npackage p\n\nfunc F() { _ = 1 }\n", want: "o.go is not u.go below the header and build-constraint lines:\n--- upstream:\npackage p\n\nfunc F() {}\n\n--- overlay:\npackage p\n\nfunc F() { _ = 1 }\n"},
		{name: "both-wrong", up: up, ov: "//go:build linux\n\npackage p\n\nfunc G() {}\n", want: "o.go is not u.go below the header and build-constraint lines:\n--- upstream:\npackage p\n\nfunc F() {}\n\n--- overlay:\npackage p\n\nfunc G() {}\n"},
		{name: "overlay-no-package", up: up, ov: "//go:build wasip1\n", want: "o.go is not u.go: overlay has no package line"},
		{name: "upstream-no-package", up: "// x\n", ov: "// overlay\n//go:build wasip1\n\npackage p\n\nfunc F() {}\n", want: "o.go is not u.go: upstream has no package line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkFPin([]byte(tc.up), []byte(tc.ov), "u.go", "o.go", build)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("checkFPin(%q) err = %v, want nil", tc.ov, err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("checkFPin(%q) err = %v, want %q", tc.ov, err, tc.want)
			}
		})
	}
}

// TestGoConstraint walks goConstraint over the forms a constraint line can
// take, compared whole: the lookalikes (`//go:buildx`, `// +buildx`) are
// not constraints, a file with no package clause has none, and a line below
// the package clause is a body, not a constraint.
func TestGoConstraint(t *testing.T) {
	for _, tc := range []struct {
		name, src, want string
	}{
		{"empty", "", ""},
		{"no-package-line", "//go:build wasip1\n", ""},
		{"one-line", "// Copyright (c) Someone.\n//go:build wasip1\n\npackage p\n", "//go:build wasip1\n"},
		{"two-lines", "//go:build a || b\n// +build a b\n\npackage p\n", "//go:build a || b\n// +build a b\n"},
		{"after-package", "package p\n//go:build x\n", ""},
		{"lookalike", "//go:buildx y\n//go:build z\npackage p\n", "//go:build z\n"},
		{"plus-build-lookalike", "// +buildx\npackage p\n", ""},
		{"doubled-space", "//go:build  wasip1\npackage p\n", "//go:build  wasip1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := goConstraint([]byte(tc.src)); got != tc.want {
				t.Fatalf("goConstraint(%q) = %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

// TestGoBodies pins goBodies' errors whole: the side without a package
// clause names it (upstream first, so two empty files give the upstream
// one), and two sides with one come back as goBody of each.
func TestGoBodies(t *testing.T) {
	for _, tc := range []struct {
		name, up, ov, wantErr string
	}{
		{"both", "package p\n", "//go:build wasip1\n\npackage p\n", ""},
		{"upstream-none", "//go:build wasip1\n", "package p\n", "upstream has no package line"},
		{"overlay-none", "package p\n", "//go:build wasip1\n", "overlay has no package line"},
		{"both-empty", "", "", "upstream has no package line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ub, ob, err := goBodies([]byte(tc.up), []byte(tc.ov))
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("goBodies(%q, %q) err = %v, want %q", tc.up, tc.ov, err, tc.wantErr)
				}
				return
			}
			if err != nil || !bytes.Equal(ub, goBody([]byte(tc.up))) || !bytes.Equal(ob, goBody([]byte(tc.ov))) {
				t.Fatalf("goBodies(%q, %q) = (%q, %q, %v)", tc.up, tc.ov, ub, ob, err)
			}
		})
	}
}

// TestModCacheDirIn pins modCacheDirIn's three answers: the directory when
// it is there, the not-in-the-cache error when it is not, and the
// not-a-directory error when a regular file sits at the path, which a bare
// os.Stat would accept.
func TestModCacheDirIn(t *testing.T) {
	cache := t.TempDir()
	for _, p := range []string{mlockPath, xdgPath, cgPath} { // the module cache's <host>/<org> parents, as a real GOMODCACHE has them
		if err := os.MkdirAll(filepath.Join(cache, filepath.FromSlash(p)), 0o777); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, path, version, want string
		mk                        func(string) error // puts what the row needs at path@version in cache
	}{
		{"present", mlockPath, "v0.1.3", "", func(d string) error { return os.MkdirAll(d, 0o777) }},
		{"absent", xdgPath, "v0.4.0", xdgPath + "@v0.4.0 is not in the module cache " + cache + " after x7Module (go mod download " + xdgPath + "@v0.4.0)", func(string) error { return nil }},
		{"regular-file", cgPath, "v1.21.0", cgPath + "@v1.21.0 in the module cache " + cache + " is not a directory", func(d string) error { return os.WriteFile(d, nil, 0o666) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := filepath.Join(cache, tc.path+"@"+tc.version)
			if err := tc.mk(d); err != nil {
				t.Fatal(err)
			}
			got, err := modCacheDirIn(cache, tc.path, tc.version)
			if tc.want == "" && (err != nil || got != d) {
				t.Fatalf("modCacheDirIn(%q, %s@%s) = (%q, %v), want (%q, nil)", cache, tc.path, tc.version, got, err, d)
			}
			if tc.want != "" && (err == nil || err.Error() != tc.want) {
				t.Fatalf("modCacheDirIn(%q, %s@%s) err = %v, want %q", cache, tc.path, tc.version, err, tc.want)
			}
		})
	}
}

// mlockUnixUpstream is upstream's mlock_unix.go as an overlay copy under the
// wasip1 name: what the wrong-file mutant's entry adds (mlock_unix_wasip1.go,
// pinned at mlock_unix.go, which matches — so the pin is no help). Upstream's
// own body names syscall's MCL constants, which wasip1 lacks, so the build
// fails where the entry must not apply.
const mlockUnixUpstream = `// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

// mangosim build overlay (compat, reach fix F): upstream's mlock_unix.go
// under the wasip1 name.

//go:build wasip1

package mlock

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func init() {
	supported = true
}

func lockMemory() error {
	// Mlockall prevents all current and future pages from being swapped out.
	return unix.Mlockall(syscall.MCL_CURRENT | syscall.MCL_FUTURE)
}
`

// mlockUnixWasip1 is the plan's rejected alternative for mlock made to
// compile: mlock_unix.go's unix answer for wasip1, supported true from init
// and LockMemory on the x/sys overlay's no-op Mlockall. The constants come
// from the x/sys overlay, which defines them: upstream's own body names
// syscall's, which wasip1 lacks, and does not even build (mlockUnixUpstream,
// the wrong-file mutant). TestRetagMutants plants this one to show
// TestReachMlock failing on the Supported() assertion: the lock nobody holds.
const mlockUnixWasip1 = `//go:build wasip1

package mlock

import (
	"golang.org/x/sys/unix"
)

func init() {
	supported = true
}

func lockMemory() error {
	// Mlockall prevents all current and future pages from being swapped out.
	return unix.Mlockall(unix.MCL_CURRENT | unix.MCL_FUTURE)
}
`

// TestRetagMutants plants one wrong version of each entry and shows the
// checks catching it: an add naming the other file of its package (mlock) or
// dropping one of its files (xdg) leaves the build broken, which the guest
// assertions are there to keep from becoming a silent success — the plan's
// rejected alternative for mlock, an add of mlock_unix.go made to compile,
// builds and claims a lock nobody holds (Supported true), which
// TestReachMlock asserts against; and a pin naming another version's file
// refuses the entry (client_golang).
func TestRetagMutants(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	t.Run("mlock-wrong-file", func(t *testing.T) {
		compat.WithOverlayFiles(t, fstest.MapFS{
			"_overlay/" + mlockPath + "@v0.1.3/mlock_unix_wasip1.go": &fstest.MapFile{Data: []byte(mlockUnixUpstream)},
		})
		dir := x7Module(t, mlockPath, "v0.1.3", mlockPath)
		i := pebbleEntry(t, mlockPath, "v0.1.3")
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		mut := saved
		// mlock_unix.go instead of mlock_unavail.go: the entry is consistent
		// (Add names the copy, Pin the upstream file it mirrors) and the pin
		// matches, so Prepare applies it — but upstream's unix file is not the
		// wasip1 answer and its body names the syscall constants wasip1 lacks.
		mut.Add = []string{"mlock_unix_wasip1.go"}
		mut.Pin = map[string]string{"mlock_unix.go": mlockUnixSHA}
		compat.Modules[i] = mut
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if ap := appliedOf(p, mlockPath); len(ap) != 1 {
			t.Fatalf("Prepare applied %d entries, note %q", len(ap), p.Note)
		}
		if out, err := wasip1(dir, p.Flags(), mlockPath); err == nil || !strings.Contains(string(out), "undefined: syscall.MCL_CURRENT") {
			t.Errorf("the wrong-file mutant builds for wasip1:\n%s", out)
		}
	})
	t.Run("mlock-silent-success", func(t *testing.T) {
		compat.WithOverlayFiles(t, fstest.MapFS{
			"_overlay/" + mlockPath + "@v0.1.3/mlock_unix_wasip1.go": &fstest.MapFile{Data: []byte(mlockUnixWasip1)},
		})
		dir := x7Module(t, mlockPath, "v0.1.3", mlockPath)
		i := pebbleEntry(t, mlockPath, "v0.1.3")
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		mut := saved
		mut.Add = []string{"mlock_unix_wasip1.go"}
		mut.Pin = map[string]string{"mlock_unix.go": mlockUnixSHA}
		compat.Modules[i] = mut
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if ap := appliedOf(p, mlockPath); len(ap) != 1 {
			t.Fatalf("Prepare applied %d entries, note %q", len(ap), p.Note)
		}
		wasm := reachTestBinary(t, dir, p, ".", "reachlock_mlock_test.go")
		tr := runGuest(t, wasm, `^TestReachMlock$`)
		if !bytes.Contains(tr, []byte("supported=true")) || !bytes.Contains(tr, []byte("--- FAIL: TestReachMlock")) {
			t.Errorf("the silent-success mutant is not caught by the Supported() assertion:\n%s", tail(tr, 30))
		}
	})
	t.Run("xdg-dropped-add", func(t *testing.T) {
		dir := x7Module(t, xdgPath, "v0.4.0", xdgPath)
		i := pebbleEntry(t, xdgPath, "v0.4.0")
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		mut := saved
		// internal/pathutil/pathutil_wasip1.go dropped from the add: the
		// census's own first errors, ExpandHome and Exists, stay undefined.
		mut.Add = []string{"paths_wasip1.go"}
		compat.Modules[i] = mut
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if ap := appliedOf(p, xdgPath); len(ap) != 1 {
			t.Fatalf("Prepare applied %d entries, note %q", len(ap), p.Note)
		}
		if out, err := wasip1(dir, p.Flags(), xdgPath); err == nil || !strings.Contains(string(out), "undefined: ExpandHome") {
			t.Errorf("the dropped-add mutant builds for wasip1:\n%s", out)
		}
	})
	t.Run("client-golang-wrong-version-pin", func(t *testing.T) {
		dir := x7Module(t, cgPath, "v1.21.0", cgPath+"/prometheus")
		i := pebbleEntry(t, cgPath, "v1.21.0")
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		mut := saved
		// the pin of another version's file: client_golang v1.20.5 ships the
		// file under the name process_collector_wasip1.go, whose bytes differ
		// (2cb095988db8...), so the v1.21.0 file never matches it.
		mut.Pin = map[string]string{"prometheus/process_collector_wasip1_js.go": "2cb095988db8bc5c0b56ef20e06d587d32770c0adb3104f2220876b7787cd718"}
		compat.Modules[i] = mut
		p := compat.Prepare(goCmd, dir, "", t.TempDir())
		if len(appliedOf(p, cgPath)) != 0 || !strings.Contains(p.Note, "upstream sha256") || !strings.Contains(p.Note, "process_collector_wasip1_js.go") {
			t.Errorf("the wrong-version pin applied %d entries, note %q", len(appliedOf(p, cgPath)), p.Note)
		}
	})
}
