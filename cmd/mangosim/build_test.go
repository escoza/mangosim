package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/host"
)

func runBuild(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var so, se bytes.Buffer
	rc := buildCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

// Exit 0 builds, 1 diagnosed failure, 2 internal error.
func TestBuildExitCodes(t *testing.T) {
	const fx = "./diag/testdata/fixtures/"
	t.Chdir("../..")
	if rc, so, se := runBuild(t, fx+"clean"); rc != 0 || !strings.Contains(so, "builds for GOOS=wasip1") {
		t.Errorf("clean: rc=%d\n%s%s", rc, so, se)
	}
	// Run-time-only classes warn but build.
	if rc, so, _ := runBuild(t, fx+"exec"); rc != 0 || !strings.Contains(so, "[exec] ") {
		t.Errorf("exec: rc=%d\n%s", rc, so)
	}
	rc, so, _ := runBuild(t, fx+"multi", "-v") // flag after the package, like mangosim test
	if rc != 1 || !strings.Contains(so, "[mmap] ") || !strings.Contains(so, "[flock] ") || !strings.Contains(so, "[cgo] ") || !strings.Contains(so, "--- raw go build output ---") {
		t.Errorf("multi: rc=%d\n%s", rc, so)
	}
	// compat had nothing to refuse there (Note ""), so no no-overlay line;
	// with -compat=false a build that works prints none either
	if strings.Contains(so, "no overlay was applied") {
		t.Errorf("multi: a no-overlay line without a note:\n%s", so)
	}
	if rc, so, se := runBuild(t, "-compat=false", fx+"clean"); rc != 0 || strings.Contains(so+se, "no overlay was applied") {
		t.Errorf("clean, -compat=false: rc=%d\n%s%s", rc, so, se)
	}
	if rc, _, se := runBuild(t, "-nosuchflag"); rc != 2 {
		t.Errorf("bad flag: rc=%d\n%s", rc, se)
	}
	// A typo is a pattern error (exit 1, no wasip1 advice), not exit 2.
	if rc, so, _ := runBuild(t, "./nosuch"); rc != 1 || !strings.Contains(so, "[pattern]") || strings.Contains(so, "wasip1 support") {
		t.Errorf("typo: rc=%d\n%s", rc, so)
	}
	t.Setenv("PATH", t.TempDir()) // no go tool to run: an internal error, not a diagnosis
	if rc, _, se := runBuild(t, fx+"clean"); rc != 2 || !strings.Contains(se, "mangosim build:") {
		t.Errorf("no go: rc=%d\n%s", rc, se)
	}
}

// `mangosim test` whose guest does not build prints the same diagnosis, not the
// raw compiler output alone.
// A failed build's no-overlay line is one line, whatever the note: the
// notes are go command errors, which have several lines (LF or CRLF), runs
// of blanks and a trailing newline.
func TestNoOverlayLine(t *testing.T) {
	const pre = "compat: no overlay was applied: "
	for _, c := range []struct{ note, want string }{
		{"-compat=false was given", "-compat=false was given"},
		{"go list -m all: exit status 1\ngo: errors parsing go.mod:\ngo.mod:5: unknown directive: bogus\n", "go list -m all: exit status 1 go: errors parsing go.mod: go.mod:5: unknown directive: bogus"},
		{"first line\r\nsecond line\r\n", "first line second line"},
		{"\n\t a  \t b\n\n\nc ", "a b c"},
	} {
		got := noOverlayLine(c.note)
		if got != pre+c.want || strings.ContainsAny(got, "\r\n") {
			t.Errorf("noOverlayLine(%q) = %q, want %q", c.note, got, pre+c.want)
		}
	}
}

func TestMangosimTestDiagnosesBuildFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test")
	}
	t.Chdir("../..")
	var so, se bytes.Buffer
	rc := testCmd([]string{"./diag/testdata/testbad", "-out", t.TempDir()}, &so, &se)
	out := dedent(so.String() + se.String())
	if rc != 1 || !strings.Contains(out, "[mmap] go.escoza.com/mangosim/diag/testdata/testbad/guest") || !strings.Contains(out, "fix: ") || !strings.Contains(out, diag.DocsURL+"#mmap") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
	if strings.Contains(out, "--- raw go build output ---") {
		t.Errorf("raw output without -v:\n%s", out)
	}
	so.Reset()
	se.Reset()
	rc = testCmd([]string{"./diag/testdata/testbad", "-out", t.TempDir(), "-v"}, &so, &se)
	if out = dedent(so.String() + se.String()); rc != 1 || !strings.Contains(out, "--- raw go build output ---\n# go.escoza.com/mangosim/diag/testdata/testbad/guest\n") {
		t.Fatalf("-v: rc=%d\n%s", rc, out)
	}
}

// `mangosim build -o` builds a guest with the fast-path imports, -fastpath=false
// without them; both run to the same trace. -overlay prints the flags.
func TestBuildFastpath(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	t.Chdir("../..")
	dir := t.TempDir()
	var wasm [2][]byte
	for i, fp := range []string{"-fastpath=true", "-fastpath=false"} {
		out := filepath.Join(dir, fmt.Sprintf("g%d.wasm", i))
		if rc, so, se := runBuild(t, "-o", out, fp, "./fastpath/testguest"); rc != 0 || !strings.Contains(so, "mangosim: built "+out) {
			t.Fatalf("%s: rc=%d\n%s%s", fp, rc, so, se)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		wasm[i] = b
	}
	if !bytes.Contains(wasm[0], []byte("sha256_block")) || bytes.Contains(wasm[1], []byte("sha256_block")) {
		t.Fatal("-fastpath did not decide the mangosim.sha256_block import")
	}
	var hash [2]string
	for i, w := range wasm {
		r, err := host.Run(w, host.Config{RunSpec: host.RunSpec{Seed: 1, Nodes: 1, StopAt: time.Minute, Net: host.DefaultNet()}, Harness: host.Harness{Fast: true}})
		if err != nil {
			t.Fatal(err)
		}
		hash[i] = r.TraceHash
	}
	if hash[0] != hash[1] {
		t.Errorf("trace %s with the fast path, %s without", hash[0], hash[1])
	}
	if rc, so, se := runBuild(t, "-o", filepath.Join(dir, "x.wasm"), "./fastpath/..."); rc != 2 {
		t.Errorf("-o with a pattern: rc=%d\n%s%s", rc, so, se)
	}
	if rc, so, se := runBuild(t, "-overlay", filepath.Join(dir, "ov")); rc != 0 || !strings.Contains(so, "-overlay="+filepath.Join(dir, "ov", "overlay.json")) {
		t.Errorf("-overlay: rc=%d\n%s%s", rc, so, se)
	}
}

// With GOFIPS140 set to a snapshot the guest's sha256 comes from the frozen
// FIPS module, so the sha256 overlay is not applied and only crc32 is. The
// message says so rather than claiming both.
func TestBuildFastpathGOFIPS140Message(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	t.Chdir("../..")
	out := filepath.Join(t.TempDir(), "g.wasm")
	t.Setenv("GOFIPS140", "v1.0.0")
	rc, so, se := runBuild(t, "-o", out, "./fastpath/testguest")
	if rc != 0 {
		t.Fatalf("rc=%d\n%s%s", rc, so, se)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if im, err := fastImportNames(wasm); err != nil || im["mangosim.sha256_block"] || !im["mangosim.crc32_update"] {
		t.Fatal("expected the crc32 import alone; the premise of this test changed")
	}
	if strings.Contains(so, "sha256, crc32") || !strings.Contains(so, "with the host fast paths (crc32)") || !strings.Contains(so, "sha256 not applied") || !strings.Contains(so, "GOFIPS140=v1.0.0") {
		t.Errorf("message does not match what was built:\n%s", so)
	}
}

// testWasm assembles a minimal module that imports the given "module.name"
// functions (all of type func()) and carries data as a data segment, so a
// test can tell an import from a string that merely spells one.
func testWasm(imports []string, data string) []byte {
	leb := func(n int) []byte { return []byte{byte(n)} } // all sizes here are < 128
	str := func(s string) []byte { return append(leb(len(s)), s...) }
	sec := func(id byte, body []byte) []byte { return append(append([]byte{id}, leb(len(body))...), body...) }
	b := []byte("\x00asm\x01\x00\x00\x00")
	b = append(b, sec(1, []byte{1, 0x60, 0, 0})...) // one type: func()
	if len(imports) > 0 {
		body := leb(len(imports))
		for _, im := range imports {
			mod, name, _ := strings.Cut(im, ".")
			body = append(body, str(mod)...)
			body = append(body, str(name)...)
			body = append(body, 0, 0) // function, type 0
		}
		b = append(b, sec(2, body)...)
	}
	b = append(b, sec(5, []byte{1, 0, 1})...) // one memory, min 1 page
	if data != "" {
		seg := append([]byte{1}, str(data)...) // passive segment
		b = append(b, sec(11, append([]byte{1}, seg...))...)
	}
	return b
}

func TestFastApplied(t *testing.T) {
	const both = "mangosim.sha256_block mangosim.crc32_update"
	for _, c := range []struct {
		name string
		wasm []byte
		used []string
		miss []string
	}{
		{"both", testWasm(strings.Fields(both), ""), []string{"sha256", "crc32"}, nil},
		{"crc32 only", testWasm([]string{"mangosim.crc32_update"}, ""), []string{"crc32"}, []string{"sha256"}},
		{"none", testWasm(nil, ""), nil, []string{"sha256", "crc32"}},
		// The names appear only as data (a guest printing them): not imports.
		{"strings in data only", testWasm(nil, "sha256_block crc32_update"), nil, []string{"sha256", "crc32"}},
		// Right names in the wrong module are not the fast paths.
		{"wrong module", testWasm([]string{"env.sha256_block", "env.crc32_update"}, ""), nil, []string{"sha256", "crc32"}},
		{"not wasm", []byte("sha256_block crc32_update"), nil, []string{"sha256", "crc32"}},
	} {
		used, miss := fastApplied(c.wasm)
		if fmt.Sprint(used) != fmt.Sprint(c.used) || fmt.Sprint(miss) != fmt.Sprint(c.miss) {
			t.Errorf("%s: used %v missing %v", c.name, used, miss)
		}
	}
	if !fastImports(testWasm(strings.Fields(both), "")) || fastImports(testWasm(nil, "sha256_block crc32_update")) {
		t.Error("fastImports disagrees with fastApplied")
	}
}

// A toolchain whose pinned upstream files differ from the ones the fast path
// was written for is refused with a clear error, by -o and by -overlay, and
// no wasm is built. The toolchain here is a fake `go` on PATH that reports a
// GOROOT in which crc32.go (a file the overlay relies on but does not
// replace) has been edited.
func TestBuildFastpathRefusesUnpinnedGo(t *testing.T) {
	t.Chdir("../..")
	real, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, f := range append(append([]fastpath.File(nil), fastpath.Files...), fastpath.Deps...) {
		b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(real)), "src", filepath.FromSlash(f.Rel)))
		if err != nil {
			t.Fatal(err)
		}
		if f.Rel == "hash/crc32/crc32.go" {
			b = append(b, "\n// a future Go changed the hook contract\n"...)
		}
		dst := filepath.Join(root, "src", filepath.FromSlash(f.Rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\necho '{\"GOROOT\":%q,\"GOMODCACHE\":\"\",\"GOVERSION\":\"go9.99\"}'\n", root)
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	out := filepath.Join(t.TempDir(), "g.wasm")
	for _, args := range [][]string{{"-o", out, "./fastpath/testguest"}, {"-overlay", t.TempDir()}} {
		rc, so, se := runBuild(t, args...)
		if rc != 2 || so != "" || !strings.Contains(se, "mangosim build: go9.99: GOROOT/src/hash/crc32/crc32.go has sha256 ") || !strings.Contains(se, "build without the fast path") {
			t.Errorf("%v: rc=%d\n%s%s", args, rc, so, se)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a wasm was built")
	}
}

// dedent drops the indentation go test adds to a multi-line failure message.
func dedent(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimLeft(l, " ")
	}
	return strings.Join(lines, "\n")
}

// UDP in the guest's own code is refused by mangosim test (it would see total
// packet loss until X3) unless -allow-udp; with it the sweep runs and the
// summary carries the warning, and failing traces carry "udp" in the header.
func TestMangosimTestUDPPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test")
	}
	t.Chdir("../..")
	out := t.TempDir()
	var so, se bytes.Buffer
	rc := testCmd([]string{"./diag/testdata/testudp", "-out", out, "-seeds", "1:2"}, &so, &se)
	msg := dedent(so.String() + se.String())
	if rc != 1 || !strings.Contains(msg, "calls UDP APIs in its own module") || !strings.Contains(msg, "-allow-udp") {
		t.Fatalf("refusal: rc=%d\n%s", rc, msg)
	}
	so.Reset()
	se.Reset()
	rc = testCmd([]string{"./diag/testdata/testudp", "-out", out, "-seeds", "1:2", "-allow-udp"}, &so, &se)
	msg = dedent(so.String() + se.String())
	if rc != 0 || !strings.Contains(msg, "build warnings") || !strings.Contains(msg, "[udp] go.escoza.com/mangosim/diag/testdata/testudp/guest") {
		t.Fatalf("allowed: rc=%d\n%s", rc, msg)
	}
}
