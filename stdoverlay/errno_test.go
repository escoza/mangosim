package stdoverlay

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// errnoSameText is the wasip1 errno whose upstream text already is Linux's;
// errnoWasiOnly the one Linux has no errno for (it keeps its wasip1 text).
// Every other errno of tables_wasip1.go (75 of 77) had a different text.
var (
	errnoSameText = []string{"EBADFD"}
	errnoWasiOnly = []string{"ENOTCAPABLE"}
)

// errnoLinuxOnly is every Errno of syscall/zerrors_linux_amd64.go that
// wasip1 has no number for: no guest can get one from syscall, so the
// replaced table has no text for them. A Go release that adds a Linux errno
// fails TestSyscallErrnoTable here, for a re-read.
var errnoLinuxOnly = strings.Fields(`EADV EBADE EBADR EBADRQC EBADSLT EBFONT ECHRNG ECOMM EDEADLOCK EDOTDOT
	EHOSTDOWN EISNAM EKEYEXPIRED EKEYREJECTED EKEYREVOKED EL2HLT EL2NSYNC EL3HLT EL3RST ELIBACC ELIBBAD
	ELIBEXEC ELIBMAX ELIBSCN ELNRNG EMEDIUMTYPE ENAVAIL ENOANO ENOCSI ENODATA ENOKEY ENOMEDIUM ENONET
	ENOPKG ENOSR ENOSTR ENOTBLK ENOTNAM ENOTUNIQ EPFNOSUPPORT EREMCHG EREMOTE EREMOTEIO ERESTART ERFKILL
	ESHUTDOWN ESOCKTNOSUPPORT ESRMNT ESTRPIPE ETIME ETOOMANYREFS EUCLEAN EUNATCH EUSERS EWOULDBLOCK EXFULL`)

// errnoFile is a parsed syscall errno file: its Errno constants (name to
// number, aliases resolved), its string table (number to text, "" for an
// entry that is not a string literal) in source order, and every other
// declaration printed without comments.
type errnoFile struct {
	num     map[string]int64
	text    map[int64]string
	keys    []string // the table's keys, in order
	imports []string
	rest    []string
}

func parseErrno(t *testing.T, name string, src []byte, table string) errnoFile {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ef := errnoFile{num: map[string]int64{}, text: map[int64]string{}}
	var tab *ast.CompositeLit
	alias := map[string]string{}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			for _, s := range g.Specs {
				ef.imports = append(ef.imports, s.(*ast.ImportSpec).Path.Value)
			}
			continue
		}
		g, ok := d.(*ast.GenDecl)
		if ok && (g.Tok == token.CONST || g.Tok == token.VAR) {
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					switch v := vs.Values[i].(type) {
					case *ast.CompositeLit:
						if id.Name == table {
							tab = v
						}
					case *ast.BasicLit: // wasip1: E2BIG Errno = 1
						if vs.Type != nil && types(vs.Type) == "Errno" {
							ef.num[id.Name], _ = strconv.ParseInt(v.Value, 0, 64)
						}
					case *ast.CallExpr: // linux: E2BIG = Errno(0x7)
						if fn, ok := v.Fun.(*ast.Ident); ok && fn.Name == "Errno" {
							if bl, ok := v.Args[0].(*ast.BasicLit); ok {
								ef.num[id.Name], _ = strconv.ParseInt(bl.Value, 0, 64)
							}
						}
					case *ast.Ident: // EOPNOTSUPP = ENOTSUP
						alias[id.Name] = v.Name
					}
				}
			}
		}
		if ok && g.Tok == token.VAR && len(g.Specs) == 1 && g.Specs[0].(*ast.ValueSpec).Names[0].Name == table {
			continue // compared entry by entry
		}
		var b bytes.Buffer
		if err := printer.Fprint(&b, fset, d); err != nil {
			t.Fatal(err)
		}
		ef.rest = append(ef.rest, b.String())
	}
	for a, to := range alias {
		if n, ok := ef.num[to]; ok {
			ef.num[a] = n
		}
	}
	if tab == nil {
		t.Fatalf("%s: no %s table", name, table)
	}
	for _, el := range tab.Elts {
		kv := el.(*ast.KeyValueExpr)
		var n int64
		switch k := kv.Key.(type) {
		case *ast.Ident:
			nn, ok := ef.num[k.Name]
			if !ok {
				t.Fatalf("%s: table key %s is not an Errno", name, k.Name)
			}
			n = nn
			ef.keys = append(ef.keys, k.Name)
		case *ast.BasicLit:
			n, _ = strconv.ParseInt(k.Value, 0, 64)
		}
		if bl, ok := kv.Value.(*ast.BasicLit); ok {
			ef.text[n], _ = strconv.Unquote(bl.Value)
		} else {
			ef.text[n] = ""
		}
	}
	return ef
}

func types(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// TestSyscallErrnoTable: the syscall set's syscall/tables_wasip1.go is
// upstream's (the pinned file) with only the errorstr strings changed, and
// each string is the running toolchain's Linux text for that errno name
// (the errors table of syscall/zerrors_linux_amd64.go). The upstream file is
// hash pinned (TestPins); the Linux table is not, so a Go release that
// changes a Linux text, adds a Linux errno or drops one fails here.
func TestSyscallErrnoTable(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	sys := filepath.Join(goroot, "src", "syscall")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(sys, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ovSrc, err := Source(Syscall, "syscall/tables_wasip1.go")
	if err != nil {
		t.Fatal(err)
	}
	up := parseErrno(t, "tables_wasip1.go", read("tables_wasip1.go"), "errorstr")
	ov := parseErrno(t, "overlay tables_wasip1.go", ovSrc, "errorstr")
	lx := parseErrno(t, "zerrors_linux_amd64.go", read("zerrors_linux_amd64.go"), "errors")

	// Everything but the table (and the runtime import, used only by
	// upstream's ENOSYS text) is upstream's, declaration by declaration.
	if !slices.Equal(up.imports, []string{`"runtime"`}) || len(ov.imports) != 0 {
		t.Errorf("imports: upstream %v, overlay %v; want [\"runtime\"] and none", up.imports, ov.imports)
	}
	if !slices.Equal(up.rest, ov.rest) {
		t.Errorf("the overlay changes more than errorstr:\nupstream\n%s\noverlay\n%s", strings.Join(up.rest, "\n"), strings.Join(ov.rest, "\n"))
	}
	if !slices.Equal(up.keys, ov.keys) || len(up.keys) != 77 {
		t.Fatalf("errorstr keys: upstream %d %v, overlay %d %v; want the same 77", len(up.keys), up.keys, len(ov.keys), ov.keys)
	}

	var differ, same, wasiOnly []string
	for _, name := range up.keys {
		n := up.num[name]
		got := ov.text[n]
		ln, onLinux := lx.num[name]
		if !onLinux {
			wasiOnly = append(wasiOnly, name)
			if got != up.text[n] {
				t.Errorf("%s (no Linux errno): overlay %q, want upstream's %q", name, got, up.text[n])
			}
			continue
		}
		want, ok := lx.text[ln]
		if !ok || want == "" {
			t.Errorf("%s: Linux errno %d has no text", name, ln)
			continue
		}
		if got != want {
			t.Errorf("%s: overlay %q, Linux %q", name, got, want)
		}
		if up.text[n] == want {
			same = append(same, name)
		} else {
			differ = append(differ, name)
		}
	}
	if !slices.Equal(same, errnoSameText) || !slices.Equal(wasiOnly, errnoWasiOnly) || len(differ) != 75 {
		t.Errorf("same text %v (want %v), wasip1 only %v (want %v), %d differing (want 75)", same, errnoSameText, wasiOnly, errnoWasiOnly, len(differ))
	}
	t.Logf("%d errnos whose wasip1 text differs from Linux's: %v", len(differ), differ)

	var linuxOnly []string
	for name := range lx.num {
		if _, ok := up.num[name]; !ok {
			linuxOnly = append(linuxOnly, name)
		}
	}
	slices.Sort(linuxOnly)
	if !slices.Equal(linuxOnly, errnoLinuxOnly) {
		t.Errorf("Linux-only errnos changed:\ngot  %v\nwant %v", linuxOnly, errnoLinuxOnly)
	}
}
