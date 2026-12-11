package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = scratchGitEnv()
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

// fetchUpstream follows a branch (a new commit upstream is picked up on the
// next fetch), pins a full sha even after the branch has moved on, and
// reports a ref that does not exist.
func TestFetchUpstream(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	up := t.TempDir()
	gitIn(t, up, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(up, "a.txt"), []byte("1"), 0o644)
	gitIn(t, up, "add", ".")
	gitIn(t, up, "commit", "-q", "-m", "first commit")
	c1 := gitIn(t, up, "rev-parse", "HEAD")

	dir := filepath.Join(t.TempDir(), "src")
	ctx := context.Background()
	got, subj, err := fetchUpstream(ctx, up, "main", dir)
	if err != nil || got != c1 || subj != "first commit" {
		t.Fatalf("branch: %q %q %v", got, subj, err)
	}

	os.WriteFile(filepath.Join(up, "a.txt"), []byte("2"), 0o644)
	gitIn(t, up, "commit", "-q", "-am", "second commit")
	c2 := gitIn(t, up, "rev-parse", "HEAD")
	if got, subj, err = fetchUpstream(ctx, up, "main", dir); err != nil || got != c2 || subj != "second commit" {
		t.Fatalf("tracking: want %s, got %q %q %v", c2, got, subj, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "2" {
		t.Fatalf("checkout is not at the new head: %q", b)
	}
	if got, _, err = fetchUpstream(ctx, up, c1, dir); err != nil || got != c1 {
		t.Fatalf("pinned: want %s, got %q %v", c1, got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "1" {
		t.Fatalf("checkout is not at the pinned commit: %q", b)
	}
	if _, _, err = fetchUpstream(ctx, up, "no-such-branch", dir); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing ref: %v", err)
	}
}
