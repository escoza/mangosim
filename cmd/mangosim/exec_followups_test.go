package main

// Regression tests for the follow-ups of the reviews of #210, #223 and #226:
// symlinks into the package's own skipped directories, a fixture loop to a
// strict ancestor, internal errors exiting 2, and the guest-trap check.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// snapshotTree builds a package directory with the files rel -> content, and
// the symlinks link -> target (all relative to the directory), and returns
// the directory.
func snapshotTree(t *testing.T, files map[string]string, links map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, s := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, target := range links {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
	}
	return dir
}

// mountPaths is the set of paths of m's files, relative to the guest root.
func mountPaths(m *execMount) map[string]bool {
	got := map[string]bool{}
	for _, f := range m.files {
		got[f.Path] = true
	}
	return got
}

// TestSnapshotSymlinkIntoSkippedDir (#226 review 328): a symlink inside the
// package directory that points into .git, mangosim-out or .mangosim (all of which
// the snapshot skips) was followed, because only "inside the package" was
// asked. Their files change from run to run, so the mount's hash changed
// and a run's own replay was refused. Such links are now skipped, with a
// warning, like a link that leaves the package.
func TestSnapshotSymlinkIntoSkippedDir(t *testing.T) {
	dir := snapshotTree(t, map[string]string{
		"a.txt":                   "A",
		".git/config":             "git 1",
		"mangosim-out/exec/t.txt": "out 1",
		compatSubdir + "/m.txt":   "mangosim 1",
		"sub/b.txt":               "B",
		"other/d.txt":             "D",
	}, map[string]string{
		"ok.txt":          "a.txt",
		"sub/peer":        "../other", // a directory link that stays in the snapshot
		"gitfile":         ".git/config",
		"gitdir":          ".git",
		"outfile":         "mangosim-out/exec/t.txt",
		"outdir":          "mangosim-out",
		"mangosimdir":     compatSubdir,
		"sub/deepgit":     "../.git/config",
		"sub/inout":       "../mangosim-out/exec",
		"sub/mangosimfil": "../" + compatSubdir + "/m.txt",
	})
	m1, err := snapshotDir(dir, "/pkg", false, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := mountPaths(m1)
	for _, p := range []string{"/pkg/a.txt", "/pkg/ok.txt", "/pkg/sub/b.txt", "/pkg/sub/peer", "/pkg/sub/peer/d.txt"} {
		if !got[p] {
			t.Errorf("%s is not in the mount (an in-package link must still be followed)", p)
		}
	}
	for p := range got {
		for _, bad := range []string{"gitfile", "gitdir", "outfile", "outdir", "mangosimdir", "deepgit", "inout", "mangosimfil"} {
			if strings.Contains(p, bad) {
				t.Errorf("%s is in the mount: a link into a skipped directory was followed", p)
			}
		}
	}
	if n := len(m1.warns); n != 8 {
		t.Errorf("%d warnings, want 8 (one per link into a skipped directory):\n%s", n, strings.Join(m1.warns, "\n"))
	}
	for _, w := range m1.warns {
		if !strings.Contains(w, "skips") {
			t.Errorf("warning %q does not say the snapshot skips the target", w)
		}
	}
	// The effect: the files behind those links change between runs, and the
	// mount's hash (which a replay checks) must not.
	for rel, s := range map[string]string{".git/config": "git 2", "mangosim-out/exec/t.txt": "out 2", compatSubdir + "/m.txt": "mangosim 2"} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m2, err := snapshotDir(dir, "/pkg", false, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if m2.sha != m1.sha {
		t.Errorf("mount sha256 changed with the contents of .git, mangosim-out and .mangosim: %s vs %s", m1.sha, m2.sha)
	}
}

// TestSnapshotLoopToStrictAncestor: sub/up -> .. leads to a directory that
// is a strict ancestor of the link's own directory, not that directory
// itself. It must be skipped as a loop, while a sibling link is still
// followed. Each loop gets its own tree: with several loops in one tree the
// copy (if the check were wrong) would branch at every level and exhaust the
// machine's memory instead of failing the test.
func TestSnapshotLoopToStrictAncestor(t *testing.T) {
	for _, c := range []struct{ name, link, target string }{
		{"parent", "sub/up", ".."},
		{"grandparent", "sub/in/up2", "../.."},
		{"self", "sub/to-self", "."},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := snapshotTree(t, map[string]string{
				"a.txt":        "A",
				"sub/b.txt":    "B",
				"sub/in/c.txt": "C",
				"other/d.txt":  "D",
			}, map[string]string{
				c.link:        c.target,
				"sub/sibling": "../other",
			})
			m, err := snapshotDir(dir, "/pkg", false, dir, "", "")
			if err != nil {
				t.Fatal(err)
			}
			got := mountPaths(m)
			for _, p := range []string{"/pkg/a.txt", "/pkg/sub/b.txt", "/pkg/sub/in/c.txt", "/pkg/sub/sibling/d.txt"} {
				if !got[p] {
					t.Errorf("%s is not in the mount", p)
				}
			}
			loop := "/pkg/" + c.link
			for p := range got {
				if p == loop || strings.HasPrefix(p, loop+"/") {
					t.Errorf("%s is in the mount: the loop %s -> %s was followed", p, c.link, c.target)
				}
			}
			if n := strings.Count(strings.Join(m.warns, "\n"), "loops back"); n != 1 {
				t.Errorf("%d loop warnings, want 1:\n%s", n, strings.Join(m.warns, "\n"))
			}
		})
	}
}

// TestLinkLoops pins the loop check on its own: the end-to-end test above
// cannot, for a check that wrongly says "no loop" makes the copy run without
// end (and eat the machine's memory). A link to t loops when a followed link
// lives in t or below it.
func TestLinkLoops(t *testing.T) {
	for _, c := range []struct {
		target string
		locs   []string
		want   bool
	}{
		{"/p", []string{"/p"}, true},                  // a link to its own directory
		{"/p", []string{"/p/sub"}, true},              // sub/up -> .. : a strict ancestor
		{"/p", []string{"/p/sub/in"}, true},           // sub/in/up2 -> ../..
		{"/p", []string{"/p/x", "/p/sub/in"}, true},   // a chain of links
		{"/p/other", []string{"/p/sub"}, false},       // a sibling
		{"/p/sub", []string{"/p"}, false},             // a link to a child
		{"/p/sub", []string{"/p/subtle"}, false},      // a name prefix is not a parent
		{"/p/sub", []string{"/p/other", "/p"}, false}, // only the links' homes count
	} {
		if got := linkLoops(c.target, c.locs); got != c.want {
			t.Errorf("linkLoops(%q, %q) = %v, want %v", c.target, c.locs, got, c.want)
		}
	}
}

// hostTrace is a trace of the test node n0.0 with the given lines.
func hostTrace(lines ...string) *host.Result {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("0.000000000 n0.0      " + l + "\n")
	}
	return &host.Result{Trace: []byte(b.String())}
}

// TestInternalErrorExitsTwo (#210 follow-up 1): a failure of mangosim itself (a
// panic in a host import, a failed instantiation, a host.Run error) says
// nothing about the test, so it is exit 2 ahead of every MANGOSIM_*_OK excuse,
// not an inconclusive (exit 3, which MANGOSIM_INCONCLUSIVE_OK=1 turned into 0).
func TestInternalErrorExitsTwo(t *testing.T) {
	panicLine := "error mangosim.fd_read: [0x10, +4) is outside guest memory (recovered by wazero)"
	for _, c := range []struct {
		name string
		r    *host.Result
		err  error
	}{
		{"host import panic", hostTrace("| === RUN   TestX", panicLine, "exit 255"), nil},
		{"instantiate failure", hostTrace("| === RUN   TestX", `error module[mangosim] import "env.foo": unresolved`, "exit 255"), nil},
		{"host.Run error", nil, os.ErrInvalid},
	} {
		o := classify(withErrMarks, "TestX", c.r, c.err, "1s", "0s")
		if o.Class != clsInternal || !strings.HasPrefix(o.Reason, "host: ") {
			t.Errorf("%s: classify %s (%s), want %s", c.name, o.Class, o.Reason, clsInternal)
		}
		recs := []execRecord{{Seed: 1, Class: clsPass}, {Seed: 2, Class: o.Class, Reason: o.Reason}}
		roll, _ := rollup(recs)
		if roll != rollInternal {
			t.Errorf("%s: rollup %s, want %s", c.name, roll, rollInternal)
		}
		for _, env := range []*execOpts{{}, {excused: exc(rollFlaky)}, {excused: exc(rollInconclusive)}, {excused: exc(rollUnsupported)}, {excused: exc(rollFlaky, rollInconclusive, rollUnsupported)}} {
			// the other tests of the package are clean, flaky or skipped
			counts := map[string]int{roll: 1, rollStablePass: 3, rollFlaky: 1, rollInconclusive: 1}
			if got := exitOf(counts, env); got != 2 {
				t.Errorf("%s: exit %d with %+v, want 2", c.name, got, *env)
			}
		}
	}
	// an internal seed outranks a failing one in the roll-up, and says so
	roll, reason := rollup([]execRecord{{Seed: 1, Class: clsFail, Reason: "boom"}, {Seed: 2, Class: clsInternal, Reason: "host: x"}})
	if roll != rollInternal || !strings.Contains(reason, "host: x") || !strings.Contains(reason, "also fail") {
		t.Errorf("fail + internal: rollup %s (%s)", roll, reason)
	}
	// negatives: the excuses still work for what they cover
	o := &execOpts{excused: exc(rollFlaky, rollInconclusive)}
	if got := exitOf(map[string]int{rollFlaky: 1, rollInconclusive: 1, rollStablePass: 1}, o); got != 0 {
		t.Errorf("flaky + inconclusive under their excuses: exit %d, want 0", got)
	}
	if got := exitOf(map[string]int{rollStableFail: 1, rollStablePass: 1}, o); got != 1 {
		t.Errorf("a failing test: exit %d, want 1", got)
	}
	if got := exitOf(map[string]int{rollInconclusive: 1}, &execOpts{}); got != 3 {
		t.Errorf("an inconclusive test: exit %d, want 3", got)
	}
	// a replay of an internal-error trace is not a reproduced failure either
	if rc, note := replayExecExit(clsInternal); rc != 2 || !strings.Contains(note, "internal") {
		t.Errorf("replayExecExit(internal) = %d, %q; want 2", rc, note)
	}
	// the help text and the exit code agree
	if h := execHelp(); !strings.Contains(h, "no MANGOSIM_*_OK excuses it") {
		t.Error("mangosim exec help does not say internal errors exit 2 whatever the excuses")
	}
}

// TestGuestTrapNeedsNoRecoveredPanic (#223 review 333): only a wasm trap of
// the guest is a crash. A host panic is never one, even when its message
// starts with "wasm error: " (the panic value can quote guest text), and
// the guest's own output (stderr lands in the trace as a "| " line) never
// counts as a host error line.
func TestGuestTrapNeedsNoRecoveredPanic(t *testing.T) {
	for _, c := range []struct {
		hostErr string
		want    bool
	}{
		{"wasm error: unreachable", true},
		{`"wasm error: integer divide by zero\nwasm stack trace:\n\tmain.f(i32)"`, true},
		{"wasm error: x (recovered by wazero)", false},
		{`"wasm error: x (recovered by wazero)\nwasm stack trace:\n\tmain.f()"`, false},
		// wazero puts the marker at the end of the first line only; the same
		// text on a later line (a stack trace) does not make a host panic.
		{`"wasm error: unreachable\nwasm stack trace:\n\tmain.f()\n(recovered by wazero)"`, true},
		{"wasm error: unreachable\nwasm stack trace:\n\tmain.f (recovered by wazero)", true},
		{"wasm error: x (recovered by wazero)\nwasm stack trace:\n\tmain.f()", false},
		{`"wasm error: x (recovered by wazero)"`, false},
		{"mangosim.fd_read: bad (recovered by wazero)", false},
		{`module[mangosim] import "env.foo": unresolved`, false},
		{"", false},
	} {
		if got := guestTrap(c.hostErr); got != c.want {
			t.Errorf("guestTrap(%q) = %v, want %v", c.hostErr, got, c.want)
		}
	}
	// A guest printing "wasm error:" (and the whole "error wasm error:" form)
	// to stderr, with a host panic: the host panic decides, so the run is an
	// internal error, never a fail (a crash) and never excusable.
	for _, c := range []struct {
		name string
		r    *host.Result
	}{
		{"guest output then host panic", hostTrace("| === RUN   TestX", "| wasm error: out of bounds memory access", "| error wasm error: unreachable", "error mangosim.fd_read: bad (recovered by wazero)", "exit 255")},
		{"host panic quoting a trap", hostTrace("| === RUN   TestX", "| wasm error: unreachable", `error "wasm error: unreachable (recovered by wazero)\nwasm stack trace:\n\tmain.f()"`, "exit 255")},
		{"host panic then guest output", hostTrace("| === RUN   TestX", "error mangosim.fd_read: bad (recovered by wazero)", "| wasm error: unreachable", "exit 255")},
	} {
		o := classify(withErrMarks, "TestX", c.r, nil, "1s", "0s")
		if o.Class != clsInternal {
			t.Errorf("%s: %s (%s), want %s", c.name, o.Class, o.Reason, clsInternal)
		}
	}
	// negative: a real trap, with the same guest output, is still a fail
	if o := classify(withErrMarks, "TestX", hostTrace("| === RUN   TestX", "| wasm error: spoof", "error wasm error: unreachable", "exit 255"), nil, "1s", "0s"); o.Class != clsFail {
		t.Errorf("real trap: %s (%s), want fail", o.Class, o.Reason)
	}
}
