package stdoverlay

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
)

// syscallProbe uses every name the syscall set adds.
const syscallProbe = `package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

func main() {
	var st syscall.Statfs_t
	var ru syscall.RawSockaddrUnix
	fmt.Println(syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB), syscall.Flock(3, syscall.LOCK_UN))
	fmt.Println(syscall.LOCK_SH, syscall.O_DIRECT, syscall.MSG_PEEK, syscall.MSG_DONTWAIT, syscall.EWOULDBLOCK == syscall.EAGAIN)
	fmt.Println(syscall.Statfs("/", &st), syscall.UnixRights(1, 2), unsafe.Sizeof(ru), unsafe.Sizeof(st))
	syscall.ForkLock.RLock()
	syscall.ForkLock.RUnlock()
	var fs syscall.Stat_t
	var rus syscall.Rusage
	l := syscall.Linger{Onoff: 1, Linger: 0}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Len: 1}
	fmt.Println(syscall.FcntlFlock(3, syscall.F_SETLK, &lk), lk.Whence, lk.Start, lk.Pid)
	fmt.Println(fs.Rdev, syscall.SetsockoptLinger(3, syscall.SOL_SOCKET, syscall.SO_LINGER, &l), syscall.Getrusage(syscall.RUSAGE_SELF, &rus), unsafe.Sizeof(l))
	fmt.Println(syscall.O_NONBLOCK, syscall.O_NDELAY, syscall.F_OK, syscall.X_OK, syscall.W_OK, syscall.R_OK)
	fmt.Println(syscall.Access("/", syscall.R_OK), syscall.Getpgrp())
	fmt.Println(syscall.Mkfifo("/f", 0o644))
}
`

// TestSyscallBuilds builds a program that uses every name of the syscall
// set, alone and together with every other set, for the running toolchain
// and every GOROOT in $STDOVERLAY_GOROOTS, and checks that the wasm's import
// section has the set's Imports.
func TestSyscallBuilds(t *testing.T) {
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{goroot}
	if v := os.Getenv("STDOVERLAY_GOROOTS"); v != "" {
		roots = append(roots, filepath.SplitList(v)...)
	}
	cases := []struct {
		name string
		sets []Set
	}{
		{"alone", []Set{Syscall}},
		{"all", []Set{Fastpath, Net, Exec, Syscall}},
	}
	for _, root := range roots {
		for _, c := range cases {
			t.Run(filepath.Base(root)+"/"+c.name, func(t *testing.T) {
				dir := t.TempDir()
				gobin := filepath.Join(root, "bin", "go")
				env, v := rootEnv(t, root)
				if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module probe\n\ngo "+v+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(syscallProbe), 0o644); err != nil {
					t.Fatal(err)
				}
				b, err := Write(Options{Go: gobin, Dir: dir, Env: env}, filepath.Join(dir, "ov"), c.sets...)
				if err != nil {
					t.Fatal(err)
				}
				out := filepath.Join(dir, "probe.wasm")
				cmd := exec.Command(b.Go, append(append([]string{"build", "-trimpath", "-o", out}, b.Flags()...), ".")...)
				cmd.Dir = dir
				cmd.Env = append(append(os.Environ(), env...), b.Env...)
				cmd.Env = append(cmd.Env, "GOOS=wasip1", "GOARCH=wasm")
				if o, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("build: %v\n%s", err, o)
				}
				wasm, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				checkImports(t, root, wasm, Syscall.Imports)
			})
		}
	}
}

// TestSyscallAddedFileRefused: the syscall set adds syscall/mangosim_wasip1.go,
// so a GOROOT in which that file exists (upstream grew it) is refused by
// Check and by Write, naming the file; a GOROOT without it passes.
func TestSyscallAddedFileRefused(t *testing.T) {
	root := fakeGoroot(t, Syscall)
	if err := Check(root, "go9.99", Syscall); err != nil {
		t.Fatalf("clean GOROOT: %v", err)
	}
	if !Syscall.Files[0].Added() {
		t.Fatal("syscall/mangosim_wasip1.go is not an added file")
	}
	if err := os.WriteFile(filepath.Join(root, "src", "syscall", "mangosim_wasip1.go"), []byte("package syscall\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := "go9.99: GOROOT/src/syscall/mangosim_wasip1.go exists"
	if err := Check(root, "go9.99", Syscall); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Check: %v, want %q", err, want)
	}
	out := filepath.Join(t.TempDir(), "ov")
	if _, err := WriteFor(Options{}, GoEnv{GOROOT: root, GOVERSION: "go9.99"}, out, Syscall); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("WriteFor: %v, want %q", err, want)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("%s written", out)
	}
}

// fakeFs is a syscall/fs_wasip1.go cut down to the type and function
// fixSyscall edits, with upstream's text (spelled out, not taken from
// syscallStatBlock, so that a wrong constant fails the tests).
const fakeFs = `package syscall

type Stat_t struct {
	Dev      uint64
	Ino      uint64
	Filetype uint8
	Nlink    uint64
	Size     uint64
	Atime    uint64
	Mtime    uint64
	Ctime    uint64

	Mode int

	// Uid and Gid are always zero on wasip1 platforms
	Uid uint32
	Gid uint32
}

func Fstat(fd int, st *Stat_t) error {
	errno := fd_filestat_get(int32(fd), unsafe.Pointer(st))
	setDefaultMode(st)
	return errnoErr(errno)
}

func setDefaultMode(st *Stat_t) {
	if st.Filetype == FILETYPE_DIRECTORY {
		st.Mode = 0700
	} else {
		st.Mode = 0600
	}
}
`

// TestFixSyscallStat: fixSyscall gives syscall/fs_wasip1.go the snippet's
// Stat_t (Rdev after Gid, past WASI's 64-byte filestat) in place of
// upstream's, and the lines that set Rdev (0, or 0x103 for a character
// device) at the top of setDefaultMode,
// for the fake file, the running toolchain's file and every GOROOT in
// $STDOVERLAY_GOROOTS; nothing else changes. It fails closed: either
// upstream text missing, twice, inside a longer line or changed, and a
// snippet without a final newline, are refused naming the file and the set.
func TestFixSyscallStat(t *testing.T) {
	const rel = "syscall/fs_wasip1.go"
	src, err := Source(Syscall, rel)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(src), "\tGid uint32\n\n\t// Rdev is set by setDefaultMode: 0, or 0x103 for a character device.\n\tRdev uint64\n}\n") {
		t.Errorf("snippet does not end in Rdev after Gid:\n%s", src)
	}
	block := fakeFs[strings.Index(fakeFs, "type Stat_t") : strings.Index(fakeFs, "func Fstat")-1]
	const mode = "func setDefaultMode(st *Stat_t) {\n"
	const zero = mode + "\tst.Rdev = 0 // mangosim syscall set: no device nodes on the simulated disk\n" +
		"\tif st.Filetype == FILETYPE_CHARACTER_DEVICE {\n" +
		"\t\tst.Rdev = 0x103 // the host's character devices are the null device and fds 0-2: Linux's /dev/null, 1:3\n" +
		"\t}\n"
	want := func(up string) string {
		return strings.Replace(strings.Replace(up, block, string(src), 1), mode, zero, 1)
	}
	ups := map[string]string{"fake": fakeFs}
	goroot, err := goenv.GOROOT()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{goroot}
	if v := os.Getenv("STDOVERLAY_GOROOTS"); v != "" {
		roots = append(roots, filepath.SplitList(v)...)
	}
	for _, r := range roots {
		b, err := os.ReadFile(filepath.Join(r, "src", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		ups[r] = string(b)
	}
	for name, up := range ups {
		got, err := fixSyscall(rel, []byte(up), src)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(got) != want(up) || strings.Count(string(got), "Rdev uint64") != 1 || strings.Count(string(got), "st.Rdev = 0 ") != 1 || strings.Count(string(got), "st.Rdev = 0x103") != 1 {
			t.Errorf("%s: fixSyscall is not upstream with the two edits:\n%s", name, got)
		}
	}

	for name, up := range map[string]string{
		"no type":          strings.Replace(fakeFs, block, "", 1),
		"type twice":       fakeFs + block,
		"type in comment":  strings.Replace(fakeFs, "type Stat_t", "// type Stat_t", 1),
		"new field":        strings.Replace(fakeFs, "\tGid uint32\n", "\tGid uint32\n\tBlksize int64\n", 1),
		"field renamed":    strings.Replace(fakeFs, "\tCtime    uint64\n", "\tCtim     uint64\n", 1),
		"no default mode":  strings.Replace(fakeFs, mode, "func setDefaultMode2(st *Stat_t) {\n", 1),
		"default twice":    fakeFs + mode + "}\n",
		"default indented": strings.Replace(fakeFs, mode, "\t"+mode, 1),
		"empty":            "",
	} {
		if _, err := fixSyscall(rel, []byte(up), src); err == nil || !strings.Contains(err.Error(), "build without the syscall overlay") || !strings.Contains(err.Error(), rel) {
			t.Errorf("%s: err %v, want a refusal naming %s and the syscall overlay", name, err, rel)
		}
	}
	for name, s := range map[string]string{"no newline": "type Stat_t struct{}", "empty": ""} {
		if _, err := fixSyscall(rel, []byte(fakeFs), []byte(s)); err == nil {
			t.Errorf("snippet %s: not refused", name)
		}
	}
	// Other files pass through; runtime.go's edit does not apply to an fs file.
	if got, err := fixSyscall("syscall/tables_wasip1.go", []byte(fakeFs), src); err != nil || !bytes.Equal(got, src) {
		t.Errorf("tables_wasip1.go: err %v, changed %v", err, !bytes.Equal(got, src))
	}
	if _, err := fixSyscall("runtime/runtime.go", []byte(fakeFs), []byte("x\n")); err == nil {
		t.Error("runtime/runtime.go given an fs file: not refused")
	}
}
