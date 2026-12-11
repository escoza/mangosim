package host

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// TestHostVersionOfAGitBuild: a binary built by `go build -buildvcs=true`
// inside a git checkout reports that checkout's commit as HostVersion: the
// whole vcs.revision for a clean tree, "<rev>+dirty" after a tracked file
// changes, and BuildRev when it is linked in. This is the only end-to-end
// cover of the HostVersion wrapper: a test binary carries no vcs stamp
// (TestHostVersionTestBinary), so a wrapper that dropped the build info
// would pass every other test, while every trace header records the wrong
// host identity.
//
// The fixture builds its own main in a git repo in t.TempDir(), offline
// against the module cache (GOPROXY=off, GOWORK=off) with a replace onto
// this gosim2 directory. git is required: the test fails, never skips,
// when it is not on PATH.
//
// Every command the fixture runs, git and go alike, gets one scrubbed
// environment (fixtureEnv below), the way scripts/export_lib.sh's
// export_git runs git: every GIT_* variable of the caller is dropped — git
// exports absolute GIT_DIR and GIT_INDEX_FILE to the hooks it runs in a
// worktree, so a hook or wrapper around `go test` could otherwise steer the
// fixture's git init/add/commit, and the `go build` after it, into the
// caller's repository — with GIT_CONFIG_NOSYSTEM=1 and
// GIT_CONFIG_GLOBAL=/dev/null, so no system, global or XDG git config of
// the caller (a core.hooksPath, an init.templateDir, an identity) is read,
// and GIT_CEILING_DIRECTORIES over the fixture dir, so git discovers no
// repository above it. HOME is kept: the offline build reads its module and
// build caches under it. The fixture runs with the caller's environment
// poisoned at the three channels that steer git: GIT_DIR and GIT_INDEX_FILE
// name a second throwaway repo (the victim), and XDG_CONFIG_HOME names a
// config that plants a pre-commit hook. The victim must come out byte for
// byte as it went in — its HEAD, its tree, its index file — and neither
// hook may have run.
//
// Wall time on a warm module and build cache: about 2 s.
func TestHostVersionOfAGitBuild(t *testing.T) {
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	gitcmd, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is required to build a checkout with a vcs stamp, and it is not on PATH: %v", err)
	}
	hostDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	gosim2Dir := filepath.Dir(hostDir)
	dir := t.TempDir()

	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := os.ReadFile(filepath.Join(gosim2Dir, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	write("go.mod", "module hvprobe\n\ngo 1.26.0\n\nrequire go.escoza.com/mangosim v0.0.0\n\nreplace go.escoza.com/mangosim => "+gosim2Dir+"\n")
	write("go.sum", string(sum))
	write(".gitignore", "hv\n") // the build output must not mark the tree dirty
	main := func(comment string) string {
		return "package main\n\nimport (\n\t\"fmt\"\n\n\t\"go.escoza.com/mangosim/host\"\n)\n\n" + comment + "func main() { fmt.Println(host.HostVersion()) }\n"
	}

	// fixtureEnv: the one environment every command of this fixture runs
	// in. See the test comment for what it keeps out and why.
	fixtureEnv := func() []string {
		env := make([]string, 0, len(os.Environ())+3)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "GIT_") {
				continue
			}
			env = append(env, kv)
		}
		return append(env,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CEILING_DIRECTORIES="+filepath.Dir(dir),
		)
	}

	// run builds or runs a command in the dir in, returning its stdout and
	// failing the test with the combined output on error. extraEnv is
	// appended after the scrub, so it cannot re-add a GIT_* name.
	run := func(name, in string, extraEnv []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = in
		cmd.Env = append(fixtureEnv(), extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	build := func(vcs bool, extra ...string) {
		t.Helper()
		args := append([]string{"build", "-o", "hv"}, extra...)
		if vcs {
			args = append(args, "-buildvcs=true")
		} else {
			args = append(args, "-buildvcs=false")
		}
		run(gocmd, dir, []string{"GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off"}, append(args, ".")...)
	}
	version := func() string {
		t.Helper()
		return run(filepath.Join(dir, "hv"), dir, nil)
	}
	git := func(args ...string) string {
		t.Helper()
		return run(gitcmd, dir, nil, args...)
	}

	// The victim: a second throwaway repo, made and read only through the
	// scrubbed environment, so the snapshots below hold whatever the poison
	// does. Its commit runs before the hook and the poison exist.
	victim := filepath.Join(t.TempDir(), "victim")
	vgitDir := filepath.Join(victim, ".git")
	vindex := filepath.Join(vgitDir, "index")
	hookMark := filepath.Join(victim, "hook-marker")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "keep.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vgit := func(args ...string) string {
		t.Helper()
		return run(gitcmd, victim, nil, args...)
	}
	vgit("init", "-q")
	vgit("add", "-A")
	vgit("-c", "user.name=x", "-c", "user.email=x@x", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "victim")
	vhead := vgit("rev-parse", "HEAD")
	vtree := vgit("ls-files", "-s")
	vindexBefore, err := os.ReadFile(vindex)
	if err != nil {
		t.Fatal(err)
	}
	// A pre-commit hook in the victim itself: the channel a wrapper around
	// `go test` would steer the fixture's commit through, since git looks a
	// steered commit's hooks up under the GIT_DIR it was handed. It writes
	// a marker the assertions below refuse to find.
	hook := "#!/bin/sh\nprintf ran >> '" + hookMark + "'\n"
	if err := os.MkdirAll(filepath.Join(vgitDir, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vgitDir, "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}

	// A second hook through the config channel: a scratch XDG_CONFIG_HOME
	// whose git/config sets core.hooksPath to a directory holding a
	// pre-commit hook — the file GIT_CONFIG_GLOBAL=/dev/null replaces.
	xdg := filepath.Join(t.TempDir(), "xdg")
	xdgHooks := filepath.Join(xdg, "hooks")
	cfgMark := filepath.Join(xdg, "hook-marker")
	if err := os.MkdirAll(xdgHooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(xdg, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[core]\n\thooksPath = " + xdgHooks + "\n"
	if err := os.WriteFile(filepath.Join(xdg, "git", "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	hook2 := "#!/bin/sh\nprintf ran >> '" + cfgMark + "'\n"
	if err := os.WriteFile(filepath.Join(xdgHooks, "pre-commit"), []byte(hook2), 0o755); err != nil {
		t.Fatal(err)
	}

	// The poison, set for the rest of the test: the caller's environment a
	// leak would exploit. GIT_DIR and GIT_INDEX_FILE name the victim;
	// XDG_CONFIG_HOME names the config with the second hook — it reaches
	// every fixture command even scrubbed, but GIT_CONFIG_GLOBAL=/dev/null
	// closes the file it would be read from.
	t.Setenv("GIT_DIR", vgitDir)
	t.Setenv("GIT_INDEX_FILE", vindex)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	// Prime the module files outside git first: -mod=mod adds the
	// requirements and sums to go.mod and go.sum, and a build that changed
	// them after the commit would stamp the tree dirty.
	write("main.go", main(""))
	build(false)
	git("init", "-q")
	git("add", "-A")
	git("-c", "user.name=x", "-c", "user.email=x@x", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "fixture")
	head := git("rev-parse", "HEAD")

	// clean: the whole commit, not a prefix.
	build(true)
	if got := version(); got != head {
		t.Errorf("clean build: HostVersion() = %q, want the commit %q", got, head)
	}

	// dirty: a tracked edit after the commit, with the build output ignored.
	write("main.go", main("// a tracked edit after the commit\n"))
	build(true)
	if got, want := version(), head+"+dirty"; got != want {
		t.Errorf("dirty build: HostVersion() = %q, want %q", got, want)
	}

	// BuildRev wins over the vcs revision.
	build(true, "-ldflags=-X go.escoza.com/mangosim/host.BuildRev=r123")
	if got := version(); got != "r123" {
		t.Errorf("BuildRev build: HostVersion() = %q, want r123", got)
	}

	// The victim is byte for byte as it went in: its HEAD, its tree, its
	// index file; and neither hook wrote its marker.
	if got := vgit("rev-parse", "HEAD"); got != vhead {
		t.Errorf("the caller's git steering reached the fixture: the victim's HEAD is now %q, want the snapshot %q", got, vhead)
	}
	if got := vgit("ls-files", "-s"); got != vtree {
		t.Errorf("the caller's git steering reached the fixture: the victim's tree is now\n%s\nwant the snapshot\n%s", got, vtree)
	}
	vindexAfter, err := os.ReadFile(vindex)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(vindexAfter, vindexBefore) {
		t.Errorf("the caller's git steering reached the fixture: the victim's index file changed (%d bytes, was %d)", len(vindexAfter), len(vindexBefore))
	}
	for _, m := range []string{hookMark, cfgMark} {
		if _, err := os.Stat(m); err == nil {
			t.Errorf("the caller's git steering reached the fixture: a pre-commit hook ran and wrote %s", m)
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}
