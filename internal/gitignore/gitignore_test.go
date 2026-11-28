package gitignore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// put writes a file of content s with mode perm, and makes the directories it needs.
func put(t *testing.T, p, s string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), perm); err != nil {
		t.Fatal(err)
	}
}

// TestWriteMade: a directory that is missing, or there without a .gitignore,
// ends with a regular .gitignore file holding exactly the one line "*", and a
// second Write changes nothing.
func TestWriteMade(t *testing.T) {
	for _, c := range []struct {
		name string
		make bool // the directory is there before Write
	}{
		{"missing directory", false},
		{"existing directory", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "mangosim-out", "nested")
			if c.make {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := Write(dir); err != nil {
					t.Fatalf("Write(%s) = %v", dir, err)
				}
				gi := filepath.Join(dir, ".gitignore")
				fi, err := os.Lstat(gi)
				if err != nil || !fi.Mode().IsRegular() {
					t.Fatalf(".gitignore after Write: %v, %v", fi, err)
				}
				if b, err := os.ReadFile(gi); err != nil || string(b) != "*\n" {
					t.Errorf(".gitignore = %q, %v; want \"*\\n\"", b, err)
				}
			}
		})
	}
}

// TestWriteMode: the .gitignore Write makes has mode 0o644, as the umask
// leaves it. A reference file made with 0o777 shows what the umask removes
// here, so the row holds under any umask.
func TestWriteMode(t *testing.T) {
	tmp := t.TempDir()
	ref := filepath.Join(tmp, "ref")
	if err := os.WriteFile(ref, nil, 0o777); err != nil {
		t.Fatal(err)
	}
	rfi, err := os.Stat(ref)
	if err != nil {
		t.Fatal(err)
	}
	umask := os.FileMode(0o777) &^ rfi.Mode().Perm()
	dir := filepath.Join(tmp, "mangosim-out")
	if err := Write(dir); err != nil {
		t.Fatalf("Write = %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if want := os.FileMode(0o644) &^ umask; fi.Mode().Perm() != want {
		t.Errorf(".gitignore mode = %o; want %o (0o644 as umask %o leaves it)", fi.Mode().Perm(), want, umask)
	}
}

// TestWriteKeeps: a .gitignore that is already there is never touched, whatever
// it is: a user's rules, an empty file (the opt-out), a directory of that name,
// a link to a file, a broken link and a link to itself. Each row would end
// differently under a Write that overwrites, follows links, or writes through
// a broken one.
func TestWriteKeeps(t *testing.T) {
	target := filepath.Join(t.TempDir(), "elsewhere", "rules")
	put(t, target, "build/\n", 0o644)
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, dir string) // makes dir and its .gitignore
		check func(t *testing.T, dir string) // what must still hold afterwards
	}{
		{"a user's file", func(t *testing.T, dir string) {
			put(t, filepath.Join(dir, ".gitignore"), "keep/\n", 0o600)
		}, func(t *testing.T, dir string) {
			b, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
			if err != nil || string(b) != "keep/\n" {
				t.Errorf(".gitignore = %q, %v; want the user's \"keep/\\n\"", b, err)
			}
		}},
		{"an empty file", func(t *testing.T, dir string) {
			put(t, filepath.Join(dir, ".gitignore"), "", 0o644)
		}, func(t *testing.T, dir string) {
			if fi, err := os.Lstat(filepath.Join(dir, ".gitignore")); err != nil || fi.Size() != 0 {
				t.Errorf(".gitignore size %d, %v; want the empty file kept", fi.Size(), err)
			}
		}},
		{"a directory of that name", func(t *testing.T, dir string) {
			put(t, filepath.Join(dir, ".gitignore", "note"), "mine\n", 0o644)
		}, func(t *testing.T, dir string) {
			fi, err := os.Lstat(filepath.Join(dir, ".gitignore"))
			if err != nil || !fi.IsDir() {
				t.Errorf(".gitignore is no longer a directory: %v, %v", fi, err)
			}
			if b, err := os.ReadFile(filepath.Join(dir, ".gitignore", "note")); err != nil || string(b) != "mine\n" {
				t.Errorf(".gitignore/note = %q, %v", b, err)
			}
		}},
		{"a link to a file", func(t *testing.T, dir string) {
			if err := os.Symlink(target, filepath.Join(dir, ".gitignore")); err != nil {
				t.Skip("no symlinks:", err)
			}
		}, func(t *testing.T, dir string) {
			if fi, err := os.Lstat(filepath.Join(dir, ".gitignore")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf(".gitignore is no longer a link: %v, %v", fi, err)
			}
			if b, err := os.ReadFile(target); err != nil || string(b) != "build/\n" {
				t.Errorf("the link's target = %q, %v; want \"build/\\n\"", b, err)
			}
		}},
		{"a broken link", func(t *testing.T, dir string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "nosuch"), filepath.Join(dir, ".gitignore")); err != nil {
				t.Skip("no symlinks:", err)
			}
		}, func(t *testing.T, dir string) {
			link, err := os.Readlink(filepath.Join(dir, ".gitignore"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the broken link's target now exists (err %v)", err)
			}
		}},
		{"a link to itself", func(t *testing.T, dir string) {
			if err := os.Symlink(".gitignore", filepath.Join(dir, ".gitignore")); err != nil {
				t.Skip("no symlinks:", err)
			}
		}, func(t *testing.T, dir string) {
			if fi, err := os.Lstat(filepath.Join(dir, ".gitignore")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf(".gitignore is no longer a link to itself: %v, %v", fi, err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "mangosim-out")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			c.setup(t, dir)
			if err := Write(dir); err != nil {
				t.Fatalf("Write = %v; want the file kept and no error", err)
			}
			c.check(t, dir)
		})
	}
}

// TestWriteRefused: the file system's refusals are errors that start with
// "gitignore:" and name the path: a dir that is a file (it cannot be made or
// hold a child), and, for a user the permissions apply to, a directory that
// cannot be written to.
func TestWriteRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mangosim-out")
	put(t, dir, "i am a file\n", 0o644)
	err := Write(dir)
	if err == nil || !strings.HasPrefix(err.Error(), "gitignore: make ") || !strings.Contains(err.Error(), dir) {
		t.Errorf("Write of a file = %v; want a \"gitignore: make <dir>\" error", err)
	}
	if b, rerr := os.ReadFile(dir); rerr != nil || string(b) != "i am a file\n" {
		t.Errorf("the file changed: %q, %v", b, rerr)
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes into a 0o555 directory: no case")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	err = Write(locked)
	if err == nil || !strings.HasPrefix(err.Error(), "gitignore: write ") || !strings.Contains(err.Error(), filepath.Join(locked, ".gitignore")) {
		t.Errorf("Write into a 0o555 directory = %v; want a \"gitignore: write <file>\" error", err)
	}
}
