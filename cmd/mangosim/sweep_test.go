package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var planted = []string{"-bug", "nosync", "-mix", "power=1,powerall=2,kill=1", "-faults", "4", "-stop", "8s"}

// raftWasmDir is one temp dir holding the package's shared raft.wasm, removed
// by TestMain after the last test, like nightlyCache. Callers treat the file
// in it as read-only: every buildRaft caller passes the path to a command
// helper untouched, and the one caller that needs a writable copy
// (keepRaft) writes its own from the bytes.
var (
	raftWasmDirOnce sync.Once
	raftWasmDirPath string
)

func raftWasmDir() string {
	raftWasmDirOnce.Do(func() {
		d, err := os.MkdirTemp("", "mangosim-raft-wasm-")
		if err != nil {
			panic(err)
		}
		raftWasmDirPath = d
	})
	return raftWasmDirPath
}

// raftBuildMemo is the raft guest, built once per test process and keyed by
// raftBuildKey (the guest's source files plus the build env), so a test that
// edits either gets its own build. The mutex is held while the first caller
// builds; a caller that ends in Skip (under -short, before the lock) or Fatal
// leaves the memo empty (key ""), so every later caller builds — and skips or
// fails — on its own, the shape keepRaftGuest documents.
var raftBuildMemo struct {
	sync.Mutex
	key  string // sha256 of the guest's sources and the build env; "" = nothing built yet
	path string // the wasm's path under raftWasmDir(); read-only for callers
	wasm []byte // the wasm bytes read back from path
}

// raftBuildKey fingerprints the tree the real buildRaft builds from: the
// module's raftguest/ and the module root with its go.mod and go.sum.
func raftBuildKey() (string, error) {
	return raftBuildKeyOf(filepath.Join("..", "..", "raftguest"), filepath.Join("..", ".."))
}

// raftBuildKeyOf fingerprints everything the guest build's bytes can depend on
// across one test process: the build env (GOOS and GOARCH appended last, as
// buildRaft's cmd.Env does, so they win), the content of every file under
// guestDir, and the module's go.mod and go.sum under modDir. The roots are
// parameters so the key tests can hash a copy of the tree instead of writing
// into raftguest/. Everything else the wasm depends on (the rest of the
// module, the Go tool) is fixed for the process: no test writes into the tree
// outside raftguest/ (TestMain checks go.mod and go.sum stay unchanged).
func raftBuildKeyOf(guestDir, modDir string) (string, error) {
	h := sha256.New()
	env := append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	sort.Strings(env)
	for _, e := range env {
		fmt.Fprintln(h, e)
	}
	root := guestDir
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "file %s %d\n", rel, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		return "", err
	}
	for _, f := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join(modDir, f))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "file %s %d\n", f, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// buildRaft builds the raft guest once per test process and returns the wasm's
// path (one shared, read-only file under raftWasmDir) and its bytes (one
// shared slice, like keepRaftGuest's). A caller that needs its own copy of
// either makes one (keepRaft writes raft.wasm beside its trace).
func buildRaft(t *testing.T) (string, []byte) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	key, err := raftBuildKey()
	if err != nil {
		t.Fatal(err)
	}
	raftBuildMemo.Lock()
	defer raftBuildMemo.Unlock()
	if raftBuildMemo.key == key {
		return raftBuildMemo.path, raftBuildMemo.wasm
	}
	out := filepath.Join(raftWasmDir(), fmt.Sprintf("raft-%s.wasm", key[:16]))
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-trimpath", "-buildvcs=false", "-o", out, "./raftguest")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building raft guest: %v\n%s", err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	raftBuildMemo.key, raftBuildMemo.path, raftBuildMemo.wasm = key, out, wasm
	return out, wasm
}

// TestBuildRaftMemoSharesOneBuild: the second caller gets the first build's
// file and bytes — the same path, equal bytes, and a wasm whose mtime the
// second call did not touch (a second build would rewrite it). This is the
// mutant kill for a memo that never caches (every caller would rebuild and
// the mtime would move).
func TestBuildRaftMemoSharesOneBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	p1, w1 := buildRaft(t)
	st1, err := os.Stat(p1)
	if err != nil {
		t.Fatal(err)
	}
	if raftBuildMemo.key == "" {
		t.Fatal("after a build the memo's key is empty: nothing was cached")
	}
	p2, w2 := buildRaft(t)
	if p2 != p1 {
		t.Fatalf("second caller's path %q, want the first caller's %q", p2, p1)
	}
	if !bytes.Equal(w2, w1) {
		t.Fatal("second caller's wasm bytes differ from the first caller's")
	}
	st2, err := os.Stat(p2)
	if err != nil {
		t.Fatal(err)
	}
	if !st2.ModTime().Equal(st1.ModTime()) {
		t.Fatal("the wasm's mtime moved on the second call: buildRaft built again")
	}
}

// TestBuildRaftMemoKeysEnv: the memo's key carries the build env, so a test
// that changes the env before its buildRaft gets its own build, not the first
// env's wasm. -gcflags=all=-N reaches the guest build through GOFLAGS (one
// token: GOFLAGS splits at white space, so -l would be refused as its own
// unknown flag) and compiles the guest without optimizations, so the bytes
// differ; under a memo that ignores the env key the second call would return
// the first env's bytes.
func TestBuildRaftMemoKeysEnv(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the raft guest")
	}
	_, plain := buildRaft(t)
	t.Setenv("GOFLAGS", "-gcflags=all=-N")
	_, unopt := buildRaft(t)
	if bytes.Equal(plain, unopt) {
		t.Fatal("the same wasm bytes under -gcflags=all=-N: the memo ignored the env key, or the flag does not reach the guest build")
	}
}

// tmpRaftTree copies everything raftBuildKey hashes — raftguest/ plus the
// module's go.mod and go.sum — into a fresh t.TempDir, so a test can change
// one input at a time without writing into the real raftguest/.
func tmpRaftTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	guest := filepath.Join(root, "raftguest")
	if err := os.MkdirAll(guest, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "raftguest")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			return os.MkdirAll(filepath.Join(guest, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(guest, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// raftTreeFiles lists the copied tree's files under raftguest/ (slash paths
// relative to root), in the order the key's walk visits them.
func raftTreeFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(filepath.Join(root, "raftguest"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	return files, err
}

// flipRaftTreeFile edits one file of the copied tree in place at the same
// length, the shape an in-place source edit between two buildRaft calls has:
// one byte (the file's first, or its last) flips. pick names the file from
// the walk's order (a fixed name, the first file, the last file). The returned
// undo restores the original bytes.
func flipRaftTreeFile(pick func(files []string) string, last bool) func(string) (func(), error) {
	return func(root string) (func(), error) {
		files, err := raftTreeFiles(root)
		if err != nil || len(files) == 0 {
			return nil, fmt.Errorf("listing the copied tree: %v (%d files)", err, len(files))
		}
		p := filepath.Join(root, filepath.FromSlash(pick(files)))
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if len(b) == 0 {
			return nil, fmt.Errorf("%s is empty", p)
		}
		edited := append([]byte(nil), b...)
		i := 0
		if last {
			i = len(edited) - 1
		}
		edited[i] ^= 0x20
		if err := os.WriteFile(p, edited, 0o644); err != nil {
			return nil, err
		}
		return func() { os.WriteFile(p, b, 0o644) }, nil
	}
}

// flipModFile is flipRaftTreeFile for go.mod or go.sum.
func flipModFile(name string, last bool) func(string) (func(), error) {
	return flipRaftTreeFile(func([]string) string { return name }, last)
}

// addRaftTreeFile adds one file to the copied tree. The returned undo
// removes it.
func addRaftTreeFile(rel string) func(string) (func(), error) {
	return func(root string) (func(), error) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.WriteFile(p, []byte("package main\n"), 0o644); err != nil {
			return nil, err
		}
		return func() { os.Remove(p) }, nil
	}
}

// renameRaftTreeFile renames one file of the copied tree, content unchanged,
// or one directory, renamed with everything under it. The callers skip a
// target that exists (os.Rename would replace a file or an empty directory
// there). The returned undo renames it back.
func renameRaftTreeFile(from, to string) func(string) (func(), error) {
	return func(root string) (func(), error) {
		a := filepath.Join(root, filepath.FromSlash(from))
		b := filepath.Join(root, filepath.FromSlash(to))
		if err := os.Rename(a, b); err != nil {
			return nil, err
		}
		return func() { os.Rename(b, a) }, nil
	}
}

// moveRaftTreeFile moves one file into another directory, keeping its base
// name and its content — the shape a cross-directory (cross-package) move
// has: the walk then sees the same (base name, length, bytes). It refuses a
// target that already exists (os.Rename would overwrite it). The returned
// undo moves it back and removes the target directory if the move created
// it.
func moveRaftTreeFile(from, to string) func(string) (func(), error) {
	return func(root string) (func(), error) {
		a := filepath.Join(root, filepath.FromSlash(from))
		b := filepath.Join(root, filepath.FromSlash(to))
		if _, err := os.Lstat(b); err == nil {
			return nil, fmt.Errorf("%s already exists", to)
		}
		_, err := os.Stat(filepath.Dir(b))
		created := os.IsNotExist(err)
		if err := os.MkdirAll(filepath.Dir(b), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(a, b); err != nil {
			return nil, err
		}
		return func() {
			os.Rename(b, a)
			if created {
				os.Remove(filepath.Dir(b))
			}
		}, nil
	}
}

// raftTreeDirs lists the copied tree's directories under raftguest/, the
// guest root raftguest itself included (slash paths relative to root), in
// walk order.
func raftTreeDirs(root string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(filepath.Join(root, "raftguest"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		dirs = append(dirs, filepath.ToSlash(rel))
		return err
	})
	return dirs, err
}

// spacedBytePositions are the evenly spaced byte positions the
// content-anywhere rows flip: the first byte, the quarters, the middle and
// the last.
var spacedBytePositions = []struct {
	name string
	at   func(n int) int
}{
	{"first", func(n int) int { return 0 }},
	{"quarter", func(n int) int { return n / 4 }},
	{"middle", func(n int) int { return n / 2 }},
	{"three-quarters", func(n int) int { return 3 * n / 4 }},
	{"last", func(n int) int { return n - 1 }},
}

// flipRaftTreeFileAt flips one byte of one copied-tree file at a position
// picked from the file's length (spacedBytePositions), same length. The
// returned undo restores the original bytes.
func flipRaftTreeFileAt(rel string, at func(n int) int) func(string) (func(), error) {
	return func(root string) (func(), error) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		i := at(len(b))
		if i < 0 || i >= len(b) {
			return nil, fmt.Errorf("%s: byte %d out of range (len %d)", rel, i, len(b))
		}
		edited := append([]byte(nil), b...)
		edited[i] ^= 0x20
		if err := os.WriteFile(p, edited, 0o644); err != nil {
			return nil, err
		}
		return func() { os.WriteFile(p, b, 0o644) }, nil
	}
}

// copiedTreeKey is raftBuildKeyOf over a copied tree (tmpRaftTree's root).
// It fails the calling test or subtest on a walk error.
func copiedTreeKey(t *testing.T, root string) string {
	t.Helper()
	k, err := raftBuildKeyOf(filepath.Join(root, "raftguest"), root)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// keyRow is one input of TestBuildRaftMemoKeysSources: a name and the
// mutation that changes exactly that input (nil: no change).
type keyRow struct {
	name   string
	mutate func(root string) (undo func(), err error)
}

// TestBuildRaftMemoKeysSources: the memo's key carries every input the guest
// build's bytes can depend on, one row per input. Each row hashes a fresh
// copy of the tree (tmpRaftTree, so nothing here touches the real
// raftguest/), changes exactly one input, and requires the key to move and
// then to come back after the change is undone. The walk hashes file
// contents anywhere in a file (a content-anywhere row flips one byte at
// every evenly spaced position — first, quarters, middle, last — of a root
// file and of a subdirectory file, not only the ends), file paths (a row
// moves a file across directories keeping its base name), go.mod and go.sum
// are hashed, and the whole build env is in the key
// (TestBuildRaftMemoKeysEnv shows a key change does lead to a rebuild).
func TestBuildRaftMemoKeysSources(t *testing.T) {
	rows := []keyRow{
		{name: "unchanged"},
		{name: "guest-first-file-first-byte", mutate: flipRaftTreeFile(func(f []string) string { return f[0] }, false)},
		{name: "guest-first-file-last-byte", mutate: flipRaftTreeFile(func(f []string) string { return f[0] }, true)},
		{name: "guest-last-file-first-byte", mutate: flipRaftTreeFile(func(f []string) string { return f[len(f)-1] }, false)},
		{name: "guest-last-file-last-byte", mutate: flipRaftTreeFile(func(f []string) string { return f[len(f)-1] }, true)},
		{name: "guest-file-added", mutate: addRaftTreeFile("raftguest/zz_keyrow.go")},
		{name: "guest-file-renamed", mutate: renameRaftTreeFile("raftguest/storebugs.go", "raftguest/storebugs2.go")},
		{name: "guest-file-moved-across-dirs", mutate: moveRaftTreeFile("raftguest/x2store/x2store.go", "raftguest/workload/x2store.go")},
		// The walk sees workload.go then x2store.go before and after this
		// move, so a key without the first path component misses it.
		{name: "guest-file-moved-workload-into-x2store", mutate: moveRaftTreeFile("raftguest/workload/workload.go", "raftguest/x2store/workload.go")},
		{name: "go-mod-first-byte", mutate: flipModFile("go.mod", false)},
		{name: "go-mod-last-byte", mutate: flipModFile("go.mod", true)},
		{name: "go-sum-first-byte", mutate: flipModFile("go.sum", false)},
		{name: "go-sum-last-byte", mutate: flipModFile("go.sum", true)},
		{name: "env-changed", mutate: func(root string) (func(), error) {
			if err := os.Setenv("ZZ_RAFT_BUILD_KEY", "1"); err != nil {
				return nil, err
			}
			return func() { os.Unsetenv("ZZ_RAFT_BUILD_KEY") }, nil
		}},
	}
	// Content anywhere: one byte flips at every evenly spaced position of a
	// root file and of a subdirectory file, so a same-length edit anywhere
	// inside a source file moves the key (the earlier table only flipped the
	// first and the last byte of whole files).
	for _, rel := range []string{"raftguest/main.go", "raftguest/store/store.go"} {
		for _, pos := range spacedBytePositions {
			rows = append(rows, keyRow{
				name:   "guest-content-anywhere-" + strings.ReplaceAll(rel, "/", "-") + "-" + pos.name,
				mutate: flipRaftTreeFileAt(rel, pos.at),
			})
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root := tmpRaftTree(t)
			k1 := copiedTreeKey(t, root)
			if row.mutate == nil {
				if k2 := copiedTreeKey(t, root); k2 != k1 {
					t.Fatal("the key moved with no input changed")
				}
				return
			}
			undo, err := row.mutate(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { // an env row must not leak past a failed row
				if undo != nil {
					undo()
				}
			})
			k2 := copiedTreeKey(t, root)
			if k2 == k1 {
				t.Fatalf("the key did not move after %s", row.name)
			}
			undo()
			undo = nil
			if k3 := copiedTreeKey(t, root); k3 != k1 {
				t.Fatalf("the key did not come back after %s was undone", row.name)
			}
		})
	}
}

// TestRaftBuildKeyMatchesCopiedTree: the production wrapper raftBuildKey
// hashes exactly the tree the rows above hash — the full raftguest/ plus the
// module's go.mod and go.sum — so raftBuildKey() equals raftBuildKeyOf on a
// fresh untouched copy (tmpRaftTree: the same relative names, bytes and
// env). A wrapper pointed at a narrower root (a subtree of raftguest/) fails
// here, instead of letting an edit of raftguest/main.go between two
// buildRaft calls serve the stale wasm.
func TestRaftBuildKeyMatchesCopiedTree(t *testing.T) {
	root := tmpRaftTree(t)
	want, err := raftBuildKeyOf(filepath.Join(root, "raftguest"), root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := raftBuildKey()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("raftBuildKey() = %s, want raftBuildKeyOf of a fresh copy of the real tree = %s: the wrapper's roots are not the tree buildRaft builds from", got, want)
	}
}

// upperCaseLetterAt returns rel with the lower-case ASCII letter at index i
// of its base name upper-cased (net_wasip1.go at 4 to net_Wasip1.go), or ""
// when that byte is no lower-case ASCII letter, so nothing would change.
func upperCaseLetterAt(rel string, i int) string {
	base := path.Base(rel)
	if i < 0 || i >= len(base) || base[i] < 'a' || base[i] > 'z' {
		return ""
	}
	return path.Join(path.Dir(rel), base[:i]+strings.ToUpper(base[i:i+1])+base[i+1:])
}

// upperFirstLetter returns rel with the first letter of its base name
// upper-cased (net_wasip1.go to Net_wasip1.go), or "" when the base name
// starts with no lower-case ASCII letter, so nothing would change.
func upperFirstLetter(rel string) string {
	return upperCaseLetterAt(rel, 0)
}

// caseFlips lists the case flips of rel: rel with each lower-case ASCII
// letter of its base name upper-cased, one at a time, in turn.
func caseFlips(rel string) []string {
	var flips []string
	for i := range path.Base(rel) {
		if to := upperCaseLetterAt(rel, i); to != "" {
			flips = append(flips, to)
		}
	}
	return flips
}

// treeFilesAfter lists the copied tree's files as the walk sees them after
// the path from (a file, or a directory with every file under it) is renamed
// to to, every file keeping its index: the walk's order is unchanged exactly
// when its listing after the rename equals this.
func treeFilesAfter(files []string, from, to string) []string {
	after := slices.Clone(files)
	for i, f := range after {
		if f == from || strings.HasPrefix(f, from+"/") {
			after[i] = to + f[len(from):]
		}
	}
	return after
}

// keepsWalkPlace renames from to to on the listing copy, lists the tree and
// undoes the rename. It reports whether every file then sits at its index in
// the walk, which a case flip needs to fail a key that folds case (the hash
// then gets the same lowered lines in the same order).
func keepsWalkPlace(t *testing.T, tree string, files []string, from, to string) bool {
	t.Helper()
	undo, err := renameRaftTreeFile(from, to)(tree)
	if err != nil {
		t.Fatalf("%s -> %s: %v", from, to, err)
	}
	after, listErr := raftTreeFiles(tree)
	undo()
	if listErr != nil {
		t.Fatal(listErr)
	}
	return slices.Equal(after, treeFilesAfter(files, from, to))
}

// TestKeepsWalkPlace: the probe the up-front guards of
// TestRaftBuildKeyTracksEveryFilePath count with answers both ways, on a tree
// built for it whose walk is m.go, zz/one.go, zz/two.go, zzo.go. A rename
// after which every file keeps its index is reported true: zz to zZ (still
// between m.go and zzo.go) and m.go to M.go (still first). A rename that moves
// files is reported false: zz to Zz (ahead of m.go, so both of its files
// move) and zz/two.go to zz/A.go (ahead of one.go). The sibling zzo.go tells
// a probe that matches the directory's name without the slash apart: there
// zzo.go would be mapped too. Each probe leaves the tree as it found it.
func TestKeepsWalkPlace(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"m.go", "zz/one.go", "zz/two.go", "zzo.go"} {
		p := filepath.Join(root, "raftguest", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package zz\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := raftTreeFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"raftguest/m.go", "raftguest/zz/one.go", "raftguest/zz/two.go", "raftguest/zzo.go"}; !slices.Equal(files, want) {
		t.Fatalf("the walk lists %v, want %v", files, want)
	}
	probes := []struct {
		from, to string // the rename probed
		kept     bool   // every file keeps its index in the walk after it
	}{
		{from: "raftguest/zz", to: "raftguest/zZ", kept: true},
		{from: "raftguest/zz", to: "raftguest/Zz", kept: false},
		{from: "raftguest/m.go", to: "raftguest/M.go", kept: true},
		{from: "raftguest/zz/two.go", to: "raftguest/zz/A.go", kept: false},
	}
	for _, p := range probes {
		if got := keepsWalkPlace(t, root, files, p.from, p.to); got != p.kept {
			t.Errorf("%s -> %s: keepsWalkPlace = %t, want %t", p.from, p.to, got, p.kept)
		}
		if after, err := raftTreeFiles(root); err != nil || !slices.Equal(after, files) {
			t.Errorf("%s -> %s: after the probe the tree lists %v (%v), want %v", p.from, p.to, after, err, files)
		}
	}
}

// pathCase is one change to a copy of the guest tree that must move the key
// (TestRaftBuildKeyTracksEveryFilePath): a file's or a directory's rename in
// place, or a file's move into another directory keeping its base name.
type pathCase struct {
	name   string // subtest name: the path and what changes
	from   string // the file's or directory's path before the change
	newRel string // its path after the change
	move   bool   // true: a move into another directory, kept base name; false: a rename in place
}

// raftKeyFileCases lists the changes tried for the file rel of the copied
// guest tree: a rename in place; a move into a new ~keymoved/ subdirectory
// of its own directory (one component deeper); the case flip of the first
// letter of its base name (a file whose base name starts with no lower-case
// letter gets no such row; the flips of every letter of every component are
// TestRaftBuildKeyTracksLetterCase's, on a tree built for it); and a move,
// keeping its base name, into every other directory, the guest root included.
func raftKeyFileCases(rel string, dirs []string) []pathCase {
	flat := strings.ReplaceAll(rel, "/", "-")
	cases := []pathCase{
		{name: flat + "-renamed-in-place", from: rel, newRel: rel + "~ren"},
		{name: flat + "-moved-into-new-subdir", from: rel, newRel: path.Join(path.Dir(rel), "~keymoved", path.Base(rel)), move: true},
	}
	if flipped := upperFirstLetter(rel); flipped != "" {
		cases = append(cases, pathCase{name: flat + "-case-flipped-in-place", from: rel, newRel: flipped})
	}
	for _, dir := range dirs {
		if dir != path.Dir(rel) {
			cases = append(cases, pathCase{
				name:   flat + "-moved-into-" + strings.ReplaceAll(dir, "/", "-"),
				from:   rel,
				newRel: path.Join(dir, path.Base(rel)),
				move:   true,
			})
		}
	}
	return cases
}

// caseFlipRows lists, for one path of the copied tree (a file or a directory),
// its rename in place with each lower-case letter of its base name upper-cased
// in turn: one row per letter.
func caseFlipRows(from string) []pathCase {
	var cases []pathCase
	for _, to := range caseFlips(from) {
		cases = append(cases, pathCase{
			name:   strings.ReplaceAll(from, "/", "-") + "-case-flipped-to-" + path.Base(to),
			from:   from,
			newRel: to,
		})
	}
	return cases
}

// raftKeyDirCases lists the changes tried for the directories of the copied
// guest tree: every directory but the guest root raftguest (its own name is
// no input of the key, which hashes the paths relative to it), renamed in
// place with each lower-case letter of its name upper-cased in turn.
func raftKeyDirCases(dirs []string) []pathCase {
	var cases []pathCase
	for _, dir := range dirs {
		if dir != "raftguest" {
			cases = append(cases, caseFlipRows(dir)...)
		}
	}
	return cases
}

// caseFlipCases lists the case flips of every component of rel below the guest
// root: each lower-case letter of its base name, then of each directory's,
// walking up to raftguest, whose own name is no input of the key.
func caseFlipCases(rel string) []pathCase {
	var cases []pathCase
	for p := rel; p != "raftguest"; p = path.Dir(p) {
		cases = append(cases, caseFlipRows(p)...)
	}
	return cases
}

// keyCaseTree builds the tree TestRaftBuildKeyTracksLetterCase runs on: one
// guest file three components deep, raftguest/abc/ghi/def.go, whose two
// directories and base name each hold a first, a middle and a last lower-case
// letter, plus a go.mod and a go.sum in the module dir (the key's other two
// inputs). Three components, not two: a key that folds case in the directory
// components after the first only (own-key-dir-comp2plus) keeps its key
// through every flip of a file whose single directory is the first.
func keyCaseTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range []struct {
		rel  string // the file's slash path from the tree's root
		body string // its bytes
	}{
		{rel: "raftguest/abc/ghi/def.go", body: "package def\n"},
		{rel: "go.mod", body: "module keycase\n\ngo 1.22\n"},
		{rel: "go.sum", body: "example.com/x v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"},
	} {
		p := filepath.Join(root, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runRaftKeyCase runs one pathCase as a subtest on a fresh tree from newTree
// (tmpRaftTree for the real tree, keyCaseTree for the letter-case property):
// the key must move after the change and come back once it is undone. A
// target that exists already is skipped (keeping the base name is then
// impossible); a nil exists is a tree where no target can be taken.
func runRaftKeyCase(t *testing.T, newTree func(*testing.T) string, exists map[string]bool, tc pathCase) {
	t.Helper()
	t.Run(tc.name, func(t *testing.T) {
		if exists[tc.newRel] {
			t.Skipf("%s already exists: %s cannot move there keeping its base name", tc.newRel, tc.from)
		}
		root := newTree(t)
		k1 := copiedTreeKey(t, root)
		change := renameRaftTreeFile(tc.from, tc.newRel)
		if tc.move {
			change = moveRaftTreeFile(tc.from, tc.newRel)
		}
		undo, err := change(root)
		if err != nil {
			t.Fatalf("%s -> %s: %v", tc.from, tc.newRel, err)
		}
		if k2 := copiedTreeKey(t, root); k2 == k1 {
			t.Fatalf("the key did not move after %s became %s", tc.from, tc.newRel)
		}
		undo()
		if k3 := copiedTreeKey(t, root); k3 != k1 {
			t.Fatalf("the key did not come back after %s -> %s was undone", tc.from, tc.newRel)
		}
	})
}

// TestRaftBuildKeyTracksEveryFilePath: for EVERY file of the real guest tree,
// the key depends on the file's full path, on no single part of it, and on
// the case of the first letter of its base name (every letter of every
// component is TestRaftBuildKeyTracksLetterCase's, on a tree built for it).
// Each case runs over a fresh copy of the tree with the file's bytes
// untouched: renaming the file in place (same directory, a
// new base name); renaming it in place with the first letter of its base
// name upper-cased (a file whose base name starts with no lower-case letter
// gets no such row); moving it, keeping its base name, into EVERY other
// directory of the copied tree, the guest root raftguest/ included; and
// moving it into a new ~keymoved/ subdirectory of its own directory (one
// component deeper). Each change must move the key, and the key must come
// back when the change is undone. The case flip keeps every other letter of
// the path, so it fails a key that folds case in every letter or in the base
// name (rv5-key-lower, rv6-key-lower-base). A file's path is an
// input of the guest build, which the go tool reads case-sensitively (a _GOOS
// suffix, the _test suffix, a leading _ or dot), so a case flip between two
// buildRaft calls can change the guest build while such a key stays and the
// stale wasm is served. The flip can fail that key only through a file that
// keeps its place in the walk, so the test stops up front when no file does.
// The flip of a base name leaves the directory part of the path as it was,
// so it cannot fail a key that folds case in that part only
// (rv6-key-lower-dir): every directory of the copied tree but the guest root
// is therefore also renamed in place, with each lower-case letter of its name
// upper-cased in turn (the root's own name is no input of the key, which
// hashes the paths relative to it). Every letter is tried because an
// upper-cased first letter sorts before every lower-case sibling, which moves
// the directory ahead of files it followed; the test counts the flips that
// keep every file's place in the walk and stops up front when there is none.
// On today's real tree that place is a property of a file's neighbours, not
// of the letter: no flip of a directory's first letter keeps it, and the rows
// here flip no letter but the first of a base name, so a key that folds only
// those letters keeps its key through every row of this test
// (own-key-base-tail, own-key-dir-first-letter) and fails
// TestRaftBuildKeyTracksLetterCase.
// With two or more directories some move keeps the walk's order (the last
// file of one directory into the next, or the next one's first file back), so
// a key that drops a path component fails whatever the layout: only the first
// component, all but the first, only the directory, only the base name (the
// rv-key-top-component, rv-key-drop-first, rv-key-dir-only and
// rv-key-basename mutants). The deeper move kills a key that keeps a fixed
// set of components which still tells every existing path apart in a
// shallow tree: the first component and the base name (rv-key-first-and-base;
// every guest file is at most two components deep). Each such key serves a
// stale wasm after a rename, a case flip or a move. A move or flip whose
// target already exists is skipped (keeping the base name is then
// impossible). The subtests are named by the path and the target, so a
// failure names both.
func TestRaftBuildKeyTracksEveryFilePath(t *testing.T) {
	tree := tmpRaftTree(t)
	files, err := raftTreeFiles(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("the copied guest tree has no files")
	}
	dirs, err := raftTreeDirs(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) < 2 {
		t.Fatalf("the copied guest tree has %d directories, want at least 2 to move files between", len(dirs))
	}
	exists := map[string]bool{} // every file and directory of the tree: a change whose target is taken is skipped
	for _, f := range files {
		exists[f] = true
	}
	for _, d := range dirs {
		exists[d] = true
	}
	// A case flip fails a case-folding key only through a path whose files
	// keep their place in the walk (the hash then gets the same lowered lines
	// in the same order), so count those on the listing copy: zero means the
	// rows below cannot fail that key, whatever this test reports.
	fileKeepPlace, dirKeepPlace := 0, 0
	for _, rel := range files {
		if to := upperFirstLetter(rel); to != "" && !exists[to] && keepsWalkPlace(t, tree, files, rel, to) {
			fileKeepPlace++
		}
	}
	for _, tc := range raftKeyDirCases(dirs) {
		if !exists[tc.newRel] && keepsWalkPlace(t, tree, files, tc.from, tc.newRel) {
			dirKeepPlace++
		}
	}
	if fileKeepPlace == 0 {
		t.Fatal("no file of the copied guest tree keeps its place in the walk with the first letter of its base name upper-cased: the case-flip row could not fail a case-folding key")
	}
	if dirKeepPlace == 0 {
		t.Fatal("no directory of the copied guest tree keeps every file's place in the walk with one letter of its name upper-cased: the directory case-flip rows could not fail a key that folds case in the directory part only")
	}
	var cases []pathCase
	for _, rel := range files {
		cases = append(cases, raftKeyFileCases(rel, dirs)...)
	}
	cases = append(cases, raftKeyDirCases(dirs)...)
	for _, tc := range cases {
		runRaftKeyCase(t, tmpRaftTree, exists, tc)
	}
}

// TestRaftBuildKeyTracksLetterCase: the key moves when the case of ANY letter
// of ANY path component below the guest root changes, and comes back when the
// change is undone. It is a property over every component x every lower-case
// letter, run on a tree built for it (keyCaseTree: one file, three components
// deep, raftguest/abc/ghi/def.go), where no flip can move the walk: a case
// flip fails a key that folds case only when every file keeps its place in the
// walk (the hash then gets the same folded lines in the same order), and with
// one file that holds for every flip. On today's real tree no flip of a
// directory name's first letter keeps it, and the base-name rows of
// TestRaftBuildKeyTracksEveryFilePath flip no letter but the first, which is
// why a key that hashed only the first letter of a base name in case, or
// lower-cased all but the first (own-key-base-tail), or did the same to a
// directory name (own-key-dir-first-letter), passed that test. Each component
// of the built file holds a first, a middle and a last lower-case letter, so
// a key that folds only one of those positions fails too. The file has two
// directory components because which of them a key folds case in matters as
// well: one that folds only the components after the first
// (own-key-dir-comp2plus) keeps its key through every flip of a file two
// components deep, whose one directory is the first. The listing of the tree
// and the count of rows are pinned: a builder that lists none, too few or too
// many fails the test instead of passing it vacuously.
func TestRaftBuildKeyTracksLetterCase(t *testing.T) {
	if files, err := raftTreeFiles(keyCaseTree(t)); err != nil {
		t.Fatal(err)
	} else if want := []string{"raftguest/abc/ghi/def.go"}; !slices.Equal(files, want) {
		t.Fatalf("the built tree lists %v, want %v: with one file no flip can move the walk", files, want)
	}
	cases := caseFlipCases("raftguest/abc/ghi/def.go")
	if len(cases) != 11 {
		t.Fatalf("caseFlipCases lists %d rows, want 11: the 3 letters of abc, the 3 of ghi and the 5 of def.go", len(cases))
	}
	for _, tc := range cases {
		runRaftKeyCase(t, keyCaseTree, nil, tc)
	}
}

// sweep runs `mangosim sweep` in-process with -cache nightlyCache(), so every
// sweep in the package shares one memoized Compiler (compilerFor) and the
// guest compiles once. A caller-supplied -cache would silently override that
// (the last flag wins), so it is refused.
func sweep(t *testing.T, wasmPath, dir, seeds string, opts []string, extra ...string) (int, string, string) {
	t.Helper()
	for _, a := range append(append([]string(nil), extra...), opts...) {
		if a == "-cache" || a == "--cache" || strings.HasPrefix(a, "-cache=") || strings.HasPrefix(a, "--cache=") {
			t.Fatalf("sweep: the test helper owns -cache (nightlyCache, one shared Compiler); drop %q", a)
		}
	}
	var so, se bytes.Buffer
	rc := sweepCmd(sweepArgs(wasmPath, dir, seeds, opts, extra...), &so, &se)
	return rc, so.String(), se.String()
}

// sweepArgs is the command line sweep runs: the shard digest, the seeds, the
// out dir, the wasm, -j 2 and the package's one compile cache, then extra
// (the caller's harness flags, e.g. -j 1: the last one wins) and the target's
// opts. sweepProc's child (TestSweepSyncCostHelper) is given the same line.
func sweepArgs(wasmPath, dir, seeds string, opts []string, extra ...string) []string {
	return append([]string{"--shard", digest, "--seeds", seeds, "--out", dir, "-wasm", wasmPath, "-j", "2", "-cache", nightlyCache()}, append(append([]string(nil), extra...), opts...)...)
}

func hashes(args ...string) (int, string, string) {
	var so, se bytes.Buffer
	rc := hashesCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

// The sweep --seeds parse refuses trailing text after the second number (an
// Sscanf leftover that used to be ignored, e.g. "5:7x") and keeps a good a:b.
func TestSweepSeedsParse(t *testing.T) {
	rc, _, se := sweep(t, "missing.wasm", t.TempDir(), "5:7x", nil)
	if rc != 2 || !strings.Contains(se, "bad --seeds (want a:b): 5:7x") {
		t.Errorf("bad --seeds: rc=%d\n%s", rc, se)
	}
	// A good a:b passes the seeds check: the sweep fails later, on the wasm.
	rc, _, se = sweep(t, "missing.wasm", t.TempDir(), "3:7", nil)
	if rc != 2 || strings.Contains(se, "bad --seeds") || !strings.Contains(se, "no such file") {
		t.Errorf("good a:b: rc=%d\n%s", rc, se)
	}
}

// The hashes -seeds parse under the same rule, and refuses an inverted range
// (the r.B < r.A check after the parse stays live).
func TestHashesSeedsParse(t *testing.T) {
	rc, _, se := hashes("-seeds", "5:7x", t.TempDir())
	if rc != 2 || !strings.Contains(se, "bad -seeds (want a:b): 5:7x") {
		t.Errorf("bad -seeds: rc=%d\n%s", rc, se)
	}
	rc, _, se = hashes("-seeds", "9:3", t.TempDir())
	if rc != 2 || !strings.Contains(se, "bad -seeds (want a:b): 9:3") {
		t.Errorf("inverted -seeds: rc=%d\n%s", rc, se)
	}
	// A good a:b passes the seeds check: the run fails later, on the dir.
	rc, _, se = hashes("-seeds", "1:3", filepath.Join(t.TempDir(), "missing"))
	if rc != 2 || strings.Contains(se, "bad -seeds") || !strings.Contains(se, "not a directory") {
		t.Errorf("good a:b: rc=%d\n%s", rc, se)
	}
}

// failSeeds lists the seeds that have artifacts under a shard directory.
func failSeeds(t *testing.T, shardDir string) []string {
	ents, err := os.ReadDir(filepath.Join(shardDir, "fail"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var s []string
	for _, e := range ents {
		s = append(s, e.Name())
	}
	sort.Strings(s)
	return s
}

func shardDirs(t *testing.T, dir string) []string {
	m, err := filepath.Glob(filepath.Join(dir, "raft", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(m)
	return m
}

// Two shards of a planted-bug sweep write one record per seed, with the guest
// sha, image digest and options in each; their merged hashes equal
// single-process scenario.Run; failing seeds have a header-carrying trace and
// faults.json. `mangosim hashes` accepts the set and refuses broken copies of it.
func TestSweepShardsMatchSingleRuns(t *testing.T) {
	wasmPath, wasm := buildRaft(t)
	dir := t.TempDir()
	for _, r := range []string{"1:4", "5:8"} {
		if rc, so, se := sweep(t, wasmPath, dir, r, planted); rc != 0 {
			t.Fatalf("sweep %s rc=%d\n%s\n%s", r, rc, so, se)
		}
	}
	rc, got, he := hashes("-seeds", "1:8", dir)
	if rc != 0 {
		t.Fatalf("hashes rc=%d %s", rc, he)
	}
	o := sim.Defaults()
	o.Bugs, o.MixSpec, o.Faults, o.StopAt = "nosync", "power=1,powerall=2,kill=1", 4, 8e9
	if err := host.ParseMix(o.MixSpec, &o.Mix); err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	bad := map[uint64]bool{}
	for s := uint64(1); s <= 8; s++ {
		out, err := scenario.Run(wasm, s, o)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&want, "%d %s\n", s, out.Result.TraceHash)
		bad[s] = out.Bad()
	}
	if got != want.String() {
		t.Fatalf("sharded hashes differ from single runs:\n%s\nwant\n%s", got, want.String())
	}

	sha := host.NewHeader(wasm, 0, nil, disk.Strict).GuestSHA256
	nbad := 0
	dirs := shardDirs(t, dir)
	if len(dirs) != 2 {
		t.Fatalf("shard dirs %v", dirs)
	}
	for _, pre := range dirs {
		b, err := os.ReadFile(filepath.Join(pre, "summary.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		recs, err := shard.ReadSummary(b)
		if err != nil || len(recs) != 4 {
			t.Fatalf("%s: %d records, %v", pre, len(recs), err)
		}
		for _, r := range recs {
			var oj map[string]any
			if r.Image != digest || r.GuestSHA256 != sha || r.Host == "" || r.Go == "" || r.OK == bad[r.Seed] ||
				json.Unmarshal(r.Options, &oj) != nil || oj["bugs"] != "nosync" || oj["faults"] != float64(4) {
				t.Errorf("record %+v (bad=%v)", r, bad[r.Seed])
			}
			_, terr := os.Stat(filepath.Join(pre, "fail", fmt.Sprint(r.Seed), "trace.txt"))
			if (terr == nil) != bad[r.Seed] {
				t.Errorf("seed %d bad=%v but trace.txt err=%v", r.Seed, bad[r.Seed], terr)
			}
			if !bad[r.Seed] {
				continue
			}
			nbad++
			tr, _ := os.ReadFile(filepath.Join(pre, "fail", fmt.Sprint(r.Seed), "trace.txt"))
			h, body, err := host.ReadTraceFile(tr, host.TraceForView)
			if err != nil || h.GuestSHA256 != sha || h.Seed != r.Seed || len(body) == 0 {
				t.Errorf("seed %d trace header %+v err=%v", r.Seed, h, err)
			}
			if got := strings.Join(h.Args, " "); !strings.Contains(got, fmt.Sprintf("-seed %d", r.Seed)) || !strings.Contains(got, "-bug nosync") {
				t.Errorf("replay args %q", got)
			}
			fj, _ := os.ReadFile(filepath.Join(pre, "fail", fmt.Sprint(r.Seed), "faults.json"))
			// D2: faults.json is a real plan; run through its own args (as
			// `raftsim -plan` does) it reproduces the seed's trace exactly.
			p, _, err := host.ParsePlan(fj)
			if err != nil || p.Seed != r.Seed || len(p.Faults) != 4 || p.Target != "raft" || !strings.Contains(strings.Join(p.Args, " "), "-bug nosync") {
				t.Errorf("seed %d faults.json %s err=%v", r.Seed, fj, err)
				continue
			}
			po := sim.Defaults()
			pfs := flag.NewFlagSet("plan", flag.ContinueOnError)
			resolve := sim.Register(pfs, &po)
			if err := pfs.Parse(p.Args); err != nil || resolve() != nil {
				t.Fatalf("plan args %v: %v", p.Args, err)
			}
			po.Plan = p
			pr, err := scenario.Run(wasm, p.Seed, po)
			if err != nil {
				t.Fatal(err)
			}
			if pr.Result.TraceHash != r.TraceSHA256 {
				t.Errorf("seed %d: plan run hash %s, sweep record %s", r.Seed, pr.Result.TraceHash, r.TraceSHA256)
			}
		}
	}
	if nbad == 0 {
		t.Error("the planted bug produced no failing seed; the artifact paths were not exercised")
	}

	// B2: hashes refuses unusable sets, with the problem on stderr.
	if rc, _, se := hashes("-seeds", "1:12", dir); rc != 2 || !strings.Contains(se, "want 1:12") {
		t.Errorf("missing tail shard: rc=%d %q", rc, se)
	}
	if rc, _, se := hashes("-seeds", "1:8", dir, dir); rc != 2 || !strings.Contains(se, "duplicate seeds") {
		t.Errorf("same shards twice: rc=%d %q", rc, se)
	}
	if rc, _, se := hashes(); rc != 2 || !strings.Contains(se, "usage") {
		t.Errorf("no args: rc=%d %q", rc, se)
	}
	if rc, _, se := hashes(filepath.Join(dir, "nope")); rc != 2 || !strings.Contains(se, "not a directory") {
		t.Errorf("bad dir: rc=%d %q", rc, se)
	}
	second := dirs[1]
	if err := os.Rename(filepath.Join(second, "shard.json"), filepath.Join(second, "shard.json.away")); err != nil {
		t.Fatal(err)
	}
	if rc, _, se := hashes(dir); rc != 2 || !strings.Contains(se, "without shard.json") {
		t.Errorf("absent shard.json: rc=%d %q", rc, se)
	}
	os.Rename(filepath.Join(second, "shard.json.away"), filepath.Join(second, "shard.json"))
	if err := os.Rename(second, filepath.Join(t.TempDir(), "away")); err != nil {
		t.Fatal(err)
	}
	if rc, _, se := hashes("-seeds", "1:8", dir); rc != 2 || !strings.Contains(se, "want 1:8") {
		t.Errorf("missing shard: rc=%d %q", rc, se)
	}
}

// B1, the reviewer's repro: seeds 8:13 (2:7 before stream layout 2, which has
// no failing seed of 2:7 since) with -bug nosync, then without it, into
// the same --out. The second run must not see the first run's failures, and
// the first run's results must be untouched. A repeat of a finished shard is
// refused. `mangosim hashes` refuses the mixed-options directory.
func TestSweepRerunWithOtherOptionsKeepsResultsApart(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	rest := planted[2:] // the options without -bug nosync
	if rc, so, se := sweep(t, wasmPath, dir, "8:13", planted); rc != 0 {
		t.Fatalf("with bug: rc=%d\n%s\n%s", rc, so, se)
	}
	withBug := shardDirs(t, dir)
	if len(withBug) != 1 || len(failSeeds(t, withBug[0])) == 0 {
		t.Fatalf("first run: dirs %v fail %v", withBug, failSeeds(t, withBug[0]))
	}
	firstFail := failSeeds(t, withBug[0])
	if rc, so, se := sweep(t, wasmPath, dir, "8:13", rest); rc != 0 {
		t.Fatalf("without bug: rc=%d\n%s\n%s", rc, so, se)
	}
	all := shardDirs(t, dir)
	if len(all) != 2 {
		t.Fatalf("both runs share one directory: %v", all)
	}
	for _, d := range all {
		var m shard.Meta
		b, err := os.ReadFile(filepath.Join(d, "shard.json"))
		if err != nil || json.Unmarshal(b, &m) != nil {
			t.Fatal(err)
		}
		var bad []string
		for _, s := range m.Bad {
			bad = append(bad, fmt.Sprint(s))
		}
		sort.Strings(bad)
		if got := failSeeds(t, d); fmt.Sprint(got) != fmt.Sprint(bad) {
			t.Errorf("%s: fail/ holds %v but shard.json says bad_seeds %v (stale artifacts)", d, got, bad)
		}
		if d == withBug[0] && fmt.Sprint(failSeeds(t, d)) != fmt.Sprint(firstFail) {
			t.Errorf("the first run's artifacts changed: %v -> %v", firstFail, failSeeds(t, d))
		}
	}
	// Same key again: refused.
	if rc, _, se := sweep(t, wasmPath, dir, "8:13", planted); rc != 2 || !strings.Contains(se, "refusing to overwrite") {
		t.Errorf("repeat of a finished shard: rc=%d %q", rc, se)
	}
	// Two configurations in one directory are not a result set.
	if rc, _, se := hashes(dir); rc != 2 || !(strings.Contains(se, "mixed options") && strings.Contains(se, "duplicate seeds")) {
		t.Errorf("mixed options: rc=%d %q", rc, se)
	}
	// An errored seed (empty hash) is refused: simulate by blanking one hash.
	only := t.TempDir()
	if rc, so, se := sweep(t, wasmPath, only, "2:4", rest); rc != 0 {
		t.Fatalf("rc=%d\n%s\n%s", rc, so, se)
	}
	sum := filepath.Join(shardDirs(t, only)[0], "summary.jsonl")
	b, _ := os.ReadFile(sum)
	recs, _ := shard.ReadSummary(b)
	b = bytes.Replace(b, []byte(recs[1].TraceSHA256), nil, 1)
	os.WriteFile(sum, b, 0o644)
	if rc, _, se := hashes(only); rc != 2 || !strings.Contains(se, "empty trace hash") {
		t.Errorf("empty hash: rc=%d %q", rc, se)
	}
}

// The shard line's kinds= tally is exactly the records' own faults fields in
// summary.jsonl, each seed counted once per kind (a seed with two kill lines
// counts kill once), a sweep whose seeds saw no fault prints kinds=map[],
// and every registry target reports the kinds (targets' FillFaults),
// so a disk-full mix shows the disk-full kind on the raft target's line. The
// per-seed counting itself is pinned in shard (TestRunCountsFaultSeeds over
// a fake target, TestFaultKindsCountDeferredKillOnce and friends over real
// traces), the printed line byte for byte in TestShardLineFaultKinds, and
// this test ties the printed map to whatever the records say.
func TestSweepPrintsFaultKindCounts(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	for _, tc := range []struct {
		name      string
		opts      []string
		seeds     string
		n         int      // records expected in summary.jsonl
		faultsOn  bool     // every record must name the kinds its plan fired
		seenKinds []string // kinds the mix must show, bare or outside:-prefixed
	}{
		{"faults on", planted, "1:4", 4, true, nil},
		{"faults off", []string{"-faults", "0", "-stop", "4s"}, "1:2", 2, false, nil},
		{"disk-full mix", []string{"-faults", "2", "-mix", "diskfull=1", "-stop", "8s"}, "1:2", 2, true, []string{shard.FaultDiskFull}},
	} {
		dir := t.TempDir()
		rc, so, se := sweep(t, wasmPath, dir, tc.seeds, tc.opts)
		if rc != 0 {
			t.Fatalf("%s: sweep rc=%d\n%s\n%s", tc.name, rc, so, se)
		}
		dirs := shardDirs(t, dir)
		if len(dirs) != 1 {
			t.Fatalf("%s: shard dirs %v", tc.name, dirs)
		}
		b, err := os.ReadFile(filepath.Join(dirs[0], "summary.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		recs, err := shard.ReadSummary(b)
		if err != nil || len(recs) != tc.n {
			t.Fatalf("%s: %d records, %v", dirs[0], len(recs), err)
		}
		// Each seed counts once per kind: dedupe within a record, then
		// tally. fmt prints the map keys sorted, as sweepCmd prints
		// Meta.FaultSeeds.
		want := map[string]int{}
		for _, r := range recs {
			seen := map[string]bool{}
			for _, k := range r.Faults {
				seen[k] = true
			}
			for k := range seen {
				want[k]++
			}
		}
		if wantLine := fmt.Sprintf("kinds=%v", want); !strings.Contains(so, wantLine) {
			t.Errorf("%s: shard line kinds= does not match the records' faults fields:\nwant %s\ngot  %s", tc.name, wantLine, so)
		}
		if tc.faultsOn {
			for _, r := range recs {
				if len(r.Faults) == 0 {
					t.Errorf("%s: seed %d faults %v, want the kinds its plan fired", tc.name, r.Seed, r.Faults)
				}
			}
			for _, k := range tc.seenKinds {
				if want[k] == 0 && want[shard.FaultOutsidePrefix+k] == 0 {
					t.Errorf("%s: kinds tally %v lacks %s (bare or outside:)", tc.name, want, k)
				}
			}
		}
		if tc.name == "faults off" {
			// No fault was exercised at all: the literal empty map.
			if !strings.Contains(so, "kinds=map[]") {
				t.Errorf("faults-off sweep does not print kinds=map[]:\n%s", so)
			}
			for _, r := range recs {
				if len(r.Faults) > 0 {
					t.Errorf("seed %d exercised faults with -faults 0: %v", r.Seed, r.Faults)
				}
			}
		}
	}
}

// shardLine pins the printed shard line byte for byte with a non-empty kinds=
// tally, the new disk-full kind included. The end-to-end test above ties the
// printed map to the records; the map's formatting lives here. fmt prints the
// map keys sorted.
func TestShardLineFaultKinds(t *testing.T) {
	meta := &shard.Meta{
		Shard:      "00000001-00000004-r1",
		Runs:       4,
		Bad:        []uint64{3},
		FaultSeeds: map[string]int{"kill": 2, "partition": 1, "disk-full": 1},
	}
	line := shardLine(meta, digest, "cafebabedeadbeefcafebabedeadbeefcafebabedeadbeefcafebabedeadbeef",
		2*time.Millisecond, 2, shard.DirBackend{Root: "/tmp/sbx"}, "raft/sha256-0123456789abcdef/00000001-00000004-r1/")
	want := "shard 00000001-00000004-r1 image=" + digest + " guest=cafebabedead runs=4 bad=1 [3] errors=0 inconclusive=0" +
		" kinds=map[disk-full:1 kill:2 partition:1] wall=2ms seeds/s=2000.00 (j=2)" +
		" -> /tmp/sbx/raft/sha256-0123456789abcdef/00000001-00000004-r1/\n"
	if line != want {
		t.Errorf("shard line mismatch:\nwant %q\ngot  %q", want, line)
	}
}

// The compile cache: a fresh cache dir is a miss (warned about on stderr); a
// second shard against the same dir hits and stays quiet. This runs the real
// binary: inside a test process the host keeps compiled guests in memory, so
// the on-disk cache is never consulted twice.
func TestSweepWarnsOnCompileCacheMiss(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	bin := filepath.Join(t.TempDir(), "mangosim")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gocmd, "build", "-o", bin, ".")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building mangosim: %v\n%s", err, b)
	}
	cache := t.TempDir()
	run := func(seed string) string {
		cmd := exec.Command(bin, "sweep", "--shard", digest, "--seeds", seed, "--out", t.TempDir(), "-wasm", wasmPath,
			"-cache", cache, "-stop", "3s", "-faults", "1", "-j", "1")
		var se bytes.Buffer
		cmd.Stderr = &se
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v\n%s", err, se.String())
		}
		return se.String()
	}
	if se := run("1:1"); !strings.Contains(se, "compile cache miss") {
		t.Fatalf("cold cache: no warning, stderr %q", se)
	}
	if se := run("2:2"); strings.Contains(se, "compile cache miss") {
		t.Fatalf("warm cache: warned: %q", se)
	}
}

func TestSweepUsageAndValidation(t *testing.T) {
	var so, se bytes.Buffer
	if rc := sweepCmd([]string{"--seeds", "1:2"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "usage") {
		t.Fatalf("rc=%d %q", rc, se.String())
	}
	wasm := filepath.Join(t.TempDir(), "x.wasm")
	os.WriteFile(wasm, []byte("\x00asm\x01\x00\x00\x00"), 0o644)
	for _, bad := range []string{"warmup", "sha256:abc", "sha256:" + strings.Repeat("G", 64), "md5:" + strings.Repeat("a", 64), digest + "0"} {
		se.Reset()
		if rc := sweepCmd([]string{"--shard", bad, "--seeds", "1:2", "--out", t.TempDir(), "-wasm", wasm}, &so, &se); rc != 2 || !strings.Contains(se.String(), "bad --shard") {
			t.Errorf("--shard %q accepted: rc=%d %q", bad, rc, se.String())
		}
	}
	se.Reset()
	if rc := sweepCmd([]string{"--shard", digest, "--seeds", "1:2", "--out", "gs://bucket/p", "-wasm", wasm}, &so, &se); rc != 2 || !strings.Contains(se.String(), "cloud backends are not built yet") {
		t.Fatalf("gs:// rc=%d %q", rc, se.String())
	}
	se.Reset()
	if rc := sweepCmd([]string{"--shard", digest, "--seeds", "1:2", "--out", t.TempDir(), "-wasm", wasm, "-mix", "bogus=1"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "unknown fault kind") {
		t.Fatalf("bad mix rc=%d %q", rc, se.String())
	}
	se.Reset()
	if rc := sweepCmd([]string{"--shard", digest, "--seeds", "1:2", "--out", t.TempDir(), "-wasm", wasm, "-target", "nosuch"}, &so, &se); rc != 2 || !strings.Contains(se.String(), "unknown target") {
		t.Fatalf("-target nosuch rc=%d %q", rc, se.String())
	}
}
