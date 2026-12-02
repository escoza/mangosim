package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
)

// versionRE is the line `mangosim version` prints for a binary nothing was
// linked into host.BuildRev (buildMangosim's): the module version, the
// revision (12 hex characters, "+dirty" or "unknown"), this toolchain and
// this platform.
var versionRE = regexp.MustCompile(`^mangosim \S+ (unknown|[0-9a-f]{12}(\+dirty)?) ` + regexp.QuoteMeta(runtime.Version()) + ` ` + runtime.GOOS + `/` + runtime.GOARCH + `\n$`)

// stamp is the build info of a binary built with gov, its main module at
// module, stamped with vcs.revision rev and vcs.modified modified.
func stamp(module, gov, rev, modified string) *debug.BuildInfo {
	b := &debug.BuildInfo{GoVersion: gov, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}}
	b.Main.Version = module
	return b
}

// TestVersionLine: versionLine of a binary with every fact and of one that
// lacks each. A version passed as buildRev (what the build linked into
// host.BuildRev) names the build, as in
// host.HostVersion: whole (not cut at 12 characters, a "+dirty" it carries
// kept), over a vcs stamp, dirty or not, and over missing build info; " "
// is set too (not trimmed). With nothing linked (buildRev "", a checkout
// build): the revision whole at 11 and 12 characters and cut at 13, "+dirty"
// only for vcs.modified "true", "unknown" without a revision, the word for a
// missing module version or Go version, no vcs settings at all, and ok false
// whatever the build info says. Each row passes c.buildRev in; the test
// writes no global.
func TestVersionLine(t *testing.T) {
	const rev, v, g, plat = "0123456789abcdef0123", "mangosim v0.1.1 ", " go1.27.3", " " + runtime.GOOS + "/" + runtime.GOARCH
	vcs := func(rev, modified string) *debug.BuildInfo { return stamp("v0.1.1", "go1.27.3", rev, modified) }
	const tag, linked = "v0.1.1-test", "mangosim (devel) v0.1.1-test"
	for _, c := range []struct {
		name     string
		buildRev string // passed to versionLine; "" = nothing linked into host.BuildRev
		bi       *debug.BuildInfo
		ok       bool
		want     string
	}{
		// A version linked in names the build.
		{"BuildRev over the stamp", tag, vcs(rev, "false"), true, v + tag + g},
		{"BuildRev over a dirty stamp: no +dirty added", tag, vcs(rev, "true"), true, v + tag + g},
		{"BuildRev over ok false beside a stamp", tag, vcs(rev, "false"), false, linked + " unknown"},
		{"BuildRev over no build info", tag, nil, false, linked + " unknown"},
		// The release build: no vcs facts, the module (devel).
		{"BuildRev, a release build", tag, &debug.BuildInfo{GoVersion: "go1.27.3", Main: debug.Module{Version: "(devel)"}}, true, linked + g},
		{"BuildRev, one character", "v", vcs(rev, "false"), true, v + "v" + g},
		{"BuildRev 11 characters", rev[:11], vcs(rev, "false"), true, v + rev[:11] + g},
		{"BuildRev 12 characters", rev[:12], vcs(rev, "false"), true, v + rev[:12] + g},
		{"BuildRev 13 characters: whole, not cut", rev[:13], vcs(rev, "false"), true, v + rev[:13] + g},
		{"BuildRev, a release version longer than 12 characters", tag + ".1", vcs(rev, "false"), true, v + tag + ".1" + g},
		{"BuildRev carrying +dirty: whole", rev[:12] + "+dirty", vcs(rev, "false"), true, v + rev[:12] + "+dirty" + g},
		{"BuildRev one space: taken as set", " ", vcs(rev, "false"), true, v + " " + g},
		// Nothing linked: the build info names the build.
		{"no BuildRev: stamped", "", vcs(rev, "false"), true, v + rev[:12] + g},
		{"no BuildRev: no vcs settings", "", &debug.BuildInfo{GoVersion: "go1.27.3", Main: debug.Module{Version: "v0.1.1"}}, true, v + "unknown" + g},
		{"no BuildRev: no build info", "", nil, false, "mangosim (devel) unknown unknown"},
		{"no BuildRev: ok false beside a stamp", "", vcs(rev, "false"), false, "mangosim (devel) unknown unknown"},
		{"dirty", "", vcs(rev, "true"), true, v + rev[:12] + "+dirty" + g},
		{"11 characters: whole", "", vcs(rev[:11], "false"), true, v + rev[:11] + g},
		{"12 characters", "", vcs(rev[:12], "false"), true, v + rev[:12] + g},
		{"13 characters: cut", "", vcs(rev[:13], "false"), true, v + rev[:12] + g},
		{"12 characters, dirty", "", vcs(rev[:12], "true"), true, v + rev[:12] + "+dirty" + g},
		{"vcs.modified TRUE", "", vcs(rev, "TRUE"), true, v + rev[:12] + g},
		{"vcs.modified 1", "", vcs(rev, "1"), true, v + rev[:12] + g},
		{"vcs.modified, no value", "", vcs(rev, ""), true, v + rev[:12] + g},
		{"vcs.revision, no value", "", vcs("", "true"), true, v + "unknown" + g},
		{"no module version", "", stamp("", "go1.27.3", rev, "false"), true, "mangosim (devel) " + rev[:12] + g},
		{"no go version", "", stamp("v0.1.1", "", rev, "false"), true, v + rev[:12] + " unknown"},
	} {
		if got := versionLine(c.buildRev, c.bi, c.ok); got != c.want+plat {
			t.Errorf("%s: versionLine = %q, want %q", c.name, got, c.want+plat)
		}
	}
}

// buildMangosimRelease builds the mangosim command as scripts/release_build.sh
// and the Dockerfile do, with the flags that matter to its build info:
// -trimpath -buildvcs=false and version linked into host.BuildRev, so the
// binary has no vcs stamp and its module version is (devel). GOFLAGS is
// cleared as in buildMangosim.
func buildMangosimRelease(t *testing.T, version string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "mangosim")
	c := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-X go.escoza.com/mangosim/host.BuildRev="+version, "-o", bin, ".")
	c.Dir = testWd
	c.Env = append(os.Environ(), "GOFLAGS=")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go build mangosim: %v\n%s", err, b)
	}
	return bin
}

// TestVersionReleaseBinary runs the release binary (buildMangosimRelease)
// through the real path, the linker's -X to the line: the linked version is
// the build revision for `version`, `-version` and `--version` alike, exit 0
// and nothing on stderr.
func TestVersionReleaseBinary(t *testing.T) {
	const version = "v0.1.1-test"
	bin := buildMangosimRelease(t, version)
	want := fmt.Sprintf("exit 0\n--- stdout\nmangosim (devel) %s %s %s/%s\n--- stderr\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	for _, args := range [][]string{{"version"}, {"-version"}, {"--version"}} {
		if got := goldenRun(t, bin, t.TempDir(), nil, args...); got != want {
			t.Errorf("release build: mangosim %s =\n%s\nwant\n%s", strings.Join(args, " "), got, want)
		}
	}
}

// TestVersionCmd runs the mangosim binary main() dispatches in: `version`,
// `-version` and `--version` print the one line and exit 0; an argument or
// a flag exits 2 with the usage on stderr and nothing on stdout; -h exits 0.
// usage is a literal, not versionUsage: the text is output the test pins
// (the help/version golden pins it too; the mutant usage-text needs it).
func TestVersionCmd(t *testing.T) {
	const usage = "usage: mangosim version  (no arguments; mangosim -version prints the same line)\n"
	bin := buildMangosim(t)
	for _, c := range []struct {
		args   []string
		rc     int
		stderr string // what stderr holds; "" = nothing, and the line on stdout
	}{
		{[]string{"version"}, 0, ""}, {[]string{"-version"}, 0, ""}, {[]string{"--version"}, 0, ""},
		{[]string{"version", "x"}, 2, usage}, {[]string{"-version", "x"}, 2, usage},
		{[]string{"version", "-h"}, 0, usage},
		{[]string{"version", "-x"}, 2, "flag provided but not defined: -x\n" + usage},
	} {
		head, rest, _ := strings.Cut(goldenRun(t, bin, t.TempDir(), nil, c.args...), "--- stdout\n")
		rc, _ := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(head), "exit "))
		out, errOut, _ := strings.Cut(rest, "--- stderr\n")
		if rc != c.rc || errOut != c.stderr || (c.stderr == "" && !versionRE.MatchString(out)) || (c.stderr != "" && out != "") {
			t.Errorf("mangosim %s: rc %d, stdout %q, stderr %q", strings.Join(c.args, " "), rc, out, errOut)
		}
	}
}

// TestVersionNearMiss: a first argument that is not exactly `version`,
// `-version` or `--version` is not the version command. Each goes to the
// no-command mode (or the unknown-command path) and fails with exit 2, as it
// does without the version command: nothing on stdout, no version line
// anywhere, and the refusal a flag the mode lacks gets or, for a real flag
// (-seed 1, no -wasm), the missing module.
func TestVersionNearMiss(t *testing.T) {
	bin := buildMangosim(t)
	for _, args := range [][]string{
		{"-version=true"}, {"-version=false"}, {"-versionx"}, {"-v"}, {"---version"}, {"-seed", "1"},
	} {
		head, rest, _ := strings.Cut(goldenRun(t, bin, t.TempDir(), nil, args...), "--- stdout\n")
		rc, _ := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(head), "exit "))
		out, errOut, _ := strings.Cut(rest, "--- stderr\n")
		if rc != 2 || out != "" || strings.Contains(out+errOut, runtime.Version()) || strings.Contains(out+errOut, "mangosim (devel)") {
			t.Errorf("mangosim %s: rc %d, stdout %q, stderr %q; want rc 2, no stdout, no version line", strings.Join(args, " "), rc, out, errOut)
		}
	}
}
