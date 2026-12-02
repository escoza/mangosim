package compat_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// The overlay file of the golang.org/x/sys entry (part B of
// the plan document).
const xsysOverlay = "_overlay/golang.org/x/sys@any/unix/mangosim_wasip1.go"

// xsysEntry is the real any-version entry of golang.org/x/sys.
func xsysEntry(t *testing.T) *compat.Module {
	t.Helper()
	var found *compat.Module
	for i := range compat.Modules {
		m := &compat.Modules[i]
		if m.Path == "golang.org/x/sys" && m.AnyVersion {
			if found != nil {
				t.Fatal("two any-version entries for golang.org/x/sys")
			}
			found = m
		}
	}
	if found == nil {
		t.Fatal("no any-version entry for golang.org/x/sys")
	}
	return found
}

// exportedNames returns the exported top-level declarations of the overlay
// file, by kind.
func exportedNames(t *testing.T, src []byte) (consts, vars, types, funcs []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), xsysOverlay, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if !n.IsExported() {
							continue
						}
						if d.Tok == token.CONST {
							consts = append(consts, n.Name)
						} else {
							vars = append(vars, n.Name)
						}
					}
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						types = append(types, s.Name.Name)
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() {
				funcs = append(funcs, d.Name.Name)
			}
		}
	}
	return
}

// The overlay file is declarations over the syscall package: it starts with the
// wasip1 constraint, imports only syscall, unsafe and time (so it builds under
// a plain Go toolchain), names no absolute path, no vgetrandom symbol (the
// upstream file of that name declares it from v0.31.0), and defines ENOSYS only
// as the alias of syscall's errno: it never returns it, the stubs of later parts
// answer from the host.
func TestXsysOverlaySource(t *testing.T) {
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(src), "//go:build wasip1\n") {
		t.Error("the file does not start with //go:build wasip1")
	}
	f, err := parser.ParseFile(token.NewFileSet(), xsysOverlay, src, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	if f.Name.Name != "unix" {
		t.Errorf("package %s", f.Name.Name)
	}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		switch p {
		case "sync", "syscall", "unsafe", "time":
		default:
			t.Errorf("imports %q", p)
		}
	}
	for _, bad := range []string{"vgetrandom", "/home/", "/tmp/", "/ro" + "ot/", "/Users/"} {
		if strings.Contains(string(src), bad) {
			t.Errorf("the file contains %q", bad)
		}
	}
	var enosys []string
	for _, l := range strings.Split(string(src), "\n") {
		if strings.Contains(l, "ENOSYS") {
			enosys = append(enosys, strings.Join(strings.Fields(l), " "))
		}
	}
	if len(enosys) != 1 || enosys[0] != "ENOSYS = syscall.ENOSYS" {
		t.Errorf("ENOSYS appears other than as the alias of syscall's: %q", enosys)
	}
}

// The errnos: each aliased one is a name of the wasip1 syscall package (a typo
// would otherwise only show as a build error), none of the Linux-only extras
// is (they would shadow nothing real but also mean the alias list is stale),
// and the extras are above the WASI range.
func TestXsysErrnos(t *testing.T) {
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	out := goRun(t, ".", "env", "GOROOT")
	table, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "src", "syscall", "tables_wasip1.go"))
	if err != nil {
		t.Skipf("no wasip1 errno table: %v", err)
	}
	have := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s+(E[A-Z0-9]+)\s+(?:Errno\s+)?=`).FindAllStringSubmatch(string(table), -1) {
		have[m[1]] = true
	}
	if len(have) < 70 {
		t.Fatalf("parsed only %d errnos from tables_wasip1.go", len(have))
	}
	aliased := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s+(E[A-Z0-9]+)\s+=\s+syscall\.(E[A-Z0-9]+)\s*$`).FindAllStringSubmatch(string(src), -1) {
		if m[1] != m[2] {
			t.Errorf("%s aliases syscall.%s", m[1], m[2])
		}
		if !have[m[2]] {
			t.Errorf("syscall.%s does not exist on wasip1", m[2])
		}
		aliased[m[1]] = true
	}
	for n := range have {
		if n != "ENOTCAPABLE" && !aliased[n] {
			t.Errorf("syscall's %s has no alias", n)
		}
	}
	extras := regexp.MustCompile(`(?m)^\s+(E[A-Z0-9]+)\s+=\s+Errno\(0x1000 \+ (\d+)\)`).FindAllStringSubmatch(string(src), -1)
	if len(extras) < 2 {
		t.Errorf("only %d extra errnos", len(extras))
	}
	for _, m := range extras {
		if have[m[1]] || aliased[m[1]] {
			t.Errorf("%s is a wasip1 errno and also an extra", m[1])
		}
	}
}

// xsysTermios is the Termios block of the overlay: the flags and control
// characters moby/term clears, as x/sys names them on Linux.
var xsysTermios = []string{
	"IGNBRK", "BRKINT", "PARMRK", "ISTRIP", "INLCR", "IGNCR", "ICRNL", "IXON",
	"OPOST",
	"ECHO", "ECHONL", "ICANON", "ISIG", "IEXTEN",
	"CSIZE", "PARENB", "CS8",
	"VMIN", "VTIME",
}

// hexLiteral parses the 0x integer literal both x/sys's generated constants
// and the overlay's Termios block are written as; anything else is false.
func hexLiteral(s string) (uint64, bool) {
	if !strings.HasPrefix(s, "0x") {
		return 0, false
	}
	n, err := strconv.ParseUint(s[2:], 16, 32)
	return n, err == nil
}

// zerrorsValue is the value x/sys gives name in one of its zerrors files, or
// false when the file does not declare it.
func zerrorsValue(zsrc []byte, name string) (uint64, bool) {
	m := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*(0x[0-9a-fA-F]+|\d+)\s*$`).FindSubmatch(zsrc)
	if m == nil {
		return 0, false
	}
	return hexLiteral(string(m[1]))
}

// TestXsysTermiosValues: the overlay's Termios block (the one whose comment
// names moby/term) declares exactly the names of xsysTermios, and each has the
// value x/sys gives it on Linux, in zerrors_linux.go or the amd64 file, at
// every x/sys version of the module cache (the values have not changed since
// 2018). A typo in a value, a swapped VMIN and VTIME, or a name added to the
// block without a Linux reference fails here.
func TestXsysTermiosValues(t *testing.T) {
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), xsysOverlay, src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	values := map[string]uint64{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST || g.Doc == nil || !strings.Contains(g.Doc.Text(), "moby/term") {
			continue
		}
		for _, s := range g.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				names = append(names, n.Name)
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Errorf("%s: value is %s, want an integer literal", n.Name, vs.Values[i])
					continue
				}
				v, ok := hexLiteral(lit.Value)
				if !ok {
					t.Errorf("%s: %s is not an integer literal", n.Name, lit.Value)
				}
				values[n.Name] = v
			}
		}
	}
	sort.Strings(names)
	if got, want := strings.Join(names, " "), sortedJoin(xsysTermios); got != want {
		t.Fatalf("the Termios block declares %d names, want the %d of xsysTermios:\n%s", len(names), len(xsysTermios), got)
	}
	tried := 0
	for _, ver := range xsysVersions {
		t.Run(ver, func(t *testing.T) {
			d := xsysDir(t, ver)
			var zsrc [][]byte
			for _, zf := range []string{"zerrors_linux.go", "zerrors_linux_amd64.go"} {
				b, err := os.ReadFile(filepath.Join(d, "unix", zf))
				if err != nil {
					t.Skipf("x/sys@%s has no %s: %v", ver, zf, err)
				}
				zsrc = append(zsrc, b)
			}
			tried++
			for _, n := range xsysTermios {
				var want uint64
				var found bool
				for _, z := range zsrc {
					if want, found = zerrorsValue(z, n); found {
						break
					}
				}
				if !found {
					t.Errorf("x/sys@%s: %s is in neither zerrors_linux.go nor zerrors_linux_amd64.go", ver, n)
					continue
				}
				if values[n] != want {
					t.Errorf("x/sys@%s: unix.%s = %#x, x/sys's Linux value is %#x", ver, n, values[n], want)
				}
			}
		})
	}
	if tried == 0 {
		t.Skip("no x/sys version is in the module cache")
	}
}

// sortedJoin is names in lexical order, joined with spaces.
func sortedJoin(names []string) string {
	c := append([]string(nil), names...)
	sort.Strings(c)
	return strings.Join(c, " ")
}

// The overlay file vets under GOOS=wasip1 by itself: it uses nothing of the
// mangosim standard-library overlay, so it also builds under a plain toolchain.
func TestXsysVet(t *testing.T) {
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": "module probe/unix\n\ngo 1.24\n"})
	if err := os.WriteFile(filepath.Join(dir, "mangosim_wasip1.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := goTry(dir, []string{"GOOS=wasip1", "GOARCH=wasm", "GOFLAGS="}, "vet", "."); err != nil {
		t.Fatalf("go vet under wasip1: %v\n%s", err, out)
	}
	// Not for another GOOS: the constraint keeps the file inert.
	if out, err := goTry(dir, []string{"GOOS=linux", "GOARCH=amd64", "GOFLAGS="}, "build", "."); err == nil || !strings.Contains(string(out), "build constraints exclude all Go files") {
		t.Errorf("the file builds for linux: %v\n%s", err, out)
	}
}

// The entry exists once, names census rows and a note, and its file is the
// one the table says.
func TestXsysEntry(t *testing.T) {
	m := xsysEntry(t)
	if m.Guard == nil || m.Kind != "add" || len(m.Census) == 0 || m.Note == "" {
		t.Errorf("entry: guard %v, kind %q, %d census rows, note %q", m.Guard != nil, m.Kind, len(m.Census), m.Note)
	}
	if len(m.Add) != 1 || m.Add[0] != "unix/mangosim_wasip1.go" {
		t.Errorf("Add %v", m.Add)
	}
}

// Every exported name of the overlay file, referenced from a program that
// imports unix, builds for wasip1 with the entry applied, in both layouts
// (copies for go test and vet, the virtual root for guest builds), at every x/sys
// version of the module cache from 2018-09 to v0.49.0, and no version builds
// without it. The program also pins the types the census relies on: Errno and
// Signal are syscall's, so an error from os or net matches errors.Is.
func TestXsysBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	m := xsysEntry(t)
	src, err := os.ReadFile(xsysOverlay)
	if err != nil {
		t.Fatal(err)
	}
	consts, vars, types, funcs := exportedNames(t, src)
	if len(consts) < 100 || len(funcs) < 20 || len(types) < 8 {
		t.Fatalf("parsed %d consts, %d funcs, %d types", len(consts), len(funcs), len(types))
	}
	var b strings.Builder
	b.WriteString("package main\n\nimport (\n\t\"errors\"\n\t\"syscall\"\n\n\t\"golang.org/x/sys/unix\"\n)\n\n")
	sort.Strings(consts)
	for _, c := range consts {
		fmt.Fprintf(&b, "const _ = unix.%s\n", c)
	}
	for _, v := range vars {
		fmt.Fprintf(&b, "var _ = &unix.%s\n", v)
	}
	for _, ty := range types {
		fmt.Fprintf(&b, "var _ unix.%s\n", ty)
	}
	for _, f := range funcs {
		fmt.Fprintf(&b, "var _ = unix.%s\n", f)
	}
	b.WriteString(`
// The types are syscall's, so these assignments need no conversion.
var (
	_ syscall.Errno      = unix.EADDRINUSE
	_ syscall.Signal     = unix.SIGTERM
	_ unix.Errno         = syscall.ENOENT
	_ *syscall.SysProcAttr = new(unix.SysProcAttr)
	_ syscall.Timespec   = unix.NsecToTimespec(1)
)

func main() {
	if !errors.Is(syscall.EADDRINUSE, unix.EADDRINUSE) || unix.EWOULDBLOCK != unix.EAGAIN || unix.ENOATTR != unix.ENODATA {
		panic("errno identity")
	}
	var st unix.Stat_t
	_ = unix.Stat(".", &st)
}
`)
	prog := b.String()
	tried := 0
	for _, ver := range xsysVersions {
		t.Run(ver, func(t *testing.T) {
			needModuleInfo(t, ver)
			tried++
			t.Setenv("GOPROXY", "off")
			t.Setenv("GOSUMDB", "off")
			t.Setenv("GOFLAGS", "-mod=mod")
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"go.mod":  "module xsysprobe\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
				"main.go": prog,
			})
			// Either text, by version: before v0.31.0 unix/ has no file for
			// wasip1 at all, after it only the one stub, so the names are
			// undefined.
			out, err := wasip1(dir, nil, ".")
			if err == nil {
				t.Fatalf("builds for wasip1 without the overlay:\n%s", out)
			}
			if !strings.Contains(string(out), "build constraints exclude all Go files") && !strings.Contains(string(out), "undefined: unix.") {
				t.Fatalf("unexpected failure without the overlay:\n%s", out)
			}
			for name, prep := range map[string]func(string, string, string, string) compat.Prep{"Prepare": compat.Prepare, "PrepareGuest": compat.PrepareGuest} {
				p := prep(goCmd, dir, "", t.TempDir())
				if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != m.Path || p.Applied[0].Version != ver || len(p.Skipped) != 0 {
					t.Fatalf("%s: %+v", name, p)
				}
				if out, err := wasip1(dir, p.Flags(), "."); err != nil {
					t.Fatalf("%s: does not build with the overlay: %v\n%s", name, err, out)
				}
			}
		})
	}
	if tried == 0 {
		t.Skip("no x/sys version is fully in the module cache")
	}
}

// The guest built through the x/sys entry is the same for any checkout path
// and output directory: the overlay files are at virtual paths, and the x/sys
// directory of the module cache is not in the wasm.
func TestXsysGuestSameBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	const ver = "v0.49.0"
	needModuleInfo(t, ver)
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	const prog = "package main\n\nimport \"golang.org/x/sys/unix\"\n\nfunc main() {\n\tvar st unix.Stat_t\n\t_ = unix.Stat(\".\", &st)\n\t_ = unix.EADDRINUSE\n}\n"
	var wasm [][]byte
	for i := 0; i < 2; i++ {
		dir := filepath.Join(t.TempDir(), strings.Repeat("c", 1+15*i), "probe")
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module xsysprobe\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
			"main.go": prog,
		})
		out := filepath.Join(t.TempDir(), strings.Repeat("o", 1+20*i))
		p := compat.PrepareGuest(goCmd, dir, "", out)
		if p.Note != "" || len(p.Applied) != 1 {
			t.Fatalf("PrepareGuest: %+v", p)
		}
		w := trimBuild(t, dir, p.Flags(), ".")
		for _, d := range []string{dir, out} {
			if strings.Contains(string(w), d) {
				t.Errorf("the wasm contains %s", d)
			}
		}
		wasm = append(wasm, w)
	}
	if string(wasm[0]) != string(wasm[1]) {
		t.Fatalf("the wasm differs between checkouts: %s vs %s", sum256(wasm[0]), sum256(wasm[1]))
	}
	t.Logf("guest sha256 %s for both checkouts", sum256(wasm[0]))
}
