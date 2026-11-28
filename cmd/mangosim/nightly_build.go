package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"go.escoza.com/mangosim/nightly"
)

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// execIn executes name args in dir and returns its combined output.
func execIn(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}

// fetchUpstream makes dir a checkout of repo at ref and returns the resolved
// commit and its subject line. ref is a full commit sha (pinned) or a branch
// or tag name (tracking). The clone is kept between nights, so a night costs
// a fetch.
func fetchUpstream(ctx context.Context, repo, ref, dir string) (commit, subject string, err error) {
	git := func(args ...string) (string, error) {
		out, err := execIn(ctx, dir, []string{"GIT_TERMINAL_PROMPT=0"}, "git", args...)
		return strings.TrimSpace(out), err
	}
	if _, serr := os.Stat(filepath.Join(dir, ".git")); serr != nil {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", "", err
		}
		if out, err := execIn(ctx, filepath.Dir(dir), []string{"GIT_TERMINAL_PROMPT=0"}, "git", "clone", "--no-checkout", "--quiet", "--", repo, dir); err != nil {
			return "", "", fmt.Errorf("git clone %s: %v\n%s", repo, err, out)
		}
	} else {
		if out, err := git("remote", "set-url", "origin", repo); err != nil {
			return "", "", fmt.Errorf("git remote set-url: %v\n%s", err, out)
		}
		if out, err := git("fetch", "--quiet", "--tags", "--force", "origin", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
			return "", "", fmt.Errorf("git fetch %s: %v\n%s", repo, err, out)
		}
	}
	resolve := func() string {
		for _, cand := range []string{"origin/" + ref, ref} {
			if out, err := git("rev-parse", "--verify", "--quiet", cand+"^{commit}"); err == nil && shaRE.MatchString(out) {
				return out
			}
		}
		return ""
	}
	commit = resolve()
	if commit == "" && shaRE.MatchString(ref) { // a pinned commit that no branch reaches
		if out, err := git("fetch", "--quiet", "origin", ref); err != nil {
			return "", "", fmt.Errorf("git fetch origin %s: %v\n%s", ref, err, out)
		}
		commit = resolve()
	}
	if commit == "" {
		return "", "", fmt.Errorf("upstream ref %q not found in %s", ref, repo)
	}
	if out, err := git("checkout", "--quiet", "--detach", "--force", commit); err != nil {
		return "", "", fmt.Errorf("git checkout %s: %v\n%s", commit, err, out)
	}
	if out, err := git("clean", "-fdxq"); err != nil {
		return "", "", fmt.Errorf("git clean: %v\n%s", err, out)
	}
	subject, _ = git("log", "-1", "--format=%s", commit)
	return commit, subject, nil
}

// buildGuest builds the guest wasm per the config's recipe, with the upstream
// module replaced by the checkout, into out. It writes build.mod and build.sum
// next to out (the recipe's inputs). On failure the error carries the tail of
// the compiler output.
func buildGuest(ctx context.Context, cfg *nightly.Config, root, checkout, out string) error {
	base := filepath.Join(root, cfg.Build.BaseModfile)
	dir := filepath.Dir(out)
	mod := filepath.Join(dir, "build.mod")
	b, err := os.ReadFile(base)
	if err != nil {
		return err
	}
	if err := os.WriteFile(mod, b, 0o644); err != nil {
		return err
	}
	if sum, err := os.ReadFile(strings.TrimSuffix(base, ".mod") + ".sum"); err == nil {
		if err := os.WriteFile(filepath.Join(dir, "build.sum"), sum, 0o644); err != nil {
			return err
		}
	}
	co, err := filepath.Abs(checkout)
	if err != nil {
		return err
	}
	if o, err := execIn(ctx, root, nil, "go", "mod", "edit", "-modfile="+mod, "-replace="+cfg.Upstream.Module+"="+co); err != nil {
		return fmt.Errorf("go mod edit: %v\n%s", err, tail(o, 30))
	}
	args := []string{"build", "-trimpath", "-buildvcs=false", "-mod=mod", "-modfile=" + mod}
	if len(cfg.Build.Tags) > 0 {
		args = append(args, "-tags", strings.Join(cfg.Build.Tags, ","))
	}
	args = append(args, "-o", out, cfg.Build.Package)
	if o, err := execIn(ctx, root, []string{"GOOS=wasip1", "GOARCH=wasm"}, "go", args...); err != nil {
		return fmt.Errorf("go build (GOOS=wasip1): %v\n%s", err, tail(o, 40))
	}
	return nil
}

// tail is the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
