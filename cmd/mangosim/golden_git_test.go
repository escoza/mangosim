package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGoldenGitProblems pins the golden test's git guard on a scratch repo:
// a golden under an ignored build/ directory and an untracked golden are
// both reported, a tracked one is not, and outside a work tree the guard
// reports nothing. The whole case runs under a hook's three variables, naming a decoy repository that must stay as built.
func TestGoldenGitProblems(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git:", err)
	}
	decoy, head := newHookRepo(t, "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE")
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		c.Env = scratchGitEnv()
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	write := func(rel string) {
		t.Helper()
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write(".gitignore")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("build/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(repo, "golden")
	write("golden/main/help")
	write("golden/build/clean")
	write("golden/mangosim-build/clean")
	git("add", ".gitignore", "golden/main/help")
	git("commit", "-q", "-m", "x")
	write("golden/main/new") // untracked

	probs := goldenGitProblems(t, dir, []string{"build/clean", "mangosim-build/clean", "main/help", "main/new"})
	all := strings.Join(probs, "\n")
	for _, want := range []string{"build/clean is git-ignored", "mangosim-build/clean is not tracked", "main/new is not tracked"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "main/help") || strings.Contains(all, "mangosim-build/clean is git-ignored") {
		t.Errorf("tracked, not ignored goldens reported:\n%s", all)
	}

	// Outside a work tree: nothing to check, no failure. The ceiling hides the scratch repo from its own subdirectory.
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", repo)
	if p := goldenGitProblems(t, sub, []string{"main/help"}); p != nil {
		t.Errorf("outside a work tree: %v", p)
	}
	assertHookRepoUntouched(t, decoy, head)
}
