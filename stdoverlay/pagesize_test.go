package stdoverlay

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// fakeRuntime is a runtime/runtime.go cut down to the lines around the one
// fixSyscall replaces.
const fakeRuntime = `package runtime

//go:linkname syscall_runtime_envs syscall.runtime_envs
func syscall_runtime_envs() []string { return append([]string{}, envs...) }

//go:linkname syscall_Getpagesize syscall.Getpagesize
func syscall_Getpagesize() int { return int(physPageSize) }

//go:linkname os_runtime_args os.runtime_args
func os_runtime_args() []string { return append([]string{}, argslice...) }
`

// pagesizeLine is upstream's syscall_Getpagesize, the line fixSyscall
// replaces (spelled out here, not taken from syscallPagesizeLine, so that a
// wrong constant fails the tests).
const pagesizeLine = "func syscall_Getpagesize() int { return int(physPageSize) }\n"

// TestFixSyscallFailsClosed: the syscall_Getpagesize line missing, twice,
// only inside a longer line, at the end without a newline, or with a new
// body upstream, and a snippet without a final newline, are refused with an
// error naming the set; other files pass through unchanged; through
// WriteFor the refusal names the toolchain and leaves out unwritten.
func TestFixSyscallFailsClosed(t *testing.T) {
	src, err := Source(Syscall, "runtime/runtime.go")
	if err != nil {
		t.Fatal(err)
	}
	missing := strings.Replace(fakeRuntime, pagesizeLine, "", 1)
	for name, up := range map[string]string{
		"missing":       missing,
		"twice":         strings.Replace(fakeRuntime, pagesizeLine, pagesizeLine+pagesizeLine, 1),
		"twice apart":   fakeRuntime + pagesizeLine,
		"inside longer": strings.Replace(fakeRuntime, pagesizeLine, "// "+pagesizeLine, 1),
		"prefix only":   strings.Replace(fakeRuntime, pagesizeLine, strings.TrimSuffix(pagesizeLine, "\n")+" // x\n", 1),
		"no final nl":   missing + strings.TrimSuffix(pagesizeLine, "\n"),
		"new body":      strings.Replace(fakeRuntime, pagesizeLine, "func syscall_Getpagesize() int { return int(physPageSize / 2) }\n", 1),
		"empty":         "",
	} {
		if _, err := fixSyscall("runtime/runtime.go", []byte(up), src); err == nil || !strings.Contains(err.Error(), "build without the syscall overlay") {
			t.Errorf("%s: err %v, want a refusal naming the syscall overlay", name, err)
		}
	}
	for name, s := range map[string]string{"no newline": "x", "empty": ""} {
		if _, err := fixSyscall("runtime/runtime.go", []byte(fakeRuntime), []byte(s)); err == nil {
			t.Errorf("snippet %s: not refused", name)
		}
	}
	for _, rel := range []string{"syscall/tables_wasip1.go", "syscall/mangosim_wasip1.go", "runtime/proc.go"} {
		if got, err := fixSyscall(rel, []byte(fakeRuntime), src); err != nil || !bytes.Equal(got, src) {
			t.Errorf("%s: err %v, changed %v", rel, err, !bytes.Equal(got, src))
		}
	}
	root := fakeGoroot(t, Syscall)
	if err := os.WriteFile(filepath.Join(root, "src", "runtime", "runtime.go"), []byte(missing), 0o644); err != nil {
		t.Fatal(err)
	}
	pinned := Syscall
	pinned.Files = append([]File(nil), Syscall.Files...)
	n := 0
	for i, f := range pinned.Files {
		if f.Rel == "runtime/runtime.go" {
			pinned.Files[i].Pins, n = []Pin{{SHA256: Sum([]byte(missing))}}, n+1
		}
	}
	if n != 1 {
		t.Fatalf("the syscall set replaces runtime/runtime.go %d times, want 1", n)
	}
	out := filepath.Join(t.TempDir(), "ov")
	if _, err := WriteFor(Options{}, GoEnv{GOROOT: root, GOVERSION: "go9.99"}, out, pinned); err == nil || !strings.Contains(err.Error(), "go9.99: ") || !strings.Contains(err.Error(), "build without the syscall overlay") {
		t.Errorf("WriteFor: %v, want a refusal naming go9.99 and the set", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("%s written", out)
	}
}

// TestFixSyscallReplaces: the output is upstream with the one line replaced
// by the snippet and nothing else changed, for the fake file, the running
// toolchain's runtime.go and every GOROOT in $STDOVERLAY_GOROOTS. The
// snippet returns 4096 on wasip1 only, and upstream's physPageSize
// otherwise, so the runtime's own page (memory growth) is untouched.
func TestFixSyscallReplaces(t *testing.T) {
	src, err := Source(Syscall, "runtime/runtime.go")
	if err != nil {
		t.Fatal(err)
	}
	const body = "func syscall_Getpagesize() int {\n\tif GOOS == \"wasip1\" {\n\t\treturn 4096\n\t}\n\treturn int(physPageSize)\n}\n"
	if !strings.HasSuffix(string(src), "\n"+body) || strings.Count(string(src), "func ") != 1 {
		t.Errorf("snippet:\n%s\nwant comment lines, then\n%s", src, body)
	}
	for _, l := range strings.Split(strings.TrimSuffix(strings.TrimSuffix(string(src), body), "\n"), "\n") {
		if !strings.HasPrefix(l, "// ") {
			t.Errorf("snippet line %q before the function is not a comment", l)
		}
	}
	ups := map[string]string{"fake": fakeRuntime}
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{goroot}
	if v := os.Getenv("STDOVERLAY_GOROOTS"); v != "" {
		roots = append(roots, filepath.SplitList(v)...)
	}
	for _, r := range roots {
		b, err := os.ReadFile(filepath.Join(r, "src", "runtime", "runtime.go"))
		if err != nil {
			t.Fatal(err)
		}
		ups[r] = string(b)
	}
	for name, up := range ups {
		got, err := fixSyscall("runtime/runtime.go", []byte(up), src)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := strings.Replace(up, pagesizeLine, string(src), 1); string(got) != want {
			t.Errorf("%s: fixSyscall is not upstream with the one line replaced:\n%s", name, got)
		}
	}
}
