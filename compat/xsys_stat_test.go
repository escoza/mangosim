package compat_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// Stat_t.Mode carries the file type: the overlay maps every WASI file type
// to its S_IFMT bits (the wasip1 syscall.Stat_t has only permission bits in
// Mode), so Stat, Lstat and Fstat can say directory, symlink, device, socket.
// The behaviour itself is run under mangosim exec for a file and a directory
// (cmd/mangosim TestExecXsysStatFileTypes; the host has no symlinks to run);
// this checks the table has no gap and that fill uses it.
func TestXsysStatMapsEveryFiletype(t *testing.T) {
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, xsysOverlay, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := func(n ast.Node) string {
		return string(src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
	}
	cases := map[string]string{}
	fill := false
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fd.Name.Name {
		case "fill":
			ast.Inspect(fd, func(n ast.Node) bool {
				if kv, ok := n.(*ast.KeyValueExpr); ok && text(kv.Key) == "Mode" {
					fill = strings.Contains(text(kv.Value), "fileTypeBits(st.Filetype)")
				}
				return true
			})
		case "fileTypeBits":
			ast.Inspect(fd, func(n ast.Node) bool {
				cc, ok := n.(*ast.CaseClause)
				if !ok || len(cc.Body) != 1 {
					return true
				}
				ret, ok := cc.Body[0].(*ast.ReturnStmt)
				if !ok {
					return true
				}
				for _, e := range cc.List {
					if sel, ok := e.(*ast.SelectorExpr); ok {
						cases[sel.Sel.Name] = text(ret.Results[0])
					}
				}
				return true
			})
		}
	}
	if !fill {
		t.Error("Stat_t.fill does not take Mode from fileTypeBits(st.Filetype)")
	}
	want := map[string]string{
		"FILETYPE_REGULAR_FILE":     "S_IFREG",
		"FILETYPE_DIRECTORY":        "S_IFDIR",
		"FILETYPE_SYMBOLIC_LINK":    "S_IFLNK",
		"FILETYPE_CHARACTER_DEVICE": "S_IFCHR",
		"FILETYPE_BLOCK_DEVICE":     "S_IFBLK",
		"FILETYPE_SOCKET_DGRAM":     "S_IFSOCK",
		"FILETYPE_SOCKET_STREAM":    "S_IFSOCK",
	}
	for ft, bits := range want {
		if cases[ft] != bits {
			t.Errorf("%s maps to %q, want %s", ft, cases[ft], bits)
		}
	}
	if len(cases) != len(want) {
		t.Errorf("fileTypeBits has cases %v, want exactly %d", cases, len(want))
	}
}

// A vendor tree of the real x/sys v0.49.0: the entry edits the vendored
// module in place, the guard passes on the vendored files, and the guest
// builds with the overlay and does not without it.
func TestXsysVendor(t *testing.T) {
	if testing.Short() {
		t.Skip("vendors and builds x/sys for wasip1")
	}
	const ver = "v0.49.0"
	needModuleInfo(t, ver)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module xsysprobe\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"main.go": "package main\n\nimport \"golang.org/x/sys/unix\"\n\nfunc main() {\n\tvar st unix.Stat_t\n\t_ = unix.Stat(\".\", &st)\n\t_ = st.Mode & unix.S_IFMT\n}\n",
	})
	goRun(t, dir, "mod", "tidy")
	goRun(t, dir, "mod", "vendor")
	t.Setenv("GOFLAGS", "")
	if out, err := wasip1(dir, nil, "."); err == nil {
		t.Fatalf("the vendored x/sys builds without the overlay:\n%s", out)
	}
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"Prepare": compat.Prepare, "PrepareGuest": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != "golang.org/x/sys" || p.Applied[0].Version != ver || len(p.Skipped) != 0 {
			t.Fatalf("%s: %+v", name, fmt.Sprint(p))
		}
		if out, err := wasip1(dir, p.Flags(), "."); err != nil {
			t.Fatalf("%s: vendored build with the overlay: %v\n%s", name, err, out)
		}
	}
}
