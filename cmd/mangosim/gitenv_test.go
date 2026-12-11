package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// scratchGitEnv is the environment of a git command that must act on the
// repository its own directory names (cmd.Dir, -C), never on the caller's:
// the process environment minus every GIT_* variable, with the user's and the
// system's git config switched off. Each of GIT_DIR, GIT_WORK_TREE and
// GIT_INDEX_FILE (what a hook or a wrapper exports) alone redirects git.
func scratchGitEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GIT_") {
			env = append(env, e)
		}
	}
	return append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}

// TestScratchGitEnv pins the filter itself: the hook rows of
// TestScratchGitIgnoresHookEnv also pass for a helper that dropped the whole environment.
func TestScratchGitEnv(t *testing.T) {
	wantGit := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	for _, c := range []struct {
		name string
		env  []string
	}{
		{"none", nil},
		{"inherited-config", []string{"GIT_CONFIG_GLOBAL=/nonexistent/gitconfig", "GIT_CONFIG_NOSYSTEM=0"}},
		{"inherited-config-count", []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=ges"}},
		{"inherited-config-parameters", []string{"GIT_CONFIG_PARAMETERS='user.name'='ges'"}},
		{"other-git", []string{"GIT_GES=1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("GES_KEPT", "1")
			for _, kv := range c.env {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					t.Fatalf("%q is not key=value", kv)
				}
				t.Setenv(k, v)
			}
			var gotGit []string
			kept := 0
			for _, e := range scratchGitEnv() {
				if strings.HasPrefix(e, "GIT_") {
					gotGit = append(gotGit, e)
				}
				if e == "GES_KEPT=1" {
					kept++
				}
			}
			if !reflect.DeepEqual(gotGit, wantGit) {
				t.Errorf("scratchGitEnv() GIT_ entries = %q, want %q", gotGit, wantGit)
			}
			if kept != 1 {
				t.Errorf("scratchGitEnv() has GES_KEPT=1 %d times, want exactly once", kept)
			}
		})
	}
}

// gitRead runs git in dir with scratchGitEnv, whatever GIT_* variables the
// test holds and whatever gitIn does, and returns its trimmed output; it fails t when git does.
func gitRead(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = scratchGitEnv()
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, b)
	}
	return strings.TrimSpace(string(b))
}

// newHookRepo builds, with gitIn and before any GIT_* variable names it, the
// decoy that stands in for the repository a git hook runs in (a developer's checkout): a scratch repository with one
// commit. It then exports vars (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE), each naming the decoy, for the rest of the
// test, and returns the decoy's work tree and its HEAD.
func newHookRepo(t *testing.T, vars ...string) (dir, head string) {
	t.Helper()
	dir = t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "first")
	for _, v := range vars {
		switch v {
		case "GIT_DIR":
			t.Setenv(v, filepath.Join(dir, ".git"))
		case "GIT_WORK_TREE":
			t.Setenv(v, dir)
		case "GIT_INDEX_FILE":
			t.Setenv(v, filepath.Join(dir, ".git", "index"))
		default:
			t.Fatalf("%s is not one of the hook's variables", v)
		}
	}
	return dir, gitRead(t, dir, "rev-parse", "HEAD")
}

// assertHookRepoUntouched fails t when the decoy newHookRepo built in dir is not as it was built.
func assertHookRepoUntouched(t *testing.T, dir, head string) {
	t.Helper()
	if got := gitRead(t, dir, "rev-parse", "HEAD"); got != head {
		t.Errorf("the hook's repository: HEAD moved from %s to %s", head, got)
	}
	if got := gitRead(t, dir, "status", "--porcelain"); got != "" {
		t.Errorf("the hook's repository: status --porcelain printed %q", got)
	}
}

// TestScratchGitIgnoresHookEnv: with a hook's GIT_DIR, GIT_WORK_TREE or
// GIT_INDEX_FILE (each alone, and the three together) naming another
// repository, gitIn still acts on the directory it is given and leaves that
// repository as it was (inherited, GIT_DIR moves the commit there, GIT_INDEX_FILE rewrites its index).
func TestScratchGitIgnoresHookEnv(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git:", err)
	}
	for _, c := range []struct {
		name string
		vars []string
	}{
		{"GIT_DIR", []string{"GIT_DIR"}},
		{"GIT_WORK_TREE", []string{"GIT_WORK_TREE"}},
		{"GIT_INDEX_FILE", []string{"GIT_INDEX_FILE"}},
		{"all-three", []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			decoy, head := newHookRepo(t, c.vars...)
			fresh := t.TempDir()
			gitIn(t, fresh, "init", "-q", "-b", "main")
			os.WriteFile(filepath.Join(fresh, "b.txt"), []byte("b\n"), 0o644)
			gitIn(t, fresh, "add", ".")
			gitIn(t, fresh, "commit", "-q", "-m", "x")
			if _, err := os.Stat(filepath.Join(fresh, ".git")); err != nil {
				t.Errorf("the scratch repository: no .git in %s (%v)", fresh, err)
			}
			assertHookRepoUntouched(t, decoy, head)
		})
	}
}
