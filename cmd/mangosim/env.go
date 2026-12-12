package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/stdoverlay"
)

// defaultStd is the -std default: every standard-library overlay set but
// sched (which changes goroutine run order, so traces, by design). syscall
// (X8) is in it: it adds names wasip1 lacks, gives Linux's errno text and
// 4096-byte page size, and changes no trace of a guest that calls none of
// Flock, Statfs, UnixRights or Getpagesize and prints no errno
// (STD=1 ./hashcheck.sh).
const defaultStd = "fastpath,net,exec,syscall"

// stdSets parses a -std value: a comma-separated list of stdoverlay set
// names, or "none" (or "") for no overlay.
func stdSets(list string) ([]stdoverlay.Set, error) {
	var sets []stdoverlay.Set
	seen := map[string]bool{}
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		if name == "" || name == "none" || seen[name] {
			continue
		}
		s, ok := stdoverlay.Lookup(name)
		if !ok {
			var all []string
			for _, s := range stdoverlay.Sets {
				all = append(all, s.Name)
			}
			return nil, fmt.Errorf("-std: unknown set %q (sets: %s, or none)", name, strings.Join(all, ", "))
		}
		seen[name] = true
		sets = append(sets, s)
	}
	return sets, nil
}

// stdSetNames is the names of sets, comma-joined ("none" for no sets).
func stdSetNames(sets []stdoverlay.Set) string {
	var n []string
	for _, s := range sets {
		n = append(n, s.Name)
	}
	if len(n) == 0 {
		return "none"
	}
	return strings.Join(n, ",")
}

// envCmd is `mangosim env [-std fastpath,net,exec,syscall] [-dir D] [-compat
// all|none] [-modfile F]`: it writes the standard library overlay for the go
// toolchain of the current directory to a cache directory, and the module
// compat overlay (package compat) for the module around the current
// directory, and prints shell lines that make the stock go command build
// wasip1 test binaries with both:
//
//	eval "$(mangosim env)" && go test -timeout 0 -exec 'mangosim exec' ./...
//
// The lines export GOOS, GOARCH and GOFLAGS (the caller's own GOFLAGS stay
// first, those of the go env file included; -trimpath is added, so test
// binaries do not hold the checkout's path), and, when the toolchain lives in
// the module cache (a shadow GOROOT is needed), GOROOT, GOTOOLCHAIN=local and
// PATH. They also export MANGOSIM_ENV_USER_GOFLAGS, MANGOSIM_ENV_GOFLAGS and
// MANGOSIM_ENV_GOMOD (and MANGOSIM_ENV_USER_GOFLAGS_FILE=1 when the caller's
// GOFLAGS are the go env file's) and, with a shadow GOROOT, the MANGOSIM_ENV_
// variables of shadowUndo, with
// which a second eval in the same shell (after a cd or a go.mod edit, say)
// recomputes everything from the caller's own GOFLAGS (userGoflags) and
// toolchain instead of building on the first one's, and unsets or restores
// the first one's GOROOT, GOTOOLCHAIN and PATH when no shadow is needed.
//
// When the module's build list has a module that compat patches, GOFLAGS
// also gets -modfile, one merged -overlay and -mod=mod (see compatEnv): the
// caller's -modfile (or -modfile F) is the base modfile and the caller's
// -overlay is merged in. MANGOSIM_ENV_GOMOD is then that module's go.mod
// (exported exactly with compat's -modfile; a vendor tree gets none), and
// mangosim exec refuses under it a test binary of another module
// (execEnvModule), which go test would otherwise build with this module's
// module graph. In a go.work workspace, when compat proves the module builds
// the same without the workspace, mangosim env also exports GOWORK=off and
// MANGOSIM_ENV_USER_GOWORK (the caller's GOWORK before it, restored on a
// second eval) and notes the set-aside on stderr; otherwise it applies no
// compat overlay and reports why. With -compat none, outside a module or with
// no patched module, the output is the standard library one.
//
// The cache directory is <user cache dir>/mangosim/std-<key>, where the key
// (stdoverlay.Key) covers the toolchain, every set's pins and sources, and
// stdoverlay.KeyFormat (bumped when the code that writes an overlay changes),
// so two toolchains or two different overlays do not share one and a stale
// overlay is not reused. Two mangosim versions that write the same overlay do
// share one, which is safe.
func envCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(stderr)
	std := fs.String("std", defaultStd, "standard-library overlay sets (comma-separated; none for no overlay)")
	dir := fs.String("dir", "", "write the overlay here (default: <user cache dir>/mangosim/std-<key>, the key covering the toolchain and the sets)")
	compatMode := fs.String("compat", "all", "experimental: module compat overlay: all (every patched module of the build list) or none")
	modfile := fs.String("modfile", "", "experimental: base modfile of the compat overlay (default: GOFLAGS' -modfile, else go.mod)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim env [-std fastpath,net,exec,syscall] [-dir D] [-compat all|none] [-modfile F]   (then: eval \"$(mangosim env)\" && go test -timeout 0 -exec 'mangosim exec' ./...)")
		fmt.Fprintln(stderr, "sets: fastpath (sha256 and crc32 on the host), net (net.Listen and net.Dial TCP through the simulated network), exec (os/exec runs child guests), syscall (syscall.Flock and the Unix names wasip1 lacks), sched (seeded goroutine run order; not in the default); none for no overlay")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	sets, err := stdSets(*std)
	if err != nil {
		fmt.Fprintln(stderr, "mangosim env:", err)
		return 2
	}
	if *compatMode != "all" && *compatMode != "none" {
		fmt.Fprintf(stderr, "mangosim env: -compat %q: want all or none\n", *compatMode)
		return 2
	}
	e, err := computeEnv(sets, *dir, *compatMode == "all", *modfile, compat.Settings{})
	for _, n := range e.notes {
		fmt.Fprintln(stderr, "# mangosim env:", n)
	}
	for _, l := range e.lines() { // after an error, the comments only
		fmt.Fprintln(stdout, l)
	}
	if err != nil {
		fmt.Fprintln(stderr, "mangosim env:", err)
		if l := unknownToolchainNote(err); l != "" {
			fmt.Fprintln(stderr, l)
		}
		return 2
	}
	return 0
}

// unknownToolchainNote is the line mangosim env adds to a refusal of the
// toolchain as one the overlays do not know: the versions they do, so the
// reader sees whether to switch toolchains or build without the overlay. "" for
// any other error.
func unknownToolchainNote(err error) string {
	if !errors.Is(err, stdoverlay.ErrUnknownToolchain) {
		return ""
	}
	return "mangosim env: the overlays know " + strings.Join(stdoverlay.KnownGoVersions(), ", ")
}

// guestEnv is what mangosim env prints for the current directory, computed by
// computeEnv for both mangosim env and mangosim check, so that check builds with
// exactly the environment a shell gets from eval "$(mangosim env)".
type guestEnv struct {
	user     string   // the caller's own GOFLAGS (userGoflags), never an earlier eval's
	goflags  string   // the GOFLAGS of the guest build (envGoflags)
	kvs      []string // KEY=VALUE pairs of the export lines, in order (envPairs, then the MANGOSIM_ENV_* variables); nil after an error
	unset    []string // variable names emitted as "unset K" after kvs (clearing envUserGoworkVar after an earlier eval); nil = none
	comments []string // shell comments for stdout, without the "# mangosim env: " prefix
	notes    []string // for stderr, one "# mangosim env: " line each: why no compat overlay, a caveat, a go.work set-aside, or what was (not) done to the module under test; nil = none
	goCmd    string   // the go tool of the guest build: "go", or the shadow GOROOT's
}

// lines is the stdout of mangosim env: the comments, then one export or unset
// line per pair and any explicit unsets.
func (e guestEnv) lines() []string {
	var out []string
	for _, l := range e.comments {
		out = append(out, "# mangosim env: "+commentSafe(l))
	}
	for _, kv := range e.kvs {
		if k, v, _ := strings.Cut(kv, "="); v == "" && unsetKey(k) {
			out = append(out, "unset "+k)
			continue
		}
		out = append(out, "export "+shellKV(kv))
	}
	for _, k := range e.unset {
		out = append(out, "unset "+k)
	}
	return out
}

// computeEnv is mangosim env's computation for the current directory: the
// standard library overlay of sets (in dir, or the cache), the compat
// overlay when withCompat (modfile is its base modfile, "" = GOFLAGS' or
// go.mod), and the environment that uses both. It reads GOFLAGS only through
// userGoflags and restores an earlier eval's GOWORK=off through goworkUndo, so
// an evaluated shell gives what a bare one does. After an error the result
// holds what was known before it (the note, the comments).
func computeEnv(sets []stdoverlay.Set, dir string, withCompat bool, modfile string, settings compat.Settings) (guestEnv, error) {
	// Every go command mangosim env runs (go env, the compat overlay's go list)
	// runs with the caller's own toolchain, GOWORK and GOFLAGS, not those that
	// an earlier eval in this shell exported (shadowUndo, goworkUndo, userGoflags).
	var e guestEnv
	undo := shadowUndo(os.Getenv)
	for _, kv := range undo {
		defer setenvFor(kv)()
	}
	_, hadUserGowork := os.LookupEnv(envUserGoworkVar)
	gwUndo, gwUndoOK := goworkUndo(os.LookupEnv)
	if gwUndoOK {
		defer setenvFor(gwUndo)()
	}
	file := ""
	fromFile := goflagsFromFile(os.Getenv)
	if fromFile {
		var err error
		if file, err = goEnvFileGoflags(); err != nil {
			return e, err
		}
	}
	e.user = userGoflags(os.Getenv, file)
	if _, err := goflagsSplit(e.user); err != nil {
		return e, fmt.Errorf("GOFLAGS %q: %v (the go command refuses it too)", e.user, err)
	}
	defer setenvFor("GOFLAGS=" + e.user)()
	b, err := stdEnvBuild(sets, dir)
	if err != nil {
		return e, err
	}
	var ce compatResult
	if withCompat {
		cwd, err := os.Getwd()
		if err == nil {
			ce, err = compatEnv("go", cwd, modfile, e.user, b, settings)
		}
		if err != nil {
			return e, err
		}
	}
	e.notes, e.comments = ce.notes, ce.comments
	if ce.prep.Build.Overlay == "" && b.Overlay != "" {
		// No compat overlay to merge them into: the go command reads only
		// the last -overlay, so the caller's would be ignored for std's.
		cwd, err := os.Getwd()
		if err == nil {
			ce.merged, err = stdUserOverlay(b, e.user, cwd)
		}
		if err != nil {
			return e, fmt.Errorf("GOFLAGS -overlay: %w", err)
		}
	}
	e.goflags = envGoflags(e.user, b, ce.prep, ce.merged, modfile)
	if err := goflagsPathError(e.goflags, b.Overlay, ce.prep.Build.Overlay, ce.prep.Build.Modfile, ce.merged); err != nil {
		return e, err
	}
	e.kvs = envPairs(b, e.goflags, os.Getenv("PATH"))
	src := "" // unset: the caller's GOFLAGS came from the environment
	if fromFile {
		src = "1"
	}
	e.kvs = append(e.kvs, envUserGoflagsVar+"="+e.user, envGoflagsVar+"="+e.goflags, envUserGoflagsFileVar+"="+src, envGomodVar+"="+ce.gomod)
	if f := compilerTrimpath(e.goflags); f != "" {
		e.comments = append(e.comments, "GOFLAGS "+f+" sets the compiler's own -trimpath, which overrides the go command's: test binaries keep the checkout's path")
	}
	e.kvs = append(e.kvs, shadowPairs(b, undo, os.Getenv)...)
	gwKVs, gwUnset := goworkPairs(ce.workspace, gwUndo, gwUndoOK, hadUserGowork, os.Getenv)
	e.kvs = append(e.kvs, gwKVs...)
	e.unset = append(e.unset, gwUnset...)
	e.goCmd = b.Go
	if e.goCmd == "" {
		e.goCmd = "go"
	}
	if len(undo) > 0 && !b.Shadow {
		if p, err := exec.LookPath("go"); err == nil {
			e.goCmd = p // the caller's go, not the old shadow's, first on this process's PATH
		}
	}
	return e, nil
}

// mangosim env exports, with a shadow GOROOT, the GOROOT it set
// (envGorootVar) and the caller's GOROOT and GOTOOLCHAIN before it, so that a
// later mangosim env in the same shell (shadowUndo) runs the caller's
// toolchain, not the shadow one, and can put them back when the new directory
// needs no shadow.
const (
	envGorootVar          = "MANGOSIM_ENV_GOROOT"
	envUserGorootVar      = "MANGOSIM_ENV_USER_GOROOT"
	envUserGotoolchainVar = "MANGOSIM_ENV_USER_GOTOOLCHAIN"
)

// shadowUndo is, as KEY=VALUE pairs (an empty value: unset), the caller's
// values of what an earlier mangosim env in this shell set for its shadow
// GOROOT (envGorootVar), each only while that setting is still in place
// (getenv is os.Getenv): GOROOT while it is that shadow root, GOTOOLCHAIN
// while it is local, and PATH without the shadow's bin directory (each copy of
// it) while it has it. nil when no earlier eval used a shadow GOROOT.
func shadowUndo(getenv func(string) string) []string {
	root := getenv(envGorootVar)
	if root == "" {
		return nil
	}
	var undo []string
	if getenv("GOROOT") == root {
		undo = append(undo, "GOROOT="+getenv(envUserGorootVar))
	}
	if getenv("GOTOOLCHAIN") == "local" {
		undo = append(undo, "GOTOOLCHAIN="+getenv(envUserGotoolchainVar))
	}
	path := filepath.SplitList(getenv("PATH"))
	bin := filepath.Join(root, "bin")
	if slices.Contains(path, bin) { // every copy: an rc file's PATH="$GOROOT/bin:$PATH" adds another
		undo = append(undo, "PATH="+strings.Join(slices.DeleteFunc(path, func(p string) bool { return p == bin }), string(filepath.ListSeparator)))
	}
	return undo
}

// shadowPairs is the export pairs, after envPairs', of the shadow GOROOT
// (getenv is read with undo, shadowUndo's, applied): with one (b.Shadow), the
// markers shadowUndo reads; without one, after an earlier eval that used one,
// undo and the markers cleared; else none.
func shadowPairs(b stdoverlay.Build, undo []string, getenv func(string) string) []string {
	if b.Shadow {
		return []string{envGorootVar + "=" + filepath.Dir(filepath.Dir(b.Go)), envUserGorootVar + "=" + getenv("GOROOT"), envUserGotoolchainVar + "=" + getenv("GOTOOLCHAIN")}
	}
	if getenv(envGorootVar) == "" {
		return nil
	}
	return append(undo, envGorootVar+"=", envUserGorootVar+"=", envUserGotoolchainVar+"=")
}

// goworkUndo is, as a KEY=VALUE pair (empty value: unset) and ok, the caller's
// GOWORK before an earlier mangosim env in this shell exported GOWORK=off
// (envUserGoworkVar), only while GOWORK is still "off". ok is false when no
// earlier eval set GOWORK=off or the caller changed GOWORK since.
func goworkUndo(lookup func(string) (string, bool)) (kv string, ok bool) {
	user, had := lookup(envUserGoworkVar)
	if !had {
		return "", false
	}
	if cur, _ := lookup("GOWORK"); cur != "off" {
		return "", false
	}
	return "GOWORK=" + user, true
}

// goworkPairs is the export pairs and unset names for GOWORK and
// envUserGoworkVar (getenv is read with goworkUndo applied): when workspace is
// non-empty, GOWORK=off and the caller's GOWORK in envUserGoworkVar; otherwise,
// when an earlier eval set envUserGoworkVar (hadPrev), the undo (if GOWORK was
// still "off") and envUserGoworkVar unset; else nothing.
func goworkPairs(workspace, undoKV string, undoOK, hadPrev bool, getenv func(string) string) (kvs, unset []string) {
	if workspace != "" {
		return []string{"GOWORK=off", envUserGoworkVar + "=" + getenv("GOWORK")}, nil
	}
	if !hadPrev {
		return nil, nil
	}
	if undoOK {
		kvs = append(kvs, undoKV)
	}
	return kvs, []string{envUserGoworkVar}
}

// unsetKey reports whether an empty value of the variable k in
// guestEnv.kvs is printed as unset (shadowPairs' and goworkPairs': what an
// earlier eval set, and the caller had not).
func unsetKey(k string) bool {
	switch k {
	case "GOROOT", "GOTOOLCHAIN", "GOWORK", envGorootVar, envUserGorootVar, envUserGotoolchainVar, envUserGoflagsFileVar, envGomodVar:
		return true
	}
	return false
}

// setenvFor sets the variable of kv ("K=V"; an empty V unsets it) in this
// process, and returns the function that puts back what was there before.
func setenvFor(kv string) func() {
	k, v, _ := strings.Cut(kv, "=")
	old, had := os.LookupEnv(k)
	if v == "" {
		os.Unsetenv(k)
	} else {
		os.Setenv(k, v)
	}
	return func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	}
}

// goEnvFileGoflags is the GOFLAGS the go command uses while the GOFLAGS
// environment variable is unset or empty: the go env file's (go env -w),
// read as it is now, not as an earlier eval in this shell saw it.
func goEnvFileGoflags() (string, error) {
	c := exec.Command("go", "env", "GOFLAGS")
	c.Env = append(os.Environ(), "GOFLAGS=") // an empty GOFLAGS: the go command reads the file's
	var se bytes.Buffer
	c.Stderr = &se
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("go env GOFLAGS: %w: %s", err, bytes.TrimSpace(se.Bytes()))
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// stdUserOverlay is, when the caller's GOFLAGS (user) has an -overlay, the
// overlay file that merges it with std's, in mangosim's cache directory (where
// userGoflags knows it as mangosim env's), else "". An entry that both replace
// differently is an error, not a silent choice of one.
func stdUserOverlay(std stdoverlay.Build, user, cwd string) (string, error) {
	uo := userOverlay(user, cwd)
	if uo == "" {
		return "", nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	dir := filepath.Join(cache, "mangosim")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return writeMergedOverlay(dir, "", std.Overlay, uo)
}

// mangosim env exports, besides GOFLAGS, the caller's GOFLAGS before it
// (envUserGoflagsVar), the GOFLAGS it exported (envGoflagsVar) and 1 when the
// caller's came from the go env file (else unset, envUserGoflagsFileVar), so
// that a later mangosim env in the same shell (userGoflags) starts from the
// caller's flags and not from its own -modfile and -overlay, which a go.mod
// edit or another shell's prune may have made stale, nor from a go env file
// that go env -w has changed since.
const (
	envUserGoflagsVar     = "MANGOSIM_ENV_USER_GOFLAGS"
	envGoflagsVar         = "MANGOSIM_ENV_GOFLAGS"
	envUserGoflagsFileVar = "MANGOSIM_ENV_USER_GOFLAGS_FILE"
	// envGomodVar is the go.mod of the module compat's -modfile in GOFLAGS is for
	// (exported exactly with it, unset otherwise); execEnvModule reads it.
	envGomodVar = "MANGOSIM_ENV_GOMOD"
	// envUserGoworkVar is the caller's GOWORK before mangosim env exported
	// GOWORK=off to set a go.work aside (exported exactly with GOWORK=off, unset
	// otherwise); goworkUndo reads it on a later eval in the same shell.
	envUserGoworkVar = "MANGOSIM_ENV_USER_GOWORK"
)

// goflagsFromFile reports whether the caller's own GOFLAGS (userGoflags) are
// the go env file's (getenv is os.Getenv): GOFLAGS is unset or empty, or it is
// what an earlier mangosim env exported (envGoflagsVar) from the file's
// (envUserGoflagsFileVar).
func goflagsFromFile(getenv func(string) string) bool {
	cur := getenv("GOFLAGS")
	return cur == "" || cur == getenv(envGoflagsVar) && getenv(envUserGoflagsFileVar) != ""
}

// compilerTrimpath is the last -gcflags or -asmflags field of goflags whose
// value ([pattern=]flags) holds the compiler's or assembler's own -trimpath
// and that no later field of the same name overrides, else "". The go command
// gives a package the flags of the latest field whose pattern it matches: a
// field without a pattern is for the packages named on the command line, all
// is for every package. So a later field of the same name with the same
// pattern or all takes this one's flags away, -trimpath included; one with
// another pattern leaves them on the packages only this one matches. The go
// command passes these flags after its own -trimpath, and the last one, the
// caller's, is the one that holds.
func compilerTrimpath(goflags string) string {
	fields := goflagsFields(goflags)
	last := ""
	for i, f := range fields {
		n := flagName(f)
		if n != "gcflags" && n != "asmflags" {
			continue
		}
		pattern, flags := patternFlags(f)
		trim := false
		for _, a := range goflagsFields(flags) {
			trim = trim || flagName(a) == "trimpath"
		}
		if !trim {
			continue
		}
		over := false
		for _, g := range fields[i+1:] {
			if p, _ := patternFlags(g); flagName(g) == n && (p == pattern || p == "all") {
				over = true
			}
		}
		if !over {
			last = flagField(f)
		}
	}
	return last
}

// patternFlags is the pattern ("" without one) and the flags of a -gcflags or
// -asmflags field, as the go command splits its value: trimmed, it is the
// flags of the packages named on the command line if it starts with "-", else
// pattern=flags.
func patternFlags(f string) (pattern, flags string) {
	_, v, _ := strings.Cut(flagField(f), "=")
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "-") {
		return "", v
	}
	pattern, flags, _ = strings.Cut(v, "=")
	return strings.TrimSpace(pattern), flags
}

// userGoflags is the caller's own GOFLAGS (getenv is os.Getenv): GOFLAGS
// without what an earlier mangosim env in this shell added. It is the only
// reader of the GOFLAGS environment variable in mangosim env.
//
//   - GOFLAGS is unset or empty, or it is what mangosim env exported from the
//     go env file's (goflagsFromFile): a shell without the eval uses the go
//     env file's GOFLAGS (go env -w), so those (file, as the file is now) are
//     the caller's.
//   - GOFLAGS is what mangosim env exported (envGoflagsVar): the caller's flags
//     then are the ones it recorded (envUserGoflagsVar).
//   - GOFLAGS was edited since: the flags mangosim env added are removed and the
//     caller's that it dropped (a -modfile or -overlay it superseded) are put
//     back first, so the edit is kept and wins; each only while mangosim env's
//     flag of that name is still in GOFLAGS (an edit that cleared, replaced
//     or removed it removed the caller's flag too).
//
// Either way, a -modfile or -overlay in mangosim's cache directory (<user cache
// dir>/mangosim) is mangosim env's and is removed too (GOFLAGS of a mangosim env that
// predates the two variables).
func userGoflags(getenv func(string) string, file string) string {
	cur := getenv("GOFLAGS")
	out, user := getenv(envGoflagsVar), getenv(envUserGoflagsVar)
	g := cur
	switch {
	case goflagsFromFile(getenv):
		g = file
	case out == "":
	case cur == out:
		g = user
	default:
		added := fieldDiff(goflagsFields(out), goflagsFields(user))
		dropped := fieldDiff(goflagsFields(user), goflagsFields(out))
		// A dropped flag is put back only while mangosim's flag of the same
		// name that superseded it is still in GOFLAGS: a caller who cleared
		// or replaced GOFLAGS, or removed that flag, has dropped it too.
		isAdded := map[string]bool{}
		for _, f := range added {
			isAdded[f] = true
		}
		still := map[string]bool{}
		curF := goflagsFields(cur)
		for _, f := range curF {
			if isAdded[f] {
				still[flagName(f)] = true
			}
		}
		var restore []string
		for _, f := range dropped {
			if still[flagName(f)] {
				restore = append(restore, f)
			}
		}
		g = strings.Join(append(restore, fieldDiff(curF, added)...), " ")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	own := filepath.Join(cache, "mangosim") + string(filepath.Separator)
	var keep []string
	for _, f := range goflagsFields(g) {
		if n := flagName(f); n == "modfile" || n == "overlay" {
			if _, v, _ := strings.Cut(f, "="); strings.HasPrefix(v, own) { // a quoted field's value ends in its quote
				continue
			}
		}
		keep = append(keep, f)
	}
	return strings.Join(keep, " ")
}

// fieldDiff is a without one occurrence of each element of b, in a's order.
func fieldDiff(a, b []string) []string {
	n := map[string]int{}
	for _, f := range b {
		n[f]++
	}
	var d []string
	for _, f := range a {
		if n[f] > 0 {
			n[f]--
			continue
		}
		d = append(d, f)
	}
	return d
}

// commentSafe is s with control characters (a newline in a module path
// would end the shell comment under eval) replaced by '?'.
func commentSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// stdEnvPairs writes the overlay of sets (into dir, or the cache dir when
// dir is empty) and returns the KEY=VALUE environment a go command needs to
// use it. goflags and path are the caller's, which are kept.
func stdEnvPairs(sets []stdoverlay.Set, dir, goflags, path string) ([]string, error) {
	b, err := stdEnvBuild(sets, dir)
	if err != nil {
		return nil, err
	}
	return envPairs(b, envGoflags(goflags, b, compat.Prep{}, "", ""), path), nil
}

// stdEnvBuild writes the overlay of sets (into dir, or the cache dir when dir
// is empty, reusing a complete one) and returns it; the zero Build for no
// sets.
func stdEnvBuild(sets []stdoverlay.Set, dir string) (stdoverlay.Build, error) {
	if len(sets) == 0 {
		return stdoverlay.Build{}, nil
	}
	o := stdoverlay.Options{}
	e, err := o.GoEnv()
	if err != nil {
		return stdoverlay.Build{}, err
	}
	var b stdoverlay.Build
	stamp := ""
	if dir == "" {
		key, err := stdoverlay.Key(e, sets...)
		if err != nil {
			return b, err
		}
		cache, err := os.UserCacheDir()
		if err != nil {
			cache = os.TempDir()
		}
		dir = filepath.Join(cache, "mangosim", "std-"+key)
		stamp = filepath.Join(dir, "complete")
		// The directory name is the key of everything the overlay depends on,
		// so a directory with the stamp is the overlay we would write: reuse
		// it, instead of rewriting files that a go command in another shell
		// may be reading.
		if b, ok := stdEnvReuse(dir, stamp); ok {
			return b, nil
		}
		// The overlay's paths are its directory's, so it is written in
		// place (not renamed into place like a compat directory), under a
		// lock: WriteFor clears the directory first, and two mangosim env runs
		// on a fresh cache would remove each other's files. The one that
		// waited finds the stamp and reuses the directory.
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return b, err
		}
		unlock, err := lockFile(dir + ".lock")
		if err != nil {
			return b, err
		}
		defer unlock()
		if b, ok := stdEnvReuse(dir, stamp); ok {
			return b, nil
		}
	}
	b, err = stdoverlay.WriteFor(o, e, dir, sets...)
	if err != nil {
		return b, err
	}
	if stamp != "" {
		if err := os.WriteFile(stamp, []byte("ok\n"), 0o644); err != nil {
			return b, err
		}
	}
	return b, nil
}

// stdEnvReuse is the overlay in the cache directory dir, if it has the stamp
// that mangosim env writes last.
func stdEnvReuse(dir, stamp string) (stdoverlay.Build, bool) {
	var b stdoverlay.Build
	if _, err := os.Stat(stamp); err != nil {
		return b, false
	}
	b.Go, b.Overlay = "go", filepath.Join(dir, "overlay.json")
	if _, err := os.Stat(filepath.Join(dir, "goroot")); err == nil {
		root := filepath.Join(dir, "goroot")
		b.Shadow, b.Go = true, filepath.Join(root, "bin", "go")
		b.Env = []string{"GOROOT=" + root, "GOTOOLCHAIN=local"}
	}
	return b, true
}

// goflagsPathError is mangosim env's error when goflags (envGoflags) names one
// of paths (the files it may add: -overlay, -modfile) and that path has
// white space, nil otherwise. GOFLAGS is split at white space by mangosim's
// own readers of it (flagValue, dropFlag, shellCompat), and by the go
// command unless quoted, so such a flag would name a file that is not
// there. The error names the path, and the user cache dir when the path is
// in it; mangosim env does not move the files elsewhere behind the user's back.
func goflagsPathError(goflags string, paths ...string) error {
	for _, p := range paths {
		if p == "" || !strings.ContainsFunc(p, unicode.IsSpace) || !strings.Contains(goflags, "="+p) {
			continue
		}
		msg := fmt.Sprintf("cannot put %q in GOFLAGS: the path has white space, and GOFLAGS is split at white space", p)
		if c, err := os.UserCacheDir(); err == nil && strings.HasPrefix(p, c+string(filepath.Separator)) {
			msg += fmt.Sprintf("; it is in the user cache dir %q: set XDG_CACHE_HOME (or HOME) so that the cache dir has none", c)
		} else {
			msg += "; pass -dir, or move the module, so that the overlay's path has none"
		}
		return errors.New(msg)
	}
	return nil
}

// envPairs is the environment that makes a go command use b (the zero Build:
// no standard library overlay), with goflags (envGoflags) as its GOFLAGS.
func envPairs(b stdoverlay.Build, goflags, path string) []string {
	kvs := []string{"GOOS=wasip1", "GOARCH=wasm"}
	kvs = append(kvs, b.Env...)
	if b.Shadow {
		kvs = append(kvs, "PATH="+filepath.Dir(b.Go)+":"+path)
	}
	return append(kvs, "GOFLAGS="+goflags)
}

// envGoflags is the GOFLAGS of mangosim env: the caller's (user) first, then
// the standard library overlay's (std, if any) and the compat overlay's
// (prep, if it applies), and -trimpath (withTrimpath). merged, if not "", is
// the one overlay file that unites prep's, std's and the caller's.
//
// Without a compat overlay it is what mangosim env printed before compat:
// user, std's -overlay, -trimpath; except that, with merged (the caller's
// -overlay and std's in one file, stdUserOverlay), the caller's -overlay is
// dropped and merged is the -overlay, since the go command reads only the
// last one. With a compat overlay, the caller's -overlay and
// (when prep has a modfile) -modfile are dropped, since ours supersede them
// (mangosim env made them the merge input and the base modfile), and -mod=mod
// is added unless the caller gave a -mod (an explicit -mod=readonly or
// -mod=vendor is the caller's choice, which compat.Prepare has seen).
//
// modfile is the -modfile mangosim env was given ("" for none). Without a
// compat modfile, an overlay was made for that file (the base modfile) or for
// the go.mod beside it, never for another: the flag stays in GOFLAGS, in
// place of the caller's own -modfile, which it superseded there, so that the
// build reads the modfile the overlay was made for (an overlay of the module
// under test alone applies to the module of -modfile, and without the flag go
// test would build go.mod's module under another module's overlay).
func envGoflags(user string, std stdoverlay.Build, prep compat.Prep, merged, modfile string) string {
	// mangosim env's -modfile is the base modfile of the overlay: without a
	// compat modfile it stays in GOFLAGS, in place of the caller's own
	g := user
	if modfile != "" && prep.Build.Modfile == "" {
		g = strings.TrimSpace(dropFlag(g, "modfile") + " -modfile=" + modfile)
	}
	if prep.Build.Overlay == "" {
		if std.Overlay == "" {
			return withTrimpath(g)
		}
		if merged != "" {
			return withTrimpath(dropFlag(g, "overlay") + " -overlay=" + merged)
		}
		return withTrimpath(g + " " + strings.Join(std.Flags(), " "))
	}
	g = dropFlag(g, "overlay")
	if prep.Build.Modfile != "" {
		g = dropFlag(g, "modfile")
	}
	ov := prep.Build.Overlay
	if merged != "" {
		ov = merged
	}
	var add []string
	if prep.Build.Modfile != "" {
		add = append(add, "-modfile="+prep.Build.Modfile)
	}
	add = append(add, "-overlay="+ov)
	if prep.Build.Modfile != "" && !hasFlag(g, "mod") {
		add = append(add, "-mod=mod")
	}
	return withTrimpath(g + " " + strings.Join(add, " "))
}

// withTrimpath is goflags with -trimpath added. go test builds the test
// binary (mangosim exec only runs it), and without -trimpath the binary and its
// stack traces hold the checkout's path and GOROOT, so a seed found in one
// checkout would not replay byte-identically from another (mangosim exec -h).
// An explicit -trimpath flag, including -trimpath=false, is the user's choice
// and is kept as it is.
func withTrimpath(goflags string) string {
	for _, f := range goflagsFields(goflags) {
		if f := flagField(f); f == "-trimpath" || strings.HasPrefix(f, "-trimpath=") || f == "--trimpath" || strings.HasPrefix(f, "--trimpath=") {
			return strings.Trim(goflags, goflagsSep)
		}
	}
	return strings.Trim(strings.Trim(goflags, goflagsSep)+" -trimpath", goflagsSep)
}

// flagName is the name of the GOFLAGS field f ("-x", "--x", "-x=v" or
// "--x=v", quoted or not), or "" if f is not a flag.
func flagName(f string) string {
	f = flagField(f)
	if !strings.HasPrefix(f, "-") {
		return ""
	}
	n := strings.TrimPrefix(strings.TrimPrefix(f, "-"), "-")
	n, _, _ = strings.Cut(n, "=")
	return n
}

// flagValue is the value of the last -name=v entry of goflags, and whether
// there is one.
func flagValue(goflags, name string) (string, bool) {
	v, ok := "", false
	for _, f := range goflagsFields(goflags) {
		if flagName(f) == name {
			_, v, _ = strings.Cut(flagField(f), "=")
			ok = true
		}
	}
	return v, ok
}

// goflagsSep is the bytes the go command splits GOFLAGS at
// (cmd/internal/quoted.Split, go1.27): other Unicode spaces stay inside a flag.
const goflagsSep = " \t\n\r"

// goflagsFields splits a GOFLAGS value into its fields the way the go command
// does (cmd/internal/quoted.Split, go1.27): at goflagsSep, except that a field
// that starts with ' or " runs to the next same quote, white space included,
// and ends there. A field keeps its quotes, so that fields joined with a space
// split the same way again; flagField is the flag the go command sees. Every
// split of GOFLAGS in mangosim goes through it, so a flag value the go command
// keeps whole (-modfile=a<U+00A0>b, '-gcflags=-l -N') stays whole. After an
// unterminated quote, which the go command refuses (goflagsSplit), the rest is
// one field.
func goflagsFields(goflags string) []string {
	f, _ := goflagsSplit(goflags)
	return f
}

// goflagsSplit is goflagsFields, with the go command's error for an
// unterminated quote.
func goflagsSplit(s string) ([]string, error) {
	var fields []string
	for {
		s = strings.TrimLeft(s, goflagsSep)
		if s == "" {
			return fields, nil
		}
		n := strings.IndexAny(s, goflagsSep)
		if q := s[0]; q == '\'' || q == '"' {
			n = strings.IndexByte(s[1:], q) + 2
			if n == 1 {
				return append(fields, s), fmt.Errorf("unterminated %c string", q)
			}
		} else if n < 0 {
			n = len(s)
		}
		fields, s = append(fields, s[:n]), s[n:]
	}
}

// flagField is the GOFLAGS field f (goflagsFields) as the go command reads
// it: without the quotes around a quoted field.
func flagField(f string) string {
	if len(f) >= 2 && (f[0] == '\'' || f[0] == '"') && f[len(f)-1] == f[0] {
		return f[1 : len(f)-1]
	}
	return f
}

// hasFlag reports whether goflags has the flag name, in any spelling.
func hasFlag(goflags, name string) bool {
	_, ok := flagValue(goflags, name)
	return ok
}

// dropFlag is goflags without the flag name, in any spelling. (GOFLAGS
// entries are whole flags, -name=value, never -name value.)
func dropFlag(goflags, name string) string {
	var keep []string
	for _, f := range goflagsFields(goflags) {
		if flagName(f) != name {
			keep = append(keep, f)
		}
	}
	return strings.Join(keep, " ")
}

// shellKV quotes the value of "K=V".
func shellKV(kv string) string {
	k, v, _ := strings.Cut(kv, "=")
	return k + "=" + shellQuote(v)
}
