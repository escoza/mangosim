package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fsGapsDir is the fixture of TestExecFsGaps: examples/boundary/fsgaps, the
// fs-gaps fixture's thirteen tests, os.Symlink, os.Readlink, an
// Lstat and a Stat of a link, a create through a dangling link, the
// readdir's link type, Chtimes read back (epoch 0 included), reloaded and
// cleared by a write, and the two fd directories (/dev/fd counts its
// descriptors, /dev/fd/N reopens at offset 0, in the NEW open's access
// mode, and 0, 1 and 2 reopen in the main process). They pass natively and,
// since the host serves the calls, under mangosim exec too; before that,
// five of the first nine were stable-fails on every seed (path_symlink
// ended the guest as unsupported, Lstat equalled Stat, Chtimes stored
// nothing) and TestWriteClearsChtimes passed without proving anything.
const fsGapsDir = "../../examples/boundary/fsgaps"

// fsGapsTests are the fixture's tests, in its file order.
var fsGapsTests = []string{
	"TestSymlink",
	"TestSymlinkDirComponent",
	"TestSymlinkLoop",
	"TestSymlinkDanglingCreate",
	"TestReaddirLinkType",
	"TestChtimesReadback",
	"TestChtimesZero",
	"TestChtimesReload",
	"TestWriteClearsChtimes",
	"TestFdCountFlat",
	"TestDevFdReopen",
	"TestDevFdReopenAccessMode",
	"TestDevFdStdioReopen",
}

// buildOverlayTestWasm builds dir's test binary for wasip1 the way a shell
// with mangosim env does: with the standard-library overlays and -trimpath
// (mangosim env's exports). The fixture's reopen-mode test calls os.Pipe,
// which the exec overlay set answers (mangosim.pipe); a binary built without
// the overlays has the stock wasip1 stub and the test stable-fails on every
// seed with "Not implemented on wasip1".
func buildOverlayTestWasm(t *testing.T, dir string) string {
	t.Helper()
	rc, envOut, se := runEnv(t, filepath.Join(testWd, dir))
	if rc != 0 {
		skipNoOverlayStderr(t, rc, se)
	}
	out := filepath.Join(t.TempDir(), "pkg.test.wasm")
	c := exec.Command("sh", "-c", envOut+"\nexec go test -c -o '"+out+"' .")
	c.Dir = filepath.Join(testWd, dir)
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go test -c in %s: %v\n%s", dir, err, b)
	}
	return out
}

// TestExecFsGaps runs the fixture natively, where the thirteen pass on the
// Linux box, and under mangosim exec, where the same thirteen must pass on
// every seed (docs/troubleshooting.md's unsupported-call entry names
// os.Symlink no longer: the calls are served; the wasm carries the
// standard-library overlays, as a shell with mangosim env builds it). Both
// runs are verbose, and the vio line the stdio reopen test writes through
// the reopen of /dev/fd/1 must reach each run's output: natively it prints
// on the run's stdout (Linux prints what fd 1's writes print), under exec
// it is a guest-output row of the run's trace, which a verbose exec run
// prints — a reopen that lost the traced output, or a traced write that
// skipped it, would write into nothing and pass on (n, err) alone.
// The vrr line (a reopen of that reopen) must reach both outputs too; the
// vch line (a child reopening its stdout, the fd 1 reopen) the native one:
// exec's output carries no child rows, host TestDevFdChildReopenTraced
// pins that line in the trace.
func TestExecFsGaps(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	nat, natErr := goIn(filepath.Join(testWd, fsGapsDir), "test", "-count=1", "-v", ".")
	if natErr != nil {
		t.Fatalf("run natively, the fixture exits with %v:\n%s", natErr, nat)
	}
	for _, l := range []string{"vio", "vrr", "vch"} {
		if !hasLine(string(nat), l) {
			t.Errorf("the native run's output does not carry the %s line the fixture writes through a reopen of /dev/fd/1:\n%s", l, nat)
		}
	}
	wasm := buildOverlayTestWasm(t, fsGapsDir)
	env := map[string]string{}
	rc, out, rep := runExec(t, fsGapsDir, wasm, env, "-test.v")
	for _, l := range []string{"vio", "vrr"} {
		if !hasLine(out, l) {
			t.Errorf("the exec run's output does not carry the %s line the fixture writes through a reopen of /dev/fd/1:\n%s", l, out)
		}
	}
	if len(rep.Tests) != len(fsGapsTests) {
		var got []string
		for _, ts := range rep.Tests {
			got = append(got, fmt.Sprintf("%s (%s, %d seeds)", ts.Name, ts.Rollup, len(ts.Seeds)))
		}
		t.Fatalf("the report holds %s; want the fixture tests\nstdout:\n%s\nstderr:\n%s", strings.Join(got, ", "), out, "")
	}
	for i, ts := range rep.Tests {
		if ts.Name != fsGapsTests[i] {
			t.Errorf("the report's test %d is %s, want %s", i, ts.Name, fsGapsTests[i])
		}
		if len(ts.Seeds) == 0 {
			t.Errorf("%s ran no seed", ts.Name)
		}
		for _, s := range ts.Seeds {
			if s.Class != clsPass {
				t.Errorf("%s, seed %d: %s (%s)", ts.Name, s.Seed, s.Class, s.Reason)
			}
		}
	}
	if rc != 0 {
		t.Errorf("mangosim exec exits %d, want 0\n%s", rc, out)
	}
}

// hasLine reports whether out holds l as a whole line (surrounding blanks
// ignored), so a marker inside another line does not count.
func hasLine(out, l string) bool {
	for _, x := range strings.Split(out, "\n") {
		if strings.TrimSpace(x) == l {
			return true
		}
	}
	return false
}
