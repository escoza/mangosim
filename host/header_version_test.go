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

// TestTraceStreamsRows: the streams key is the random-stream layout the run
// drew with (Header.Streams). Absent or 0 is layout 1, every 0.1.x trace;
// this host draws layout 3 (StreamLayout), so a rerun accepts only 3 and
// refuses every other layout (Header.CheckStreams), with the release to
// replay it with where one is known; a view accepts any. A negative value is
// a bad header for either use, and a value that is not an int fails the
// decode. Each row runs through ReadTraceFile for a rerun and for a view.
// The boundary rows: 0 is the absent form (-1 is refused as negative), 2 is
// the layout below this host's and 4 the one above (both refused), and 1 is
// the released layout. The last
// rows pin the order of the checks: version, disk model, stream layout, then
// the body.
func TestTraceStreamsRows(t *testing.T) {
	const base = `"guest_sha256":"g","host":"h1","go":"go1","seed":1,"args":null`
	const refusal = "trace header: recorded with random-stream layout "
	const here = "; this mangosim draws the fault plan and the message delays from separate streams (layout 3), so the seed gives a different run here. Replay it with the release that recorded it (host h1)"
	const old = refusal + "1 (mangosim 0.1.x)" + here
	const badJSON = "bad trace header: "
	for _, tc := range []struct {
		name, key string // key: the streams member with its comma, "" for absent
		rerun     string // "" accepted, else a substring of the error
		view      string // "" accepted, else a substring of the error
	}{
		{"absent", "", old, ""},
		{"null", `"streams":null,`, old, ""},
		{"0", `"streams":0,`, old, ""},
		{"1", `"streams":1,`, old, ""},
		{"2", `"streams":2,`, refusal + "2" + here, ""},
		{"3", `"streams":3,`, "", ""},
		{"4", `"streams":4,`, refusal + "4" + here, ""},
		{"MaxInt64", `"streams":9223372036854775807,`, refusal + "9223372036854775807" + here, ""},
		{"-1", `"streams":-1,`, "bad trace header: streams -1", "bad trace header: streams -1"},
		{"MinInt64", `"streams":-9223372036854775808,`, "bad trace header: streams -9223372036854775808", "bad trace header: streams -9223372036854775808"},
		{"2^63", `"streams":9223372036854775808,`, badJSON + "json: cannot unmarshal number 9223372036854775808", badJSON + "json: cannot unmarshal number 9223372036854775808"},
		{"a string", `"streams":"2",`, badJSON, badJSON},
		{"a float", `"streams":2.5,`, badJSON, badJSON},
		{"a bool", `"streams":true,`, badJSON, badJSON},
		{"an array", `"streams":[2],`, badJSON, badJSON},
		{"an object", `"streams":{"n":2},`, badJSON, badJSON},
		{"2, version 3", `"version":3,"streams":2,`, "recorded by a newer mangosim (header version 3", "recorded by a newer mangosim (header version 3"},
		{"-1, version 3", `"version":3,"streams":-1,`, "recorded by a newer mangosim (header version 3", "recorded by a newer mangosim (header version 3"},
		{"3, version 2", `"version":2,"streams":3,`, "", ""},
		{"2, version 2", `"version":2,"streams":2,`, refusal + "2" + here, ""},
		{"1, version 2", `"version":2,"streams":1,`, old, ""},
		{"2, unknown disk model", `"streams":2,"disk":"zfs+linux",`, "bad trace header (written by another mangosim?)", "bad trace header (written by another mangosim?)"},
		{"3, body mismatch", `"streams":3,`, "trace body does not match its header", "trace body does not match its header"},
		{"1, body mismatch", `"streams":1,`, old, "trace body does not match its header"},
		{"2, body mismatch", `"streams":2,`, refusal + "2" + here, "trace body does not match its header"},
	} {
		j := `{` + tc.key + base + `}`
		file := headerLine(j)
		if strings.Contains(tc.name, "body mismatch") {
			file = append(file, []byte("0.000000001 sim edited\n")...) // a second line the header's sha256 does not cover
		}
		_, _, errRerun := ReadTraceFile(file, TraceForRerun)
		_, _, errView := ReadTraceFile(file, TraceForView)
		got := map[string]error{"rerun": errRerun, "view": errView}
		for _, use := range []string{"rerun", "view"} {
			e, want := got[use], tc.rerun
			if use == "view" {
				want = tc.view
			}
			switch {
			case want == "" && e != nil:
				t.Errorf("%s: %s: %v, want accepted", tc.name, use, e)
			case want != "" && (e == nil || !strings.Contains(e.Error(), want)):
				t.Errorf("%s: %s: %v, want %q", tc.name, use, e, want)
			}
		}
		// The layout refusal is the whole message, not a prefix of it.
		if tc.rerun != "" && strings.HasPrefix(tc.rerun, refusal) && got["rerun"] != nil && got["rerun"].Error() != tc.rerun {
			t.Errorf("%s: rerun: %q, want exactly %q", tc.name, got["rerun"], tc.rerun)
		}
	}
	// The zero TraceUse is no use: it reads nothing, and its error comes
	// before the file's, for a file with no header at all. Outside this
	// package a use cannot be spelled any other way (one unexported field),
	// so the zero value is the only use that is neither constant.
	const zero = "trace use: the zero TraceUse; pass host.TraceForRerun or host.TraceForView"
	for _, b := range [][]byte{headerLine(`{` + base + `}`), []byte("0.000000000 sim x\n")} {
		if _, _, err := ReadTraceFile(b, TraceUse{}); err == nil || err.Error() != zero {
			t.Errorf("ReadTraceFile(TraceUse{}) = %v, want %q", err, zero)
		}
	}
	if TraceForRerun == TraceForView || TraceForRerun == (TraceUse{}) || TraceForView == (TraceUse{}) {
		t.Errorf("the two uses and the zero value must differ: rerun %v, view %v", TraceForRerun, TraceForView)
	}
	// Header.CheckStreams on its own: the layout this host draws passes, with
	// the key absent or set to it; the refusal names the layout recorded and,
	// for layout 1, the release that recorded with it: the sentence the plan
	// gives for this host (layout 3) reading a 0.1.x trace. A layout 2 trace
	// (main between the two stream PRs, never released) is refused the same
	// way, with no release named. The layout 1
	// host's wording (one stream) stays pinned through streamLayoutRefusal.
	for _, tc := range []struct {
		streams int
		want    string // "" accepted, else the whole message
	}{
		{0, old}, {1, old},
		{2, refusal + "2" + here},
		{3, ""},
		{4, refusal + "4" + here},
		{-2, "trace header: recorded with random-stream layout -2; this mangosim draws the fault plan and the message delays from separate streams (layout 3), so the seed gives a different run here. Replay it with the release that recorded it (host h1)"},
	} {
		h := Header{Streams: tc.streams, Host: "h1"}
		err := h.CheckStreams()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("CheckStreams(streams %d) = %v, want accepted", tc.streams, err)
		case tc.want != "" && (err == nil || err.Error() != tc.want):
			t.Errorf("CheckStreams(streams %d) = %q, want %q", tc.streams, err, tc.want)
		}
	}
	if got, want := streamLayoutRefusal(1, 2, "h9"), "trace header: recorded with random-stream layout 1 (mangosim 0.1.x); this mangosim draws the fault plan and the message delays from separate streams (layout 2), so the seed gives a different run here. Replay it with the release that recorded it (host h9)"; got == nil || got.Error() != want {
		t.Errorf("streamLayoutRefusal(1, 2) = %v, want %q", got, want)
	}
	if got, want := streamLayoutRefusal(2, 1, "h9"), "trace header: recorded with random-stream layout 2; this mangosim draws the fault plan and the message delays from one stream (layout 1), so the seed gives a different run here. Replay it with the release that recorded it (host h9)"; got == nil || got.Error() != want {
		t.Errorf("streamLayoutRefusal(2, 1) = %v, want %q", got, want)
	}
}
