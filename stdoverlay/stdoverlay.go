// Package stdoverlay replaces a few standard-library files of a wasip1 guest
// build through `go build -overlay`. The replacements come in named sets
// (Set); each replaces whole upstream files and calls mangosim.* wasm imports
// that host exports. Write writes the merged overlay of any number of
// sets for the toolchain the go command selects.
//
// Every replaced file (Set.Files) and every upstream file a replacement
// relies on without replacing it (Set.Deps) is pinned by sha256, so a Go
// release that edits any of them is refused rather than mis-patched; that
// refusal wraps ErrUnknownToolchain, so a caller may fall back to building
// without the overlay while failing on every other overlay error. A file
// with no pinned hash is an added file: the set adds it to a package, and a
// toolchain in which it already exists is refused.
//
// The go command refuses an overlay of files beneath GOMODCACHE, which is
// where a toolchain fetched by GOTOOLCHAIN=auto lives. For such a GOROOT,
// Write builds a shadow GOROOT of symlinks under out with real directories
// only on the paths to the replaced files, and the build runs that
// toolchain's go with GOROOT pointing at the shadow. -trimpath output is
// byte-identical either way (fastpath's TestShadowGorootSameBytes).
//
// The sets and their sources: Sets, and _overlay/<set name>/<GOROOT/src
// path> in this directory.
//
// What must stay true of this package: SPEC.md in this directory.
package stdoverlay

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed _overlay
var files embed.FS

// File is one upstream standard-library file.
type File struct {
	Rel string // path under GOROOT/src, slash-separated
	// SHA256 are the accepted sha256s of the upstream file. Empty (Set.Files
	// only) means an added file: the set puts a new file into the package,
	// so Check refuses a toolchain in which Rel exists ("upstream now has
	// this file; re-review the set"), and the replacement has no upstream
	// source (Fix is not applied).
	Pins []Pin
}

// Pin is one accepted sha256 of an upstream file and the Go releases whose
// file has it. The releases are the one record of which toolchains a set was
// checked against: KnownGoVersions derives from them, and TestPinsGoroots
// (STDOVERLAY_GOROOTS) checks each against a real GOROOT of that release.
type Pin struct {
	SHA256 string   // hex sha256 of the upstream file (Sum); never empty in a pin table
	Go     []string // releases ("go1.24.4"), oldest first; nil only in test-built pins
}

func pin(sha string, gos ...string) Pin { return Pin{SHA256: sha, Go: gos} }

// Added reports whether f is an added file (no pinned hash).
func (f File) Added() bool { return len(f.Pins) == 0 }

// Hashes are the accepted sha256s of f, in pin order.
func (f File) Hashes() []string {
	var out []string
	for _, p := range f.Pins {
		out = append(out, p.SHA256)
	}
	return out
}

// Set is a named group of standard-library replacements.
type Set struct {
	Name    string   // short name ("fastpath"); the sources are _overlay/<Name>/<Rel>
	Desc    string   // name in errors: "build without the <Desc>" ("fast path")
	Files   []File   // replaced files
	Deps    []File   // upstream files the replacements rely on, pinned but not replaced
	Imports []string // the mangosim.* wasm imports the replacements call ("mangosim.sha256_block")
	// Detect, if set, replaces Imports as what identifies the set in a built
	// wasm (Identify): the subset of Imports that nothing outside this set
	// imports (mangosim/mmap and the compat overlays import mangosim.flock,
	// simnet imports mangosim.sock_listen and sock_dial, a bench guest
	// imports mangosim.crc32_update). A set whose every import is shared makes
	// its replacements call a marker import unconditionally (an init), so a
	// wasm built with the set always has it and one built without never does.
	Detect []string
	// Fix, if set, adapts a replacement source to the upstream file it
	// replaces (one of the pinned versions), for a source that cannot be the
	// same for all of them (exec.go).
	Fix func(rel string, upstream, src []byte) ([]byte, error)
}

// Identify returns the wasm imports that identify the set: any one of them in
// a wasm's import section means the wasm was built with the set. Each is
// imported by this set's replacements only (TestIdentifyUnique).
func (s Set) Identify() []string {
	if s.Detect != nil {
		return s.Detect
	}
	return s.Imports
}

// pinned is the Files that replace an upstream file, then Deps: the files
// whose upstream contents Check hashes. Added files are not among them.
func (s Set) pinned() []File {
	var out []File
	for _, f := range s.Files {
		if !f.Added() {
			out = append(out, f)
		}
	}
	return append(out, s.Deps...)
}

// versions are the releases every pinned file of s has a pin for: the
// toolchains whose files Check accepts for s, in the first file's pin order.
// A release that only some files name is not one of them.
func (s Set) versions() []string {
	var out []string
	for i, f := range s.pinned() {
		var names []string
		for _, p := range f.Pins {
			names = append(names, p.Go...)
		}
		if i == 0 {
			out = names
			continue
		}
		out = slices.DeleteFunc(out, func(v string) bool { return !slices.Contains(names, v) })
	}
	return out
}

// Fastpath routes SHA-256 block compression and CRC-32 (IEEE, Castagnoli)
// to the host (fastpath has the host half and the
// measurements). Each pin names the releases whose file has that hash.
//
// Deps:
//
//   - crypto/internal/fips140/sha256/sha256.go: Digest.h is [8]uint32, which
//     the host reads and writes as 8 little-endian words through
//     unsafe.Pointer (a type change would still compile), and block(dig, p)
//     is what the overlay's block function is called from.
//   - hash/crc32/crc32.go: the archInit*/archUpdate* hook contract that
//     crc32_otherarch.go fills in, and the ieeeTable8/castagnoliTable8 names
//     it uses.
var Fastpath = Set{
	Name: "fastpath",
	Desc: "fast path",
	Files: []File{
		{Rel: "crypto/internal/fips140/sha256/sha256block_noasm.go", Pins: []Pin{pin("b481697aa528de27d61b405f4cdc5f5ab262c0a64d291a6d8e17ecf2e6f0793d", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "hash/crc32/crc32_otherarch.go", Pins: []Pin{pin("d1ea13e0d46e3ed8ea97331f2c979f447a377a1dede1c585ff2454f500a5b38e", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
	},
	Deps: []File{
		{Rel: "crypto/internal/fips140/sha256/sha256.go", Pins: []Pin{
			pin("25831dcfd27f53c86d87ba9a3a9ef6851654b0aa4ec30e40f07b3714d7371b6d", "go1.24.4"),
			pin("94f8a5508cda46bc036b891d32eae19eb31253946d3442e44d4bb3e0341643b8", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "hash/crc32/crc32.go", Pins: []Pin{
			pin("e58a8bab79519fc144331e7a5f69246f5728762fff50c97e3bd6ffbe8096039e", "go1.24.4"),
			pin("85f9b1484d31d449fda4c70b6df4e8c78455b5384d06fecd5f7a359638de2f76", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
	},
	Imports: []string{"mangosim.sha256_block", "mangosim.crc32_update"},
	Detect:  []string{"mangosim.sha256_block"}, // crc32_update is also imported by the bench guest fastpath/fastbench/callguest
}

// Net routes the stock net package's TCP sockets (net.Listen, net.Dial,
// httptest.NewServer on 127.0.0.1) to the host instead of Go's in-guest fake
// network (host/loopback.go has the host half). The
// replacements are upstream's go1.27.3 files with marked "mangosim:" regions:
//
//   - net/net_fake.go: socket() sends SOCK_STREAM tcp/tcp4/tcp6 to
//     mangosim.sock_listen / mangosim.sock_dial and reads the addresses back with
//     mangosim.sock_name; every other socket (UDP, Unix) goes to upstream's
//     socket, kept verbatim as fakeSocket. fakeListen makes the file a
//     Unix socket bound to a path has (mangosimBindFile; EADDRINUSE when the
//     path exists, as bind(2)), which upstream's UnixListener.close unlinks,
//     and a Unix bind of a bare name (no directory component) is accepted,
//     as bind(2) accepts it: it binds in the working directory (its file is
//     the name there), and an abstract "@name" binds no file, as on Linux.
//     A fake socket's SO_SNDBUF (UDP and Unix) is accepted too
//     (setWriteBuffer, as Linux's, which never errors), so servers that set
//     the buffer run. A wildcard bind (no IP, 0.0.0.0, [::]) registers
//     under its family's wildcard slot a second time (a dual-stack [::]
//     bind holds the v4 slot too), and a lookup of a loopback destination
//     falls back to it, so a wildcard-bound socket receives what another
//     socket of the same guest sends to a loopback address of its port (a
//     wildcard dial's 127.0.0.1:port included; a datagram to a non-loopback
//     address arrives nowhere, as before) and sends with a loopback source
//     (127.0.0.1, or ::1 to a v6-only receiver), so its replies arrive, as
//     on Linux; a bind whose family's slot is held is EADDRINUSE, as
//     bind(2) without SO_REUSEADDR refuses it, and a closed socket frees
//     the port again.
//     (go1.24.4's upstream file differs only in writeMsgInet4/6, where
//     go1.27 fixed a nil-interface bug.) A UDP send that finds no socket — a
//     connected write's ECONNRESET, an unconnected send's silent drop, the
//     drop when the socket it found has no queue — calls mangosim.udp_nomatch
//     first, so the host counts the misses and exec's timeout verdict names
//     their addresses (host/udpnomatch.go); a send that reaches a socket
//     never calls it.
//   - net/fd_fake.go: accept() gives an accepted connection the addresses
//     the host reports (upstream leaves them empty), so http.Request's
//     RemoteAddr is a real address. (go1.24.4's differs only in comments.)
//   - net/interface_stub.go: net.Interfaces, InterfaceAddrs,
//     InterfaceByIndex/InterfaceByName and an interface's Addrs report the
//     node's interfaces instead of upstream's empty answer: lo (127.0.0.1/8,
//     ::1/128, up|loopback|running) and eth0 (up|broadcast|multicast|running),
//     whose IPv4 is the node's own (mangosim.sock_name(-1),
//     so two nodes of one run list different rows) with Linux's MTU, flags
//     and a MAC derived from the node's address; MulticastAddrs stays empty
//     (the node joins no multicast groups). Everything is a pure function of
//     the node's address: no draw and no trace line. (Upstream's file is the
//     same from go1.24.4 to go1.27.3.)
//   - net/sockopt_fake.go, net/tcpsockopt_stub.go: SetKeepAlive,
//     SetKeepAlivePeriod, SetNoDelay, SetLinger and the buffer sizes of a
//     host TCP socket return nil and set nothing (the simulated network has
//     none of them), as Linux accepts them; upstream's ENOPROTOOPT made
//     servers that check the error (etcd's keepalive listener) close every
//     accepted connection. UDP and Unix sockets keep upstream's answers,
//     but net_fake.go's setWriteBuffer answers nil for them all.
//     (Upstream's two files are the same from go1.24.4 to go1.27.3.)
//
// Deps:
//
//   - net/fd_wasip1.go: closeRead/closeWrite of a host socket (no fakeNetFD)
//     shut it down through the pfd, which is what TCPConn.CloseWrite needs.
//   - net/file_wasip1.go: FileListener/FileConn (simnet's path) build
//     their netFD with fd_fake.go's newPollFD, which the set replaces.
var Net = Set{
	Name: "net",
	Desc: "net overlay",
	Files: []File{
		{Rel: "net/net_fake.go", Pins: []Pin{
			pin("4b17916dd0605c13d6de8a397e867a6b49b11e1b8a66323a3ba9354501dbeb54", "go1.24.4", "go1.25.0"),
			pin("784b369c57be52fa87ace5f10e07e3c24b45d549639e1487734b793024188df3", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "net/fd_fake.go", Pins: []Pin{
			pin("934c7aceb105fbf346cf6c4343fb8aeae49b3d47161198fa7cdc2ee2a468ad86", "go1.24.4"),
			pin("544bc4bdded58ee13ea2db8f5b11631afc647df8bac13f6693d692dd290f57b3", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "net/interface_stub.go", Pins: []Pin{pin("da6e430fd555e2c2acaec31f241e7d3ae5265e6f543bc20652481a6ae066c920", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "net/sockopt_fake.go", Pins: []Pin{pin("bdba169556903d963cbd678e8ed6b70bbdd87257b4e658f94c2d9ccbc374d64b", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "net/tcpsockopt_stub.go", Pins: []Pin{pin("95fae3835bd80bbefbded9bf91eae9c0988ed93c69d996a4c453979fa6a05650", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
	},
	Deps: []File{
		{Rel: "net/fd_wasip1.go", Pins: []Pin{pin("629fc5dc83f12fbe23737bff209b1598554220bfb45d834cf56806c8d1191571", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "net/file_wasip1.go", Pins: []Pin{pin("d913f74b21cb6d1efafe5c79834d45c00a151ac5ec32679e977f779b0bbe0993", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
	},
	Imports: []string{"mangosim.sock_listen", "mangosim.sock_dial", "mangosim.sock_name", "mangosim.udp_nomatch"},
	Detect:  []string{"mangosim.sock_name"}, // sock_listen and sock_dial are also imported by simnet
}

// Sets are all the sets (the registry Lookup searches), one table literal.
// To add a set: write <name>.go with the Set value and its source under
// _overlay/<name>/, and add one line here (TestSetsTable fails until both
// are done). The order is that of the former init()-appended registry
// (Fastpath, Net, then Exec, Sched, Syscall; Yield and Leak appended, Cleanup
// last) and is pinned by TestSetsTable;
// cmd/mangosim's env and fastimports iterate it. Write takes its own list and
// does not consult Sets; the order of sets passed to Write does not change
// the overlay it writes (no file belongs to two sets).
var Sets = []Set{Fastpath, Net, Exec, Sched, Syscall, Yield, Leak, Cleanup}

// Lookup returns the set named name.
func Lookup(name string) (Set, bool) {
	for _, s := range Sets {
		if s.Name == name {
			return s, true
		}
	}
	return Set{}, false
}

// Source returns the replacement source of rel in set s.
func Source(s Set, rel string) ([]byte, error) {
	return files.ReadFile(path.Join("_overlay", s.Name, rel))
}

// Build is what Write produced. Run Go (not whatever "go" is on PATH) with
// Env added to the environment and Flags added to `go build`:
//
//	env $Env GOOS=wasip1 GOARCH=wasm $Go build $Flags ...
type Build struct {
	Go      string   // the go command to run
	Env     []string // extra environment (GOROOT and GOTOOLCHAIN for a shadow GOROOT; else empty)
	Overlay string   // overlay JSON
	Shadow  bool     // a shadow GOROOT is in use
}

// Flags are the go build flags of b.
func (b Build) Flags() []string { return []string{"-overlay=" + b.Overlay} }

// Options of Write.
type Options struct {
	Go     string   // go command (default "go" on PATH)
	Dir    string   // directory whose go.mod picks the toolchain (default ".")
	Env    []string // extra environment for the go command
	Shadow bool     // use a shadow GOROOT even if GOROOT is not under GOMODCACHE (tests)
	// Edit, if set, rewrites the source of each replaced file before it is
	// written (fastpath's HostMin uses it). It is called for every replaced
	// file of every set given to Write, with that set, so an Edit meant for
	// one set must check s.Name and return src unchanged for the others.
	Edit func(s Set, rel string, src []byte) ([]byte, error)
}

// GoEnv is the part of `go env` that Write needs.
type GoEnv struct {
	GOROOT     string // root of the toolchain's standard library
	GOMODCACHE string // module cache directory; a GOROOT beneath it forces a shadow GOROOT
	GOVERSION  string // toolchain version, e.g. "go1.24.3"
}

// GoEnv runs `go env` for the toolchain o selects.
func (o Options) GoEnv() (GoEnv, error) {
	g := o.Go
	if g == "" {
		g = "go"
	}
	c := exec.Command(g, "env", "-json", "GOROOT", "GOMODCACHE", "GOVERSION")
	c.Dir = o.Dir
	c.Env = append(os.Environ(), o.Env...)
	var se bytes.Buffer
	c.Stderr = &se
	out, err := c.Output()
	if err != nil {
		return GoEnv{}, fmt.Errorf("go env: %v\n%s", err, se.Bytes())
	}
	var e GoEnv
	if err := json.Unmarshal(out, &e); err != nil {
		return e, fmt.Errorf("go env: %v", err)
	}
	if e.GOROOT == "" {
		return e, fmt.Errorf("go env: no GOROOT")
	}
	return e, nil
}

// Sum is the hex sha256 of b, as Pin.SHA256 holds it.
func Sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// under reports whether p is dir or beneath it.
func under(p, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Write writes the merged overlay of sets under out (out/files,
// out/overlay.json and, if needed, out/goroot) for the toolchain that o.Go
// selects in o.Dir. It refuses, with an error and without touching out, no
// sets, a toolchain in which any file of any set's Files or Deps is not one
// of its pinned versions, two sets that replace the same file, a file that
// one set replaces and another pins as an unchanged Dep (that set relies on
// the upstream contents, which the first set changes), and a replacement
// whose source or Edit fails. Only an I/O error while writing out (after
// every check passed) can leave a partial out behind.
func Write(o Options, out string, sets ...Set) (Build, error) {
	e, err := o.GoEnv()
	if err != nil {
		return Build{}, err
	}
	return WriteFor(o, e, out, sets...)
}

// ErrUnknownToolchain is (wrapped in) Check's and Write's error when a
// toolchain is not a version the sets pin: a file's sha256 is none of its
// accepted ones, or a pinned file is absent (SPEC.md invariant 1). A caller
// that falls back to building without the overlay tests for it with errors.Is;
// any other error is a failure to fix, not a toolchain to skip.
var ErrUnknownToolchain = errors.New("stdoverlay: unknown toolchain")

// KnownGoVersions are the Go releases every set accepts (the intersection of
// the releases each set's pins name), oldest first. mangosim env names them
// when it refuses a toolchain as unknown.
func KnownGoVersions() []string { return knownGoVersions(Sets) }

func knownGoVersions(sets []Set) []string {
	var out []string
	for i, s := range sets {
		vs := s.versions()
		if i == 0 {
			out = vs
			continue
		}
		out = slices.DeleteFunc(out, func(v string) bool { return !slices.Contains(vs, v) })
	}
	slices.SortFunc(out, version.Compare)
	return slices.Compact(out)
}

// UnknownVersionPhrase is the stable clause of Check's unknown-version
// refusal ("... has sha256 <h>, <phrase> <Desc> knows (...)"). The refusal's
// text is byte-identical to the pre-sentinel one (fastpath's write.golden and
// cmd/mangosim's build test pin it), so it carries none of ErrUnknownToolchain's
// words; a caller that sees only the text, not the error value (a
// subprocess's stderr, cmd/mangosim's TestEnvCmdExec), matches on this phrase.
const UnknownVersionPhrase = "not a version mangosim's"

// unknownToolchain is Check's unknown-version refusal. Error is the refusal
// text itself and Unwrap is ErrUnknownToolchain, so errors.Is holds without
// the sentinel's words in the text (a %w prefix would put them there).
type unknownToolchain struct {
	msg string // the refusal text, Check's own format for it
}

func (e unknownToolchain) Error() string { return e.msg }
func (e unknownToolchain) Unwrap() error { return ErrUnknownToolchain }

// Check returns an error unless every file of every set's Files and Deps
// under goroot is one of its pinned versions and no added file exists there.
// version names the toolchain in the error. The refusal of a file whose hash
// is none of its accepted ones, or of a pinned file that does not exist,
// wraps ErrUnknownToolchain; the refusals of an added file upstream now has and
// of a file Check cannot read for any other reason do not (they name the fix,
// and no version of the set is involved).
func Check(goroot, version string, sets ...Set) error {
	for _, s := range sets {
		for _, f := range s.Files {
			if !f.Added() {
				continue
			}
			if _, err := os.Lstat(filepath.Join(goroot, "src", filepath.FromSlash(f.Rel))); err == nil {
				return fmt.Errorf("%s: GOROOT/src/%s exists, but mangosim's %s adds it; upstream now has this file, re-review the set; build without the %s",
					version, f.Rel, s.Desc, s.Desc)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s: %v; build without the %s", version, err, s.Desc)
			}
		}
		for _, f := range s.pinned() {
			up, err := os.ReadFile(filepath.Join(goroot, "src", filepath.FromSlash(f.Rel)))
			if errors.Is(err, fs.ErrNotExist) {
				// A Go that moved or dropped a pinned file is a version the
				// pins do not know, like one that edited it.
				return unknownToolchain{fmt.Sprintf(
					"%s: GOROOT/src/%s does not exist, %s %s knows; build without the %s",
					version, f.Rel, UnknownVersionPhrase, s.Desc, s.Desc)}
			}
			if err != nil {
				return fmt.Errorf("%s: %v; build without the %s", version, err, s.Desc)
			}
			if h := Sum(up); !slices.Contains(f.Hashes(), h) {
				return unknownToolchain{fmt.Sprintf(
					"%s: GOROOT/src/%s has sha256 %s, %s %s knows (%s); build without the %s",
					version, f.Rel, h, UnknownVersionPhrase, s.Desc, strings.Join(f.Hashes(), ", "), s.Desc)}
			}
		}
	}
	return nil
}

// WriteFor is Write for the toolchain described by e (Write runs `go env`
// to get it).
func WriteFor(o Options, e GoEnv, out string, sets ...Set) (Build, error) {
	var b Build
	if len(sets) == 0 {
		return b, fmt.Errorf("stdoverlay: no sets")
	}
	seen := map[string]string{}
	for _, s := range sets {
		for _, f := range s.Files {
			if prev, ok := seen[f.Rel]; ok {
				return b, fmt.Errorf("stdoverlay: sets %s and %s both replace %s", prev, s.Name, f.Rel)
			}
			seen[f.Rel] = s.Name
		}
	}
	for _, s := range sets {
		for _, f := range s.Deps {
			if by, ok := seen[f.Rel]; ok && by != s.Name {
				return b, fmt.Errorf("stdoverlay: set %s replaces %s, which set %s relies on unchanged (a Dep)", by, f.Rel, s.Name)
			}
		}
	}
	if err := Check(e.GOROOT, e.GOVERSION, sets...); err != nil {
		return b, err
	}
	// Every source and edit before anything is written, so that their
	// failure leaves out untouched too.
	type repl1 struct {
		rel string // path under GOROOT/src, slash-separated
		src []byte // replacement source after Fix and Edit
	}
	var srcs []repl1
	for _, s := range sets {
		for _, f := range s.Files {
			src, err := sourceFor(s, f, e.GOROOT)
			if err != nil {
				return b, fmt.Errorf("%s: %w", e.GOVERSION, err)
			}
			if o.Edit != nil {
				if src, err = o.Edit(s, f.Rel, src); err != nil {
					return b, err
				}
			}
			srcs = append(srcs, repl1{f.Rel, src})
		}
	}
	var err error
	if out, err = filepath.Abs(out); err != nil {
		return b, err
	}
	for _, sub := range []string{"files", "goroot"} {
		if err := os.RemoveAll(filepath.Join(out, sub)); err != nil {
			return b, err
		}
	}
	root := e.GOROOT
	b.Go = o.Go
	if b.Go == "" {
		b.Go = "go"
	}
	b.Env = append(b.Env, o.Env...)
	if o.Shadow || under(e.GOROOT, e.GOMODCACHE) {
		root = filepath.Join(out, "goroot")
		var rels []string
		for _, s := range sets {
			for _, f := range s.Files {
				rels = append(rels, path.Dir(f.Rel))
			}
		}
		if err := shadow(e.GOROOT, root, rels); err != nil {
			return b, err
		}
		b.Shadow = true
		b.Go = filepath.Join(root, "bin", "go")
		b.Env = append(b.Env, "GOROOT="+root, "GOTOOLCHAIN=local")
	}
	repl := map[string]string{}
	for _, f := range srcs {
		dst := filepath.Join(out, "files", filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return b, err
		}
		if err := os.WriteFile(dst, f.src, 0o644); err != nil {
			return b, err
		}
		repl[filepath.Join(root, "src", filepath.FromSlash(f.rel))] = dst
	}
	js, err := json.MarshalIndent(struct {
		Replace map[string]string // go build -overlay JSON: GOROOT file path -> replacement file path
	}{repl}, "", "  ")
	if err != nil {
		return b, err
	}
	b.Overlay = filepath.Join(out, "overlay.json")
	return b, os.WriteFile(b.Overlay, js, 0o644)
}

// shadow makes dst a copy of the tree src made of symlinks, except that every
// directory on the way to each of dirs (relative to src/src) is a real
// directory, so that overlay paths through them are not beneath GOMODCACHE.
func shadow(src, dst string, dirs []string) error {
	real := map[string]bool{".": true, "src": true}
	for _, d := range dirs {
		for p := path.Join("src", d); p != "src"; p = path.Dir(p) {
			real[p] = true
		}
	}
	var link func(rel string) error
	link = func(rel string) error {
		if err := os.MkdirAll(filepath.Join(dst, filepath.FromSlash(rel)), 0o755); err != nil {
			return err
		}
		ents, err := os.ReadDir(filepath.Join(src, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		for _, en := range ents {
			r := path.Join(rel, en.Name())
			if real[r] {
				if err := link(r); err != nil {
					return err
				}
				continue
			}
			if err := os.Symlink(filepath.Join(src, filepath.FromSlash(r)), filepath.Join(dst, filepath.FromSlash(r))); err != nil {
				return err
			}
		}
		return nil
	}
	return link(".")
}
