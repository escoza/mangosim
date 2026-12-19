package main

// mangosim report (run report rule RR1): one failing mangosim exec trace
// in, one report bundle out (bundle.go). Parse and validate first, with no
// side effect (R22); then write the bundle into a temporary sibling of -o,
// replay it from its own files (the check, default reproduceBundle) and keep
// it under -o only when that replay reproduced a failing class (R18).

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// reportDeps is what report reaches outside the process through (R8): git,
// the tool's own build facts and the bundle check. Tests inject each.
type reportDeps struct {
	// git runs git with args (every call starts with "-C", the package
	// directory) and returns its combined output.
	git func(args ...string) (string, error)
	// tool is the running tool's module version, OS and architecture
	// (ModuleVersion, OS, Arch; report fills the rest from the header).
	tool func() viewer.ReportTool
	// check replays the bundle in dir and returns mangosim replay's exit code
	// and the run's outcome (default reproduceBundle).
	check func(dir string, stdout, stderr io.Writer) (int, outcome)
}

// reportCmd implements `mangosim report [-o DIR] [-repo URL] [-commit SHA]
// [-analysis FILE] trace.txt` and, with -by-class, `mangosim report
// -by-class REPORT`: the run's failures by class and reason, written to
// stdout, nothing else written. It returns the process exit code: 0 wrote a
// bundle (or, for -by-class, read and printed the report), 2 refused
// (nothing written), 3 when the run passes now (the failure did not
// reproduce; nothing written), else the bundle check's code (nothing
// written). Only 0 means a bundle exists.
func reportCmd(args []string, stdout, stderr io.Writer) int {
	return reportRun(args, reportDeps{git: reportGit, tool: reportTool, check: reproduceBundle}, stdout, stderr)
}

// reportGit is the default reportDeps.git.
func reportGit(args ...string) (string, error) {
	return execIn(context.Background(), "", nil, "git", args...)
}

// reportTool is the default reportDeps.tool: the module version Go stamped
// on this binary ("(devel)" for a checkout build before Go 1.24 and for a
// -buildvcs=false release build, "" when there is no build info) and the
// platform. install_version comes from the recorded host, not from this
// (reportParse).
func reportTool() viewer.ReportTool { return reportToolOf(debug.ReadBuildInfo()) }

// reportToolOf is the module version Go stamped on a binary, the Go version
// it was built with and its platform, as the build info debug.ReadBuildInfo
// returned for it says (ok false: it has none). reportTool is this binary's;
// `mangosim version` (versionLine) prints all three.
func reportToolOf(bi *debug.BuildInfo, ok bool) viewer.ReportTool {
	t := viewer.ReportTool{OS: runtime.GOOS, Arch: runtime.GOARCH}
	if ok {
		t.ModuleVersion, t.Go = bi.Main.Version, bi.GoVersion
	}
	return t
}

// reportKind is one row of reportKinds: a trace target form and whether
// report takes it.
type reportKind struct {
	prefix string // the target's prefix, as replayFileRelax dispatches on it (TestReportKinds)
	refuse string // "" = supported; else the refusal
}

// reportKinds is every trace target form; a target that matches no row (a
// registry target, or none) is refused naming it (A2, A3).
var reportKinds = []reportKind{
	{prefix: "exec:"},
	{prefix: "sim:", refuse: "report supports mangosim exec traces; this is a sim.Run trace (replay it with the go test command in its header)"},
}

// reportKindErr is nil when report takes a trace of target, else the refusal.
func reportKindErr(target string) error {
	for _, k := range reportKinds {
		if strings.HasPrefix(target, k.prefix) {
			if k.refuse != "" {
				return errors.New(k.refuse)
			}
			return nil
		}
	}
	return fmt.Errorf("report supports mangosim exec traces; target %q is not one", target)
}

// commitRE is a full git commit id.
var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// stripUserinfo is url without the user name and password of a
// scheme://user:pass@host form. An scp-like git address (user@host:path)
// names a user and never a password, and stays as it is.
func stripUserinfo(url string) string {
	i := strings.Index(url, "://")
	if i < 0 {
		return url
	}
	rest := url[i+3:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	if at := strings.LastIndex(rest[:end], "@"); at >= 0 {
		return url[:i+3] + rest[at+1:]
	}
	return url
}

// gitFacts is the repo URL, commit and dirty flag of the package directory
// dir. repo and commit, when non-empty, override git's; git is asked only for
// what is not given. The dirty flag is git status's answer for dir, false when
// dir is not a git checkout (then -repo and -commit are both required).
func gitFacts(git func(args ...string) (string, error), dir, repo, commit string) (string, string, bool, error) {
	var notGit error
	if commit == "" {
		out, err := git("-C", dir, "rev-parse", "HEAD")
		if err != nil {
			notGit = fmt.Errorf("%s is not a git checkout (git rev-parse HEAD: %v: %s); give -repo and -commit", dir, err, strings.TrimSpace(out))
		} else {
			commit = strings.TrimSpace(out)
		}
	}
	if repo == "" && notGit == nil {
		out, err := git("-C", dir, "remote", "get-url", "origin")
		if err != nil {
			notGit = fmt.Errorf("%s has no git remote origin (%v: %s); give -repo", dir, err, strings.TrimSpace(out))
		} else {
			repo = strings.TrimSpace(out)
		}
	}
	if notGit != nil {
		return "", "", false, notGit
	}
	if !commitRE.MatchString(commit) {
		return "", "", false, fmt.Errorf("commit %q is not a 40-hex git commit id", commit)
	}
	repo = stripUserinfo(repo)
	if repo == "" {
		return "", "", false, errors.New("the repo URL is empty; give -repo")
	}
	dirty := false
	if out, err := git("-C", dir, "status", "--porcelain", "--", "."); err == nil {
		dirty = strings.TrimSpace(out) != ""
	}
	return repo, commit, dirty, nil
}

// outputCap is the most guest output the document holds whole; longer output
// is cut to its first and last lines, outputEdgeLines each and at most
// outputCap/2 bytes each.
const (
	outputCap       = 1 << 20
	outputEdgeLines = 2000
)

// cutOutput is the document's output for the run's output lines.
func cutOutput(lines []string) viewer.ReportText {
	n := 0
	for _, l := range lines {
		n += len(l) + 1
	}
	if n <= outputCap {
		return viewer.ReportText{Head: strings.Join(lines, "\n")}
	}
	h, hb := 0, 0
	for h < len(lines) && h < outputEdgeLines && hb+len(lines[h])+1 <= outputCap/2 {
		hb += len(lines[h]) + 1
		h++
	}
	t, tb := 0, 0
	for t < len(lines)-h && t < outputEdgeLines && tb+len(lines[len(lines)-1-t])+1 <= outputCap/2 {
		tb += len(lines[len(lines)-1-t]) + 1
		t++
	}
	return viewer.ReportText{
		Head:         strings.Join(lines[:h], "\n"),
		Tail:         strings.Join(lines[len(lines)-t:], "\n"),
		OmittedLines: int64(len(lines) - h - t),
	}
}

// reportPlan is what report's parse and validate step decided: everything
// the write needs, read before anything is written.
type reportPlan struct {
	tracePath string        // the recorded trace
	out       string        // the bundle directory to create
	h         host.Header   // the recorded header
	body      []byte        // the recorded body
	wasm      []byte        // the test binary, read from the recorded path
	zone      []byte        // the time zone database the run mounted; nil if none
	doc       viewer.Report // the document without class, reason, output, files and trace
}

// reportArgs is what reportFlags parsed: the flag values of the command's
// two modes and the one positional argument each takes.
type reportArgs struct {
	out      string          // -o: the bundle directory to create; "" = report beside the trace
	repo     string          // -repo: the project's repository URL; "" = git remote get-url origin
	commit   string          // -commit: the project's 40-hex commit; "" = git rev-parse HEAD
	analysis string          // -analysis: the analysis file's path; "" = no analysis
	byClass  bool            // -by-class: print the exec report's failures by class and reason; false = write a bundle
	noBuild  bool            // -no-build: refuse a trace whose recorded test binary is gone, as before the rebuild
	rest     []string        // the one positional argument: the trace (bundle), or the report JSON or exec out directory (-by-class)
	given    map[string]bool // the flags named on the command line, by name (fs.Visit); a name absent = not given
}

// reportBundleFlags are the flags of the bundle mode alone; -by-class takes
// none of them (reportByClass writes nothing).
var reportBundleFlags = []string{"o", "repo", "commit", "analysis", "no-build"}

// reportFlags defines report's flags on a new flag set and parses args with
// report's loop, which takes flags after the argument too. The command's two
// modes (the bundle, and -by-class's summary) share the one set, so -h shows
// them together and neither mode takes the other's words: -by-class with a
// bundle flag is refused here, before anything is read (R22).
func reportFlags(args []string, stderr io.Writer) (*reportArgs, error) {
	a := &reportArgs{given: map[string]bool{}}
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&a.out, "o", "", "bundle directory to create (default: report beside the trace); must not exist or be empty")
	fs.StringVar(&a.repo, "repo", "", "repository URL of the project (default: git remote get-url origin in the package directory)")
	fs.StringVar(&a.commit, "commit", "", "40-hex commit of the project (default: git rev-parse HEAD in the package directory)")
	fs.StringVar(&a.analysis, "analysis", "", fmt.Sprintf("file holding an AI-drafted analysis, shown as plain text in the report (at most %d KiB)", viewer.MaxAnalysisBytes>>10))
	fs.BoolVar(&a.byClass, "by-class", false, "print the recorded exec run's failures by class and reason, one block per class, largest first, and write nothing: the argument is report.json, or the exec out directory holding it")
	fs.BoolVar(&a.noBuild, "no-build", false, "experimental: do not rebuild the test binary when the recorded one is gone (refuse as before the rebuild existed)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim report [-o DIR] [-repo URL] [-commit SHA] [-analysis FILE] TRACE")
		fmt.Fprintln(stderr, "       mangosim report -by-class REPORT")
		fmt.Fprintln(stderr, "experimental: replays the failing mangosim exec run recorded in TRACE and, when the")
		fmt.Fprintln(stderr, "failure reproduces, writes a report bundle: the run's document, its trace with")
		fmt.Fprintln(stderr, "host paths blanked and its test binary. The test binary must be built with")
		fmt.Fprintln(stderr, "-trimpath (eval \"$(mangosim env)\"). Exit 0 wrote it, 2 refused, 3 passes now,")
		fmt.Fprintln(stderr, "else replay's code; only exit 0 writes a bundle.")
		fmt.Fprintln(stderr, "-by-class reads the exec run's report instead (report.json, or the exec out")
		fmt.Fprintln(stderr, "directory holding it) and prints its failures by class and reason. It writes")
		fmt.Fprintln(stderr, "nothing and exits 0 when the report was read, 2 otherwise.")
		fs.PrintDefaults()
	}
	var rest []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	fs.Visit(func(f *flag.Flag) { a.given[f.Name] = true })
	if a.byClass {
		for _, f := range reportBundleFlags {
			if a.given[f] {
				fs.Usage()
				return nil, fmt.Errorf("-by-class prints a summary and writes nothing; drop -%s", f)
			}
		}
	}
	if len(rest) != 1 {
		fs.Usage()
		if a.byClass {
			return nil, errors.New("want one report.json or exec out directory")
		}
		return nil, errors.New("want one trace")
	}
	a.rest = rest
	return a, nil
}

// reportParse validates the parsed arguments and the trace (R22): any error
// here is exit 2 with nothing written. The rebuild of a trace whose recorded
// test binary is gone (execBuildWasm, unless -no-build) prints its one
// matched line on stderr.
func reportParse(a *reportArgs, deps reportDeps, stderr io.Writer) (*reportPlan, error) {
	p := &reportPlan{tracePath: a.rest[0], out: a.out}
	raw, err := os.ReadFile(p.tracePath)
	if err != nil {
		return nil, err
	}
	if p.h, p.body, err = parseTraceChecked(raw, host.TraceForRerun); err != nil { // report replays the run
		return nil, fmt.Errorf("%s: %w", p.tracePath, err)
	}
	if err := reportKindErr(p.h.Target); err != nil {
		return nil, fmt.Errorf("%s: %w", p.tracePath, err)
	}
	if p.h.Exec["guest_dir"] == "" {
		return nil, fmt.Errorf("%s was built without -trimpath, so it replays only on this machine; build under eval \"$(mangosim env)\" and record again", p.tracePath)
	}
	if p.out == "" {
		p.out = filepath.Join(filepath.Dir(p.tracePath), "report")
	}
	// Clean drops a trailing slash, so the temporary sibling is made beside
	// -o and renamed onto it; a name with no last element is refused here,
	// before the replay, not by the rename after it.
	p.out = filepath.Clean(p.out)
	if b := filepath.Base(p.out); b == "." || b == ".." || b == string(filepath.Separator) {
		return nil, fmt.Errorf("-o %s names no new directory; give a path that ends in the bundle's name", p.out)
	}
	if ents, err := os.ReadDir(p.out); err == nil && len(ents) > 0 {
		return nil, fmt.Errorf("%s exists and is not empty; give an -o that does not exist", p.out)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if fi, err := os.Stat(filepath.Dir(p.out)); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the directory to hold %s does not exist", p.out)
	}
	// An -analysis given with no file (an unset shell variable, say) is
	// refused, not read as no analysis: the flag fails closed.
	var analysisText string
	switch {
	case a.given["analysis"] && a.analysis == "":
		return nil, errors.New("-analysis names no file; leave the flag out for a report with no analysis")
	case a.given["analysis"]:
		if analysisText, err = readAnalysis(a.analysis); err != nil {
			return nil, fmt.Errorf("-analysis %s: %w", a.analysis, err)
		}
	}
	dir, zoneSrc, _, err := resolveExecMount(p.tracePath, p.h, os.Getenv)
	if err != nil {
		return nil, err
	}
	// The bundle is written into a temporary sibling of -o first, so -o's
	// parent is what must stay out of the run's snapshot (execOutDir's rule
	// for MANGOSIM_OUT): a bundle there would change the mount, so its own
	// replay would be refused and every later recording would mount it. The
	// refusal names the default (-o, beside the trace), which is always
	// acceptable here: a path the snapshot holds has every ancestor held, so
	// a directory holding the trace would hold the trace, and
	// resolveExecMount refuses a trace whose package directory holds it. A
	// mount=module trace was recorded with the whole module root mounted, so
	// the snapshot the check guards is the module root's.
	scope, perr := parseMountScope(p.h.Exec["mount"])
	if perr != nil {
		return nil, fmt.Errorf("refusing to report %s: %v", p.tracePath, perr)
	}
	hold, kind := dir, "the package directory"
	module := scope == execMountModule
	if module {
		if root, _, ok := moduleAt(dir); ok {
			hold, kind = root, "the module root"
		}
	}
	if snapshotHolds(hold, filepath.Dir(p.out), module) {
		return nil, fmt.Errorf("-o %s is inside %s %s, which mangosim exec copies onto the simulated disk: the bundle's files would change the mount and its replay would be refused; give a directory outside it, or under a mangosim-out directory; -o %s, the default, would do", p.out, kind, hold, filepath.Join(filepath.Dir(p.tracePath), "report"))
	}
	// The recorded test binary, or a rebuild that takes its place: report
	// publishes the binary, so the bytes must hash to the trace's
	// guest_sha256, exactly as a replay's do (execAcceptWasm;
	// execBuildWasm, the same rebuild resolveExecWasm takes). A trace that
	// records no binary path (a report bundle's own trace.txt, hostPathKeys
	// blanked) is refused as before, never rebuilt: the bundle already is the
	// published form of that run.
	model, err := execReplayModel(p.h)
	if err != nil {
		return nil, err
	}
	wasmPath := p.h.Exec["wasm"]
	p.wasm, err = os.ReadFile(wasmPath)
	if err != nil && !a.noBuild && wasmPath != "" {
		for _, dir := range execRebuildDirs(p.tracePath, p.h, "") {
			fmt.Fprint(stderr, execRebuildStart(dir))
			data, berr := execBuildWasm(dir, p.h)
			if berr != nil {
				err = fmt.Errorf("%w (the rebuild in %s did not take its place: %v)", err, dir, berr)
				continue
			}
			if _, got := execAcceptWasm(data, p.h, model); got != p.h.GuestSHA256 {
				err = fmt.Errorf("%w (the rebuilt binary from %s has sha256 %s, not the trace's)", err, dir, got)
				continue
			}
			p.wasm = data
			fmt.Fprint(stderr, execRebuildNote(dir))
			err = nil
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the recorded test binary: %w", err)
	}
	if bundleHas(roleZone, p.h) {
		if p.zone, err = os.ReadFile(zoneSrc); err != nil {
			return nil, fmt.Errorf("the recorded time zone database: %w", err)
		}
	}
	gitRepo, gitCommit, dirty, err := gitFacts(deps.git, dir, a.repo, a.commit)
	if err != nil {
		return nil, err
	}
	p.doc = docFromHeader(scrubHeader(p.h))
	p.doc.Format, p.doc.Kind = viewer.ReportFormat, "exec"
	p.doc.Repo, p.doc.Commit, p.doc.Dirty = gitRepo, gitCommit, dirty
	t := deps.tool()
	p.doc.Tool.ModuleVersion, p.doc.Tool.OS, p.doc.Tool.Arch = t.ModuleVersion, t.OS, t.Arch
	// The install line names the recorded host when it is a release: `go
	// install ...@<host>` then builds a binary whose host is that release
	// (host.HostVersion), the one build the replay takes. A build that names
	// itself by a revision or a digest gets the build line, even when its
	// module version is a release (viewer.ReportTool.InstallVersion).
	p.doc.Tool.InstallVersion = viewer.InstallVersion(p.doc.Tool.Host)
	p.doc.Analysis = analysisText
	return p, nil
}

// readAnalysis reads the -analysis file, the one place the analysis comes
// from (RR3): the tool has no model call and no environment variable for it.
// The text is checked with viewer.CheckAnalysis, the document reader's rule,
// and kept as the file holds it. At most viewer.MaxAnalysisBytes+1 bytes are
// read, so a file with no end (/dev/zero, a pipe that keeps writing) is
// refused once it passes the limit instead of read whole.
func readAnalysis(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("the analysis file: %w", err)
	}
	defer f.Close()
	size := int64(-1)
	if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
		size = fi.Size()
	}
	return readAnalysisFrom(f, size)
}

// readAnalysisFrom is readAnalysis on an open file r whose size is size
// (-1 = unknown: not a regular file). An analysis over the limit is refused
// with that size when it is known to be over, else without one.
func readAnalysisFrom(r io.Reader, size int64) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, viewer.MaxAnalysisBytes+1))
	if err != nil {
		return "", fmt.Errorf("the analysis file: %w", err)
	}
	if len(b) > viewer.MaxAnalysisBytes {
		if size > viewer.MaxAnalysisBytes {
			return "", fmt.Errorf("the analysis is %d bytes, over the %d-byte limit", size, viewer.MaxAnalysisBytes)
		}
		return "", fmt.Errorf("the analysis is over the %d-byte limit", viewer.MaxAnalysisBytes)
	}
	if err := viewer.CheckAnalysis(string(b)); err != nil {
		return "", fmt.Errorf("the analysis %w", err)
	}
	return string(b), nil
}

// reportRun is reportCmd with its dependencies given.
func reportRun(args []string, deps reportDeps, stdout, stderr io.Writer) int {
	a, err := reportFlags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	if a.byClass {
		return reportByClass(a, stdout, stderr)
	}
	p, err := reportParse(a, deps, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	tmp, err := os.MkdirTemp(filepath.Dir(p.out), "."+filepath.Base(p.out)+".tmp-*")
	if err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(tmp)
		}
	}()
	rc, err := reportWrite(p, tmp, deps, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	if rc != 1 {
		return rc
	}
	// os.Rename refuses an existing directory even when it is empty, so an
	// -o that parse found empty is removed first; os.Remove removes only
	// an empty directory, never one that gained files since.
	if fi, err := os.Lstat(p.out); err == nil && fi.IsDir() {
		if err := os.Remove(p.out); err != nil {
			fmt.Fprintf(stderr, "mangosim report: %v\n", err)
			return 2
		}
	}
	if err := os.Rename(tmp, p.out); err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	keep = true
	reportWrote(p, stdout)
	return 0
}

// reportWrite writes the bundle into tmp, checks it, and on a reproduced
// failure completes the document from the check's outcome. It returns 1 (a
// reproduced failure) when tmp holds the finished bundle; any other code
// means tmp must be removed: 3 for a check that passes now (exit 0 is kept
// for "wrote a bundle"), else the check's own code.
func reportWrite(p *reportPlan, tmp string, deps reportDeps, stdout, stderr io.Writer) (int, error) {
	trace := scrubHeader(p.h).Marshal(p.body)
	data := map[bundleRole][]byte{roleTrace: trace, roleWasm: p.wasm}
	if p.zone != nil {
		data[roleZone] = p.zone
	}
	doc := p.doc
	doc.Files = []viewer.ReportFile{}
	for _, f := range bundleFiles {
		if b, ok := data[f.role]; ok {
			doc.Files = append(doc.Files, fileRow(f.name, b))
		}
	}
	doc.Trace = viewer.Cut(trace)
	if err := writeBundle(tmp, &doc, data); err != nil {
		return 0, err
	}
	rc, oc := deps.check(tmp, stdout, stderr)
	if rc != 1 {
		if rc == 0 {
			fmt.Fprintf(stderr, "mangosim report: %s seed %d passes now; no report written\n", p.h.Target, p.h.Seed)
			return 3, nil
		}
		return rc, nil
	}
	if r, _ := replayExecExit(oc.Class); r != 1 {
		return 0, fmt.Errorf("the bundle check exited 1 with class %q, not a failing class", oc.Class)
	}
	doc.Class, doc.Reason, doc.Output = oc.Class, oc.Reason, cutOutput(oc.Out.plain())
	if err := writeBundle(tmp, &doc, map[bundleRole][]byte{}); err != nil {
		return 0, err
	}
	if _, err := loadBundle(tmp, host.TraceForRerun); err != nil { // the bundle report just wrote, whose replay is its check
		return 0, err
	}
	return 1, nil
}

// reportWarnBytes is the bundle size above which report warns.
const reportWarnBytes = 50 << 20

// reportWrote prints the "wrote" line and what the bundle publishes.
func reportWrote(p *reportPlan, stdout io.Writer) {
	var names []string
	var size int64
	for _, f := range bundleFiles {
		if fi, err := os.Stat(filepath.Join(p.out, f.name)); err == nil {
			names = append(names, f.name)
			size += fi.Size()
		}
	}
	fmt.Fprintf(stdout, "wrote %s (%s), %d bytes\n", p.out, strings.Join(names, ", "), size)
	var keys, env []string
	for _, kv := range p.doc.Exec {
		keys = append(keys, kv.Key)
	}
	for _, kv := range p.doc.Env {
		env = append(env, kv.Key)
	}
	pub := fmt.Sprintf("it publishes the test binary, the trace, the exec keys %s and the guest environment variables %s", strings.Join(keys, " "), strings.Join(env, " "))
	if p.doc.Dirty {
		pub += ", from a package directory with uncommitted changes"
	}
	fmt.Fprintln(stdout, pub)
	if size > reportWarnBytes {
		fmt.Fprintf(stdout, "warning: the bundle is %d bytes, over %d\n", size, reportWarnBytes)
	}
}
