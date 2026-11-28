package main

import (
	"runtime/debug"
	"testing"
)

// TestEnvModuleApplies: the module check is for a test binary whose package
// is in the build's main module. It is skipped only on positive evidence that
// the package is outside it: no main module (the standard library), a
// replacement or a checksum (a dependency). A binary with no readable build
// info is checked, and the main module's version string decides nothing (the
// go command can stamp a VCS version on it). Every conjunct of each
// condition, as a product.
func TestEnvModuleApplies(t *testing.T) {
	if envGomodName != envGomodVar {
		t.Fatalf("the tests name the variable %q, the code %q", envGomodName, envGomodVar)
	}
	const sum = "h1:DuWc4L14BT8cxmoPlA0oFWKLr9krPZVp2cJYhpQeUQE="
	for _, readable := range []bool{false, true} {
		for _, path := range []string{"", "example.com/m"} {
			for _, replaced := range []bool{false, true} {
				for _, checked := range []string{"", sum} {
					main := debug.Module{Path: path, Version: "(devel)", Sum: checked}
					if replaced {
						main.Replace = &debug.Module{Path: "../m", Version: "(devel)"}
					}
					var bi *debug.BuildInfo // as wasmBuildInfo returns it: nil when there is none
					if readable {
						bi = &debug.BuildInfo{GoVersion: "go1.27.3", Path: path + ".test", Main: main}
					}
					want := !readable || (path != "" && !replaced && checked == "")
					if got := envModuleApplies(bi, readable); got != want {
						t.Errorf("readable %v, path %q, replaced %v, sum %q: envModuleApplies = %v, want %v", readable, path, replaced, checked, got, want)
					}
				}
			}
		}
	}

	// The shapes the go command writes (go version -m of a test binary).
	for _, c := range []struct {
		name string
		bi   *debug.BuildInfo
		ok   bool
		want bool
	}{
		{"the main module, (devel)", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "go.escoza.com/mangosim/disk.test",
			Main: debug.Module{Path: "go.escoza.com/mangosim", Version: "(devel)"}}, true, true},
		{"the main module under a -modfile, (devel)", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "xsysmod.test",
			Main: debug.Module{Path: "xsysmod", Version: "(devel)"}}, true, true},
		{"the main module, a stamped version and no checksum", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "example.com/m.test",
			Main: debug.Module{Path: "example.com/m", Version: "v0.9.1-12-gabcde34.dirty"}}, true, true},
		{"the main module, a release version", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "example.com/m.test",
			Main: debug.Module{Path: "example.com/m", Version: "v1.0.0"}}, true, true},
		{"a dependency, with its checksum", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "github.com/tetratelabs/wazero/api.test",
			Main: debug.Module{Path: "github.com/tetratelabs/wazero", Version: "v1.12.0", Sum: sum}}, true, false},
		{"a dependency replaced by a directory", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "golang.org/x/sys/unix.test",
			Main: debug.Module{Path: "golang.org/x/sys", Version: "v0.15.0", Replace: &debug.Module{Path: "../sys", Version: "(devel)"}}}, true, false},
		{"a dependency replaced by compat's copy", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "golang.org/x/sys/unix.test",
			Main: debug.Module{Path: "golang.org/x/sys", Version: "v0.15.0", Replace: &debug.Module{Path: "./.mangosim/compat-k/mod/golang.org/x/sys@v0.15.0", Version: "(devel)"}}}, true, false},
		{"the standard library: no main module", &debug.BuildInfo{GoVersion: "go1.27.3", Path: "strings.test"}, true, false},
		{"no readable build info", nil, false, true},
	} {
		if got := envModuleApplies(c.bi, c.ok); got != c.want {
			t.Errorf("%s: envModuleApplies = %v, want %v", c.name, got, c.want)
		}
	}
}
