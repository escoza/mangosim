package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// xsysGuestTest runs under mangosim exec: it calls unix.Stat, Lstat and Fstat on
// a regular file and a directory and checks the S_IFMT bits, which the wasip1
// syscall.Stat_t keeps in Filetype and not in Mode. (No symlink: the host
// does not implement path_symlink and would end the guest as unsupported;
// the S_IFLNK mapping is checked in compat's TestXsysStatMapsEveryFiletype.)
const xsysGuestTest = `package xsysprobe

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStatFileTypes(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "d")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path string
		stat       uint32 // wanted file type of Stat
		lstat      uint32 // and of Lstat
	}{
		{"file", file, unix.S_IFREG, unix.S_IFREG},
		{"dir", sub, unix.S_IFDIR, unix.S_IFDIR},
	} {
		var st, lst unix.Stat_t
		if err := unix.Stat(c.path, &st); err != nil {
			t.Fatalf("%s: Stat: %v", c.name, err)
		}
		if err := unix.Lstat(c.path, &lst); err != nil {
			t.Fatalf("%s: Lstat: %v", c.name, err)
		}
		if got := st.Mode & unix.S_IFMT; got != c.stat {
			t.Errorf("%s: Stat type %#x, want %#x", c.name, got, c.stat)
		}
		if got := lst.Mode & unix.S_IFMT; got != c.lstat {
			t.Errorf("%s: Lstat type %#x, want %#x", c.name, got, c.lstat)
		}
		if st.Mode&0o777 == 0 {
			t.Errorf("%s: Stat mode %#o has no permission bits", c.name, st.Mode)
		}
		f, err := os.Open(c.path)
		if err != nil {
			t.Fatal(err)
		}
		var fst unix.Stat_t
		err = unix.Fstat(int(f.Fd()), &fst)
		f.Close()
		if err != nil {
			t.Fatalf("%s: Fstat: %v", c.name, err)
		}
		if got := fst.Mode & unix.S_IFMT; got != c.stat {
			t.Errorf("%s: Fstat type %#x, want %#x", c.name, got, c.stat)
		}
	}
	var st unix.Stat_t
	if err := unix.Stat(file, &st); err != nil || st.Size != 1 {
		t.Errorf("file: err %v size %d", err, st.Size)
	}
}
`

// TestExecXsysStatFileTypes: a guest that imports golang.org/x/sys/unix
// through the any-version overlay sees the file type in Stat_t.Mode, as on
// Linux: S_IFMT is S_IFREG or S_IFDIR, from Stat, Lstat and Fstat.
func TestExecXsysStatFileTypes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds x/sys for wasip1")
	}
	const ver = "v0.49.0"
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(strings.TrimSpace(string(out)), "cache", "download", "golang.org", "x", "sys", "@v", ver+".info")
	if _, err := os.Stat(info); err != nil {
		t.Skipf("golang.org/x/sys@%s is not in the module cache", ver)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":       "module xsysprobe\n\ngo 1.24\n\nrequire golang.org/x/sys " + ver + "\n",
		"stat_test.go": xsysGuestTest,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	p := compat.Prepare("go", dir, "", t.TempDir())
	if p.Note != "" || len(p.Applied) != 1 || p.Applied[0].Path != "golang.org/x/sys" {
		t.Fatalf("compat.Prepare: %+v", p)
	}
	wasm := filepath.Join(t.TempDir(), "pkg.test.wasm")
	args := append(append([]string{"test", "-c", "-o", wasm}, p.Flags()...), ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %v\n%s", err, b)
	}
	rc, so, rep := runExec(t, syscallStubDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2", "MANGOSIM_J": "2"})
	if got := classes(rep)["TestStatFileTypes"]; got != rollStablePass || rc != 0 {
		t.Errorf("TestStatFileTypes: %q rc %d, want %q\n%s", got, rc, rollStablePass, so)
	}
}
