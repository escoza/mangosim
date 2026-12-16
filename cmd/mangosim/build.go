package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/internal/goflags"
	"go.escoza.com/mangosim/stdoverlay"
)

// buildCmd is `mangosim build [-v] [-o out.wasm] [-fastpath=false] [-modfile f]
// [-tags t] [-compat=false] [packages]` (default ./...). It builds for GOOS=wasip1
// GOARCH=wasm, the guest target.
//
// Without -o it checks that the packages build. Exit 0: they build
// (warnings about UDP and os/exec, which build and fail at run time, are
// printed but do not fail it). Exit 1: they do not build, and every failing
// package is listed with its class, position, import chain and a fix. Exit
// 2: mangosim itself could not run (no go tool, unreadable go list output, bad
// flags).
//
// With -o it builds the one package to that wasm file with -trimpath, and by
// default with the standard-library overlay sets of stdoverlay
// (-std fastpath,net,exec,syscall,cleanup; none for no overlay): fastpath runs
// sha256 and crc32 natively in the host, with identical results, net routes
// the stock net package's TCP (loopback) through the simulated network (T2),
// exec lets os/exec run wasm children as processes of the same simulated
// node (X5), syscall adds the Unix names wasip1 leaves undefined
// (syscall.Flock on the host's flock table, stubs the host sees; X8), and
// cleanup holds the fault window closed while the testing package removes a
// t.TempDir. A
// build that fails is diagnosed as above. Without -o the check does not
// apply the -std sets.
//
// Unless -compat=false, the dependency overlays of package compat (X2, X7:
// bbolt, go-sockaddr, ...) are applied to the build through a temporary
// modfile and overlay; the module's own go.mod and go.sum are not touched.
// What compat cannot apply is explained under the failing package.
//
// -overlay DIR only writes the overlay of the -std sets to DIR and prints the
// environment and go build flags that use it, for a build mangosim does not run.
func buildCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	verbose := fs.Bool("v", false, "also print the raw output of the go command")
	out := fs.String("o", "", "build the package to this wasm file")
	fast := fs.Bool("fastpath", true, "experimental: with -o: route sha256 and crc32 to the host (same as dropping fastpath from -std)")
	std := fs.String("std", defaultStd, "with -o: standard-library overlay sets (mangosim env -h; none for no overlay): fastpath routes sha256 and crc32 to the host, net routes net.Listen and net.Dial TCP (loopback) through the simulated network, exec runs os/exec children as child guests, syscall adds syscall.Flock and the Unix names wasip1 lacks, cleanup holds the fault window closed while the testing package removes a t.TempDir, sched makes the goroutine run order a function of the seed (not in the default)")
	modfile := fs.String("modfile", "", "experimental: the go.mod file of the guest build (passed to the go command as -modfile)")
	tags := fs.String("tags", "", "the build tags of the guest build (passed to the go command as -tags)")
	useCompat := fs.Bool("compat", true, "experimental: apply the dependency overlays of go.escoza.com/mangosim/compat to the build")
	ovDir := fs.String("overlay", "", "experimental: write the fast-path overlay to this directory, print how to use it, and exit")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim build [-v] [-o out.wasm [-std fastpath,net,exec,syscall,cleanup|none] [-fastpath=false]] [-modfile f] [-tags t] [-compat=false] [packages]  (default ./...)")
		fmt.Fprintln(stderr, "       mangosim build -overlay DIR")
		fs.PrintDefaults()
	}
	var pkgs []string
	for len(args) > 0 { // flags may follow the package list
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pkgs = append(pkgs, fs.Arg(0))
		args = fs.Args()[1:]
	}
	sets, err := stdSets(*std)
	if err != nil {
		fmt.Fprintln(stderr, "mangosim build:", err)
		return 2
	}
	if !*fast {
		sets = withoutSet(sets, "fastpath")
	}
	if *ovDir != "" {
		if len(sets) == 0 {
			fmt.Fprintln(stderr, "mangosim build: -overlay with no -std sets")
			return 2
		}
		b, err := stdoverlay.Write(stdoverlay.Options{}, *ovDir, sets...)
		if err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
		env := strings.Join(b.Env, " ")
		if env != "" {
			env += " "
		}
		fmt.Fprintf(stdout, "%sGOOS=wasip1 GOARCH=wasm %s build -trimpath %s ...\n", env, b.Go, strings.Join(b.Flags(), " "))
		return 0
	}
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	// The diagnosis reads every package's source from disk (diag scans for
	// os/exec and UDP), so it needs real overlay copies (Prepare). Only the
	// guest build (-o) uses the virtual directories of PrepareGuest, which
	// exist for the go command but not on disk.
	//
	// SIGINT and SIGTERM cancel ctx: the go commands stop and the temporary
	// directories below are removed by the deferred cleanups on the way out,
	// as they would be after an error (a bare signal would skip the defers).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var extra, dextra []string // flags of the guest build; flags of the diagnosis
	var prep, dprep compat.Prep
	if *useCompat {
		tmp, err := os.MkdirTemp("", "mangosim-compat-")
		if err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
		defer os.RemoveAll(tmp)
		root, rel, mod, note, err := compatRoot("go", pkgs, *modfile)
		if err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
		if note != "" { // no module to read go.mod from: no overlay, as with Prepare's notes
			dprep.Note, prep.Note = note, note
		} else {
			// the go.work check (compat.Scope) lists what this build compiles
			scope := compat.Scope{Tags: *tags, Pkgs: rel}
			dprep = scope.Prepare("go", root, mod, filepath.Join(tmp, "diag"))
			dextra = append(dextra, dprep.Flags()...)
			if *out != "" {
				prep = scope.PrepareGuest("go", root, mod, filepath.Join(tmp, "guest"))
				extra = append(extra, prep.Flags()...)
			}
		}
		for _, w := range dprep.Warn { // the guest's Prep says the same
			fmt.Fprintln(stderr, "mangosim build:", w)
		}
	} else {
		dprep.Note = "-compat=false was given"
		prep.Note = dprep.Note
	}
	if *modfile != "" && prep.Build.Modfile == "" {
		extra = append(extra, "-modfile="+*modfile)
	}
	if *modfile != "" && dprep.Build.Modfile == "" {
		dextra = append(dextra, "-modfile="+*modfile)
	}
	if *tags != "" {
		extra = append(extra, "-tags="+*tags)
		dextra = append(dextra, "-tags="+*tags)
	}
	// the go command of the guest build and its environment: with -std sets on
	// a shadow GOROOT, its go and GOROOT, which the diagnosis needs too, as
	// the merged overlay names files under the shadow root
	gocmd, env := "go", []string(nil)
	diagnose := func() int {
		o := diag.Options{Ctx: ctx, Go: gocmd}
		if len(dextra) > 0 {
			flags, err := goflagsJoin(dextra)
			if err != nil {
				fmt.Fprintln(stderr, "mangosim build:", err)
				return 2
			}
			// the environment's own GOFLAGS (the census sets -mod=mod) stay
			o.Env = []string{"GOFLAGS=" + diagGOFLAGS(os.Getenv("GOFLAGS"), flags)}
		}
		o.Env = append(append(o.Env, env...), dprep.Env()...)
		rep, err := diag.Diagnose(o, pkgs)
		if ctx.Err() != nil { // a killed go build prints nothing: not a clean build
			fmt.Fprintln(stderr, "mangosim build: interrupted")
			return 2
		}
		if err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
		fmt.Fprint(stdout, rep.Format(*verbose))
		said := map[string]bool{}
		for _, f := range rep.Failures {
			if msg := dprep.Explain(f.Package); msg != "" && !said[msg] {
				said[msg] = true
				fmt.Fprintf(stdout, "%s (first failing package: %s)\n", msg, f.Package)
			}
		}
		if dprep.Note != "" && !rep.Ok() { // stdout too, which the census logs keep: stderr's warning may not be there
			fmt.Fprintln(stdout, noOverlayLine(dprep.Note))
		}
		if rep.Unparsed != "" {
			return 2
		}
		if !rep.Ok() {
			return 1
		}
		fmt.Fprintf(stdout, "mangosim: %s builds for GOOS=wasip1 GOARCH=wasm\n", fmt.Sprint(pkgs))
		return 0
	}
	if *out == "" {
		return diagnose()
	}
	if len(pkgs) != 1 || strings.Contains(pkgs[0], "...") {
		fmt.Fprintln(stderr, "mangosim build: -o needs exactly one package")
		return 2
	}
	if len(sets) > 0 {
		tmp, err := os.MkdirTemp("", "mangosim-std-")
		if err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
		defer os.RemoveAll(tmp)
		b, err := stdoverlay.Write(stdoverlay.Options{}, filepath.Join(tmp, "ov"), sets...)
		if err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
		gocmd, env = b.Go, b.Env
		// one -overlay only: merge ours with the fast paths' (for the guest
		// build and, if it fails, for the diagnosis)
		for _, x := range []struct {
			p     compat.Prep // guest or diagnosis prep whose -overlay is merged with the stdoverlay one
			flags *[]string   // go build flag list to append b.Flags() to and rewrite -overlay in
			name  string      // file name of the merged overlay under tmp: "merged.json", "merged-diag.json"
		}{{prep, &extra, "merged.json"}, {dprep, &dextra, "merged-diag.json"}} {
			if x.p.Build.Overlay != "" {
				merged := filepath.Join(tmp, x.name)
				if err := compat.MergeOverlays(merged, x.p.Build.Overlay, b.Overlay); err != nil {
					fmt.Fprintln(stderr, "mangosim build:", err)
					return 2
				}
				for i, f := range *x.flags {
					if strings.HasPrefix(f, "-overlay=") {
						(*x.flags)[i] = "-overlay=" + merged
					}
				}
			} else {
				*x.flags = append(*x.flags, b.Flags()...)
			}
		}
	}
	intoDir := outIsDir(*out) // decided before the build, as go decides it
	cmd := exec.CommandContext(ctx, gocmd, append(append([]string{"build", "-trimpath", "-buildvcs=false", "-o", *out}, extra...), pkgs[0])...)
	// Interrupt rather than kill go build: it gets the chance to stop its
	// tools and clean up (not guaranteed: a go-build* work directory can
	// still be left in $TMPDIR, as after a Ctrl-C without mangosim).
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	cmd.Env = append(append(append(os.Environ(), env...), prep.Env()...), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "mangosim build: interrupted")
			return 2
		}
		if *verbose {
			stderr.Write(b)
		}
		if rc := diagnose(); rc != 0 {
			return rc
		}
		fmt.Fprintf(stderr, "mangosim build: %v\n%s", err, b) // diagnosis blamed nothing
		return 2
	}
	path := *out
	if intoDir { // go wrote the command into the directory, under its own name for it
		if path, err = dirTarget(ctx, gocmd, cmd.Env, extra, *out, pkgs[0]); err != nil {
			fmt.Fprintln(stderr, "mangosim build:", err)
			return 2
		}
	}
	wasm, err := readGuest(path, pkgs[0])
	if err != nil {
		fmt.Fprintln(stderr, "mangosim build:", err)
		return 2
	}
	if wasm == nil {
		fmt.Fprintf(stdout, "mangosim: built %s (not a regular file: not read back)\n", path)
		return 0
	}
	how := "without the host fast paths"
	if hasSet(sets, "fastpath") {
		how = fastSummary(path)
	}
	if hasSet(sets, "net") {
		how += "; net: " + netNote(wasm)
	}
	imp, _ := fastImportNames(wasm) // what the program links, not what -std asked for
	if hasExecSet(imp) {
		how += "; os/exec runs child guests"
	}
	if slices.Contains(wasmStdSets(imp), "syscall") {
		how += "; syscall: Flock and the Unix names"
	}
	if hasSet(sets, "sched") {
		how += "; sched: seeded goroutine run order"
	}
	fmt.Fprintf(stdout, "mangosim: built %s %s\n", path, how)
	return 0
}

// diagGOFLAGS is the GOFLAGS of mangosim build's diagnosis: the environment's
// own GOFLAGS (the census sets -mod=mod), then flags, trimmed at goflags.Sep,
// the bytes the go command splits at, so a flag that starts or ends with
// another Unicode space reaches the go command as the user's go reads it.
func diagGOFLAGS(env, flags string) string {
	return strings.Trim(env+" "+flags, goflags.Sep)
}

// outIsDir says whether go build -o out writes into a directory: out is an
// existing directory or ends in a path separator (go's runBuild).
func outIsDir(out string) bool {
	if strings.HasSuffix(out, "/") || strings.HasSuffix(out, string(os.PathSeparator)) {
		return true
	}
	fi, err := os.Stat(out)
	return err == nil && fi.IsDir()
}

// dirTarget is the file go build -o dir wrote for the command pkg: dir and
// the name go gives the command (DefaultExecName, see execName), from go
// list with the build's env and flags (a -modfile can name another module
// path). Not from go list's install target: there is none for a
// cross-compiled command under GOBIN, and an empty GOBIN in the env does
// not clear one that go env -w wrote (go then reads the go env file).
func dirTarget(ctx context.Context, gocmd string, env, flags []string, dir, pkg string) (string, error) {
	c := exec.CommandContext(ctx, gocmd, append(append([]string{"list", "-f", execNameFormat}, flags...), pkg)...)
	c.Env = env
	var se strings.Builder
	c.Stderr = &se
	b, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("go list %s, for the file go build -o %s wrote: %v\n%s", pkg, dir, err, se.String())
	}
	name, err := execTarget(string(b))
	if err != nil {
		return "", fmt.Errorf("cannot tell the file go build -o %s wrote for %s: %v", dir, pkg, err)
	}
	return filepath.Join(dir, name), nil
}

// execNameFormat is the go list -f template execTarget reads: one line per
// main package with its import path, "m" if it is in a module, and its .go
// files joined by "/" (a file name holds none), tab-separated.
const execNameFormat = `{{if eq .Name "main"}}{{.ImportPath}}{{"\t"}}{{with .Module}}m{{end}}{{"\t"}}{{join .GoFiles "/"}}{{"\n"}}{{end}}`

// execTarget is the name go build -o dir gives the one main package in out,
// go list's output in execNameFormat. Anything but exactly one line of
// three fields that gives a name is an error (an empty import path gives
// none).
func execTarget(out string) (string, error) {
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 || lines[0] == "" {
		return "", fmt.Errorf("go list names no single main package (%q)", out)
	}
	f := strings.Split(lines[0], "\t")
	if len(f) != 3 || strings.ContainsAny(f[0], " \r") || f[1] != "" && f[1] != "m" || strings.Contains(f[2], "\r") {
		return "", fmt.Errorf("go list line %q is not import path, module mark, files", lines[0])
	}
	name := execName(f[0], f[1] == "m", strings.Split(f[2], "/"))
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("go list line %q gives no file name", lines[0])
	}
	return name, nil
}

// execName is go's DefaultExecName (cmd/go/internal/load, go 1.27): a
// package of .go files named on the command line is named after its first
// file; any other after the import path's last element or, in module mode,
// the element before a major-version one (example.com/tool/v2 is tool).
// modules stands for go's ModulesEnabled: in module mode a package in no
// module is in std or cmd, and their paths end in no version element.
func execName(importPath string, modules bool, goFiles []string) string {
	if importPath == "command-line-arguments" {
		return strings.TrimSuffix(goFiles[0], ".go") // execTarget's split gives one at least
	}
	_, elem := path.Split(importPath)
	if modules && elem != importPath && isVersionElement(elem) {
		_, elem = path.Split(path.Dir(importPath))
	}
	return elem
}

// isVersionElement is go's: v2, v3, ..., v10 and on, not v0, v1 or v01.
func isVersionElement(s string) bool {
	if len(s) < 2 || s[0] != 'v' || s[1] == '0' || s[1] == '1' && len(s) == 2 {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || '9' < s[i] {
			return false
		}
	}
	return true
}

// readGuest reads back the file go build -o wrote at path for pkg and
// refuses one that is not wasm: a Go archive (go build -o of a package
// that is not main writes one), an empty or other file, a directory. A
// path that is no regular file but a device or a pipe (-o /dev/null) is
// not read: nil, nil.
func readGuest(path, pkg string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory, not the wasm go build wrote", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	switch {
	case err != nil:
		return nil, err
	case bytes.HasPrefix(b, []byte("\x00asm")):
		return b, nil
	case bytes.HasPrefix(b, []byte("!<arch>\n")):
		return nil, fmt.Errorf("%s is not wasm: %s is not a main package (-o needs a command)", path, pkg)
	}
	return nil, fmt.Errorf("%s is not wasm (%d bytes, no wasm magic)", path, len(b))
}

// fastSummary says which host fast paths the wasm at path really uses, read
// from its imports rather than assumed: with GOFIPS140 set to a snapshot the
// guest's sha256 comes from the frozen FIPS module, so the sha256 overlay is
// not applied and only crc32 is.
func fastSummary(path string) string {
	wasm, err := os.ReadFile(path)
	if err != nil {
		return "(could not read it back to check which host fast paths apply)"
	}
	used, missing := fastApplied(wasm)
	why := ""
	if len(missing) > 0 {
		why = "; " + strings.Join(missing, ", ") + " not applied"
		if v := os.Getenv("GOFIPS140"); v != "" {
			why += " (GOFIPS140=" + v + ")"
		}
	}
	if len(used) == 0 {
		return "with no host fast paths" + why
	}
	return "with the host fast paths (" + strings.Join(used, ", ") + ")" + why
}

// noOverlayLine is the stdout line of a failed build that applied no
// overlay. The note is folded onto one line: it is often a go command's
// error, which has several, and the census logs grep the line whole.
func noOverlayLine(note string) string {
	return "compat: no overlay was applied: " + strings.Join(strings.Fields(note), " ")
}

// compatRoot is where compat reads go.mod and vendor/ from: the module
// root (the directory of `go env GOMOD` in the cwd), not the cwd, which may
// be a subdirectory. It also returns the package patterns relative to that
// root (relPatterns) and modfile made absolute, as go reads -modfile from the
// cwd. With no module in the cwd see compatModRoot: a note (the build goes on
// without the overlay) or an error.
func compatRoot(goCmd string, pkgs []string, modfile string) (root string, rel []string, mod, note string, err error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", nil, "", "", err
	}
	me, err := goModuleEnv(goCmd, cwd)
	if err != nil {
		return "", nil, "", "", err
	}
	if root, note, err = compatModRoot(me, cwd); root == "" {
		return "", nil, "", note, err
	}
	if mod = modfile; mod != "" && !filepath.IsAbs(mod) {
		mod = filepath.Join(cwd, mod)
	}
	return root, relPatterns(cwd, root, pkgs), mod, "", nil
}

// compatModRoot is compatRoot's decision from what go env says in cwd. In a
// module: its root (GOMOD, when it names a file, is absolute). In workspace
// mode outside every module of the go.work, where GOMOD is /dev/null too:
// a note, and the build goes on without the overlay, as compatEnv's
// workspace note (compat patches the build list of one module). Otherwise
// (GOMOD "" in GOPATH mode; /dev/null with no go.work or GOWORK=off) there
// is no go.mod to apply an overlay to: an error, not a build without it.
func compatModRoot(me goModEnv, cwd string) (root, note string, err error) {
	switch {
	case me.gomod != "" && me.gomod != os.DevNull:
		return filepath.Dir(me.gomod), "", nil
	case me.gomod == os.DevNull && me.gowork != "" && me.gowork != "off":
		return "", "workspace mode (" + me.gowork + ") with no module in " + cwd + ": run it in one of the workspace's modules to apply the overlays", nil
	}
	return "", "", fmt.Errorf("no go.mod in %s or above (go env GOMOD=%q): run it in a module, or give -compat=false", cwd, me.gomod)
}

// relPatterns rewrites the directory patterns of pkgs (".", "..", "./x",
// "../x", an absolute path; "..." included) from cwd to root, for a go
// command run in root: "./x" under root, else absolute. Import paths and
// their patterns are the same from both and stay.
func relPatterns(cwd, root string, pkgs []string) []string {
	var out []string
	for _, p := range pkgs {
		if p == "." || p == ".." || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || filepath.IsAbs(p) {
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			if r, err := filepath.Rel(root, p); err == nil && r == "." {
				p = "."
			} else if err == nil && r != ".." && !strings.HasPrefix(r, "../") {
				p = "./" + filepath.ToSlash(r)
			}
		}
		out = append(out, p)
	}
	return out
}

// goflagsJoin joins go flags into a GOFLAGS value, quoting a flag with a
// blank or a quote in it (a temporary directory under a TMPDIR with a space)
// as the go command's GOFLAGS splitting reads it; a flag with both quote
// kinds cannot be written there.
func goflagsJoin(flags []string) (string, error) {
	var out []string
	for _, f := range flags {
		switch {
		case !strings.ContainsAny(f, " \t\n\r'\""):
		case !strings.Contains(f, `"`):
			f = `"` + f + `"`
		case !strings.Contains(f, "'"):
			f = "'" + f + "'"
		default:
			return "", fmt.Errorf("cannot pass %s in GOFLAGS: it has both quote kinds", f)
		}
		out = append(out, f)
	}
	return strings.Join(out, " "), nil
}

func hasSet(sets []stdoverlay.Set, name string) bool {
	for _, s := range sets {
		if s.Name == name {
			return true
		}
	}
	return false
}

func withoutSet(sets []stdoverlay.Set, name string) []stdoverlay.Set {
	var keep []stdoverlay.Set
	for _, s := range sets {
		if s.Name != name {
			keep = append(keep, s)
		}
	}
	return keep
}
