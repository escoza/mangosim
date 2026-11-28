package host

import (
	"runtime/debug"
	"strings"
	"testing"
)

// TestHostVersionOrder pins hostVersion's order over its four sources:
// BuildRev, the vcs revision, the main module version, the executable
// digest. Each row sets every source after the one it expects, so swapping
// two adjacent sources changes a row, and "(devel)" and "" fall through to
// the digest instead of being taken as versions.
func TestHostVersionOrder(t *testing.T) {
	const exe = "exe:0123456789ab"
	rev := debug.BuildSetting{Key: "vcs.revision", Value: "4481b24e88092db771014d4d2d68ba5c9b9b67e9"}
	dirty := debug.BuildSetting{Key: "vcs.modified", Value: "true"}
	clean := debug.BuildSetting{Key: "vcs.modified", Value: "false"}
	bi := func(version string, s ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: "example.com/tool", Version: version}, Settings: s}
	}
	for _, c := range []struct {
		name     string
		buildRev string
		bi       *debug.BuildInfo
		want     string
	}{
		{"BuildRev over all", "abc", bi("v1.2.3", rev, dirty), "abc"},
		{"BuildRev over the digest", "abc", nil, "abc"},
		{"vcs over module", "", bi("v1.2.3", rev, clean), rev.Value},
		// A checkout build at a tag: Go stamps the clean release, and the
		// revision still wins, since a local tag can name any commit.
		{"vcs over a clean release, no vcs.modified", "", bi("v1.2.3", rev), rev.Value},
		{"vcs over a clean pre-release", "", bi("v0.1.0-rc.1", rev, clean), rev.Value},
		{"vcs over a pseudo-version", "", bi("v0.0.0-20261124040634-4481b24e8809", rev, clean), rev.Value},
		{"vcs over a tag-based pseudo-version", "", bi("v1.2.4-0.20261124040634-4481b24e8809", rev, clean), rev.Value},
		{"vcs dirty over module", "", bi("v1.2.3", rev, dirty), rev.Value + "+dirty"},
		{"vcs over (devel): a checkout build", "", bi("(devel)", rev, dirty), rev.Value + "+dirty"},
		{"vcs over empty version", "", bi("", rev), rev.Value},
		{"module over digest", "", bi("v1.2.3"), "v1.2.3"},
		{"pseudo-version over digest", "", bi("v0.0.0-20261124040634-4481b24e8809"), "v0.0.0-20261124040634-4481b24e8809"},
		{"module, modified but no revision", "", bi("v1.2.3", dirty), "v1.2.3"},
		{"empty revision falls through", "", bi("v1.2.3", debug.BuildSetting{Key: "vcs.revision"}), "v1.2.3"},
		{"(devel) falls through", "", bi("(devel)"), exe},
		{"empty version falls through", "", bi(""), exe},
		{"(devel) with only vcs.modified falls through", "", bi("(devel)", dirty), exe},
		{"no build info", "", nil, exe},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := hostVersion(c.buildRev, c.bi, func() string { return exe }); got != c.want {
				t.Errorf("hostVersion(%q, ...) = %q, want %q", c.buildRev, got, c.want)
			}
		})
	}
}

// TestHostVersionTestBinary: a test binary has no BuildRev and no vcs
// revision, and its main module version is "" or "(devel)", so HostVersion
// is the executable digest, as before the module version was a source.
func TestHostVersionTestBinary(t *testing.T) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("no build info in the test binary")
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			t.Skipf("test binary has a vcs revision %q", s.Value)
		}
	}
	if BuildRev != "" || (bi.Main.Version != "" && bi.Main.Version != "(devel)") {
		t.Skipf("BuildRev %q, module version %q", BuildRev, bi.Main.Version)
	}
	if got := HostVersion(); !strings.HasPrefix(got, "exe:") {
		t.Errorf("HostVersion() = %q in a test binary, want exe:<digest>", got)
	}
}
