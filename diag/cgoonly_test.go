package diag

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The cgo-only dependency: a module whose only files for wasip1 are cgo
// files. The wasip1 go list (cgo off) never loads it, because its only
// importer is behind a cgo tag; a build with cgo on loads it and fails —
// "# runtime/cgo / cgo: unknown ptrSize for $GOARCH \"wasm\"" on go1.27.3
// (testdata/recorded/cgoblock.txt), or go's own load error of the dependency
// (testdata/recorded/loaderr-dep.txt, the two-line shape: "package <root>"
// over a tab-indented "imports <dep>: build constraints exclude all Go files
// in <dir>"). DataDog/zstd v1.4.1 under badger v2/v3's y/zstd_cgo.go is the
// case. The report must name the dependency, say that the build ran with cgo
// on when go named no package, and give CGO_ENABLED=0 as the fix — the
// importer that has a non-cgo fallback is named as it, so a library with a
// fallback is never called replaceable. It must never say "no package could
// be blamed" for the dependency. The recorded bytes are a real run's, with
// the host path of the recorded module scrubbed to /home/user/probe as the
// scrub rules require (dispatch f1-record printed the unscrubbed line).
//
// The go tool here is a shim whose list shapes are recorded from real runs on
// the vm box (dispatch job zstd-probe3: go list -e -deps -json on a module
// that imports DataDog/zstd v1.4.1 from a cgo-tagged file, with
// CGO_ENABLED=1 and without); every build output row is fed from a file under
// testdata/recorded, whose bytes are a real GOOS=wasip1 go build's (recorded
// by dispatch job f1-record on the vm box). TestCgoOnlyDependencyReal runs
// the same fixture against the real go tool and DataDog/zstd.
func TestCgoOnlyDependency(t *testing.T) {
	const (
		pkg  = "github.com/DataDog/zstd"
		dir  = "/home/user/go/pkg/mod/github.com/!data!dog/zstd@v1.4.1"
		root = "example.com/probe"
	)
	cgoblk := readRecorded(t, "cgoblock.txt")
	// The recorded load error names its own root, dependency and directory;
	// the row's go lists name them too, so the recorded bytes are fed
	// verbatim.
	loaderr := readRecorded(t, "loaderr-dep.txt")
	lroot, ldep, ldir := recordedLoadErr(t, loaderr)
	zstdOn := `{"ImportPath":"` + pkg + `","Dir":"` + dir + `","GoFiles":null,"CgoFiles":["errors.go","zstd.go","zstd_stream.go"],"Imports":[],"Error":null}`
	for _, c := range []struct {
		name     string
		offList  string // what go list answers with cgo off
		onList   string // what go list answers with cgo on
		buildOut string // what go build prints before exiting buildRC
		buildRC  int
		nfails   int
		verify   func(t *testing.T, rep *Report)
	}{
		{
			name:    "go1.27 shape: the build runs cgo and stops at runtime/cgo",
			offList: `{"ImportPath":"` + root + `","Name":"probe","Dir":"/src/probe","GoFiles":["plain.go","nocgo.go"],"Imports":[],"Error":null}`,
			onList: `{"ImportPath":"` + root + `","Name":"probe","Dir":"/src/probe","GoFiles":["plain.go"],"CgoFiles":["cgo.go"],"Imports":["` + pkg + `"],"Error":null}
` + zstdOn,
			buildOut: cgoblk,
			buildRC:  1,
			nfails:   1,
			verify: func(t *testing.T, rep *Report) {
				f := find(rep.Failures, CGO, pkg)
				if f == nil {
					t.Fatalf("want one %s failure, got %+v", CGO, rep.Failures)
				}
				// The build's output named no package, so the finding says
				// what happened instead of wording go's load error — and the
				// note says the files ran cgo, not that they were dropped.
				want := cgoRanMsg + CgoRanNote + "errors.go, zstd.go, zstd_stream.go)"
				if f.Msgs[0] != want {
					t.Errorf("msg %q, want %q", f.Msgs[0], want)
				}
				if !strings.Contains(f.Pos, "zstd@v1.4.1") {
					t.Errorf("pos %q, want the module directory", f.Pos)
				}
				// The importer is in the cgo-off list: it is the fallback, so
				// the fix is CGO_ENABLED=0 and never "replace the library".
				wantFix := "set CGO_ENABLED=0 (or unset it): " + root + " then builds without cgo and no longer imports " + pkg
				if f.Fix != wantFix {
					t.Errorf("fix %q, want %q", f.Fix, wantFix)
				}
			},
		},
		{
			name:    "the build fails to load the dependency: go's own two-line load error",
			offList: `{"ImportPath":"` + lroot + `","Name":"probe","Dir":"/src/probe","GoFiles":["main.go"],"Imports":[],"Error":null}`,
			onList: `{"ImportPath":"` + lroot + `","Name":"probe","Dir":"/src/probe","GoFiles":null,"CgoFiles":["main.go"],"Imports":["` + ldep + `"],"Error":null}
{"ImportPath":"` + ldep + `","Dir":"` + ldir + `","GoFiles":null,"CgoFiles":["x.go"],"Imports":[],"Error":null}`,
			buildOut: loaderr,
			buildRC:  1,
			nfails:   1,
			verify: func(t *testing.T, rep *Report) {
				f := find(rep.Failures, CGO, ldep)
				if f == nil {
					t.Fatalf("want one %s failure for %s, got %+v", CGO, ldep, rep.Failures)
				}
				// The message is go's own line after "imports <dep>: ", not a
				// wording of ours; the note names the cgo file the list saw.
				want := "build constraints exclude all Go files in " + ldir + CgoRanNote + "x.go)"
				if f.Msgs[0] != want {
					t.Errorf("msg %q, want %q", f.Msgs[0], want)
				}
				// The blame is the dependency, never the root whose command
				// printed the line.
				if len(rep.Failures) != 1 || rep.Failures[0].Package != ldep {
					t.Errorf("blamed %+v, want %s only", rep.Failures, ldep)
				}
				if !strings.Contains(f.Pos, ldir) {
					t.Errorf("pos %q, want the recorded directory", f.Pos)
				}
				wantFix := "set CGO_ENABLED=0 (or unset it): " + lroot + " then builds without cgo and no longer imports " + ldep
				if f.Fix != wantFix {
					t.Errorf("fix %q, want %q", f.Fix, wantFix)
				}
			},
		},
		{
			// Two cgo-only packages: zstd behind example.com/via, which is
			// itself behind probe's cgo file. via's importer (probe) builds
			// without cgo, so via's fix names it; zstd's only importer (via)
			// needs cgo itself, so zstd's fix promises nothing about a
			// fallback — it says CGO_ENABLED=0 and where the build stops
			// reaching the package.
			name:    "a chain: the importer that itself needs cgo promises no fallback",
			offList: `{"ImportPath":"` + root + `","Name":"probe","Dir":"/src/probe","GoFiles":["plain.go","nocgo.go"],"Imports":[],"Error":null}`,
			onList: `{"ImportPath":"` + root + `","Name":"probe","Dir":"/src/probe","GoFiles":["plain.go"],"CgoFiles":["cgo.go"],"Imports":["example.com/via"],"Error":null}
{"ImportPath":"example.com/via","Dir":"/src/via","GoFiles":null,"CgoFiles":["via.go"],"Imports":["` + pkg + `"],"Error":null}
` + zstdOn,
			buildOut: cgoblk,
			buildRC:  1,
			nfails:   2,
			verify: func(t *testing.T, rep *Report) {
				via := find(rep.Failures, CGO, "example.com/via")
				if via == nil {
					t.Fatalf("no failure for example.com/via: %+v", rep.Failures)
				}
				if via.Fix != "set CGO_ENABLED=0 (or unset it): "+root+" then builds without cgo and no longer imports example.com/via" {
					t.Errorf("via fix %q", via.Fix)
				}
				f := find(rep.Failures, CGO, pkg)
				if f == nil {
					t.Fatalf("no failure for %s: %+v", pkg, rep.Failures)
				}
				if f.Fix != "set CGO_ENABLED=0 (or unset it): with cgo off the build does not reach "+pkg {
					t.Errorf("fix %q, want the fallback-free form", f.Fix)
				}
				if f.Msgs[0] != cgoRanMsg+CgoRanNote+"errors.go, zstd.go, zstd_stream.go)" {
					t.Errorf("msg %q", f.Msgs[0])
				}
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			shim := fakeGo(t, cgoShim(c.offList, c.onList, c.buildOut, c.buildRC))
			rep, err := Diagnose(Options{Go: shim}, []string{"./..."})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(rep.Failures); n != c.nfails {
				t.Fatalf("%d failures, want %d:\n%s", n, c.nfails, rep.Format(false))
			}
			out := rep.Format(false)
			if !strings.Contains(out, "[cgo] ") || !strings.Contains(out, Doc(CGO)) {
				t.Errorf("report misses the blame or the docs link:\n%s", out)
			}
			if strings.Contains(out, "no package could be blamed") || rep.Unparsed != "" {
				t.Errorf("the build failure is unblamed:\n%s", out)
			}
			if strings.Contains(out, CgoNote) || strings.Contains(out, "dropped when cross-compiling") {
				t.Errorf("a cgo-on finding says its files were dropped:\n%s", out)
			}
			c.verify(t, rep)
		})
	}
}

// What must stay unblamed: a build that does not fail, a package the cgo list
// does not name, a "# runtime/cgo" block with no cgo-only dependency behind
// it, an imports line go cannot attribute, and a package the cgo-off list
// already blamed from the list. Each row guards one way a culprit could be
// invented or a real one hidden; nfails is the failure count the row wants,
// and deny is a string that must not appear in the report.
func TestCgoOnlyNoFalseBlame(t *testing.T) {
	const (
		pkg  = "github.com/DataDog/zstd"
		dir  = "/home/user/go/pkg/mod/github.com/!data!dog/zstd@v1.4.1"
		root = "example.com/probe"
	)
	// Real source directories: the run-time scan reads every package's files,
	// and an unreadable one is an [other] warning of its own.
	src := t.TempDir()
	probe := filepath.Join(src, "probe")
	if err := os.MkdirAll(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		name string
		body string
	}{{"plain.go", "package probe\n"}, {"nocgo.go", "package probe\n"}, {"cgo.go", "package probe\n"}} {
		if err := os.WriteFile(filepath.Join(probe, f.name), []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	only := filepath.Join(src, "only")
	if err := os.Mkdir(only, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(only, "only.go"), []byte("package only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// What the wasip1 go list with cgo off sees: the probe package only.
	offList := `{"ImportPath":"` + root + `","Name":"probe","Dir":"` + probe + `","GoFiles":["plain.go","nocgo.go"],"Imports":[],"Error":null}`
	// The probe package with a cgo file beside plain files is not cgo-only:
	// it builds without cgo.
	onListMixed := `{"ImportPath":"` + root + `","Name":"probe","Dir":"` + probe + `","GoFiles":["plain.go"],"CgoFiles":["cgo.go"],"Error":null}`
	// The recorded load error, fed verbatim: its dependency is not in the cgo
	// list, so nothing is blamed on it.
	loaderr := readRecorded(t, "loaderr-dep.txt")
	_, ldep, _ := recordedLoadErr(t, loaderr)
	for _, c := range []struct {
		name     string
		offList  string
		onList   string
		buildOut string
		buildRC  int
		nfails   int    // the failure count the row wants
		nmsgs    int    // the blamed finding's message count; 0 = not checked
		want     string // a failure class and package the report must hold; "" = clean
		deny     string // never in the report; "" = nothing
	}{
		{
			name:    "cgo off: the cgo-only dependency is never loaded, the build succeeds",
			offList: offList, onList: onListMixed, buildRC: 0,
		},
		{
			// The failure is not cgo's (a compile error, blamed as other), so
			// the cgo-only dependency the module also holds stays unblamed:
			// without the "# runtime/cgo" block the cgo list is never asked.
			// The cgo-on list holds the dependency, so only the block decides.
			name:    "a failure that is not cgo's does not blame the cgo-only dependency",
			offList: offList,
			onList: `{"ImportPath":"` + root + `","Name":"probe","Dir":"` + probe + `","GoFiles":["plain.go","nocgo.go"],"CgoFiles":[],"Error":null}
{"ImportPath":"` + pkg + `","Dir":"` + dir + `","GoFiles":null,"CgoFiles":["zstd.go"],"Error":null}`,
			buildOut: "# example.com/probe\nplain.go:1:1: expected declaration, found junk", buildRC: 1,
			nfails: 1, want: "[other] example.com/probe", deny: "[cgo] " + pkg,
		},
		{
			name:    "the runtime/cgo block alone names no module",
			offList: offList, onList: onListMixed,
			buildOut: readRecorded(t, "cgoblock.txt"), buildRC: 1,
			nfails: 0, want: "no package could be blamed", deny: "[cgo]",
		},
		{
			// Not blamed, but not hidden either: go's own two-line load error
			// stays in the raw output; what must not happen is a finding
			// naming the dependency.
			name:    "a load error for a package the cgo list does not know is not blamed",
			offList: offList, onList: onListMixed,
			buildOut: loaderr, buildRC: 1,
			nfails: 0, want: "no package could be blamed", deny: "[cgo] " + ldep,
		},
		{
			// The same, for an imports line that is not an exclusion and for
			// one go cannot attribute at all: nothing on the line is blamed
			// whatever its words are.
			name:    "an imports line without an attributable package is not blamed",
			offList: offList, onList: onListMixed,
			buildOut: "package " + root + "\n\timports example.com/nosuch: no required module provides package example.com/nosuch\n\timports malformed", buildRC: 1,
			nfails: 0, want: "no package could be blamed", deny: "[cgo] example.com/nosuch",
		},
		{
			// The root's own load error is go's one-line form, and the root is
			// in the cgo-off list with it: the list path blames it, and the
			// build's echo of the same error must not add a second message.
			name:     "a root the cgo-off list loaded is blamed once, from the list",
			offList:  `{"ImportPath":"example.com/only","Name":"only","Dir":"` + only + `","GoFiles":null,"Imports":[],"Error":{"Err":"build constraints exclude all Go files in ` + only + `"}}`,
			onList:   `{"ImportPath":"example.com/only","Name":"only","Dir":"` + only + `","GoFiles":null,"CgoFiles":["only.go"],"Error":null}`,
			buildOut: `package example.com/only: build constraints exclude all Go files in ` + only, buildRC: 1,
			nfails: 1, nmsgs: 1, want: "[cgo] example.com/only",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			shim := fakeGo(t, cgoShim(c.offList, c.onList, c.buildOut, c.buildRC))
			rep, err := Diagnose(Options{Go: shim}, []string{"./..."})
			if err != nil {
				t.Fatal(err)
			}
			out := rep.Format(false)
			if c.want == "" {
				if !rep.Ok() || len(rep.Failures) != 0 || strings.Contains(out, "no package could be blamed") {
					t.Fatalf("want a clean report, got %+v:\n%s", rep.Failures, out)
				}
			} else {
				if !strings.Contains(out, c.want) {
					t.Fatalf("report misses %q:\n%s", c.want, out)
				}
			}
			if n := len(rep.Failures); n != c.nfails {
				t.Fatalf("%d failures, want %d:\n%s", n, c.nfails, out)
			}
			if c.nmsgs > 0 {
				for i := range rep.Failures {
					if len(rep.Failures[i].Msgs) > c.nmsgs {
						t.Fatalf("%s has %d messages, want %d: %+v", rep.Failures[i].Package, len(rep.Failures[i].Msgs), c.nmsgs, rep.Failures[i])
					}
				}
			}
			if c.deny != "" && strings.Contains(out, c.deny) {
				t.Errorf("report holds %q:\n%s", c.deny, out)
			}
		})
	}
}

// The recorded load-error shape, end to end on the real go tool: a module
// whose dependency has no file for wasip1 (a build tag the target excludes).
// go list -e loads the dependency with its error and the list path blames it;
// the build then prints go's own two-line load error, and the build's echo
// must not add a second finding. Offline: the module tree needs nothing from
// the network.
func TestBuildLoadErrorBlamedOnceFromList(t *testing.T) {
	dir := t.TempDir()
	for rel, s := range map[string]string{
		"go.mod":  "module example.com/le\n\ngo 1.24\n",
		"main.go": "package main\n\nimport _ \"example.com/le/dep\"\n\nfunc main() {}\n",
		"dep/x.go": `//go:build ignore

package dep
`,
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := Diagnose(Options{Dir: dir}, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Unparsed != "" {
		t.Errorf("the load error is unattributed:\n%s", rep.Unparsed)
	}
	if len(rep.Failures) != 1 {
		t.Fatalf("%d failures, want the dependency only: %+v\n%s", len(rep.Failures), rep.Failures, rep.Format(true))
	}
	f := rep.Failures[0]
	if !strings.HasSuffix(f.Package, "example.com/le/dep") || f.Class == CGO {
		t.Errorf("blamed %+v, want example.com/le/dep and not as cgo", f)
	}
	if len(f.Msgs) != 1 {
		t.Errorf("%d messages, want the list's one: %+v", len(f.Msgs), f.Msgs)
	}
}

// The same fixture against the real go tool and DataDog/zstd v1.4.1 (the
// diag/testdata/extmod/zstdcgo package, badger's y/zstd_cgo.go shape): with
// cgo on the build stops at runtime/cgo, the report says the build ran cgo,
// and it names zstd with CGO_ENABLED=0 as the fix — the importer zstdcgo has
// the non-cgo fallback, so the library is never called replaceable; with cgo
// off, as every cross-compile defaults to, the pure-Go fallback builds and
// nothing is blamed. Needs the network.
func TestCgoOnlyDependencyReal(t *testing.T) {
	if os.Getenv("MANGOSIM_EXT_FIXTURES") == "" {
		t.Skip("set MANGOSIM_EXT_FIXTURES=1 (fetches DataDog/zstd)")
	}
	const dir = "testdata/extmod"
	rep, err := Diagnose(Options{Dir: dir, Env: []string{"CGO_ENABLED=1"}}, []string{"./zstdcgo"})
	if err != nil {
		t.Fatal(err)
	}
	f := find(rep.Failures, CGO, "github.com/DataDog/zstd")
	if f == nil || len(rep.Failures) != 1 {
		t.Fatalf("want one cgo failure for DataDog/zstd, got %+v", rep.Failures)
	}
	// The build's output named no package, so the message says what happened
	// and the note names the cgo files — never worded as go's load error, and
	// never as files dropped from a build that ran them.
	if !strings.HasPrefix(f.Msgs[0], cgoRanMsg) || !strings.Contains(f.Msgs[0], CgoRanNote) {
		t.Errorf("msg %q, want %q with the cgo-on note", f.Msgs[0], cgoRanMsg)
	}
	if strings.Contains(f.Msgs[0], "build constraints exclude") || strings.Contains(f.Msgs[0], CgoNote) {
		t.Errorf("msg %q, want no invented load error and no dropped-files wording", f.Msgs[0])
	}
	if !strings.Contains(f.Fix, "set CGO_ENABLED=0") || !strings.Contains(f.Fix, "extfixtures/zstdcgo then builds without cgo and no longer imports github.com/DataDog/zstd") {
		t.Errorf("fix %q, want the fallback named and CGO_ENABLED=0", f.Fix)
	}
	if strings.Contains(f.Fix, "use a pure-Go library") {
		t.Errorf("fix %q tells the user to replace a library that has the fallback", f.Fix)
	}
	if rep.Unparsed != "" {
		t.Errorf("the build failure is unblamed:\n%s", rep.Unparsed)
	}
	// The control: cgo off (what a cross-compile defaults to) builds the
	// fixture through its pure-Go fallback and blames nothing.
	rep, err = Diagnose(Options{Dir: dir}, []string{"./zstdcgo"})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Ok() || len(rep.Failures) != 0 {
		t.Fatalf("with cgo off the fixture builds: %+v\n%s", rep.Failures, rep.Format(true))
	}
}

// readRecorded reads a recorded go build output from testdata/recorded. Each
// file holds the bytes of one real run verbatim; the run and the box are
// named where the file is read.
func readRecorded(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "recorded", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// recordedLoadErr takes the recorded load-error output apart: the root
// package whose go command printed it, and the dependency with the directory
// go names, so a fixture's go lists can name what the recorded bytes name.
func recordedLoadErr(t *testing.T, out string) (root, dep, dir string) {
	t.Helper()
	const pre = "build constraints exclude all Go files in "
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "package ") && !strings.Contains(line, ": ") {
			root = strings.TrimPrefix(line, "package ")
		}
		if m := loadErrRE.FindStringSubmatch(line); m != nil && strings.HasPrefix(m[2], pre) {
			dep, dir = m[1], strings.TrimPrefix(m[2], pre)
		}
	}
	if root == "" || dep == "" || dir == "" {
		t.Fatalf("the recorded output has no two-line load error:\n%s", out)
	}
	return root, dep, dir
}

// cgoShim builds a go tool script for the cgo-only tests: go list answers
// offList under CGO_ENABLED=0 and onList under CGO_ENABLED=1 (the recorded
// shapes above); go build prints buildOut and exits buildRC.
func cgoShim(offList, onList, buildOut string, buildRC int) string {
	s := `if [ "$1" = list ]; then
if [ "$CGO_ENABLED" = 1 ]; then
cat <<'JSON'
` + onList + `
JSON
else
cat <<'JSON'
` + offList + `
JSON
fi
exit 0
fi
`
	if buildOut != "" {
		s += "cat <<'OUT'\n" + buildOut + "\nOUT\n"
	}
	return s + "exit " + strconv.Itoa(buildRC) + "\n"
}
