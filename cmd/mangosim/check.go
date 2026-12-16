package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/diag"
	"go.escoza.com/mangosim/internal/goflags"
)

// checkCmd is `mangosim check [-v] [-x] [-tags t] [-modfile f] [packages]`
// (default ./...): the build pre-flight. It builds the test binaries of the
// packages for GOOS=wasip1 GOARCH=wasm with the environment mangosim env
// prints for this directory (computeEnv, whatever the shell exported), so the
// go test -exec 'mangosim exec' that follows reuses the build cache. Only when
// that fails does it diagnose the failure and build the same packages
// natively (diag.Compare), and the exit code comes from that comparison:
//
//	0  the test binaries build for wasip1; nothing native ran
//	1  every wasip1 failure is a native error too (same file:line and
//	   message), a go vet
//	   finding or a pattern not found: not a mangosim limit; a native error no
//	   wasip1 failure is gets a "fails natively only" line, decides no code
//	3  a wasip1 failure that can be a limit is no native error: a mangosim
//	   limit, one "mangosim: unsupported:" line per such failure
//	2  a half could not be judged (no go tool, unreadable go list, output
//	   that blames no package, has no error line to compare or stops early,
//	   never compiled the failure's package, interrupted)
//	   or bad flags
//
// 2 wins over 3, 3 over 1, 1 over 0 (checkExit). The class of a failure
// picks its message and link, never the code. MANGOSIM_UNSUPPORTED_OK is not
// read: it excuses a result of a run, and a build that failed ran nothing.
func checkCmd(args []string, stdout, stderr io.Writer) int {
	f, ok := parseCheck(args, stderr)
	if !ok {
		return 2
	}
	// SIGINT and SIGTERM cancel ctx, as in buildCmd: the go commands stop,
	// and a killed build is exit 2, never a verdict.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p, err := planCheck(f)
	for _, n := range p.env.notes {
		fmt.Fprintln(stderr, "# mangosim env:", n)
	}
	if err != nil {
		fmt.Fprintln(stderr, "mangosim check:", err)
		return 2
	}
	r := runCheck(ctx, p, stderr)
	reportCheck(r, p, f.verbose, stdout, stderr)
	return checkExit(r)
}

// checkFlags is the parsed command line of mangosim check.
type checkFlags struct {
	verbose bool     // -v: also the grouped diagnosis and the raw output of every go command
	trace   bool     // -x: print the environment and the go commands on stderr before running them
	tags    string   // -tags: build tags of both halves; "" = none
	modfile string   // -modfile: the go.mod of both halves (the base of the compat overlay); "" = go.mod
	pkgs    []string // package patterns; never empty after parseCheck
}

// parseCheck reads the flags, which may follow the packages, and refuses a
// value GOFLAGS cannot carry before any go command runs.
func parseCheck(args []string, stderr io.Writer) (checkFlags, bool) {
	var f checkFlags
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&f.verbose, "v", false, "also print the grouped diagnosis and the raw output of both builds")
	fs.BoolVar(&f.trace, "x", false, "print the environment (as mangosim env prints it) and the go commands before running them")
	fs.StringVar(&f.tags, "tags", "", "the build tags of both builds (as go test -tags; comma-separated)")
	fs.StringVar(&f.modfile, "modfile", "", "the go.mod file of both builds (as go test -modfile; the base of the compat overlay)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim check [-v] [-x] [-tags t] [-modfile f] [packages]  (default ./...)")
		fmt.Fprintln(stderr, "exit 0 the test binaries build for wasip1; 1 every failure is a native compile error too (same file:line and message), a go vet finding or a pattern not found; 3 a mangosim limit (no native error with its message at its file:line), even beside a 1; 2 mangosim could not tell")
		fs.PrintDefaults()
	}
	for len(args) > 0 { // flags may follow the package list
		if err := fs.Parse(args); err != nil {
			return f, false
		}
		if fs.NArg() == 0 {
			break
		}
		f.pkgs = append(f.pkgs, fs.Arg(0))
		args = fs.Args()[1:]
	}
	// The go command splits GOFLAGS at space, tab, newline and carriage
	// return (cmd/internal/quoted.Split, go1.27), so a value holding one of
	// them would become two flags; other Unicode spaces stay in the value.
	for _, v := range []struct {
		name string // flag name, for the message
		val  string // the flag's value, checked for white space
		hint string // how to write the value without white space; "" = none
	}{{"tags", f.tags, " (separate tags with commas)"}, {"modfile", f.modfile, ""}} {
		if strings.ContainsAny(v.val, goflags.Sep) {
			fmt.Fprintf(stderr, "mangosim check: -%s %q: GOFLAGS is split at white space%s\n", v.name, v.val, v.hint)
			return f, false
		}
	}
	if len(f.pkgs) == 0 {
		f.pkgs = []string{"./..."}
	}
	return f, true
}

// checkPlan is what mangosim check runs: the environment of each half.
type checkPlan struct {
	env    guestEnv // mangosim env's result; its kvs carry -tags and -modfile in GOFLAGS
	native string   // GOFLAGS of the native half: the caller's own, with -tags and -modfile
	pkgs   []string // package patterns of both halves
	trace  bool     // -x
}

// planCheck computes mangosim env's environment with its defaults and puts the
// command line's -tags and -modfile into both halves' GOFLAGS. The native
// half starts from the caller's own GOFLAGS (userGoflags), never from
// mangosim's overlay or modfile flags.
func planCheck(f checkFlags) (checkPlan, error) {
	sets, err := stdSets(defaultStd)
	if err != nil {
		return checkPlan{}, err
	}
	e, err := computeEnv(sets, "", true, f.modfile, compat.Settings{Tags: f.tags}) // the structural check of the module under test reads the build's -tags
	p := checkPlan{env: e, native: e.user, pkgs: f.pkgs, trace: f.trace}
	if err != nil {
		return p, err
	}
	guest := e.goflags
	if f.modfile != "" {
		// A -modfile that is not the caller's is the compat overlay's, made
		// from f.modfile: it stays.
		userMod, _ := goflags.Value(e.user, "modfile")
		if v, ok := goflags.Value(guest, "modfile"); !ok || v == userMod {
			guest = dropFlag(guest, "modfile") + " -modfile=" + f.modfile
		}
		p.native = dropFlag(p.native, "modfile") + " -modfile=" + f.modfile
	}
	if f.tags != "" {
		guest = dropFlag(guest, "tags") + " -tags=" + f.tags
		p.native = dropFlag(p.native, "tags") + " -tags=" + f.tags
	}
	guest, p.native = strings.Trim(guest, goflags.Sep), strings.Trim(p.native, goflags.Sep)
	if guest != e.goflags {
		kvs := append([]string(nil), e.kvs...)
		for i, kv := range kvs {
			if strings.HasPrefix(kv, "GOFLAGS=") {
				kvs[i] = "GOFLAGS=" + guest
			}
		}
		p.env.kvs, p.env.goflags = kvs, guest
	}
	return p, nil
}

// checkResult is what runCheck saw; checkExit maps it to the exit code.
type checkResult struct {
	built bool             // the wasip1 test binaries built; nothing else ran
	raw   string           // output of the wasip1 go test -c, kept for -v and for an error
	cmp   *diag.Comparison // the diagnosis and the native half, after a failed build; nil otherwise
	err   error            // a half could not be judged, or ctx was done; wins over everything else
}

// runCheck builds the test binaries for wasip1 and, only on a build
// failure, runs diag.Compare. A go command that did not run, or ran under a
// done ctx, is an error, never a build result.
func runCheck(ctx context.Context, p checkPlan, stderr io.Writer) checkResult {
	args := append([]string{"test", "-c", "-o", os.DevNull}, p.pkgs...)
	if p.trace {
		for _, l := range p.env.lines() {
			fmt.Fprintln(stderr, l)
		}
		fmt.Fprintln(stderr, p.env.goCmd+" "+strings.Join(args, " "))
	}
	var r checkResult
	cmd := exec.CommandContext(ctx, p.env.goCmd, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	cmd.Env = append(os.Environ(), p.env.kvs...)
	b, err := cmd.CombinedOutput()
	r.raw = string(b)
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		r.err = errors.New("interrupted")
		return r
	case err == nil:
		r.built = true
		return r
	case !errors.As(err, &ee):
		r.err = fmt.Errorf("go test -c for wasip1: %v", err)
		return r
	}
	// nativeUndoEnv undoes the shell's shadow GOROOT and GOWORK=off, so the
	// native half builds with the user's own toolchain, not the shell's
	// patched standard library; diag.NativeEnv clears the wasip1 env and
	// adds the user's GOFLAGS after the undo.
	o := diag.Options{Go: p.env.goCmd, Env: p.env.kvs, Ctx: ctx, Tests: true, NativeEnv: append(nativeUndoEnv(os.Getenv), "GOFLAGS="+p.native)}
	if p.trace { // what Compare is given, not the plan
		var kvs []string
		for _, kv := range o.NativeEnv {
			kvs = append(kvs, shellKV(kv))
		}
		fmt.Fprintf(stderr, "# on failure: the diagnosis, then the native half: GOOS=%s GOARCH=%s %s %s %s\n", runtime.GOOS, runtime.GOARCH, strings.Join(kvs, " "), o.Go, strings.Join(args, " "))
	}
	r.cmp, r.err = diag.Compare(o, p.pkgs)
	if ctx.Err() != nil { // killed after Compare's last check: no verdict
		r.err = errors.New("interrupted")
	}
	return r
}

// checkExit is the exit code of a check: 2 when a half could not be judged,
// else 0 when the wasip1 build succeeded, else 3 when a wasip1 failure that
// can be a limit is not a native error too (judge), else 1: every wasip1
// failure is a native error too, a go vet finding or a pattern that was not
// found, none of which mangosim causes. Each failure is judged by itself, never
// by its package's name: a package can hold a limit and an error at once. A
// native error no wasip1 failure is (a file the wasip1 build leaves out or
// never reaches) decides no code. A failed wasip1 build with no completed
// native build (cmp or cmp.Native nil: the diagnosis blamed nothing), or a
// failure judge cannot judge, is 2: exit 3 needs a native build that ran.
func checkExit(r checkResult) int {
	switch {
	case r.err != nil:
		return 2
	case r.built:
		return 0
	case r.cmp == nil || r.cmp.Native == nil || len(r.cmp.Wasip1.Failures) == 0:
		return 2
	}
	errs := nativeErrs(r.cmp.Native.Raw)
	rc := 1
	for _, f := range r.cmp.Wasip1.Failures {
		switch _, _, v := judge(f, r.cmp.Native, errs); {
		case v == unjudged:
			return 2
		case v == wasip1Only && f.Class != diag.Vet && f.Class != diag.Pattern:
			rc = 3
		}
	}
	return rc
}

// checkVerdict is what judge says of one wasip1 failure.
type checkVerdict int

const (
	wasip1Only checkVerdict = iota // a message of it is no native error
	alsoNative                     // each message of it is a native error: at its file:line or, with no position, its text
	unjudged                       // a message of it is no native error, and the native output of its package cannot show that
)

// judge says whether wasip1 failure f is a native error too: each of its
// messages is a native error with its text at the message's own file:line
// (the column may differ), or, for a message with no position, a native error with no
// position and the message's text. e is the native error of the first
// message when f is alsoNative. Else miss is f's first message no native
// error is, and f is wasip1Only, or unjudged when the native build fails in
// f's package or its external test package (nativeFails) and the output
// there cannot show the miss: no error line under either, or a line after
// which the compiler stops early (stopsEarly); or when the native build
// never compiled f's package (diag.Native.Unbuilt), because a package it
// imports, directly or not, failed natively, or a target whose import
// closure holds it ended "[setup failed]" (a load error) and no target that
// got past setup reaches it.
// One message is never judged for another: diag merges a package's messages
// of one class into one f.
func judge(f diag.Finding, n *diag.Native, errs []nativeErr) (e nativeErr, miss int, v checkVerdict) {
	for i := range max(1, len(f.Msgs)) {
		m, ok := matchMsg(f, i, errs)
		if !ok {
			return nativeErr{}, i, missVerdict(f, n, errs)
		}
		if i == 0 {
			e = m
		}
	}
	return e, 0, alsoNative
}

// matchMsg is the first native error that f's message i is: one with its
// text (trimmed, without diag's cgo note) at its file:line, the column
// aside, or, with no position, with its raw text and no position. A native
// error at its file:line with another text is another error: the compiler
// words one error the same for both targets, and a text that differs there
// (a type defined differently per target) is a wasip1 difference too. Only
// a positioned message is trimmed: there the text is a further condition
// beside the file:line, so a trim can only let a message match that the
// file:line alone matched before; with no position the text is the whole
// match, and a trim would let a limit match an error it is not.
func matchMsg(f diag.Finding, i int, errs []nativeErr) (nativeErr, bool) {
	pos, text := msgAt(f, i)
	key := posKey(pos)
	if key != "" {
		text, _, _ = strings.Cut(strings.TrimSpace(text), diag.CgoNote)
	}
	for _, e := range errs {
		if text != "" && e.text == text && (key != "" && posKey(e.pos) == key || key == "" && e.pos == "") {
			return e, true
		}
	}
	return nativeErr{}, false
}

// msgAt is f's message i and its position: Poss[i], or Pos when diag gave no
// Poss; "" for a message f does not have.
func msgAt(f diag.Finding, i int) (pos, text string) {
	if i < len(f.Msgs) {
		text = f.Msgs[i]
	}
	switch {
	case f.Poss == nil:
		pos = f.Pos
	case i < len(f.Poss):
		pos = f.Poss[i]
	}
	return pos, text
}

// missVerdict is the verdict of f when one of its messages is no native
// error: unjudged when the go command never compiled f's package natively
// (diag.Native.Unbuilt: a package it imports, directly or not, failed
// natively, or a load error ended "[setup failed]" every target, or test
// binary, whose import closure holds it; go names that failure by the
// target, not by f's package), else wasip1Only, unless the native build
// fails in f's package or its external test package with no error line
// there, or with one after which the compiler stops early; then unjudged.
func missVerdict(f diag.Finding, n *diag.Native, errs []nativeErr) checkVerdict {
	switch {
	case slices.Contains(n.Unbuilt, f.Package):
		return unjudged
	case !nativeFails(n, f.Package):
		return wasip1Only
	}
	v := unjudged
	for _, e := range errs {
		if pairs(e.pkg, f.Package) {
			if stopsEarly(e) {
				return unjudged
			}
			v = wasip1Only
		}
	}
	return v
}

// stopsEarly reports whether the compiler prints no more errors for the
// package after e: a syntax error (it then never type-checks the package)
// or its "too many errors" line (the 10-error cap). go 1.27's other scanner
// errors ("newline in string") do not stop it: the type errors follow.
func stopsEarly(e nativeErr) bool {
	return strings.HasPrefix(e.text, "syntax error") || e.text == "too many errors"
}

// posKeyRE is a position's file:line, after an optional "./" and before an
// optional column.
var posKeyRE = regexp.MustCompile(`^(?:\./)?(\S+?\.go:\d+)(?::\d+)?$`)

// posKey is pos as file:line, or "" when pos is not a file:line[:col].
func posKey(pos string) string {
	if m := posKeyRE.FindStringSubmatch(pos); m != nil {
		return m[1]
	}
	return ""
}

// reportCheck prints the result: one line per finding on stdout (the
// verdict), an error on stderr, and with -v the grouped diagnosis and the
// raw output of every go command that ran.
func reportCheck(r checkResult, p checkPlan, verbose bool, stdout, stderr io.Writer) {
	if verbose && r.raw != "" {
		fmt.Fprintf(stdout, "--- wasip1 go test -c output ---\n%s", withNL(r.raw))
	}
	if verbose && r.cmp != nil {
		fmt.Fprint(stdout, r.cmp.Wasip1.Format(true))
		if r.cmp.Native != nil {
			fmt.Fprintf(stdout, "--- native go test -c output ---\n%s", withNL(r.cmp.Native.Raw))
		}
	}
	switch rc := checkExit(r); {
	case r.err != nil:
		fmt.Fprintln(stderr, "mangosim check:", r.err)
	case rc == 0:
		fmt.Fprintf(stdout, "mangosim: %s build for GOOS=wasip1 GOARCH=wasm\n", strings.Join(p.pkgs, " "))
	case rc == 1 || rc == 3:
		reportFailures(r.cmp, stdout)
	case r.cmp != nil && r.cmp.Native != nil && len(r.cmp.Wasip1.Failures) > 0: // judge: unjudged
		fmt.Fprintln(stderr, "mangosim check: the native build's output cannot show whether a wasip1 failure fails natively too (it fails in the failure's package with no error line, or with a syntax error or too many errors, after which the compiler stops; or go compiled nothing of that package, because a package it imports, directly or not, fails natively, or a load error ended [setup failed] every target that imports it); the output is in mangosim check -v")
	default: // the build failed and the diagnosis blamed no package
		fmt.Fprintf(stderr, "mangosim check: the wasip1 build failed and no package could be blamed:\n%s", withNL(r.raw))
	}
}

// reportFailures prints the verdict lines of exit 1 or 3, one per wasip1
// failure in order: a "compile error" (or "vet") line when it is a native
// error too (judge), printed once however many failures it is, else a "vet"
// line for a go vet finding, else an "unsupported" line, both naming the
// failure's first message that is no native error. Then a "fails natively only" line per package the
// native build fails in that no wasip1 failure is an error of, which no exit
// code counts. A package with no native error line of its own on the import
// chain (Via) of a failure that is a native error too gets none: it fails
// only because that dependency does, and the wasip1 build reports it.
func reportFailures(c *diag.Comparison, stdout io.Writer) {
	host := runtime.GOOS + "/" + runtime.GOARCH
	errs := nativeErrs(c.Native.Raw)
	seen := map[string]bool{}    // packages a native error of which is a wasip1 failure
	via := map[string]bool{}     // packages on the import chain of such a failure
	said := map[nativeErr]bool{} // native errors with a line printed
	for _, f := range c.Wasip1.Failures {
		e, miss, v := judge(f, c.Native, errs)
		switch {
		case v == alsoNative:
			seen[e.pkg] = true
			for _, p := range f.Via {
				via[p] = true
			}
			if !said[e] {
				said[e] = true
				fmt.Fprintf(stdout, "mangosim: %s: %s: %s: also fails for %s, so this is not a mangosim limit\n", e.kind(), e.pkg, e.msg(), host)
			}
		case f.Class == diag.Vet:
			fmt.Fprintln(stdout, "mangosim: vet: "+vetLine(f, miss))
		default:
			fmt.Fprintln(stdout, "mangosim: unsupported: "+limitLine(f, miss))
		}
	}
	for _, pkg := range c.Native.Failed {
		if seen[pkg] {
			continue
		}
		e, own := nativeErr{text: "(the error is in mangosim check -v)"}, false
		for _, x := range errs {
			if x.pkg == pkg {
				e, own = x, true
				break
			}
		}
		if !own && via[pkg] {
			continue
		}
		fmt.Fprintf(stdout, "mangosim: fails natively only: %s: %s: %s: the %s build fails here and the wasip1 build does not report it, so it decides no exit code\n", pkg, e.kind(), e.msg(), host)
	}
}

// vetLine is the text of a go vet finding after its "mangosim: vet: " prefix,
// for f's message i.
func vetLine(f diag.Finding, i int) string {
	msg := msgLine(f, i)
	return fmt.Sprintf("%s: %s: go vet's finding, on which go test fails too; not a mangosim limit; see %s", f.Package, msg, diag.Doc(f.Class))
}

// limitLine is the text of a mangosim limit after its "mangosim: unsupported: "
// prefix: the package, the class, message i and its position, whose code it
// is, and the link of the class.
func limitLine(f diag.Finding, i int) string {
	msg := msgLine(f, i)
	whose := "a dependency"
	if f.Own {
		whose = "your module"
	}
	return fmt.Sprintf("%s: %s: %s (%s): not a test failure; see %s", f.Package, f.Class, msg, whose, diag.Doc(f.Class))
}

// msgLine is f's message i and, when it has one, " at " its position;
// "(no message)" for a message f does not have.
func msgLine(f diag.Finding, i int) string {
	pos, msg := msgAt(f, i)
	if msg == "" {
		msg = "(no message)"
	}
	if pos != "" {
		msg += " at " + pos
	}
	return msg
}

// nativeFails reports whether the native build failed in pkg or in its
// external test package.
func nativeFails(n *diag.Native, pkg string) bool {
	for _, p := range n.Failed {
		if pairs(p, pkg) {
			return true
		}
	}
	return false
}

// pairs reports whether the native failure of package native is the wasip1
// failure of package wasip1: the same package, or its external test package.
func pairs(native, wasip1 string) bool { return native == wasip1 || native == wasip1+"_test" }

// errPosRE is a compiler error line: file:line[:col]: message.
var errPosRE = regexp.MustCompile(`^(\S+?\.go:\d+(?::\d+)?): (.*)$`)

// nativeErr is one error line of the native build's output.
type nativeErr struct {
	pkg  string // the package of its block or "package p" line
	pos  string // file:line[:col] as go printed it; "" for a line with none
	text string // the message without its position, or the line as go printed it
	vet  bool   // the line is in go vet's "# [p]" block, not the compiler's
}

// kind is how a verdict line names e: "vet" or "compile error".
func (e nativeErr) kind() string {
	if e.vet {
		return "vet"
	}
	return "compile error"
}

// msg is e's message and, when it has one, its position.
func (e nativeErr) msg() string {
	if e.pos == "" {
		return e.text
	}
	return e.text + " at " + e.pos
}

// nativeErrs is every error line of the native build's output, in order:
// each line of a "# p", "# p [p.test]" or go vet's "# [p]" block
// (diag.Block), and each "package p: error" line with the indented lines
// below a bare "package p". Nothing comes from go test's FAIL summary or from
// under a header that names no package.
func nativeErrs(raw string) []nativeErr {
	var errs []nativeErr
	add := func(pkg, line string, vet bool) {
		if pkg == "" || line == "" {
			return
		}
		e := nativeErr{pkg: pkg, text: line, vet: vet}
		if m := errPosRE.FindStringSubmatch(line); m != nil {
			e.pos, e.text = m[1], m[2]
		}
		errs = append(errs, e)
	}
	cur, vet := "", false
	for _, line := range strings.Split(raw, "\n") {
		if pkg, v, ok := diag.Block(line); ok {
			cur, vet = pkg, v
			continue
		}
		switch {
		case strings.HasPrefix(line, "# "): // a header Block does not read: blames nothing
			cur = ""
		case strings.HasPrefix(line, "package "):
			pkg, msg, _ := strings.Cut(strings.TrimPrefix(line, "package "), ": ")
			pkg, _, _ = strings.Cut(pkg, " ")
			add(pkg, strings.TrimSpace(msg), false)
			cur, vet = pkg, false // "package p" alone: the error is on the indented lines below
		case strings.HasPrefix(line, "FAIL"): // go test's summary, not an error line
			cur = ""
		case cur != "":
			add(cur, strings.TrimSpace(line), vet)
		}
	}
	return errs
}

// withNL is s ending in a newline; "" stays "".
func withNL(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		return s + "\n"
	}
	return s
}
