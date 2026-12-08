package codecheck

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// crashModeProblems lists every non-test host.Config or host.RunSpec
// composite literal outside the host package that does not set the crash
// mode (host.RunSpec.Crash, whose zero value CrashUnset refuses a guest that
// imports the crash/recover helper). The shape is allowlisted: a
// host.RunSpec literal must have a Crash key; a host.Config literal must
// have a RunSpec key whose value is a host.RunSpec literal (which the first
// rule then checks). Anything else, a Config with no RunSpec or one whose
// RunSpec is a variable or a call, is a problem: the check cannot see the
// mode there, so it fails closed.
func crashModeProblems(tr tree) []string {
	var out []string
	for _, dir := range tr.dirs() {
		if dir == "host" {
			continue
		}
		p := tr[dir]
		for _, f := range p.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				cl, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				typ := hostLitType(cl)
				if typ == "" {
					return true
				}
				pos := p.Fset.Position(cl.Pos())
				where := fmt.Sprintf("%s:%d", p.FileName(f), pos.Line)
				switch typ {
				case "RunSpec":
					if litValue(cl, "Crash") == nil {
						out = append(out, where+": host.RunSpec literal without Crash")
					}
				case "Config":
					v := litValue(cl, "RunSpec")
					if v == nil {
						out = append(out, where+": host.Config literal without RunSpec (and so without Crash)")
					} else if inner, ok := v.(*ast.CompositeLit); !ok || hostLitType(inner) != "RunSpec" {
						out = append(out, where+": host.Config literal whose RunSpec is not a host.RunSpec literal (the Crash mode cannot be checked)")
					}
				}
				return true
			})
		}
	}
	return out
}

// hostLitType is "Config" or "RunSpec" for a host.Config or host.RunSpec
// literal, "" otherwise.
func hostLitType(cl *ast.CompositeLit) string {
	sel, ok := cl.Type.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "host" {
		return ""
	}
	if sel.Sel.Name == "Config" || sel.Sel.Name == "RunSpec" {
		return sel.Sel.Name
	}
	return ""
}

// litValue is the value of key in a keyed composite literal, nil if absent.
func litValue(cl *ast.CompositeLit, key string) ast.Expr {
	for _, e := range cl.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == key {
				return kv.Value
			}
		}
	}
	return nil
}

// TestCrashModeEveryConfig: every host.Config a caller outside host builds
// sets Crash, so a new caller cannot compile and forget it (crash-helper
// plan, section 5).
func TestCrashModeEveryConfig(t *testing.T) {
	if probs := crashModeProblems(loadTree(t, filepath.Join("..", ".."))); len(probs) > 0 {
		t.Errorf("set RunSpec.Crash (host.CrashOff unless the caller runs the crash/recover helper):\n%s", strings.Join(probs, "\n"))
	}
}

// TestCrashModeProblemsFixture: each shape the check refuses is reported,
// each it accepts is not, the host package and tests are exempt.
func TestCrashModeProblemsFixture(t *testing.T) {
	src := `package p

import "go.escoza.com/mangosim/host"

var rs host.RunSpec

var (
	ok1 = host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff, Seed: 1}}
	ok2 = host.RunSpec{Crash: host.CrashSeeded}
	bad1 = host.Config{RunSpec: host.RunSpec{Seed: 1}}
	bad2 = host.Config{Harness: host.Harness{Fast: true}}
	bad3 = host.Config{RunSpec: rs}
	bad4 = host.RunSpec{Nodes: 1}
	bad5 = host.Config{}
)
`
	tr := fixtureTree(t, map[string]string{
		"p/p.go":         src,
		"p/p_test.go":    strings.Replace(src, "package p", "package p", 1),
		"host/config.go": strings.Replace(src, "package p", "package host", 1),
	})
	got := crashModeProblems(tr)
	want := []string{
		"p/p.go:10: host.RunSpec literal without Crash",                      // bad1 (its Config is fine)
		"p/p.go:11: host.Config literal without RunSpec",                     // bad2
		"p/p.go:12: host.Config literal whose RunSpec is not a host.RunSpec", // bad3
		"p/p.go:13: host.RunSpec literal without Crash",                      // bad4
		"p/p.go:14: host.Config literal without RunSpec",                     // bad5
	}
	if len(got) != len(want) {
		t.Fatalf("problems:\n%s\nwant %d", strings.Join(got, "\n"), len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("problem %d = %q, want prefix %q", i, got[i], w)
		}
	}
	if slices.ContainsFunc(got, func(s string) bool {
		return strings.Contains(s, ":8:") || strings.Contains(s, ":9:") || strings.HasPrefix(s, "host/") || strings.Contains(s, "_test.go")
	}) {
		t.Errorf("an accepted shape, the host package or a test file was reported: %q", got)
	}
}
