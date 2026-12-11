package host

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// TestDiskTraceFormats: disk.FaultTraceFormats is the one source of truth
// for the disk fault lines host traces, and trace.KillDeferred and
// trace.KillAfter (trace/kill.go) for the deferred-kill lines. An allowlist
// over every tracef call of host's non-test files: the format is a string
// literal that does not start with "disk:", one of disk's Trace*
// constants, or one of trace's Fmt* constants (trace/kinds.go) that does
// not start with "disk:". Every Trace* constant is in FaultTraceFormats,
// every one is traced somewhere, and disk.IsFaultTrace accepts each
// formatted line. Each deferred-kill spelling is one Fmt* constant, is
// traced somewhere, and is not a disk fault line.
func TestDiskTraceFormats(t *testing.T) {
	consts := srcConsts(t, filepath.Join("..", "disk", "trace.go"), "Trace") // disk's Trace* constants
	fmts := srcConsts(t, filepath.Join("..", "trace", "kinds.go"), "Fmt")    // trace's Fmt* constants
	kills := map[string]string{}                                             // the Fmt* constants of the deferred-kill spellings
	for name, v := range fmts {
		if trace.IsKillDeferred(v) || trace.IsKillAfter(v) {
			kills[name] = v
		}
	}
	if n := len(trace.KillDeferred) + len(trace.KillAfter); len(kills) != n {
		t.Errorf("trace has %d Fmt* constants of a deferred-kill spelling, KillDeferred and KillAfter have %d", len(kills), n)
	}
	for name, v := range kills {
		if !trace.IsKillDeferred(v) && !trace.IsKillAfter(v) {
			t.Errorf("trace.%s (%q) is in neither trace.KillDeferred nor trace.KillAfter", name, v)
		}
		if strings.HasPrefix(strings.TrimSpace(v), "disk:") || disk.IsFaultTrace(v) {
			t.Errorf("trace.%s (%q) reads as a disk fault line", name, v)
		}
	}
	if len(consts) != len(disk.FaultTraceFormats) {
		t.Errorf("disk has %d Trace* constants, FaultTraceFormats has %d", len(consts), len(disk.FaultTraceFormats))
	}
	for name, v := range consts {
		if !slices.Contains(disk.FaultTraceFormats, v) {
			t.Errorf("disk.%s (%q) is not in disk.FaultTraceFormats", name, v)
		}
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	used, usedKill := map[string]bool{}, map[string]bool{}
	fs := token.NewFileSet()
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(x ast.Node) bool {
			c, ok := x.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := c.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "tracef" || len(c.Args) < 2 {
				return true
			}
			pos := fs.Position(c.Pos())
			switch a := c.Args[1].(type) {
			case *ast.BasicLit:
				v, err := strconv.Unquote(a.Value)
				if err != nil || a.Kind != token.STRING {
					t.Errorf("%s: tracef format %s is not a string literal", pos, a.Value)
				} else if strings.HasPrefix(strings.TrimSpace(v), "disk:") {
					t.Errorf("%s: tracef format %q: use a disk.Trace* constant", pos, v)
				}
			case *ast.SelectorExpr:
				id, _ := a.X.(*ast.Ident)
				switch {
				case id != nil && id.Name == "disk" && consts[a.Sel.Name] != "":
					used[a.Sel.Name] = true
				case id != nil && id.Name == "trace" && strings.HasPrefix(strings.TrimSpace(fmts[a.Sel.Name]), "disk:"):
					t.Errorf("%s: tracef format trace.%s: use a disk.Trace* constant", pos, a.Sel.Name)
				case id != nil && id.Name == "trace" && kills[a.Sel.Name] != "":
					usedKill[a.Sel.Name] = true
				case id != nil && id.Name == "trace" && fmts[a.Sel.Name] != "":
					// a Kinds row's constant (trace.TestKindsMatchSource pins it)
				default:
					t.Errorf("%s: tracef format is not a string literal, a disk.Trace* or a trace.Fmt* constant", pos)
				}
			default:
				t.Errorf("%s: tracef format is not a string literal, a disk.Trace* or a trace.Fmt* constant", pos)
			}
			return true
		})
	}
	for name, v := range kills {
		if !usedKill[name] {
			t.Errorf("trace.%s (%q) is never traced by host", name, v)
		}
	}
	for name, v := range consts {
		if !used[name] {
			t.Errorf("disk.%s (%q) is never traced by host", name, v)
		}
		line := v
		switch {
		case strings.Contains(v, "%d") && strings.Contains(v, "%s"):
			line = fmt.Sprintf(v, 5, "data/MANIFEST")
		case strings.Contains(v, "%s"):
			line = fmt.Sprintf(v, "write ino=5 off=0 len=8 landed=0 path=data/MANIFEST")
		case strings.Contains(v, "%d"):
			line = fmt.Sprintf(v, 5)
		}
		if !disk.IsFaultTrace(line) {
			t.Errorf("disk.IsFaultTrace(%q) = false for the format disk.%s", line, name)
		}
	}
}

// srcConsts reads the string constants named prefix* from the Go file at
// path: name to value.
func srcConsts(t *testing.T, path, prefix string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, prefix) {
					continue
				}
				v, err := strconv.Unquote(vs.Values[i].(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				consts[name.Name] = v
			}
		}
	}
	return consts
}
