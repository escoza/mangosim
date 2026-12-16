package main

import (
	"archive/zip"
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

// TestInitCrashModuleSteps: the module step lines init crash prints before
// the next steps it always printed, one row per module shape. A row's want*
// "" means the line is absent; both "" is today's output byte for byte
// (TestInitCrashGolden is the no-go.mod row of that). "<mod>" in a want
// stands for the target module's root, "<base>" for the workspace root.
// from is where the command runs: "" is the module itself (mod), where the
// step lines run as typed; "out" is another module's directory, where they
// carry go -C so a paste edits the target module's go.mod.
func TestInitCrashModuleSteps(t *testing.T) {
	rows := []struct {
		name       string
		goMod      string            // the module's go.mod text
		tree       map[string]string // extra files, paths relative to the workspace root the module sits in
		from       string            // "" = the module; "out" = another module's directory
		wantGet    string            // the go get line, without its two-space indent
		wantVendor string            // the vendor line, without its two-space indent
	}{
		{
			name:    "no requirement",
			goMod:   "module example.com/mystore\n\ngo 1.24\n",
			wantGet: "go get go.escoza.com/mangosim@latest",
		},
		{
			name:  "requirement present",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire go.escoza.com/mangosim v0.9.0\n",
		},
		{
			name:  "requirement in a block",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire (\n\texample.com/lib v1.0.0\n\tgo.escoza.com/mangosim v0.9.0 // indirect\n)\n",
		},
		{
			name:  "replace to a checkout",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire example.com/lib v1.0.0\n\nreplace go.escoza.com/mangosim => /home/you/mangosim\n",
		},
		{
			name:  "replace of one version",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nreplace go.escoza.com/mangosim v0.9.0 => ../mangosim\n",
		},
		{
			name:  "replace in a block",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nreplace (\n\texample.com/lib v1.0.0 => ./lib\n\tgo.escoza.com/mangosim => ../mangosim\n)\n",
		},
		{
			name:  "mangosim's own module",
			goMod: "module go.escoza.com/mangosim\n\ngo 1.26.0\n",
		},
		{
			name:       "vendored without mangosim",
			goMod:      "module example.com/mystore\n\ngo 1.24\n",
			tree:       map[string]string{"m/vendor/modules.txt": "example.com/lib v1.0.0 h1:x\n\n"},
			wantGet:    "go get go.escoza.com/mangosim@latest",
			wantVendor: "go mod vendor",
		},
		{
			name:  "vendored with the kit package",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire go.escoza.com/mangosim v0.9.0\n",
			tree:  map[string]string{"m/vendor/modules.txt": "# go.escoza.com/mangosim v0.9.0\n## explicit; go 1.24\ngo.escoza.com/mangosim/mangosim/crashtest\n"},
		},
		{
			name:       "required, vendor short of the kit package",
			goMod:      "module example.com/mystore\n\ngo 1.24\n\nrequire go.escoza.com/mangosim v0.9.0\n",
			tree:       map[string]string{"m/vendor/modules.txt": "example.com/lib v1.0.0 h1:x\n"},
			wantVendor: "go mod vendor",
		},
		{
			name:       "vendored with the module but no kit package",
			goMod:      "module example.com/mystore\n\ngo 1.24\n\nrequire go.escoza.com/mangosim v0.9.0\n",
			tree:       map[string]string{"m/vendor/modules.txt": "# go.escoza.com/mangosim v0.9.0\n## explicit; go 1.24\ngo.escoza.com/mangosim/mangosim/knob\n"},
			wantVendor: "go mod vendor",
		},
		{
			name:    "workspace, module short of a requirement",
			goMod:   "module example.com/mystore\n\ngo 1.24\n",
			tree:    map[string]string{"go.work": "go 1.24\n\nuse ./m\n"},
			wantGet: "go get go.escoza.com/mangosim@latest",
		},
		{
			// `go work vendor` fills the vendor directory at the workspace
			// root, beside go.work.
			name:       "vendored workspace",
			goMod:      "module example.com/mystore\n\ngo 1.24\n",
			tree:       map[string]string{"go.work": "go 1.24\n\nuse ./m\n", "vendor/modules.txt": "example.com/lib v1.0.0 h1:x\n"},
			wantGet:    "go get go.escoza.com/mangosim@latest",
			wantVendor: "go work vendor",
		},
		{
			name:  "vendored workspace with the kit package",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire go.escoza.com/mangosim v0.9.0\n",
			tree:  map[string]string{"go.work": "go 1.24\n\nuse ./m\n", "vendor/modules.txt": "# go.escoza.com/mangosim v0.9.0\n## explicit; go 1.24\ngo.escoza.com/mangosim/mangosim/crashtest\n"},
		},
		{
			// Workspace mode vendors the workspace, never a used module's own
			// vendor tree, so a short module tree under a non-vendored go.work
			// names no vendor command — but the module's go.mod still needs
			// the requirement for the import to resolve, go get as anywhere.
			name:       "workspace above a vendored module",
			goMod:      "module example.com/mystore\n\ngo 1.24\n",
			tree:       map[string]string{"go.work": "go 1.24\n\nuse ./m\n", "m/vendor/modules.txt": "example.com/lib v1.0.0 h1:x\n"},
			wantGet:    "go get go.escoza.com/mangosim@latest",
			wantVendor: "",
		},
		{
			// A go.mod a line of which modTokens cannot lex (a Go rune literal
			// holds a rune modfile's lexer rejects outside quotes) gets no
			// advice: init never guesses about a file it cannot parse.
			name:  "unlexable go.mod",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire '\x0c' v1.0.0\n",
		},
		{
			name:  "unlexable line in a block",
			goMod: "module example.com/mystore\n\ngo 1.24\n\nrequire (\n\t'\x0c' v1.0.0\n)\n",
		},
		{
			// A go.mod whose module line goModPath cannot read is no advice
			// either.
			name:  "no module line",
			goMod: "go 1.24\n",
		},
		{
			// The command runs in another module: the step lines carry go -C
			// so a paste from that other module edits the target module's
			// go.mod, not the working directory's.
			name:    "another module on the command line",
			goMod:   "module example.com/mystore\n\ngo 1.24\n",
			from:    "out",
			wantGet: "go -C <mod> get go.escoza.com/mangosim@latest",
		},
		{
			// The same, with the workspace vendored: go work vendor runs at
			// the go.work, so its -C names the workspace root, while the
			// go get still names the target module's root.
			name:       "another module, vendored workspace",
			goMod:      "module example.com/mystore\n\ngo 1.24\n",
			tree:       map[string]string{"go.work": "go 1.24\n\nuse ./m\n", "vendor/modules.txt": "example.com/lib v1.0.0 h1:x\n"},
			from:       "out",
			wantGet:    "go -C <mod> get go.escoza.com/mangosim@latest",
			wantVendor: "go -C <base> work vendor",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			base := initTempDir(t)
			mod := filepath.Join(base, "m")
			files := map[string]string{
				"m/go.mod":   row.goMod,
				"m/store.go": string(initStoreFixture(t)),
			}
			for k, v := range row.tree {
				files[k] = v
			}
			// The command runs inside the module it writes to unless the row
			// says otherwise: the step lines run as typed only from there
			// (initModuleRoot of the working directory is the target's root).
			// from "out" runs it from a second module, whose root is not the
			// target's, so the lines carry go -C.
			workdir := mod
			if row.from == "out" {
				files["here/go.mod"] = "module example.com/here\n\ngo 1.24\n"
				workdir = filepath.Join(base, "here")
			}
			for _, rel := range slices.Sorted(maps.Keys(files)) {
				p := filepath.Join(base, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(files[rel]), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			rc, so, se := runInit(t, workdir, "crash", "-dir", mod)
			if rc != 0 || se != "" {
				t.Fatalf("init crash: rc %d, stderr %q", rc, se)
			}
			var want strings.Builder
			want.WriteString("wrote " + mod + "/crash_test.go\n")
			want.WriteString("wrote " + filepath.Join(mod, "AGENTS.md") + " (section mangosim:crash)\n")
			want.WriteString("next: fill in openCrashKV in that file, then run\n")
			for _, step := range []string{row.wantGet, row.wantVendor} {
				if step != "" {
					want.WriteString("  " + strings.ReplaceAll(strings.ReplaceAll(step, "<mod>", mod), "<base>", base) + "\n")
				}
			}
			want.WriteString("  go test -race -count=1 -run '^TestCrashKV$' " + mod + "\n")
			want.WriteString("  eval \"$(mangosim env)\"\n")
			want.WriteString("  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^TestCrashKV$' " + mod + "\n")
			if so != want.String() {
				t.Errorf("stdout:\n%s\nwant:\n%s", so, want.String())
			}
		})
	}
}

// TestInitSelfVersion: the version the printed go get pins, from the build
// facts the binary carries: the release version linked into BuildRev by the
// release build, else the main module version debug.BuildInfo reports, when
// either is a plain release version; latest when neither is, because go get
// cannot fetch what the other shapes name.
func TestInitSelfVersion(t *testing.T) {
	for _, c := range []struct {
		name string
		rev  string
		bi   *debug.BuildInfo
		ok   bool
		want string
	}{
		{"no build info", "", nil, false, "latest"},
		{"no main version", "", &debug.BuildInfo{}, true, "latest"},
		{"a checkout build", "", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "latest"},
		{"a release", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.9.0"}}, true, "v0.9.0"},
		{"a pseudo-version", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261201000000-abcdef123456"}}, true, "latest"},
		{"a pre-release", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.9.0-rc1"}}, true, "latest"},
		{"a dirty version", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.9.0+dirty"}}, true, "latest"},
		{"a two-part version", "", &debug.BuildInfo{Main: debug.Module{Version: "v0.9"}}, true, "latest"},
		{"a four-part version", "", &debug.BuildInfo{Main: debug.Module{Version: "1.2.3.4"}}, true, "latest"},
		{"an empty part", "", &debug.BuildInfo{Main: debug.Module{Version: "1..3"}}, true, "latest"},
		{"a release linked in BuildRev", "v1.2.3", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "v1.2.3"},
		{"a release without the leading v", "1.2.3", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "v1.2.3"},
		{"a revision in BuildRev, release on the module", "9a1b2c3d4e5f", &debug.BuildInfo{Main: debug.Module{Version: "v0.9.0"}}, true, "v0.9.0"},
		{"a revision in BuildRev, pseudo-version on the module", "9a1b2c3d4e5f", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261201000000-abcdef123456"}}, true, "latest"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := initSelfVersion(c.rev, c.bi, c.ok); got != c.want {
				t.Errorf("initSelfVersion(%q) = %q, want %q", c.rev, got, c.want)
			}
		})
	}
}

// TestInitModuleNeedsVersion: the go get line pins the version it is given, a
// released one verbatim, so a released mangosim tells a new user the version
// it is, never latest. here = root: the line runs as typed, with no -C.
func TestInitModuleNeedsVersion(t *testing.T) {
	base := initTempDir(t)
	mod := filepath.Join(base, "m")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	const modText = "module example.com/mystore\n\ngo 1.24\n"
	for _, c := range []struct{ version, want string }{
		{"v0.9.0", "go get go.escoza.com/mangosim@v0.9.0"},
		{"latest", "go get go.escoza.com/mangosim@latest"},
	} {
		get, vendor := initModuleNeeds(modText, mod, mod, mod, c.version)
		if get != c.want || vendor != "" {
			t.Errorf("initModuleNeeds(version %s) = %q, %q; want %q and no vendor line", c.version, get, vendor, c.want)
		}
	}
}

// TestInitCrashModuleStepsPaste: the printed step lines and the printed
// native command, pasted into sh as printed, in a temp module that does not
// require mangosim yet: go get fetches it from a file:// proxy serving a
// stub, go mod vendor brings the kit package into the vendor tree, and the
// written crash_test.go compiles and runs (it fails on the template's
// TODO(mangosim) blank, as the file says it does until the blanks are
// filled). init runs from another module (the test binary's own), so the
// printed step lines carry go -C; the paste runs them from a third directory
// that is in no module, the way a reader pastes them from where they are,
// and only the native go test runs from the target module, which `go test
// <dir>` needs (a go test outside a module resolves no module to run in).
func TestInitCrashModuleStepsPaste(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	if testing.Short() {
		t.Skip("runs go get, go mod vendor and go test on a stub module")
	}
	proxy := filepath.Join(t.TempDir(), "proxy")
	seedStubProxy(t, proxy)
	base := initTempDir(t)
	mod := filepath.Join(base, "m")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/mystore\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "store.go"), initStoreFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	// A vendor tree the kit package is missing from: init then prints
	// go mod vendor after the go get, and both are pasted below.
	if err := os.MkdirAll(filepath.Join(mod, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "vendor", "modules.txt"), []byte("example.com/lib v1.0.0 h1:x\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// init runs from the test binary's own directory, inside the mangosim
	// module, so the target module is another module's: the printed step
	// lines carry go -C, and the paste below proves they work from a third
	// directory in no module at all.
	rc, so, se := runInit(t, "", "crash", "-dir", mod)
	if rc != 0 || se != "" {
		t.Fatalf("init crash: rc %d, stderr %q", rc, se)
	}
	var getLine, vendorLine, testLine string
	for _, l := range strings.Split(so, "\n") {
		switch {
		case strings.HasPrefix(l, "  go ") && strings.Contains(l, " get "+initModulePath+"@"):
			getLine = strings.TrimPrefix(l, "  ")
		case strings.HasPrefix(l, "  go ") && (strings.HasSuffix(l, " mod vendor") || strings.HasSuffix(l, " work vendor")):
			vendorLine = strings.TrimPrefix(l, "  ")
		case strings.HasPrefix(l, "  go test -race "):
			testLine = strings.TrimPrefix(l, "  ")
		}
	}
	if getLine == "" || vendorLine == "" || testLine == "" {
		t.Fatalf("init printed no %q / %q / go test lines:\n%s", "go get", "go mod vendor", so)
	}
	// The -C form is what is pasted: the target module is not the one this
	// test runs in, so the paste proves the lines a reader gets from outside
	// edit the target module and not the working directory's.
	for name, l := range map[string]string{"go get": getLine, "vendor": vendorLine} {
		if !strings.HasPrefix(l, "go -C "+mod) && !strings.HasPrefix(l, "go -C '"+mod+"'") {
			t.Errorf("the %s line does not run in the target module with go -C: %q", name, l)
		}
	}
	// The paste's working directory: a directory in no module (initTempDir
	// checked that no go.mod sits above it), so a step line without go -C
	// would fail there with "go.mod file not found".
	pasteFrom := t.TempDir()
	script := "export GOPROXY=file://" + proxy + " GOSUMDB=off GOFLAGS=-modcacherw GOTOOLCHAIN=local\n" +
		"cd " + shellQuote(pasteFrom) + "\n" +
		getLine + " && " + vendorLine + " && cd " + shellQuote(mod) + " && " + testLine + "\n"
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = pasteFrom
	cmd.Env = append(os.Environ(),
		"GOENV=off",
		"GOPROXY=file://"+proxy, "GOSUMDB=off", "GOFLAGS=-modcacherw", "GOTOOLCHAIN=local", // rw: t.TempDir's removal needs it
		"GOMODCACHE="+filepath.Join(t.TempDir(), "gomodcache"),
		"GOCACHE="+filepath.Join(t.TempDir(), "gocache"),
	)
	out, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte("--- FAIL: TestCrashKV")) || !bytes.Contains(out, []byte("TODO(mangosim): fill in openCrashKV")) {
		t.Fatalf("pasted lines: err=%v\nscript:\n%s\noutput:\n%s", err, script, out)
	}
	// A compile failure would say so before any test ran; the TODO failure
	// proves the file built against the vendored kit package.
	for _, bad := range []string{"build failed", "no required module", "cannot find package", "inconsistent vendoring"} {
		if bytes.Contains(out, []byte(bad)) {
			t.Errorf("pasted lines output names %q:\n%s", bad, out)
		}
	}
}

// TestInitCrashUnreadableGoMod: a go.mod that cannot be read gives no advice
// and does not fail init: the command writes the test file and prints the
// steps it always printed, none of the module's.
func TestInitCrashUnreadableGoMod(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a go.mod chmod 0")
	}
	base := initTempDir(t)
	mod := filepath.Join(base, "m")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	gomod := filepath.Join(mod, "go.mod")
	if err := os.WriteFile(gomod, []byte("module example.com/mystore\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(gomod, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(gomod, 0o644) })
	if err := os.WriteFile(filepath.Join(mod, "store.go"), initStoreFixture(t), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := runInit(t, "", "crash", "-dir", mod)
	if rc != 0 || se != "" {
		t.Fatalf("init crash on an unreadable go.mod: rc %d, stderr %q; want 0 and none", rc, se)
	}
	for _, banned := range []string{"go get ", "go mod vendor", "go -C "} {
		if strings.Contains(so, banned) {
			t.Errorf("init printed %q advice on an unreadable go.mod:\n%s", banned, so)
		}
	}
	if so != "wrote "+mod+"/crash_test.go\n"+
		"wrote "+filepath.Join(mod, "AGENTS.md")+" (section mangosim:crash)\n"+
		"next: fill in openCrashKV in that file, then run\n"+
		"  go test -race -count=1 -run '^TestCrashKV$' "+mod+"\n"+
		"  eval \"$(mangosim env)\"\n"+
		"  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^TestCrashKV$' "+mod+"\n" {
		t.Errorf("stdout on an unreadable go.mod:\n%s", so)
	}
}

// seedStubProxy seeds a file:// module proxy at dir with a stub
// go.escoza.com/mangosim v0.9.0 holding only what initdata/crash_kv.go.tmpl
// names of the kit, so `go get go.escoza.com/mangosim@latest` in the paste
// test works with no network.
func seedStubProxy(t *testing.T, dir string) {
	t.Helper()
	modpath, version := initModulePath, "v0.9.0"
	pkg := "mangosim/crashtest/crashtest.go"
	files := map[string]string{
		"go.mod": "module " + modpath + "\n\ngo 1.24\n",
		pkg: `// Package crashtest is the stub of the kit the paste test compiles
// against: only the names initdata/crash_kv.go.tmpl uses.
package crashtest

import "testing"

// KVStore is the store the template wires.
type KVStore struct {
	Put    func(key, value []byte) error
	Delete func(key []byte) error
	Get    func(key []byte) ([]byte, bool, error)
	Close  func() error
	Sync   func() error
}

// KVWorkload is the workload the template builds.
type KVWorkload struct {
	Open func(dir string) (KVStore, error)
}

// RunKV opens the store once; an open error fails the test, as the kit's
// does.
func RunKV(t *testing.T, w KVWorkload) {
	s, err := w.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if s.Close != nil {
		_ = s.Close()
	}
}
`,
	}
	at := filepath.Join(dir, modpath, "@v")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, "list"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, version+".info"), []byte(`{"Version":"`+version+`","Time":"2026-12-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, version+".mod"), []byte(files["go.mod"]), 0o644); err != nil {
		t.Fatal(err)
	}
	z, err := os.Create(filepath.Join(at, version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	w := zip.NewWriter(z)
	for _, name := range []string{"go.mod", pkg} {
		f, err := w.Create(modpath + "@" + version + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}
