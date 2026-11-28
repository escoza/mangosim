package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// TestFindModuleForms: findModule reads the module path from every form a
// go.mod can declare it in, and falls back to the directory name when none
// can be read or the module statement is one go rejects.
func TestFindModuleForms(t *testing.T) {
	for _, c := range []struct{ name, mod, want string }{
		{"plain", "module example.com/m\n\ngo 1.22\n", "example.com/m"},
		{"crlf", "module example.com/m\r\ngo 1.22\r\n", "example.com/m"},
		{"tab", "module\texample.com/m\n", "example.com/m"},
		{"trailing comment", "module example.com/m // the module\n", "example.com/m"},
		{"comment no space", "module example.com/m//x\n", "example.com/m"},
		{"comment before", "// header\nmodule example.com/m\n", "example.com/m"},
		{"block", "module (\n\texample.com/m\n)\n", "example.com/m"},
		{"block comments", "module ( // c\n\t// c2\n\n\texample.com/m // c3\n)\n", "example.com/m"},
		{"block quoted", "module (\n\t\"example.com/m\"\n)\n", "example.com/m"},
		{"quoted", "module \"example.com/m\"\n", "example.com/m"},
		{"back-quoted", "module `example.com/m`\n", "example.com/m"},
		{"quoted comment", "module \"example.com/m\" // c\n", "example.com/m"},
		{"unterminated quote", "module \"example.com/m\n", "fallback"},
		{"no path", "module\ngo 1.22\n", "fallback"},
		{"no path comment", "module // x\n", "fallback"},
		{"empty block", "module (\n)\n", "fallback"},
		{"modulex", "modulex foo\n", "fallback"},
		{"module-prefixed word", "modulefoo\n", "fallback"},
		{"two words", "module a b\n", "fallback"},
		{"comment only", "// module example.com/m\n", "fallback"},
		{"empty", "", "fallback"},
		{"later module line", "modulex foo\nmodule example.com/m\n", "example.com/m"},
		{"module line in require block", "require (\n\tmodule v1.0.0\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module line in exclude block", "exclude (\n\tmodule v1.0.0\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module line in replace block", "replace (\n\tmodule v1.0.0 => ../module\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module line in retract block", "retract (\n\tmodule v1.0.0\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module line in tool block", "tool (\n\tmodule\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module line in ignore block", "ignore (\n\tmodule\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module line in godebug block", "godebug (\n\tmodule x\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"module-prefixed block", "modulex (\n\texample.com/m\n)\n\nmodule example.com/m\n", "example.com/m"},
		{"block no space", "module(\n\texample.com/m\n)\n", "example.com/m"},
		{"block crlf", "module ( // c\r\n\texample.com/m // c3\r\n)\r\n", "example.com/m"},
		{"empty block one line", "module ( )\nmodule example.com/m\n", "example.com/m"},
		{"empty block then directive", "module (\n)\nmodule example.com/m\n", "example.com/m"},
		{"unclosed block", "module (\n\texample.com/m\n", "fallback"},
		{"paren on path line", "module (\n\texample.com/m )\n", "fallback"},
		{"paren glued to path", "module (\n\texample.com/m)\n", "fallback"},
		{"junk after closing paren", "module (\n\texample.com/m\n) junk\n", "fallback"},
		{"two paths in block", "module (\n\ta\n\tb\n)\n", "fallback"},
		{"two words on block path line", "module (\n\ta b\n)\n", "fallback"},
		{"unclosed other block", "require (\n\texample.com/x v1.0.0\n\nmodule example.com/m\n", "fallback"},
		{"path on paren line, later path", "module ( example.com/m\n)\nmodule example.com/n\n", "fallback"},
		{"junk after one-line block, lone paren", "module ( ) junk\n)\nmodule example.com/m\n", "fallback"},
		{"paren as second token, later path", "module x )\nmodule example.com/m\n", "fallback"},
		{"two words after paren", "module ( a b\n)\nmodule example.com/m\n", "fallback"},
		{"paren as third token of four", "module a ) b\nmodule example.com/m\n", "fallback"},
		{"form feed after verb", "module\fexample.com/m\n", "fallback"},
		{"vertical tab after path", "module example.com/m\v\n", "fallback"},
		{"form feed after path", "module example.com/m\f\n", "fallback"},
		{"form feed in block", "module (\n\texample.com/m\f\n)\n", "fallback"},
		{"nbsp junk after path", "module example.com/m\u00a0junk\n", "fallback"},
		{"next line junk after path", "module example.com/m\u0085junk\n", "fallback"},
		{"em space junk after path", "module example.com/m\u2003junk\n", "fallback"},
		{"nbsp junk on block line", "module (\n\texample.com/m\u00a0junk\n)\n", "fallback"},
		{"nbsp padding before path", "module \u00a0example.com/m\n", "fallback"},
		{"nbsp padding after path", "module example.com/m\u00a0\n", "fallback"},
		{"control after path", "module example.com/m\x01\n", "fallback"},
		{"nbsp after other block paren", "require (\u00a0\n\tmodule x\n)\nmodule example.com/m\n", "fallback"},
		{"nbsp quoted path", "module \"example.com/m\u00a0\"\n", "example.com/m\u00a0"},
		{"nbsp after quoted path", "module \"example.com/m\"\u00a0\n", "fallback"},
		{"nbsp back-quoted path", "module `example.com/m\u00a0`\n", "example.com/m\u00a0"},
		{"rune literal space", "module ' '\n", "fallback"},
		{"rune literal form feed", "module '\f'\n", "fallback"},
		{"rune literal nbsp", "module '\u00a0'\n", "fallback"},
		{"rune literal space in block", "module (\n\t' '\n)\n", "fallback"},
		{"rune literal nbsp in block", "module (\n\t'\u00a0'\n)\n", "fallback"},
		{"rune literal next line in block", "module (\n\t'\u0085'\n)\n", "fallback"},
		{"bad line before block path", "module (\n\tx\f\n\texample.com/m\n)\n", "fallback"},
		{"bad line in require block", "require (\n\tx\f\n)\nmodule example.com/m\n", "fallback"},
		{"unclosed quote with form feed before", "require \"x\f\nmodule example.com/m\n", "fallback"},
		{"unclosed back quote with form feed before", "require `x\f\nmodule example.com/m\n", "fallback"},
		{"commented module before", "// module example.com/c\nmodule example.com/m\n", "example.com/m"},
		{"blank lines", "\n\nmodule example.com/m\n\n", "example.com/m"},
		{"trailing spaces", "module example.com/m \t\n", "example.com/m"},
		{"hash comment", "module example.com/m # x\n", "fallback"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "fallback")
			sub := filepath.Join(root, "sub")
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(c.mod), 0o644); err != nil {
				t.Fatal(err)
			}
			r, p := findModule(sub)
			if r != root || p != c.want {
				t.Errorf("findModule = (%q, %q), want (%q, %q)", r, p, root, c.want)
			}
			if _, pkg, rel := execPackage(sub); pkg != c.want+"/sub" || rel != "sub" {
				t.Errorf("execPackage pkg = %q rel = %q, want %q", pkg, rel, c.want+"/sub")
			}
		})
	}
}

// TestFindModuleGoModDir: a directory named go.mod is not a go.mod file; the
// walk goes on to the next go.mod up.
func TestFindModuleGoModDir(t *testing.T) {
	up := t.TempDir()
	root := filepath.Join(up, "fallback")
	if err := os.MkdirAll(filepath.Join(root, "go.mod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(up, "go.mod"), []byte("module example.com/up\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, p := findModule(root); r != filepath.Clean(up) || p != "example.com/up" {
		t.Errorf("findModule = (%q, %q), want (%q, %q)", r, p, filepath.Clean(up), "example.com/up")
	}
}

// TestFindModuleBadRunes: outside "..." and `...` quotes, go's lexer rejects
// every rune that fails !unicode.IsSpace(r) && unicode.IsPrint(r), other than
// the space, tab and CR it skips and the newline that ends a line. Each such
// rune, after the verb, after the path, on a block's path line, on a block
// line before the path, after another block's `(`, on a line inside another
// block, or inside ' quotes, which go takes for bare-token runes, makes the
// go.mod one go rejects, and goModPath reads "".
func TestFindModuleBadRunes(t *testing.T) {
	var bad []rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if (unicode.IsSpace(r) || r < 0x20 || r == 0x7f) && !strings.ContainsRune(" \t\r\n", r) {
			bad = append(bad, r)
		}
	}
	if len(bad) != 49 {
		t.Fatalf("%d runes, want 49 (29 C0 controls, DEL, 19 other white space)", len(bad))
	}
	for _, r := range bad {
		for _, mod := range []string{
			"module " + string(r) + "example.com/m\n",
			"module example.com/m" + string(r) + "\n",
			"module (\n\texample.com/m" + string(r) + "junk\n)\n",
			"module (\n\tx" + string(r) + "\n\texample.com/m\n)\n",
			"require (" + string(r) + "\n\tmodule x\n)\nmodule example.com/m\n",
			"require (\n\tx" + string(r) + "\n)\nmodule example.com/m\n",
			"module '" + string(r) + "'\n",
			"module (\n\t'" + string(r) + "'\n)\n",
		} {
			if p := goModPath(mod); p != "" {
				t.Errorf("goModPath(%q) = %q, want \"\"", mod, p)
			}
		}
	}
}
