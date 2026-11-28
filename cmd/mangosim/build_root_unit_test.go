package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// relPatterns moves the directory patterns from cwd to root and leaves import
// paths and words that only start with a dot.
func TestRelPatterns(t *testing.T) {
	const root, cwd = "/r", "/r/mm"
	for _, c := range []struct{ in, want string }{
		{".", "./mm"},
		{"./", "./mm"},
		{"./...", "./mm/..."},
		{"./x/...", "./mm/x/..."},
		{"..", "."},
		{"../", "."},
		{"../x", "./x"},
		{"../..", "/"},        // above root: absolute
		{"../../o/p", "/o/p"}, // beside root: absolute
		{"/r/mm/y", "./mm/y"}, // absolute under root
		{"/r", "."},           // absolute, the root itself
		{"/rr/y", "/rr/y"},    // a prefix of root's name is not under it
		{"/elsewhere/z", "/elsewhere/z"},
		{"bm/mm", "bm/mm"},
		{"all", "all"},
		{".hidden", ".hidden"}, // starts with "." but is not "./"
		{"..x", "..x"},         // starts with ".." but is not "../"
		{"...", "..."},
	} {
		if got := relPatterns(cwd, root, []string{c.in}); len(got) != 1 || got[0] != c.want {
			t.Errorf("relPatterns(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := relPatterns(cwd, root, []string{".", "bm/x", "../y"}); strings.Join(got, " ") != "./mm bm/x ./y" {
		t.Errorf("several: %q", got)
	}
}

// goflagsJoin quotes what GOFLAGS would split, and refuses what it cannot quote.
func TestGoflagsJoin(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string // "" with err
		err  bool
	}{
		{nil, "", false},
		{[]string{"-mod=mod", "-overlay=/t/o.json"}, "-mod=mod -overlay=/t/o.json", false},
		{[]string{"-overlay=/t/sp ace/o.json"}, `"-overlay=/t/sp ace/o.json"`, false},
		{[]string{"-modfile=/t/a\tb.mod"}, "\"-modfile=/t/a\tb.mod\"", false},
		{[]string{"-modfile=/t/a\nb.mod"}, "\"-modfile=/t/a\nb.mod\"", false},
		{[]string{"-modfile=/t/a\rb.mod"}, "\"-modfile=/t/a\rb.mod\"", false},
		{[]string{"-modfile=/t/it's.mod"}, `"-modfile=/t/it's.mod"`, false},
		{[]string{`-modfile=/t/a"b.mod`}, `'-modfile=/t/a"b.mod'`, false},
		{[]string{`-modfile=/t/a"b c.mod`}, `'-modfile=/t/a"b c.mod'`, false},
		{[]string{"-x", `-modfile=/t/a"b'.mod`}, "", true},
	} {
		got, err := goflagsJoin(c.in)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("goflagsJoin(%q) = %q, %v; want %q, err=%v", c.in, got, err, c.want, c.err)
		}
	}
}

// compatModRoot over GOMOD {"", /dev/null, a go.mod} x GOWORK {"", off, a
// go.work}: a go.mod gives its directory whatever GOWORK says; /dev/null
// with a go.work in use (a workspace root) is a note; the rest is the
// refusal.
func TestCompatModRoot(t *testing.T) {
	const cwd = "/w"
	const root, ws = "the module root", "workspace note"
	for _, c := range []struct{ gomod, gowork, want string }{
		{"", "", "error"},
		{"", "off", "error"},
		{"", "/w/go.work", "error"}, // GOPATH mode
		{os.DevNull, "", "error"},
		{os.DevNull, "off", "error"},
		{os.DevNull, "/w/go.work", ws},
		{"/w/app/go.mod", "", root},
		{"/w/app/go.mod", "off", root},
		{"/w/app/go.mod", "/w/go.work", root},
	} {
		r, note, err := compatModRoot(goModEnv{gomod: c.gomod, gowork: c.gowork}, cwd)
		got := "?"
		switch {
		case err != nil && r == "" && note == "" && strings.Contains(err.Error(), "no go.mod in /w or above (go env GOMOD=\""+c.gomod+"\")"):
			got = "error"
		case err == nil && r == "" && note == "workspace mode (/w/go.work) with no module in /w: run it in one of the workspace's modules to apply the overlays":
			got = ws
		case err == nil && r == "/w/app" && note == "":
			got = root
		}
		if got != c.want {
			t.Errorf("compatModRoot(GOMOD=%q GOWORK=%q) = %q, %q, %v: %s, want %s", c.gomod, c.gowork, r, note, err, got, c.want)
		}
	}
}

// readGuest takes only a file that starts with the wasm magic, names a Go
// archive as a package that is not main, and does not read a path that is
// no regular file (/dev/null).
func TestReadGuest(t *testing.T) {
	dir := t.TempDir()
	const pkg = "./p"
	for _, c := range []struct {
		name, body, want string // want: "ok", "skip", or a piece of the error
	}{
		{"wasm", "\x00asm\x01\x00\x00\x00", "ok"},
		{"magic only", "\x00asm", "ok"},
		{"short magic", "\x00as", "is not wasm (3 bytes"},
		{"empty", "", "is not wasm (0 bytes"},
		{"magic later", "x\x00asm", "is not wasm (5 bytes"},
		{"archive", "!<arch>\n__.PKGDEF", "is not wasm: ./p is not a main package (-o needs a command)"},
		{"archive without newline", "!<arch>", "is not wasm (7 bytes"},
		{"text", "package main\r\n", "is not wasm (14 bytes"},
		{"dir", "", "is a directory, not the wasm go build wrote"},
		{"missing", "", "no such file or directory"},
		{os.DevNull, "", "skip"},
	} {
		p := filepath.Join(dir, c.name)
		switch c.name {
		case "dir":
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		case "missing":
		case os.DevNull:
			p = os.DevNull
		default:
			if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		b, err := readGuest(p, pkg)
		got := "?"
		switch {
		case err == nil && b != nil && string(b) == c.body:
			got = "ok"
		case err == nil && b == nil && p == os.DevNull:
			got = "skip"
		case err != nil && b == nil && strings.Contains(err.Error(), c.want):
			got = c.want
		}
		if got != c.want {
			t.Errorf("%s: readGuest = %q, %v; want %s", c.name, b, err, c.want)
		}
	}
}

// execTarget reads one main package's go list line and names the file go
// build -o dir writes for it, as go's DefaultExecName: the import path's last
// element, the one before a major-version element in module mode only, the
// first file's name for files named on the command line. Every other output
// shape is an error.
func TestExecTarget(t *testing.T) {
	for _, c := range []struct{ out, want string }{ // want: the name, or "error"
		{"bm/ok\tm\tmain.go\n", "ok"},
		{"bm/ok\tm\tmain.go", "ok"}, // no final newline
		{"ok\tm\tmain.go\n", "ok"},
		{"bm/ok\t\tmain.go\n", "ok"},
		{"example.com/tool/v2\tm\tmain.go\n", "tool"},
		{"example.com/tool/v2\t\tmain.go\n", "v2"}, // GOPATH mode: no version rule
		{"example.com/tool/v3\tm\tmain.go\n", "tool"},
		{"example.com/tool/v10\tm\tmain.go\n", "tool"},
		{"example.com/tool/v19\tm\tmain.go\n", "tool"},
		{"example.com/tool/v1\tm\tmain.go\n", "v1"},
		{"example.com/tool/v0\tm\tmain.go\n", "v0"},
		{"example.com/tool/v01\tm\tmain.go\n", "v01"},
		{"example.com/tool/v\tm\tmain.go\n", "v"},
		{"example.com/tool/v2x\tm\tmain.go\n", "v2x"},
		{"example.com/tool/v2/\tm\tmain.go\n", "error"}, // the last element is empty
		{"example.com/tool/V2\tm\tmain.go\n", "V2"},
		{"example.com/tool/x2\tm\tmain.go\n", "x2"},
		{"example.com/tool/vx\tm\tmain.go\n", "vx"},
		{"example.com/tool/v2-\tm\tmain.go\n", "v2-"},
		{"v2\tm\tmain.go\n", "v2"}, // the whole path: no element before it
		{"command-line-arguments\tm\tb.go/a.go\n", "b"},
		{"command-line-arguments\t\tmain.go\n", "main"},
		{"bm/ok\tm\tmain.go # x\n", "ok"}, // the files field names only a command-line package
		// malformed shapes
		{"", "single"}, // single: "no single main package"
		{"\n", "single"},
		{"bm/a\tm\ta.go\nbm/b\tm\tb.go\n", "single"}, // two main packages
		{"bm/a\tm\ta.go\n\n", "single"},              // an empty line after
		{"\nbm/a\tm\ta.go\n", "single"},              // an empty line before
		{"bm/ok\tm\tmain.go\r\n", "error"},           // CRLF
		{"bm/ok\r\tm\tmain.go\n", "error"},
		{"bm/ok\tm\n", "error"},             // two fields
		{"bm/ok\tm\tmain.go\tx\n", "error"}, // four fields
		{"bm/ok", "error"},                  // one field
		{"\tm\tmain.go\n", "error"},         // no import path
		{"bm/ok x\tm\tmain.go\n", "error"},  // two words
		{"bm/ok \tm\tmain.go\n", "error"},   // trailing space in the path
		{"bm/ok\tmm\tmain.go\n", "error"},   // a mark that extends m
		{"bm/ok\tm \tmain.go\n", "error"},   // trailing space in the mark
		{"bm/ok\tM\tmain.go\n", "error"},
		{"bm/..\tm\tmain.go\n", "error"},
		{"bm/.\tm\tmain.go\n", "error"},
		{"command-line-arguments\tm\t\n", "error"}, // no files
		{"command-line-arguments\tm\t.go\n", "error"},
	} {
		got, err := execTarget(c.out)
		switch {
		case err != nil && strings.Contains(err.Error(), "go list names no single main package"):
			got = "single"
		case err != nil:
			got = "error"
		}
		if got != c.want {
			t.Errorf("execTarget(%q) = %q (%v), want %q", c.out, got, err, c.want)
		}
	}
}
