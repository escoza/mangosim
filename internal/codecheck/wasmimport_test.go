package codecheck

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// wasmImportViolations checks the //go:wasmimport directives in files (path
// to content): each names a module the host provides (exports' keys) and a
// function that module exports; a directive line without exactly a module
// and a name is a violation too. Only a line whose text starts with the
// directive counts, so a directive quoted inside a string is not one. It
// returns the violations and the number of directives read.
func wasmImportViolations(files map[string]string, exports map[string][]string) (bad []string, n int) {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		for i, line := range strings.Split(files[p], "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "//go:wasmimport") {
				continue
			}
			n++
			at := p + ":" + strconv.Itoa(i+1)
			f := strings.Fields(line)
			if f[0] != "//go:wasmimport" || len(f) != 3 {
				bad = append(bad, at+": malformed directive "+line)
				continue
			}
			names, ok := exports[f[1]]
			switch {
			case !ok:
				bad = append(bad, at+": module "+f[1]+" is neither host.ImportModule ("+host.ImportModule+") nor wasi_snapshot_preview1")
			case !slices.Contains(names, f[2]):
				bad = append(bad, at+": "+f[1]+"."+f[2]+" is not exported by the host")
			}
		}
	}
	return bad, n
}

// wasmImportFiles returns, by slash path relative to root, the content of
// every Go file under root that mentions go:wasmimport. The walk skips
// nothing: nested modules, _ and . directories, testdata and build-tagged
// files are read like any other (TestWasmImportFilesCoverage).
func wasmImportFiles(root string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "go:wasmimport") {
			rel, _ := filepath.Rel(root, p)
			files[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return files, err
}

// TestWasmImportFilesCoverage: on a fixture tree with a foreign directive in
// each place a walk is tempted to skip (a nested module, an _overlay
// directory, a testdata directory, a dot directory and a build-tagged
// _wasip1.go file), the walk returns every one and each is reported.
func TestWasmImportFilesCoverage(t *testing.T) {
	root := t.TempDir()
	src := func(mod string) string {
		return "//go:build wasip1\n\npackage p\n\n//go:wasmimport " + mod + " f\nfunc f()\n"
	}
	fixture := map[string]string{
		"go.mod":             "module fixture\n",
		"top.go":             src("foreign_top"),
		"nested/go.mod":      "module nested\n",
		"nested/n.go":        src("foreign_nested"),
		"_overlay/o.go":      src("foreign_overlay"),
		"pkg/testdata/td.go": src("foreign_testdata"),
		".hidden/h.go":       src("foreign_hidden"),
		"pkg/shim_wasip1.go": src("foreign_wasip1"),
		"pkg/plain.go":       "package p\n",
		"pkg/notgo.txt":      src("foreign_txt"),
	}
	for p, c := range fixture {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := wasmImportFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".hidden/h.go", "_overlay/o.go", "nested/n.go", "pkg/shim_wasip1.go", "pkg/testdata/td.go", "top.go"}
	got := slices.Sorted(maps.Keys(files))
	if !slices.Equal(got, want) {
		t.Errorf("walk found %v, want %v", got, want)
	}
	bad, n := wasmImportViolations(files, map[string][]string{host.ImportModule: {"f"}})
	if n != len(want) || len(bad) != len(want) {
		t.Errorf("n=%d, violations %v; want %d of each", n, bad, len(want))
	}
	for _, p := range want {
		if !slices.ContainsFunc(bad, func(b string) bool { return strings.HasPrefix(b, p+":5: module foreign_") }) {
			t.Errorf("%s: its foreign directive is not reported in %v", p, bad)
		}
	}
}

// TestWasmImportModule: every //go:wasmimport directive in every Go file
// under the module root (nested modules, _overlay and testdata included:
// the walk skips nothing) imports from host.ImportModule or
// wasi_snapshot_preview1, a function the host's builder exports. A
// directive that names another module would build a guest the host refuses
// to load; one naming an unexported function fails at instantiation.
func TestWasmImportModule(t *testing.T) {
	exports, err := host.HostExports()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := exports[host.ImportModule]; !ok {
		t.Fatalf("host exports no %s module: %v", host.ImportModule, exports)
	}
	files, err := wasmImportFiles(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bad, n := wasmImportViolations(files, exports)
	for _, b := range bad {
		t.Error(b)
	}
	// The tree holds dozens; a walk that found none went blind.
	if n < 10 {
		t.Fatalf("found %d //go:wasmimport directives under the module root, want at least 10", n)
	}
}

// TestWasmImportViolations: the checker's cases on fixtures. Each line
// is one file; a clean one has no violation.
func TestWasmImportViolations(t *testing.T) {
	m := host.ImportModule // the fixtures follow the constant, so a rename of the module keeps them valid
	ex := map[string][]string{m: {"sched_seed"}, "wasi_snapshot_preview1": {"fd_write"}}
	for _, c := range []struct {
		src  string
		want string // "" = clean
	}{
		{"//go:wasmimport " + m + " sched_seed\nfunc f()", ""},
		{"\t//go:wasmimport wasi_snapshot_preview1 fd_write\nfunc f()", ""},
		{"s := \"//go:wasmimport other x\"", ""},
		{"// a comment naming go:wasmimport", ""},
		{"//go:wasmimport other sched_seed", "module other is neither"},
		{"//go:wasmimport " + m + "2 sched_seed", "module " + m + "2 is neither"},
		{"//go:wasmimport " + m + " nosuch", m + ".nosuch is not exported"},
		{"//go:wasmimport wasi_snapshot_preview1 sched_seed", "wasi_snapshot_preview1.sched_seed is not exported"},
		{"//go:wasmimport " + m, "malformed"},
		{"//go:wasmimport " + m + " sched_seed extra", "malformed"},
		{"//go:wasmimportx " + m + " sched_seed", "malformed"},
	} {
		bad, _ := wasmImportViolations(map[string]string{"a.go": c.src}, ex)
		switch {
		case c.want == "" && len(bad) != 0:
			t.Errorf("%q: %v, want clean", c.src, bad)
		case c.want != "" && (len(bad) != 1 || !strings.Contains(bad[0], c.want)):
			t.Errorf("%q: %v, want one violation with %q", c.src, bad, c.want)
		}
	}
	// A violation in the last of several files is found too.
	bad, n := wasmImportViolations(map[string]string{"a.go": "//go:wasmimport mangosim sched_seed", "z.go": "//go:wasmimport mangosim nosuch"}, ex)
	if n != 2 || len(bad) != 1 || !strings.HasPrefix(bad[0], "z.go:1:") {
		t.Errorf("two files: n=%d %v", n, bad)
	}
}
