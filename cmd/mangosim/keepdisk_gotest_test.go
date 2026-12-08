package main

// TestKeepDiskGoTestExec is in a file of its own that uses only helpers older
// than the disk capture, so the same file runs against a mangosim without it
// and fails there (the PR's failing-on-old evidence).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// keepdiskFixture is the package whose tests write test.db under t.TempDir()
// and then end in one way each.
const keepdiskFixture = "testdata/exec/keepdisk"

// keepKnown is the fixture's test.db content (keepdisk.Known).
const keepKnown = "keepdisk-known-bytes-0123456789\n"

// keepManifest is the part of MANIFEST.json these tests read.
type keepManifest struct {
	Format   int    `json:"format"`
	Target   string `json:"target"`
	Seed     uint64 `json:"seed"`
	TraceSHA string `json:"trace_sha256"`
	Captures []struct {
		Dir     string `json:"dir"`
		Point   string `json:"point"`
		View    string `json:"view"`
		Node    int    `json:"node"`
		Line    int    `json:"line"`
		Trigger string `json:"trigger"`
		Files   []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	} `json:"captures"`
}

func readKeepManifest(t *testing.T, dir string) keepManifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "MANIFEST.json"))
	if err != nil {
		t.Fatalf("no MANIFEST.json: %v", err)
	}
	var m keepManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// keepFilesUnder maps each file named name under dir/capture to its content,
// keyed by its path relative to dir/capture. It is found by name because the
// guest draws the name of t.TempDir()'s directory.
func keepFilesUnder(t *testing.T, dir, capture, name string) map[string]string {
	t.Helper()
	root := filepath.Join(dir, capture)
	got := map[string]string{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				t.Errorf("read %s: %v", p, rerr)
			}
			rel, _ := filepath.Rel(root, p)
			got[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return got
}

// keepWallTime is a wall-clock duration in go test's or the runner's output:
// two runs of the same seed differ there and nowhere else.
var keepWallTime = regexp.MustCompile(`[0-9]+(\.[0-9]+)?(ns|µs|us|ms|s|m)\b`)

// keepSplit is out without wall times, and the lines a capture added (the
// "kept" line and the no-error-line note), which it leaves out.
func keepSplit(out string) (rest string, added []string) {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, ": kept ") || strings.Contains(l, "the test failed without") {
			added = append(added, l)
			continue
		}
		keep = append(keep, keepWallTime.ReplaceAllString(l, "T"))
	}
	return strings.Join(keep, "\n"), added
}

// TestKeepDiskGoTestExec is the user's path, as a child process: `go test
// -exec 'mangosim exec'` on the fixture package, first recording the failing
// seed, then replaying it with MANGOSIM_REPLAY, then the same with
// MANGOSIM_KEEP_DISK. The fixture writes test.db under t.TempDir(), syncs it
// and calls t.Fatalf; testing's cleanup then removes the directory. The tree
// must hold test.db under fail-n0 (taken at the t.Fatalf line) and not under
// end-n0 (after the cleanup). A mangosim without the capture ignores the
// variable and writes no tree.
func TestKeepDiskGoTestExec(t *testing.T) {
	if testing.Short() {
		t.Skip("builds mangosim and runs go test three times")
	}
	bin := buildMangosim(t)
	out := t.TempDir()
	goTest := func(env ...string) (int, string) {
		t.Helper()
		c := exec.Command("go", "test", "-count=1", "-exec", bin+" exec", "-run", "^TestFatal$", ".")
		c.Dir = filepath.Join(testWd, keepdiskFixture)
		c.Env = append(os.Environ(), append([]string{"GOOS=wasip1", "GOARCH=wasm", "MANGOSIM_OUT=" + out, "MANGOSIM_SEEDS=1:1", "MANGOSIM_J=1"}, env...)...)
		var b bytes.Buffer
		c.Stdout, c.Stderr = &b, &b
		err := c.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return 0, b.String()
		case errors.As(err, &ee):
			return ee.ExitCode(), b.String()
		}
		t.Fatalf("go test: %v\n%s", err, b.String())
		return 0, ""
	}

	// (1) The plain run fails and records the seed's trace.
	rc, o1 := goTest()
	if rc != 1 {
		t.Fatalf("plain run: exit %d, want 1\n%s", rc, o1)
	}
	rb, err := os.ReadFile(filepath.Join(execPkgOut(t, out, keepdiskFixture), "report.json"))
	if err != nil {
		t.Fatalf("no report: %v\n%s", err, o1)
	}
	var rep execReport
	if err := json.Unmarshal(rb, &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Tests) != 1 || len(rep.Tests[0].Seeds) != 1 || rep.Tests[0].Seeds[0].Trace == "" {
		t.Fatalf("report %+v", rep.Tests)
	}
	trace := rep.Tests[0].Seeds[0].Trace
	if !strings.Contains(o1, filepath.Base(trace)) {
		t.Errorf("the plain run's output does not name the trace %s\n%s", trace, o1)
	}

	// (2) The replay, and (3) the replay with the capture: the same exit code
	// and output, plus one line.
	rcS, oS := goTest("MANGOSIM_REPLAY=" + trace)
	keep := filepath.Join(t.TempDir(), "keep")
	rcK, oK := goTest("MANGOSIM_REPLAY="+trace, "MANGOSIM_KEEP_DISK="+keep)
	if rcK != rcS {
		t.Errorf("exit %d with the capture, %d without\n--- without\n%s--- with\n%s", rcK, rcS, oS, oK)
	}
	restS, addS := keepSplit(oS)
	restK, addK := keepSplit(oK)
	if len(addS) != 0 || len(addK) != 1 || restK != restS {
		t.Errorf("output with the capture is not the replay's plus one line (added %q)\n--- without\n%s\n--- with\n%s", addK, oS, oK)
	}
	m := readKeepManifest(t, keep)

	// The tree holds the db file, taken at the t.Fatalf line.
	fail := keepFilesUnder(t, keep, "fail-n0", "test.db")
	if len(fail) != 1 {
		t.Fatalf("test.db under fail-n0: %v, want exactly one\n%s", fail, oK)
	}
	var failPath string
	for p, c := range fail {
		failPath = p
		if c != keepKnown {
			t.Errorf("fail-n0/%s = %q, want %q", p, c, keepKnown)
		}
		if !strings.Contains(p, "tmp/") {
			t.Errorf("fail-n0/%s is not below the tmp directory", p)
		}
	}
	// The cleanup ran: the end of the run no longer has it.
	if end := keepFilesUnder(t, keep, "end-n0", "test.db"); len(end) != 0 {
		t.Errorf("test.db under end-n0 %v: the fixture's cleanup did not run", end)
	}
	sum := sha256.Sum256([]byte(keepKnown))
	var sawFail, sawEnd, sawSHA bool
	for _, c := range m.Captures {
		switch c.Dir {
		case "fail-n0":
			sawFail = c.Point == "error-line" && c.Trigger == "error-mark" && c.Line > 0
			for _, f := range c.Files {
				if strings.HasSuffix(failPath, f.Path) && f.SHA256 == hex.EncodeToString(sum[:]) {
					sawSHA = true
				}
			}
		case "end-n0":
			sawEnd = c.Point == "end"
		}
	}
	if !sawFail || !sawEnd || !sawSHA {
		t.Errorf("manifest: fail-n0 error-line/error-mark with a line %v, end-n0 %v, test.db sha256 %v\n%+v", sawFail, sawEnd, sawSHA, m.Captures)
	}
}
