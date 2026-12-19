package stdoverlay

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Exec runs os/exec children as child guests of the same simulated node
// (host/proc.go has the host half). The replacements
// are upstream's go1.27.3 files with marked "mangosim:" regions:
//
//   - syscall/syscall_wasip1.go: StartProcess, Wait4 and Kill call
//     mangosim.proc_spawn, proc_wait and proc_kill; WaitStatus decodes the
//     host's status. SysProcAttr declares Setsid, Setpgid and Pgid, and
//     StartProcess refuses a spawn that sets any of them through
//     mangosim.sysprocattr (a host-visible stub, as the syscall set's Statfs). internal/strconv.Itoa (go1.24.4: internal/itoa) is a
//     local itoa, so the one copy builds on both; nothing else changes.
//   - os/pipe_wasm.go: Pipe over mangosim.pipe (upstream returns ENOSYS).
//   - os/wait_unimp.go: on wasip1, Process.blockUntilWaitable waits for the
//     child's exit through the poller (mangosim.proc_waitfd), so Wait4 never
//     parks the whole single-threaded guest in the host while other
//     goroutines still have the child's pipes to drain.
//   - os/executable_wasm.go: executable answers host.SelfExe's value (the
//     literal "/mangosim/self.wasm"; a standard-library file cannot import
//     the host) for both argv[0] values mangosim gives a guest — SelfExe, and
//     host.DefaultArgv0 ("guest") — so os.Executable works in any binary
//     mangosim exec runs, as the process-name readers of a native suite
//     (OpenTelemetry's process detector, traefik) expect, whether or not the
//     binary ever reaches os/exec. Any other argv[0] keeps upstream's error.
//   - os/exec/lp_wasm.go: lookPath searches the simulated disk as
//     lp_unix.go does (upstream finds nothing). go1.24.4's file names the
//     function LookPath (go1.27 moved LookPath to lookpath.go), so Fix
//     renames it there.
//
// Deps:
//
//   - os/exec_unix.go: Process.wait is syscall.Wait4(pid) and
//     Process.signal is syscall.Kill(pid), so the handle StartProcess
//     returns may be 0 (go1.24.4; go1.25.0, which differs from go1.27 only
//     in spelling errProcessReleased as errors.New; go1.26.10 = go1.27.0 =
//     go1.27.3).
//   - os/pidfd_other.go: no pidfd on wasip1, so os keeps only the pid
//     (the same in all of them).
//
// go1.25.0's replaced files are go1.24.4's (lp_wasm.go defines LookPath, so
// Fix renames); go1.26.10's are go1.27's.
//
// os/exec_posix.go (startProcess passes f.Fd() of each attr.Files entry and
// execenv.Default when Env is nil) differs between go1.24.4 and go1.27 in
// unrelated code and is not pinned.
var Exec = Set{
	Name: "exec",
	Desc: "exec overlay",
	Files: []File{
		{Rel: "syscall/syscall_wasip1.go", Pins: []Pin{
			pin("1c312f27ab74156cb04656239d28be6e23aaacb90bb110db30490f9f6daddcd3", "go1.24.4", "go1.25.0"),
			pin("2017243455e2f7f62bdd0c36040be61af3989b5d96ab81d115d24228657ed1b1", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "os/pipe_wasm.go", Pins: []Pin{pin("489f8474573b072f95ca0522dd9cc8c92a5e9e9e6eff97f892d49b8f4b7a4d7b", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "os/wait_unimp.go", Pins: []Pin{pin("1aaefda3a61a0d20f5f374f6181c1eced43612df07a8e82948c6124f4a46abcc", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "os/executable_wasm.go", Pins: []Pin{pin("f63828c80a46c8b05895aaee425d5a766c112c2a02904b60a2d0868abed531d4", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "os/exec/lp_wasm.go", Pins: []Pin{
			pin("68e9883164587f40fb239609cbd64b921e672d37e5fc993e59572dbf3ed0f52e", "go1.24.4", "go1.25.0"),
			pin("0f96273c2fe46bce8a32d1c2d7d371cd08a6368dcafb6f00803c2c5c5b3b72db", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
	},
	Deps: []File{
		{Rel: "os/exec_unix.go", Pins: []Pin{
			pin("8313dc235f5623f1474cdd802305a397ce6da6c0bc11fd40ca3f85c0dd73d9eb", "go1.24.4"),
			pin("a2635bff41614353eb33eb4a6c075f3e0a984cd996db68935e632e0f39c449d5", "go1.25.0"),
			pin("6e5581c9945c2364c01c26ed4d8659f0b0c10cd32b4eab3000132dc98e8e92f4", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "os/pidfd_other.go", Pins: []Pin{pin("fad483ca74092ba62abc53c236e2b19f553e6dd3bbe5be11dd50c52d3f1fe751", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
	},
	Imports: []string{"mangosim.pipe", "mangosim.proc_spawn", "mangosim.proc_wait", "mangosim.proc_waitfd", "mangosim.proc_kill", "mangosim.sysprocattr"},
	// proc_kill is also imported by the test guest host/testdata/callspin, built without this set.
	Detect: []string{"mangosim.pipe", "mangosim.proc_spawn", "mangosim.proc_wait", "mangosim.proc_waitfd"},
	Fix:    fixExec,
}

// fixExec adapts the exec set's go1.27 sources to the upstream file they
// replace.
func fixExec(rel string, upstream, src []byte) ([]byte, error) {
	if rel != "os/exec/lp_wasm.go" || !bytes.Contains(upstream, []byte("\nfunc LookPath(")) {
		return src, nil
	}
	const from, to = "\nfunc lookPath(", "\nfunc LookPath("
	if bytes.Count(src, []byte(from)) != 1 {
		return nil, fmt.Errorf("stdoverlay: %s: no single %q to rename", rel, from[1:])
	}
	return bytes.Replace(src, []byte(from), []byte(to), 1), nil
}

// sourceFor is the replacement source of f in s for the toolchain at
// goroot: Source, then s.Fix with the upstream file.
func sourceFor(s Set, f File, goroot string) ([]byte, error) {
	src, err := Source(s, f.Rel)
	if err != nil || s.Fix == nil || f.Added() {
		return src, err
	}
	up, err := os.ReadFile(filepath.Join(goroot, "src", filepath.FromSlash(f.Rel)))
	if err != nil {
		return nil, err
	}
	return s.Fix(f.Rel, up, src)
}

// KeyFormat is the first thing Key hashes. It stands for the code that turns
// a set's sources into overlay files (each Set.Fix, and Write's layout and
// generated files), which Key cannot hash: bump it in any change to that
// code that can change what Write writes, or an old cache directory would be
// reused for a different overlay.
const KeyFormat = "stdoverlay/4"

// Key is a short hex hash of what an overlay of sets written for the
// toolchain e depends on: KeyFormat, the toolchain (GOROOT, GOVERSION) and
// every set's name, pins and replacement sources. With KeyFormat kept up to
// date, two calls agree only when Write would write the same overlay
// (without Options.Edit), so it names a cache directory that does not go
// stale: <cache>/std-<Key>. The order of sets does not matter (Write's
// overlay does not depend on it either), so -std net,exec and -std exec,net
// share one directory.
func Key(e GoEnv, sets ...Set) (string, error) {
	sets = slices.Clone(sets)
	slices.SortFunc(sets, func(a, b Set) int { return strings.Compare(a.Name, b.Name) })
	h := sha256.New()
	str := func(s string) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	str(KeyFormat)
	str(e.GOROOT)
	str(e.GOVERSION)
	for _, s := range sets {
		str(s.Name)
		for _, f := range s.Files {
			str("F" + f.Rel)
			for _, x := range f.Hashes() {
				str(x)
			}
			src, err := Source(s, f.Rel)
			if err != nil {
				return "", err
			}
			str(string(src))
		}
		for _, f := range s.Deps {
			str("D" + f.Rel)
			for _, x := range f.Hashes() {
				str(x)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}
