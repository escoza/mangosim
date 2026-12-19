package main

import (
	"bytes"
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"

	"go.escoza.com/mangosim/host"
)

// initData holds the crash-test templates and AGENTS.md section of mangosim init.
//
//go:embed initdata/crash_kv.go.tmpl
//go:embed initdata/crash_log.go.tmpl
//go:embed initdata/agents_crash.md
var initData embed.FS

// initToken is the only token init replaces in a shape's template: the
// package name the test file is written into.
const initToken = "__PACKAGE__"

// initAgentsFile is the embedded AGENTS.md body, the crash kit's recipe (guide
// chapter 11 includes it byte for byte: TestKitDocs in examples);
// initAgentsBegin/End frame it.
const (
	initAgentsFile  = "initdata/agents_crash.md"
	initAgentsBegin = "<!-- mangosim:crash begin -->"
	initAgentsEnd   = "<!-- mangosim:crash end -->"
)

// initModulePath is the module path of mangosim itself: what the written
// test's imports need, and the module a target module must not be mistaken
// for.
const initModulePath = "go.escoza.com/mangosim"

// initKitPkg is the one package of initModulePath the shape templates import
// (crash_kv.go.tmpl, crash_log.go.tmpl); a vendor tree lists it when it can
// build the test.
const initKitPkg = initModulePath + "/mangosim/crashtest"

// initShape is one row of initShapes: a kind of crash test `mangosim init
// crash` can write.
type initShape struct {
	name     string // the -shape value, and how the help text lists it
	template string // the embedded template file, relative to initData's root
	testFunc string // the test function the template defines, named in the next-steps text
	blank    string // the function the template leaves for the user to fill in
}

// initShapes is the shape table: add a row with its template for a new shape.
var initShapes = []initShape{
	{name: "kv", template: "initdata/crash_kv.go.tmpl", testFunc: "TestCrashKV", blank: "openCrashKV"},
	{name: "log", template: "initdata/crash_log.go.tmpl", testFunc: "TestCrashLog", blank: "openCrashLog"},
}

// initArgs is the typed value initParse returns: the words of `mangosim init
// crash` after the flags are read.
type initArgs struct {
	shape string // -shape: the shape row's name
	dir   string // -dir: the package directory to write into, as given
	help  bool   // -h was given: print the flags and the paragraph, write nothing
}

// initRequest is what initRun writes and initReport prints: a validated request.
type initRequest struct {
	shape initShape // the row the file is written from
	dir   string    // the cleaned package directory
	pkg   string    // the package name read from the directory
	path  string    // the file to create: <dir>/crash_test.go
	bytes []byte    // the template with pkg filled in

	agentsPath  string      // module root's AGENTS.md path; empty when no go.mod was found
	agentsExist bool        // whether agentsPath existed at plan time; false creates it
	agentsOld   []byte      // AGENTS.md bytes read at plan time; nil when absent or no go.mod
	agentsNew   []byte      // AGENTS.md bytes to write; nil when no go.mod was found
	agentsMode  os.FileMode // permission bits for AGENTS.md: 0o644 when absent, else the file's own

	modGet    string // the `go get go.escoza.com/mangosim@v` line printed first; "" when the module already has mangosim
	modVendor string // the vendor command printed after modGet (go mod vendor, go work vendor); "" when no vendor tree is short of initKitPkg
}

// initCmd is `mangosim init crash [-shape kv|log] [-dir <package dir>]`: it
// writes a crash test into <dir>/crash_test.go and prints the next steps.
// Exit 0 on success and on -h, 2 on a refusal (nothing is written), 1 when
// the write fails.
func initCmd(args []string, stdout, stderr io.Writer) int {
	return initCommand(args, stdout, stderr, initRun)
}

// initCommand is initCmd with the write step passed in, so a test can fail
// the write after a good plan without a race: a file that appears between
// initPlan and the write, or a write that errors. The production path is
// initRun.
func initCommand(args []string, stdout, stderr io.Writer, run func(initRequest) error) int {
	// `mangosim init -h` is the help text the golden runs; the subcommand
	// word comes after it only when a command follows.
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		_, rc := initParse(args[:1], stderr)
		return rc
	}
	if len(args) == 0 || args[0] != "crash" {
		fmt.Fprintln(stderr, "mangosim init: usage: mangosim init crash [-shape "+initShapeNames("|")+"] [-dir <package dir>]")
		return 2
	}
	a, rc := initParse(args[1:], stderr)
	if rc != 0 || a.help {
		return rc
	}
	p, err := initPlan(a)
	if err != nil {
		fmt.Fprintln(stderr, "mangosim init:", err)
		return 2
	}
	if err := run(p); err != nil {
		fmt.Fprintln(stderr, "mangosim init:", err)
		return 1
	}
	initReport(stdout, p)
	return 0
}

// initParse reads the flags of `mangosim init crash` into a typed value. It
// writes the flag set's own errors and its -h text to stderr; a non-zero rc
// is the exit code to return.
func initParse(args []string, stderr io.Writer) (initArgs, int) {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var a initArgs
	fs.StringVar(&a.shape, "shape", initShapes[0].name, "crash-test shape to write ("+initShapeNames(", ")+")")
	fs.StringVar(&a.dir, "dir", ".", "package directory to write crash_test.go into")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim init crash [-shape "+initShapeNames("|")+"] [-dir <package dir>]")
		fmt.Fprintln(stderr, "Writes <dir>/crash_test.go for the shape: a seeded workload, a power loss at a seeded disk operation, a reopen, and a check against a model. The store calls are left as marked blanks to fill in. Shapes: "+initShapeNames(", ")+". It also adds or replaces the mangosim:crash section of the module root's AGENTS.md.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.help = true
			return a, 0
		}
		return a, 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "mangosim init: unexpected argument %q\n", fs.Arg(0))
		return a, 2
	}
	// -dir's default is ".", so an empty value is always the user's own
	// -dir "": refuse it here rather than let initPlan clean it to "." and
	// write into the current directory. No file has been touched yet.
	if a.dir == "" {
		fmt.Fprintln(stderr, "mangosim init: -dir is empty (use -dir . for the current directory)")
		return a, 2
	}
	return a, 0
}

// initPlan checks a request and builds what initRun writes. Every refusal
// happens here, before the file is created: an unknown shape, a -dir that is
// not a directory, an existing crash_test.go, and a directory whose non-test
// .go files do not name exactly one package, or a malformed AGENTS.md.
func initPlan(a initArgs) (initRequest, error) {
	shape, ok := initShapeOf(a.shape)
	if !ok {
		return initRequest{}, fmt.Errorf("unknown shape %q (shapes: %s)", a.shape, initShapeNames(", "))
	}
	dir := filepath.Clean(a.dir)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return initRequest{}, fmt.Errorf("%s: not a directory", dir)
	}
	path := dir + "/crash_test.go"
	if _, err := os.Lstat(path); err == nil {
		return initRequest{}, fmt.Errorf("%s: already exists, not overwritten", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return initRequest{}, fmt.Errorf("%s: %w", path, err)
	}
	pkg, err := initPackage(dir)
	if err != nil {
		return initRequest{}, err
	}
	tmpl, err := initData.ReadFile(shape.template)
	if err != nil {
		return initRequest{}, fmt.Errorf("read template %s: %w", shape.template, err)
	}
	if n := strings.Count(string(tmpl), initToken); n != 1 {
		return initRequest{}, fmt.Errorf("template %s: %s appears %d times, want 1", shape.template, initToken, n)
	}
	req := initRequest{
		shape: shape,
		dir:   dir,
		pkg:   pkg,
		path:  path,
		bytes: []byte(strings.Replace(string(tmpl), initToken, pkg, 1)),
	}
	if err := initPlanAgents(&req); err != nil {
		return initRequest{}, err
	}
	return req, nil
}

// initReadAgents reads a regular AGENTS.md via Lstat (refusing symlinks and
// directories). A missing file returns info nil and exist=false.
func initReadAgents(path string) ([]byte, os.FileInfo, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("%s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, false, fmt.Errorf("%s: not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, false, fmt.Errorf("%s: %w", path, err)
	}
	return b, info, true, nil
}

// initPlanAgents populates req's AGENTS.md fields and module step lines
// (modGet, modVendor) from the nearest go.mod at or above req.dir; missing
// go.mod leaves agentsPath empty and both steps empty.
func initPlanAgents(req *initRequest) error {
	abs, err := filepath.Abs(req.dir)
	if err != nil {
		return fmt.Errorf("%s: module root: %w", req.dir, err)
	}
	root := initModuleRoot(abs)
	if root == "" {
		return nil
	}
	initPlanModule(req, root)
	body, err := initData.ReadFile(initAgentsFile)
	if err != nil {
		return fmt.Errorf("read %s: %w", initAgentsFile, err)
	}
	path := filepath.Join(root, "AGENTS.md")
	old, info, exist, err := initReadAgents(path)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if exist {
		mode = info.Mode().Perm()
		if mode&0o200 == 0 {
			return fmt.Errorf("%s: read-only (no owner write bit), not changed", path)
		}
		if n, ok := initLinkCount(info); ok && n > 1 {
			return fmt.Errorf("%s: has %d hard links, not changed (a rename would split the link)", path, n)
		}
	}
	next, err := initAgentsBytes(path, old, exist, body)
	if err != nil {
		return err
	}
	req.agentsPath, req.agentsExist, req.agentsOld, req.agentsNew, req.agentsMode = path, exist, old, next, mode
	return nil
}

// initPlanModule fills req's module step lines from the go.mod at root, the
// module directory dir belongs to. The steps are advice for the user (init
// never runs them and never edits go.mod): `go get go.escoza.com/mangosim@v`
// before the written test builds, when the module's go.mod does not yet
// provide mangosim, and the vendor command after it, when a vendor tree does
// not list the kit package yet. An unreadable go.mod (a module line goModPath
// cannot read, or a line modTokens cannot lex) fills neither: init never
// guesses about a file it cannot parse. A go.mod that cannot be read at all
// fails nothing: the advice is dropped and init writes the test file as
// before. The lines run as typed only when the process's working directory
// is in the module root itself (initModuleRoot of os.Getwd); from anywhere
// else they carry go -C <dir>, so a paste edits the go.mod the written test
// lives in and not the working directory's.
func initPlanModule(req *initRequest, root string) {
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return
	}
	here := ""
	if wd, err := os.Getwd(); err == nil {
		here = initModuleRoot(wd)
	}
	bi, biOK := debug.ReadBuildInfo()
	req.modGet, req.modVendor = initModuleNeeds(string(b), root, req.dir, here, initSelfVersion(host.BuildRev, bi, biOK))
}

// initModuleRoot is the nearest directory at or above from that holds a
// go.mod, "" when there is none. It is the same walk initPlanAgents makes for
// the target's module root, over the working directory for here.
func initModuleRoot(from string) string {
	d, err := filepath.Abs(from)
	if err != nil {
		return ""
	}
	for info, err := os.Stat(filepath.Join(d, "go.mod")); err != nil || info.IsDir(); info, err = os.Stat(filepath.Join(d, "go.mod")) {
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
	return d
}

// initModuleNeeds is what the module at root still needs for the written test
// to build: the `go get` line when its go.mod has no requirement on
// initModulePath, is not initModulePath itself, and has no replace that
// provides it (a replace without a require is the user's own setup, and go
// get there would fetch what the replace pins); and, after the go get, the
// vendor command when a vendor tree is in use and does not list initKitPkg
// yet (initVendorStep). Either may be ""; dir is where a go.work above it
// makes the workspace's vendor tree the one in use. When here, the module
// root of the working directory ("" when the working directory is in no
// module), is not root, the lines carry go -C <dir>: a paste from the working
// directory would otherwise edit the wrong go.mod, or none.
func initModuleNeeds(mod, root, dir, here, version string) (get, vendor string) {
	if p := goModPath(mod); p == "" || p == initModulePath {
		return "", "" // no readable module line, or mangosim's own module
	}
	required, replaced, ok := initModNeedsScan(mod)
	if !ok {
		return "", ""
	}
	plain := here != "" && here == root
	prefix := "go "
	if !plain {
		prefix = "go -C " + shellQuote(root) + " "
	}
	if !required && !replaced {
		get = prefix + "get " + initModulePath + "@" + version
	}
	txt, vdir, vsub := initVendorStep(root, dir)
	if b, err := os.ReadFile(txt); err == nil && !initVendorHasKit(string(b)) {
		if plain {
			vendor = "go " + vsub
		} else {
			vendor = "go -C " + shellQuote(vdir) + " " + vsub
		}
	}
	return get, vendor
}

// initModNeedsScan reads mod's require and replace statements once: whether a
// require names initModulePath and whether a replace names it. ok is false
// when a line modTokens cannot lex, in a block or out of one (modBlock), ends
// the scan: the file is not one init parses advice from. A block's body is
// its tokens in order, and either statement names the module by its bare path.
func initModNeedsScan(mod string) (required, replaced, ok bool) {
	ok = true
	lines := strings.Split(mod, "\n")
	for i := 0; i < len(lines); i++ {
		toks, lok := modTokens(lines[i])
		switch {
		case !lok:
			return required, replaced, false
		case len(toks) == 0:
		case toks[0] == "require" && len(toks) == 2 && toks[1] == "(":
			body, end := modBlock(lines, i+1)
			if end < 0 {
				return required, replaced, false
			}
			required = required || slices.Contains(body, initModulePath)
			i = end
		case toks[0] == "require" && len(toks) >= 3:
			required = required || toks[1] == initModulePath
		case toks[0] == "replace" && len(toks) == 2 && toks[1] == "(":
			body, end := modBlock(lines, i+1)
			if end < 0 {
				return required, replaced, false
			}
			replaced = replaced || slices.Contains(body, initModulePath)
			i = end
		case toks[0] == "replace" && len(toks) >= 4: // the path, then its version if it names one
			replaced = replaced || toks[1] == initModulePath
		}
	}
	return required, replaced, true
}

// initVendorStep is the modules.txt of the vendor tree in use around dir, the
// directory its fill command runs in, and the command's words after go: the
// go.work directory's file, that directory and `work vendor` when a go.work
// sits at or above dir (workspace mode vendors the workspace, and `go mod
// vendor` does not apply), else the module root's file, the module root and
// `mod vendor`. A file that does not exist is no vendor tree: the caller's
// read fails and fills nothing. The directory is what go -C names when the
// working directory is outside the module (initModuleNeeds); the words come
// without the leading go so either form is one string: `go mod vendor`, or
// `go -C <dir> mod vendor`.
func initVendorStep(root, dir string) (modulesTxt, cmdDir, vendorSub string) {
	wsDir, ws := initGoWork(dir)
	if ws {
		return filepath.Join(wsDir, "vendor", "modules.txt"), wsDir, "work vendor"
	}
	return filepath.Join(root, "vendor", "modules.txt"), root, "mod vendor"
}

// initGoWork is the directory of the nearest go.work at or above dir, and
// whether there is one.
func initGoWork(dir string) (found string, ok bool) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for ; ; d = filepath.Dir(d) {
		if info, err := os.Stat(filepath.Join(d, "go.work")); err == nil && !info.IsDir() {
			return d, true
		}
		if parent := filepath.Dir(d); parent == d {
			return "", false
		}
	}
}

// initVendorHasKit reports whether a vendor/modules.txt lists initKitPkg: a
// line that is exactly the package path (package lines are bare paths;
// module lines start with #).
func initVendorHasKit(modulesTxt string) bool {
	for _, l := range strings.Split(modulesTxt, "\n") {
		if strings.TrimSuffix(l, "\r") == initKitPkg {
			return true
		}
	}
	return false
}

// initSelfVersion is the version the printed go get pins: this binary's own
// release version when it has one, "latest" when it does not. A release
// binary is built with -ldflags "-X go.escoza.com/mangosim/host.BuildRev=
// <version>" (scripts/release_build.sh), so its version is in buildRev, which
// the caller passes as versionLine passes host.BuildRev; a plain go build in
// a checkout stamps a pseudo-version on the module (sometimes "+dirty"),
// which go get cannot fetch. So: the first of buildRev and debug.BuildInfo's
// main module version (bi and ok are ReadBuildInfo's results, parameters the
// way versionLine's are) that initReleaseVersion reads as a plain release
// version, "latest" when neither is one.
func initSelfVersion(buildRev string, bi *debug.BuildInfo, ok bool) string {
	if v := initReleaseVersion(buildRev); v != "" {
		return v
	}
	if ok {
		if v := initReleaseVersion(bi.Main.Version); v != "" {
			return v
		}
	}
	return "latest"
}

// initReleaseVersion is v as a plain release version v<digits>.<digits>.
// <digits>: the leading v optional on input, always printed; any other shape
// — a pseudo-version, a pre-release, a +dirty or +metadata suffix, a bare
// revision — is "".
func initReleaseVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	rest := v
	for n := 0; n < 2; n++ {
		i := strings.IndexByte(rest, '.')
		if i <= 0 || strings.Trim(rest[:i], "0123456789") != "" {
			return ""
		}
		rest = rest[i+1:]
	}
	if rest == "" || strings.Trim(rest, "0123456789") != "" {
		return ""
	}
	return "v" + v
}

// initAgentsBytes replaces the marked mangosim:crash section in old or appends
// one, keeping surrounding bytes unchanged. Marker errors name path and line.
func initAgentsBytes(path string, old []byte, exist bool, body []byte) ([]byte, error) {
	nl := "\n"
	if i := bytes.IndexByte(old, '\n'); i > 0 && old[i-1] == '\r' {
		nl = "\r\n"
	}
	text := strings.TrimSuffix(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n") + "\n"
	section := []byte(strings.ReplaceAll(initAgentsBegin+"\n"+text+initAgentsEnd+"\n", "\n", nl))
	if !exist || len(old) == 0 {
		return section, nil
	}
	var beginLine, endLine, beginStart, endEnd int
	var fenceChar byte
	fenceLen, fenceLine, fenceIndent := 0, 0, 0
	for pos, lineNo := 0, 1; pos < len(old); lineNo++ {
		next := len(old)
		if i := bytes.IndexByte(old[pos:], '\n'); i >= 0 {
			next = pos + i + 1
		}
		line := old[pos:next]
		content := strings.TrimSuffix(string(line), "\n")
		if len(content) < len(line) {
			content = strings.TrimSuffix(content, "\r")
		}
		indent, closerIndent := initFenceIndent(content, fenceIndent)
		consumed := false
		if fenceChar != 0 {
			consumed = true
			if closerIndent && initFenceCloses(content[indent:], fenceChar, fenceLen) {
				fenceChar, fenceLen = 0, 0
			}
		} else if ch, n := initFenceOpens(content[indent:]); n >= 3 {
			fenceChar, fenceLen, fenceLine, fenceIndent = ch, n, lineNo, indent
			consumed = true
		}
		if !consumed {
			switch content {
			case initAgentsBegin:
				if beginLine != 0 {
					return nil, fmt.Errorf("%s:%d: duplicate %s marker (first at line %d)", path, lineNo, initAgentsBegin, beginLine)
				}
				beginLine, beginStart = lineNo, pos
			case initAgentsEnd:
				if endLine != 0 {
					return nil, fmt.Errorf("%s:%d: duplicate %s marker (first at line %d)", path, lineNo, initAgentsEnd, endLine)
				}
				endLine, endEnd = lineNo, next
			}
		}
		pos = next
	}
	if fenceChar != 0 {
		return nil, fmt.Errorf("%s:%d: unclosed code fence, not changed", path, fenceLine)
	}
	switch {
	case beginLine != 0 && endLine == 0:
		return nil, fmt.Errorf("%s:%d: %s without matching %s", path, beginLine, initAgentsBegin, initAgentsEnd)
	case beginLine == 0 && endLine != 0:
		if bytes.HasPrefix(old, []byte{0xEF, 0xBB, 0xBF}) {
			return nil, fmt.Errorf("%s:%d: %s without matching %s (the file starts with a byte-order mark, so line 1 is text, not a marker)", path, endLine, initAgentsEnd, initAgentsBegin)
		}
		return nil, fmt.Errorf("%s:%d: %s without matching %s", path, endLine, initAgentsEnd, initAgentsBegin)
	case beginLine != 0 && endLine < beginLine:
		return nil, fmt.Errorf("%s:%d: %s before %s (line %d)", path, endLine, initAgentsEnd, initAgentsBegin, beginLine)
	case beginLine != 0:
		return append(append(append([]byte(nil), old[:beginStart]...), section...), old[endEnd:]...), nil
	}
	out := append([]byte(nil), old...)
	if old[len(old)-1] != '\n' {
		out = append(out, nl...)
	}
	return append(append(out, nl...), section...), nil
}

// initFenceIndent returns the number of leading spaces on s and whether s may
// close a fence opened with base leading spaces: at most base+3 leading spaces
// and no tab. A tab or a fourth space past the opener indents to a code block,
// so such a line is fence content rather than a closing fence (CommonMark).
func initFenceIndent(s string, base int) (int, bool) {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	if n > base+3 || (n < len(s) && s[n] == '\t') {
		return n, false
	}
	return n, true
}

// initFenceOpens reports the fence character and run length when s, a line
// with its leading spaces removed, opens a fenced code block: three or more
// backticks or tildes. A leading tab is not stripped, so a tab-indented line
// does not open a fence.
func initFenceOpens(s string) (byte, int) {
	if s == "" || (s[0] != '`' && s[0] != '~') {
		return 0, 0
	}
	n := 0
	for n < len(s) && s[n] == s[0] {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	return s[0], n
}

// initFenceCloses reports whether s, a line after its leading spaces, closes a
// block opened by ch repeated at least n times: the same character, at least
// as many, and nothing else but trailing spaces or tabs.
func initFenceCloses(s string, ch byte, n int) bool {
	s = strings.TrimRight(s, " \t")
	if len(s) < n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != ch {
			return false
		}
	}
	return true
}

// initPackage reads the package name of dir from the non-test files the go
// command would build here, taken in name order: every such file must name
// the same package. A file the build context excludes — a _test.go, a
// //go:build ignore generator, a name starting with _ or ., another GOOS —
// does not vote, since the go test the user runs next will not compile it.
func initPackage(dir string) (string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("%s: package name: %w", dir, err)
	}
	pkg, first := "", ""
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(dir, name)
		if err != nil {
			return "", fmt.Errorf("%s: package name: %s: %w", dir, name, err)
		}
		if !match {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.PackageClauseOnly)
		if err != nil {
			return "", fmt.Errorf("%s: package name: %s: %w", dir, name, err)
		}
		if first == "" {
			first, pkg = name, f.Name.Name
			continue
		}
		if f.Name.Name != pkg {
			return "", fmt.Errorf("%s: package name: %s is %s, %s is %s", dir, first, pkg, name, f.Name.Name)
		}
	}
	if pkg == "" {
		return "", fmt.Errorf("%s: no Go package (no non-test .go file): run it in your store's package, or start one with a file that holds only `package <name>`", dir)
	}
	return pkg, nil
}

// initRun creates p.path with O_EXCL and writes p.bytes; an error after the
// create removes the file it created (and any temp file for AGENTS.md).
func initRun(p initRequest) error {
	f, err := os.OpenFile(p.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("%s: %w", p.path, err)
	}
	if _, err := f.Write(p.bytes); err != nil {
		f.Close()
		os.Remove(p.path)
		return fmt.Errorf("%s: write: %w", p.path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(p.path)
		return fmt.Errorf("%s: close: %w", p.path, err)
	}
	if p.agentsPath != "" {
		if err := initWriteAgents(p); err != nil {
			os.Remove(p.path)
			return err
		}
	}
	return nil
}

// initWriteAgents confirms p.agentsPath matches initPlan, then atomically
// writes p.agentsNew with p.agentsMode via a temp file in the same directory,
// synced before the rename and with the directory synced after it. Every path
// after CreateTemp removes the temp name.
func initWriteAgents(p initRequest) error {
	cur, _, exist, err := initReadAgents(p.agentsPath)
	if err != nil {
		return fmt.Errorf("%s: changed since plan: %w", p.agentsPath, err)
	}
	if exist != p.agentsExist || !bytes.Equal(cur, p.agentsOld) {
		return fmt.Errorf("%s: changed since plan", p.agentsPath)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p.agentsPath), ".AGENTS.md.*")
	if err != nil {
		return fmt.Errorf("%s: temp file: %w", p.agentsPath, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	defer tmp.Close()
	if _, err := tmp.Write(p.agentsNew); err != nil {
		return fmt.Errorf("%s: write: %w", p.agentsPath, err)
	}
	if err := tmp.Chmod(p.agentsMode); err != nil {
		return fmt.Errorf("%s: chmod: %w", p.agentsPath, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("%s: sync: %w", p.agentsPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%s: close: %w", p.agentsPath, err)
	}
	if err := os.Rename(tmpName, p.agentsPath); err != nil {
		return fmt.Errorf("%s: rename: %w", p.agentsPath, err)
	}
	dir, err := os.Open(filepath.Dir(p.agentsPath))
	if err != nil {
		return fmt.Errorf("%s: open directory: %w", p.agentsPath, err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("%s: sync directory: %w", p.agentsPath, err)
	}
	return nil
}

// initReport prints the next steps after the write: where the file is and
// the two commands that run it.
func initReport(w io.Writer, p initRequest) {
	pkg := initPackagePath(p.dir)
	fmt.Fprintf(w, "wrote %s\n", p.path)
	if p.agentsPath == "" {
		fmt.Fprintf(w, "no go.mod at or above %s: AGENTS.md not changed\n", p.dir)
	} else if p.agentsExist {
		fmt.Fprintf(w, "updated %s (section mangosim:crash)\n", p.agentsPath)
	} else {
		fmt.Fprintf(w, "wrote %s (section mangosim:crash)\n", p.agentsPath)
	}
	fmt.Fprintf(w, "next: fill in %s in that file, then run\n", p.shape.blank)
	for _, step := range []string{p.modGet, p.modVendor} {
		if step != "" {
			fmt.Fprintf(w, "  %s\n", step)
		}
	}
	fmt.Fprintf(w, "  go test -race -count=1 -run '^%s$' %s\n", p.shape.testFunc, pkg)
	fmt.Fprintln(w, `  eval "$(mangosim env)"`)
	fmt.Fprintf(w, "  MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec \"mangosim exec\" -run '^%s$' %s\n", p.shape.testFunc, pkg)
}

// initPackagePath is the package argument of the next-step go test commands:
// "." for the current directory, "./<dir>" for a relative one, and the path
// itself for an absolute one.
func initPackagePath(dir string) string {
	switch {
	case dir == ".":
		return "."
	case filepath.IsAbs(dir):
		return dir
	default:
		return "./" + dir
	}
}

// initShapeOf returns the row of initShapes named name, if there is one.
func initShapeOf(name string) (initShape, bool) {
	for _, s := range initShapes {
		if s.name == name {
			return s, true
		}
	}
	return initShape{}, false
}

// initShapeNames lists the names of initShapes separated by sep, for the usage
// line ("|") and for the help prose and unknown-shape refusal (", ").
func initShapeNames(sep string) string {
	names := make([]string, len(initShapes))
	for i, s := range initShapes {
		names[i] = s.name
	}
	return strings.Join(names, sep)
}
