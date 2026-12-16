package main

// The last resort of a replay, shrink -exec or report whose trace's test
// binary is not at hand: build it again in every package directory the
// command already resolves (execRebuildDirs, execBuildWasm), and accept the
// bytes only when their sha256 is the trace's guest_sha256. resolveExecWasm
// takes it after its candidates (replay and shrink -exec), report after its
// recorded path; a replay never runs a binary that was accepted on its name
// or path (D1).

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/stdoverlay"
)

// execRebuildDirPrefix is the name prefix of the temporary directory
// execBuildWasm builds in. It is removed before execBuildWasm returns, on
// a match and on a refusal alike; tests assert none is left behind.
const execRebuildDirPrefix = "mangosim-rebuild-"

// execCopyName is the hidden command a rebuild gives `go test -exec`
// (execBuildWasm): `go test -exec '<mangosim> exec-copy <dst>'` builds the
// test binary exactly as a recording's `go test -exec 'mangosim exec'` does —
// the same build action, so the same bytes: the go command omits the test
// main's debug info from the binary it runs (cmd/go's OmitDebug) and keeps it
// for `go test -c`, so a `go test -c` rebuild hashes to other bytes than the
// recording. execCopyCmd copies the binary instead of running it, so no test
// runs. Not a user command: main dispatches it before the commands table, so
// it has no -h and no docs section.
const execCopyName = "exec-copy"

// execCopyCmd is `mangosim exec-copy <dst> <binary> [-test.* ...]`, the
// `go test -exec` tool of a rebuild (execCopyName): go test runs it with the
// test binary it built as its first argument, and it copies those bytes to dst
// and exits 0, so no test runs. 0 copied; 2 could not (go test reports the
// tool's failure, and the rebuild reads it as a build error).
func execCopyCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "mangosim exec-copy: want <dst> <binary> (the go test -exec tool of a rebuild)")
		return 2
	}
	b, err := os.ReadFile(args[1])
	if err != nil {
		fmt.Fprintf(stderr, "mangosim exec-copy: %v\n", err)
		return 2
	}
	if err := os.WriteFile(args[0], b, 0o644); err != nil {
		fmt.Fprintf(stderr, "mangosim exec-copy: %v\n", err)
		return 2
	}
	return 0
}

// execRebuildStart is the stderr line before a rebuild's build: a build takes
// tens of seconds, and without the line it prints nothing while it runs. One
// line per directory built, each naming its directory.
func execRebuildStart(dir string) string {
	return fmt.Sprintf("no saved test binary matches; rebuilding it in %s\n", dir)
}

// execRebuildMismatch is the one sentence a refusal gains when a rebuild was
// tried and its sha256 differed from the trace's: what differs is something a
// build reads that the trace does not carry.
func execRebuildMismatch() string {
	return "\na rebuilt binary whose sha256 differs means the checkout, the Go version, the build flags or the `mangosim env` (its -std) differ from the recording, or the recording ran a `go test -c` binary: replay from the trace's commit, with the recording's Go version and `mangosim env`, and put the build flags the recording used in GOFLAGS, which `mangosim env` keeps"
}

// execRebuildNote is the one stderr line a rebuild accepted for its sha256
// prints. The replay, shrink or report then goes ahead exactly as with the
// saved binary: stdout, verdicts and exit codes are that run's.
func execRebuildNote(dir string) string {
	return fmt.Sprintf("rebuilt the test binary from %s: its sha256 matches the trace\n", dir)
}

// execAcceptWasm loads wasm and returns its Module with the guest_sha256 a
// header of these bytes would record. It is the one acceptance check of a
// candidate or rebuilt test binary (host.ModuleHashes: one Load, one header
// per set of bytes), and its caller compares got with the trace's
// GuestSHA256, so a binary is never taken on its name or path, and no caller
// hashes a module again.
func execAcceptWasm(data []byte, h host.Header, model disk.Model) (m *host.Module, got string) {
	m = host.Load(data)
	return m, host.NewModuleHeader(m, h.Seed, h.Args, model).GuestSHA256
}

// execRebuildSets is what execBuildWasm builds with when the shell's
// mangosim env is not in force: the sets of a default eval, plus the
// recorded sched set (Header.Sched is present exactly when the binary was
// built with it, writeExecTrace), and whether the compat overlay applies at
// all: the trace records what the binary was built with in Exec["compat"],
// and a build recorded as "none" must not be rebuilt with one. The rest of
// what can differ (-std none or a non-default list, -tags given on the go
// test command line) is recorded nowhere a rebuild reads, so such a rebuild
// hashes to other bytes and is refused on them, never replayed.
func execRebuildSets(h host.Header) ([]stdoverlay.Set, bool, error) {
	sets, err := stdSets(defaultStd)
	if err != nil {
		return nil, false, err
	}
	if h.Sched != "" {
		s, ok := stdoverlay.Lookup("sched")
		if !ok {
			return nil, false, fmt.Errorf("the sched set is missing from the overlay table (trace header sched %q)", h.Sched)
		}
		sets = append(sets, s)
	}
	return sets, h.Exec["compat"] != "none", nil
}

// execRebuildDirs lists the package directories a rebuild tries, in order and
// without a duplicate: the same directory under two spellings is one build,
// so the dedupe key is the resolved path (EvalSymlinks, the cleaned absolute
// path when that fails). The candidates are execDirCandidates' — dirPath,
// replay's -dir, alone when given; then the recorded directory and the
// module-relative path around the working directory and the trace — and only
// the ones that exist: a recorded directory whose code has moved on must not
// stop the fresh checkout around the working directory from being tried too
// (the caller hashes what each builds and takes the first that matches).
func execRebuildDirs(file string, h host.Header, dirPath string) []string {
	cands, _ := execDirCandidates(file, h, dirPath)
	var dirs []string
	seen := map[string]bool{}
	for _, d := range cands {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			continue
		}
		key, err := filepath.Abs(d)
		if err != nil {
			key = filepath.Clean(d)
		}
		if r, err := filepath.EvalSymlinks(key); err == nil {
			key = r
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		dirs = append(dirs, d)
	}
	return dirs
}

// execBuildWasm builds a recorded exec run's test binary again in the package
// directory dir and returns its bytes. It runs
// `go test -count=1 -vet=off -exec '<mangosim> exec-copy <tmp>' .` there,
// without a shell — the build of a recording's
// `go test -exec 'mangosim exec'` (execCopyName), so the same bytes. -count=1
// so a cached test result cannot skip the -exec tool and leave no binary to
// copy; measured on go1.27.3 a -exec run always ran its tool again, flag or
// no flag (vm-52, tl-spike-cache.sh), so the flag is insurance against the go
// command's result cache, not a measured requirement, and
// -vet=off because a vet finding fails a build whose bytes are fine (the
// recording may have run with vet off; the hash check, not vet, decides).
// The environment is the one the shell holds when a mangosim env is in force
// there (MANGOSIM_ENV_GOFLAGS; the go command is the shadow GOROOT's when
// that env put one in force), and otherwise what `mangosim env` computes for
// the directory (computeEnv with execRebuildSets: the default -std sets, the
// recorded sched set and the compat overlay of the recorded build). Either
// way GOOS and GOARCH are pinned to the recorded wasip1 build, last in the
// environment. The build writes only into a temporary directory that is
// removed before the call returns; the go command itself may write go.mod or
// go.sum (-mod=mod of the compat overlay), as the recording's own build did.
// A failed build is an error whose message is the build's first error line;
// the caller refuses with it (nothing is replayed).
func execBuildWasm(dir string, h host.Header) ([]byte, error) {
	// computeEnv and the go command take the directory from the working
	// directory, so this process works in the package directory for the
	// build and puts the old one back afterwards. A replay is
	// single-threaded up to here (no run has started), so nothing else is
	// reading the old working directory.
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(dir); err != nil {
		return nil, fmt.Errorf("no rebuild: %v", err)
	}
	defer func() { _ = os.Chdir(wd) }()
	tmp, err := os.MkdirTemp("", execRebuildDirPrefix)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	out := filepath.Join(tmp, "test.wasm")
	var goCmd string
	var kvs []string
	if os.Getenv(envGoflagsVar) != "" {
		// The shell's mangosim env is in force: build with the environment as
		// it stands, the way the recording was built (an eval exported
		// GOFLAGS, GOROOT, GOWORK and PATH). The go command is the shadow
		// GOROOT's when that env put one in force.
		goCmd = "go"
		if root := os.Getenv(envGorootVar); root != "" && os.Getenv("GOROOT") == root {
			goCmd = filepath.Join(root, "bin", "go")
		}
	} else {
		sets, withCompat, err := execRebuildSets(h)
		if err != nil {
			return nil, err
		}
		e, err := computeEnv(sets, "", withCompat, "", compat.Settings{})
		if err != nil {
			return nil, fmt.Errorf("no rebuild: %v", err)
		}
		kvs, goCmd = e.kvs, e.goCmd
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("no rebuild: %v", err)
	}
	cmd := exec.Command(goCmd, "test", "-count=1", "-vet=off", "-exec", shellQuote(self)+" "+execCopyName+" "+shellQuote(out), ".")
	cmd.Env = append(append(os.Environ(), kvs...), "GOOS=wasip1", "GOARCH=wasm")
	b, cerr := cmd.CombinedOutput()
	if cerr != nil {
		return nil, fmt.Errorf("rebuilt from %s: %s", dir, execBuildErrLine(b))
	}
	data, err := os.ReadFile(out)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("rebuilt from %s: the build produced no test binary (a package with no test files?): %s", dir, execBuildErrLine(b))
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// execBuildErrLine is the first error line of a failed rebuild build's
// output: the first line that is neither blank, a "# package" banner, a
// "go: downloading" progress line, nor a go test verdict ("FAIL" or
// "FAIL\t<pkg> [build failed]"). Output with no
// such line gives its first non-blank line (a flag error, say), and output
// with none at all gives a fixed note, so the refusal's rebuild entry always
// names something.
func execBuildErrLine(b []byte) string {
	first := ""
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if first == "" {
			first = l
		}
		if strings.HasPrefix(l, "#") || strings.HasPrefix(l, "go: downloading ") || l == "FAIL" || strings.HasPrefix(l, "FAIL\t") {
			continue
		}
		return l
	}
	if first == "" {
		return "the go command printed nothing"
	}
	return first
}
