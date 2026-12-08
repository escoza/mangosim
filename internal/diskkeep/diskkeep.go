// Package diskkeep writes a replayed run's kept disk trees into a host
// directory: one capture per power loss, one at a test's first error line,
// one per node at the end of the run, each under a size bound and named in a
// manifest that is written only when the tree is complete. It imports only
// disk, for the Tree alias that is its one view of a disk, and nothing here
// reads the host, the trace or the clock. See SPEC.md for the layout, the
// manifest fields and the invariants.
package diskkeep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.escoza.com/mangosim/disk"
)

const (
	// ErrorMark is the ErrorLine trigger for a line that is an unescaped
	// error mark (the first t.Error or t.Fatal line of a test). The capture
	// directory is fail-n<node>.
	ErrorMark = "error-mark"
	// HiddenMark is the ErrorLine trigger for a line where an escape may
	// hide an error mark. The capture directory is hidden-n<node>.
	HiddenMark = "hidden-mark"

	// manifestName is the manifest's file name, directly under DIR.
	manifestName = "MANIFEST.json"
	// formatVersion is the manifest's "format" number.
	formatVersion = 1

	// entryCost is the bytes charged per created entry, whatever its kind:
	// the order of an inode plus one block on ext4.
	entryCost = 4096
	// maxNameLen is the longest name written, in bytes (Linux NAME_MAX).
	maxNameLen = 255
	// maxPathLen, the longest absolute host path of a written entry, is per
	// OS: pathmax_bsd.go (1023, macOS and the BSDs) and pathmax_other.go (4095).

	// defaultMaxMiB is the bound in MiB when the user gives none.
	defaultMaxMiB = 1024
	// maxMiB is the largest count of MiB whose bytes fit an int64.
	maxMiB = math.MaxInt64 >> 20
)

// Request is a parsed -keep-disk setting. A nil *Request means off: Check
// and Used say so, and nothing is written. It is built only by Parse.
type Request struct {
	dir      string // absolute host directory of the tree; "" only on a zero Request, which nobody builds
	maxBytes int64  // bytes; entry charges plus file bytes over every capture and the manifest stay within it
	origin   string // the setting's name as the user typed it (-keep-disk or MANGOSIM_KEEP_DISK); messages only
	maxName  string // the size-bound setting's name (-keep-disk-max-mb or MANGOSIM_KEEP_DISK_MAX_MB); messages only
	used     bool   // Open succeeded once; false until then, so a request no replay applied is still caught
}

// RunInfo is what the manifest says about the run.
type RunInfo struct {
	Target string // the target's name, as the replay's header names it
	Seed   uint64 // the run's seed
}

// Parse turns the two settings into a Request. dir "" and maxMB "" give a
// nil request (the setting is off). maxMB without dir is an error. A
// relative dir is made absolute, so the tree is where the caller's shell
// is, not where a go test child runs. maxMB is a whole number of MiB from 1
// to 8796093022207; "" is the default of 1024. origin names the setting in
// messages, and names its size-bound companion after it.
func Parse(dir, maxMB, origin string) (*Request, error) {
	if dir == "" {
		if maxMB != "" {
			return nil, fmt.Errorf("%s without %s: a size bound needs a directory", boundName(origin), origin)
		}
		return nil, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", origin, dir, err)
	}
	maxBytes := int64(defaultMaxMiB) << 20
	if maxMB != "" {
		n, err := parseMiB(maxMB)
		if err != nil {
			return nil, fmt.Errorf("%s %q: %w", boundName(origin), maxMB, err)
		}
		maxBytes = n << 20
	}
	return &Request{dir: abs, maxBytes: maxBytes, origin: origin, maxName: boundName(origin)}, nil
}

// parseMiB parses a count of MiB: decimal digits only, from 1 to maxMiB, so
// the bytes fit an int64.
func parseMiB(s string) (int64, error) {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("must be a whole number of MiB from 1 to %d, written in decimal digits", int64(maxMiB))
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > int64(maxMiB) {
		return 0, fmt.Errorf("must be a whole number of MiB from 1 to %d", int64(maxMiB))
	}
	return n, nil
}

// boundName returns the name of origin's size-bound companion: a flag's
// (origin starts with "-") -max-mb form, or else a setting's _MAX_MB form.
// It tells the two apart by the dash, not by the setting's prefix, so no
// partial setting name is written here (cmd/mangosim TestEnvVars).
func boundName(origin string) string {
	if strings.HasPrefix(origin, "-") {
		return origin + "-max-mb"
	}
	return origin + "_MAX_MB"
}

// Check applies the DIR rules before any run starts: DIR does not exist, or
// is an empty directory; its parent exists and is a directory. A file, a
// symbolic link (to an empty directory too) and a non-empty directory are
// refused, never merged into. A nil request passes.
func (r *Request) Check() error {
	if r == nil {
		return nil
	}
	fi, err := os.Stat(filepath.Dir(r.dir))
	if err != nil {
		return fmt.Errorf("%s %q: parent directory: %w", r.origin, r.dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s %q: parent %q is not a directory", r.origin, r.dir, filepath.Dir(r.dir))
	}
	fi, err = os.Lstat(r.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s %q: %w", r.origin, r.dir, err)
	}
	return checkDir(r.origin, r.dir, fi, os.ReadDir)
}

// checkDir refuses a DIR that exists and is not an empty directory. Lstat
// is the caller's, so the mode is the link's own, not its target's.
func checkDir(origin, dir string, fi fs.FileInfo, readDir func(string) ([]fs.DirEntry, error)) error {
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s %q is a symbolic link; name a directory that does not exist or is empty", origin, dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s %q is not a directory; name a directory that does not exist or is empty", origin, dir)
	}
	ents, err := readDir(dir)
	if err != nil {
		return fmt.Errorf("%s %q: %w", origin, dir, err)
	}
	if len(ents) > 0 {
		return fmt.Errorf("%s %q is not empty (%d entries); an existing tree is never merged into", origin, dir, len(ents))
	}
	return nil
}

// Open creates DIR when absent, opens it as an os.Root and returns the Sink
// of one run. DIR is reached only through an os.Root on its parent and is
// made with an exclusive Mkdir, so a file or a symbolic link swapped in for
// DIR since Check is refused, not followed. A request opens once: a second
// Open is an error. A nil request is a caller error: the setting is off.
func (r *Request) Open(run RunInfo) (*Sink, error) {
	if r == nil {
		return nil, errors.New("diskkeep: Open on a nil request (the setting is off)")
	}
	if r.used {
		return nil, fmt.Errorf("%s %q: opened twice; one request writes one tree", r.origin, r.dir)
	}
	if err := r.Check(); err != nil {
		return nil, err
	}
	if openChecked != nil {
		openChecked(r)
	}
	base := filepath.Base(r.dir)
	parent, err := os.OpenRoot(filepath.Dir(r.dir))
	if err != nil {
		return nil, fmt.Errorf("%s %q: parent directory: %w", r.origin, r.dir, err)
	}
	defer parent.Close()
	if err := parent.Mkdir(base, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("%s %q: %w", r.origin, r.dir, err)
	}
	fi, err := parent.Lstat(base)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", r.origin, r.dir, err)
	}
	if err := checkDir(r.origin, r.dir, fi, func(string) ([]fs.DirEntry, error) {
		return readDirRoot(parent, base)
	}); err != nil {
		return nil, err
	}
	// The kernel counts the path with every symbolic link resolved (macOS
	// namei adds a link's target length), so the cap counts the longer of
	// DIR as given and DIR resolved. A directory that cannot be resolved is
	// refused: there is no bound to count against.
	capDir, err := evalSymlinks(r.dir)
	if err != nil {
		return nil, fmt.Errorf("%s %q: resolving the directory for the path bound: %w", r.origin, r.dir, err)
	}
	if len(capDir) < len(r.dir) {
		capDir = r.dir
	}
	root, err := parent.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", r.origin, r.dir, err)
	}
	r.used = true
	return &Sink{root: root, dir: capDir, maxBytes: r.maxBytes, maxName: r.maxName, run: run, caps: []capEntry{}}, nil
}

// evalSymlinks resolves DIR for the path cap in Open; a variable only so a
// test can make the resolution fail (TestOpenUnresolvable).
var evalSymlinks = filepath.EvalSymlinks

// openChecked, when set, runs inside Open after Check passed and before
// DIR's parent is opened, so a test can swap something in for DIR between
// the two layers and see the second refuse it alone (TestOutputDirRules).
// Only the package's tests set it, through useOpenChecked; nil in every
// other build, where it costs a nil check per Open.
var openChecked func(r *Request)

// readDirRoot lists base inside r, for checkDir.
func readDirRoot(r *os.Root, base string) ([]fs.DirEntry, error) {
	f, err := r.Open(base)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// Origin is the setting's name as the user typed it (-keep-disk or
// MANGOSIM_KEEP_DISK), for a caller's own messages. A nil request has none.
func (r *Request) Origin() string {
	if r == nil {
		return ""
	}
	return r.origin
}

// Dir is the absolute directory the tree goes in. A nil request has none.
func (r *Request) Dir() string {
	if r == nil {
		return ""
	}
	return r.dir
}

// Used reports whether Open succeeded on r once. A nil request is used: there
// is nothing to apply, so a guard that checks it raises no error.
func (r *Request) Used() bool {
	return r == nil || r.used
}

// MaxMiB is the size bound in whole MiB (Parse keeps whole MiB), for a caller
// that passes the setting on as MANGOSIM_KEEP_DISK_MAX_MB. A nil request has
// none.
func (r *Request) MaxMiB() int64 {
	if r == nil {
		return 0
	}
	return r.maxBytes >> 20
}

// Delegate marks r applied by a child process that opens the same setting
// itself (a go test run of a sim.Run scenario: the replay runs there). The
// caller has Checked r and gives the child DIR and the bound; it must not
// Open r. Whether the child wrote a tree is for ReadSummary to say.
func (r *Request) Delegate() {
	if r != nil {
		r.used = true
	}
}

// ReadSummary reads the MANIFEST.json a delegated child wrote in DIR and
// returns its counts (Charged is 0: the manifest does not record it). It
// refuses a missing or malformed manifest, a format it does not know, and one
// that names another target, seed or trace hash than the replay the caller
// ran: a tree that is not this run's is no capture of it.
func (r *Request) ReadSummary(run RunInfo, traceSHA256 string) (Summary, error) {
	if r == nil {
		return Summary{}, errors.New("diskkeep: ReadSummary on a nil request (the setting is off)")
	}
	b, err := os.ReadFile(filepath.Join(r.dir, manifestName))
	if err != nil {
		return Summary{}, fmt.Errorf("%s: %w", manifestName, err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Summary{}, fmt.Errorf("%s: %w", manifestName, err)
	}
	switch {
	case m.Format != formatVersion:
		return Summary{}, fmt.Errorf("%s: format %d, want %d", manifestName, m.Format, formatVersion)
	case m.Target != run.Target || m.Seed != run.Seed:
		return Summary{}, fmt.Errorf("%s is of %s seed %d, not %s seed %d", manifestName, m.Target, m.Seed, run.Target, run.Seed)
	case m.TraceSHA256 != traceSHA256:
		return Summary{}, fmt.Errorf("%s has trace sha256 %s, not %s", manifestName, m.TraceSHA256, traceSHA256)
	}
	return countCaptures(m.Captures), nil
}

// Tree is what a capture reads: every directory and regular file under a
// disk's root, a directory before its entries. *disk.FS implements it
// (Walk). path is never empty and may be kept; data is nil for a directory
// and aliases the disk's page cache for a file, so fn must not modify or
// keep it.
//
// It is an alias of disk.Tree, not a type of this package: Go matches a
// method's parameter types by identity, so for *Sink to satisfy the
// host.DiskSink interface (which names disk.Tree) the two must be the same
// type. That is how a *Sink reaches the host's tap without host importing
// this package.
type Tree = disk.Tree

// Sink receives a run's captures and writes them under DIR. Its methods are
// called from the host's goroutine only; it has no lock. The first failure
// is sticky: every later call does nothing and Close returns it.
type Sink struct {
	root        *os.Root   // DIR; never nil in a Sink Open returned
	dir         string     // DIR's absolute path; the host path length check and messages
	maxBytes    int64      // bytes; the bound over entry charges plus file bytes
	maxName     string     // the size-bound setting's name; the bound's error says to raise it
	run         RunInfo    // target and seed, written to the manifest
	err         error      // sticky: the first failure; nil until one
	charged     int64      // bytes charged so far; 0 before the first entry
	caps        []capEntry // one per capture taken, in order; Close writes them
	crashes     int        // power losses so far; the next capture is crash-%04d with this plus one
	failTaken   bool       // the error-mark capture was taken; a second error-mark call is an error
	hiddenTaken bool       // the hidden-mark capture was taken; a second hidden-mark call is an error
	closed      bool       // Close ran; a capture after it is an error
}

// Summary is what Close reports: the counts of the tree it wrote.
type Summary struct {
	Captures int   // capture directories written
	Files    int   // regular files written, over every capture
	Bytes    int64 // file bytes written, without the entry charges
	Charged  int64 // bytes charged against the bound, entry charges and the manifest included
}

// PowerLoss takes the crashed node's disk, just after the power loss is
// applied: the durable state recovery reads. Captures are crash-<ordinal>-n<node>,
// the ordinal counting the run's power losses in trace order.
func (s *Sink) PowerLoss(node int, name string, virtNS int64, t Tree) {
	if s.err != nil {
		return
	}
	s.crashes++
	s.capture(fmt.Sprintf("crash-%04d-n%d", s.crashes, node), capEntry{
		Point: "power-loss", View: "durable", Node: node, NodeName: name, VirtNS: virtNS,
	}, t)
}

// End takes every node's disk at the end of the run, the page cache view.
// nodes[i] names ts[i]; a mismatch is an error and nothing is written.
func (s *Sink) End(nodes []string, virtNS int64, ts []Tree) {
	if s.err != nil {
		return
	}
	if len(nodes) != len(ts) {
		s.setErr(fmt.Errorf("end: %d node names for %d disks", len(nodes), len(ts)))
		return
	}
	for i, name := range nodes {
		if s.err != nil {
			return
		}
		s.capture(fmt.Sprintf("end-n%d", i), capEntry{Point: "end", View: "cache", Node: i, NodeName: name, VirtNS: virtNS}, ts[i])
	}
}

// ErrorLine takes the test process's disk at a line of its stdout. trigger
// ErrorMark captures under fail-n<node> and HiddenMark under hidden-n<node>;
// each is taken at most once per run. A second call with the same trigger,
// a line number below 1 or an unknown trigger is a sticky error; a call with
// the other trigger is not.
func (s *Sink) ErrorLine(node int, name string, virtNS int64, line int, trigger string, t Tree) {
	if s.err != nil {
		return
	}
	var dir string
	switch trigger {
	case ErrorMark:
		if s.failTaken {
			s.setErr(fmt.Errorf("a second %s capture at line %d; one is taken per run", trigger, line))
			return
		}
		s.failTaken = true
		dir = fmt.Sprintf("fail-n%d", node)
	case HiddenMark:
		if s.hiddenTaken {
			s.setErr(fmt.Errorf("a second %s capture at line %d; one is taken per run", trigger, line))
			return
		}
		s.hiddenTaken = true
		dir = fmt.Sprintf("hidden-n%d", node)
	default:
		s.setErr(fmt.Errorf("error line %d: unknown trigger %q", line, trigger))
		return
	}
	if line < 1 {
		s.setErr(fmt.Errorf("%s: line number %d is below 1", dir, line))
		return
	}
	s.capture(dir, capEntry{Point: "error-line", View: "cache", Node: node, NodeName: name, VirtNS: virtNS, Line: line, Trigger: trigger}, t)
}

// capture writes one capture directory. Its entry joins the manifest only
// when every entry of the tree was written.
func (s *Sink) capture(dir string, e capEntry, t Tree) {
	if s.closed {
		s.setErr(fmt.Errorf("%s: a capture after Close", dir))
		return
	}
	e.Dir = dir
	e.Files = []fileEntry{} // an empty capture lists no files as [], never null
	if err := s.writeTree(dir, t, &e); err != nil {
		s.setErr(err)
		return
	}
	s.caps = append(s.caps, e)
}

// walkErr carries the path of the entry fn was handling when it failed.
type walkErr struct {
	path string // the entry's guest path, components joined by "/"; "" never
	err  error  // what refused or failed it
}

func (e *walkErr) Error() string { return e.err.Error() }
func (e *walkErr) Unwrap() error { return e.err }

// writeTree makes the capture directory and the tree under it. Every
// directory is made with Mkdir and every file with an O_EXCL open, through
// the os.Root, and every entry is charged before it is created. Names are
// checked before anything of the entry is made.
func (s *Sink) writeTree(dir string, t Tree, e *capEntry) error {
	if err := s.charge(entryCost); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if err := s.root.Mkdir(dir, 0o755); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	err := t.Walk(func(path []string, isDir bool, data []byte) error {
		guest := strings.Join(path, "/")
		p := "/" + guest
		for _, c := range path {
			if err := checkName(c); err != nil {
				return &walkErr{guest, err}
			}
		}
		if n := len(s.dir) + 1 + len(dir) + len(p); n > maxPathLen {
			return &walkErr{guest, fmt.Errorf("host path would be %d bytes, over %d", n, maxPathLen)}
		}
		if isDir {
			if err := s.charge(entryCost); err != nil {
				return &walkErr{guest, err}
			}
			if err := s.root.Mkdir(dir+p, 0o755); err != nil {
				return &walkErr{guest, err}
			}
			return nil
		}
		if err := s.charge(entryCost + int64(len(data))); err != nil {
			return &walkErr{guest, err}
		}
		if err := s.create(dir+p, data); err != nil {
			return &walkErr{guest, err}
		}
		sum := sha256.Sum256(data)
		e.Files = append(e.Files, fileEntry{Path: guest, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		return nil
	})
	var we *walkErr
	if errors.As(err, &we) {
		return fmt.Errorf("%s %q: %w", dir, we.path, we.err)
	}
	if err != nil {
		return fmt.Errorf("%s: walk: %w", dir, err)
	}
	return nil
}

// create makes one file with an exclusive open and writes all of data.
func (s *Sink) create(p string, data []byte) error {
	f, err := s.root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// checkName refuses a name the host cannot hold verbatim or that would
// leave the capture: empty, ".", "..", a "/", a NUL, more than 255 bytes or
// not valid UTF-8. Control characters and other bytes legal on Linux pass.
func checkName(c string) error {
	switch {
	case c == "":
		return errors.New("name is empty")
	case c == ".":
		return errors.New(`name is "."`)
	case c == "..":
		return errors.New(`name is ".."`)
	case strings.Contains(c, "/"):
		return errors.New(`name holds "/"`)
	case strings.ContainsRune(c, 0):
		return errors.New("name holds a NUL byte")
	case len(c) > maxNameLen:
		return fmt.Errorf("name is %d bytes, over %d", len(c), maxNameLen)
	case !utf8.ValidString(c):
		return errors.New("name is not valid UTF-8")
	}
	return nil
}

// charge counts cost bytes against the bound before anything is created:
// cost > maxBytes - charged is an error and the entry is not made. It is a
// subtraction so it cannot overflow.
func (s *Sink) charge(cost int64) error {
	if cost > s.maxBytes-s.charged {
		return fmt.Errorf("size bound of %d bytes reached: the entry needs %d bytes and %d are left; raise %s", s.maxBytes, cost, s.maxBytes-s.charged, s.maxName)
	}
	s.charged += cost
	return nil
}

// setErr stores the first failure; later ones are dropped.
func (s *Sink) setErr(err error) {
	if s.err == nil {
		s.err = err
	}
}

// Close ends the tree. It returns the sticky error when a capture failed,
// or an error when reproduced is false (the run is not the recorded one);
// otherwise it charges and writes MANIFEST.json and returns the counts. The
// manifest is the last entry made, so a tree without it is incomplete.
func (s *Sink) Close(traceSHA256 string, reproduced bool) (Summary, error) {
	defer s.root.Close()
	if s.closed {
		s.setErr(errors.New("Close called twice; the tree was already ended"))
		return Summary{}, s.err
	}
	s.closed = true
	if s.err == nil && !reproduced {
		s.setErr(errors.New("the replay did not reproduce the recorded trace; no manifest is written"))
	}
	if s.err != nil {
		return Summary{}, s.err
	}
	m := manifest{Format: formatVersion, Target: s.run.Target, Seed: s.run.Seed, TraceSHA256: traceSHA256, BoundBytes: s.maxBytes, Captures: s.caps}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		s.setErr(fmt.Errorf("%s: %w", manifestName, err))
		return Summary{}, s.err
	}
	b = append(b, '\n')
	if err := s.charge(entryCost + int64(len(b))); err != nil {
		s.setErr(fmt.Errorf("%s: %w", manifestName, err))
		return Summary{}, s.err
	}
	if err := s.create(manifestName, b); err != nil {
		s.setErr(fmt.Errorf("%s: %w", manifestName, err))
		return Summary{}, s.err
	}
	sum := countCaptures(s.caps)
	sum.Charged = s.charged
	return sum, nil
}

// countCaptures is the Summary of caps without Charged: the captures, the
// files and their bytes. Close and ReadSummary both count with it, so the
// line a delegated replay prints matches the one of a replay in process.
func countCaptures(caps []capEntry) Summary {
	sum := Summary{Captures: len(caps)}
	for _, c := range caps {
		for _, f := range c.Files {
			sum.Files++
			sum.Bytes += f.Size
		}
	}
	return sum
}

// manifest is MANIFEST.json, format 1. Every value is deterministic: no
// wall time and no host path.
type manifest struct {
	Format      int        `json:"format"`       // formatVersion; a reader refuses a number it does not know
	Target      string     `json:"target"`       // RunInfo.Target
	Seed        uint64     `json:"seed"`         // RunInfo.Seed
	TraceSHA256 string     `json:"trace_sha256"` // sha256 of the replayed trace body; equal to the recording's when reproduced
	BoundBytes  int64      `json:"bound_bytes"`  // the size bound in bytes
	Captures    []capEntry `json:"captures"`     // one per capture directory, in the order taken
}

// capEntry is one capture directory of the manifest.
type capEntry struct {
	Dir      string      `json:"dir"`               // the capture directory's name, directly under DIR
	Point    string      `json:"point"`             // "power-loss", "error-line" or "end"
	View     string      `json:"view"`              // "durable" (after a power loss) or "cache" (the page cache)
	Node     int         `json:"node"`              // the node id
	NodeName string      `json:"node_name"`         // the node's name in the run
	VirtNS   int64       `json:"virt_ns"`           // virtual nanoseconds of the capture
	Line     int         `json:"line,omitempty"`    // stdout line number of the trigger; 0 unless Point is "error-line"
	Trigger  string      `json:"trigger,omitempty"` // ErrorMark or HiddenMark; "" unless Point is "error-line"
	Files    []fileEntry `json:"files"`             // the regular files written, in walk order
}

// fileEntry is one written file of a capture.
type fileEntry struct {
	Path   string `json:"path"`   // the guest's path from the disk root, components joined by "/"
	Size   int64  `json:"size"`   // bytes written; a hole is its zero bytes, so this is the modelled size
	SHA256 string `json:"sha256"` // hex sha256 of the bytes written
}
