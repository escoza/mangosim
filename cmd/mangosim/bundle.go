package main

// The report bundle (run report rules RR1 and RR2): one directory
// holding the report document (viewer.Report), the recorded trace with its
// host paths blanked, the test binary and, for a run that mounted one, its
// time zone database. bundleFiles is the one list of its files: the writer
// (report), the reader (loadBundle) and the "wrote" line loop over it, and no
// other string in this file or report.go names one
// (TestBundleFileNamesOnlyInTable).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
	"go.escoza.com/mangosim/viewer"
)

// bundleRole is what a bundle file holds.
type bundleRole int

const (
	roleDoc   bundleRole = iota // the report document, viewer.Report as JSON
	roleTrace                   // the recorded trace: the scrubbed header and the recorded body
	roleWasm                    // the test binary; its sha256 is the header's guest_sha256
	roleZone                    // the time zone database the run mounted (zoneinfo_sha256 in the header)
)

// bundleFile is one file of a bundle.
type bundleFile struct {
	name string                   // the file's name in the bundle directory; names come from this table, never from run.json
	role bundleRole               // what the file holds
	max  int64                    // most bytes the writer writes and the reader reads; > 0
	key  string                   // the trace header key recording this file's sha256; "" for the document and trace.txt (host.ReadTraceFile checks its body against trace_sha256)
	sum  func(host.Header) string // the header's value for key; nil exactly when key is ""
}

// bundleFiles is every file of a bundle of format viewer.ReportFormat, in the
// order the document's files list names them (the document itself excluded),
// which is also the order loadBundle reads them in. The caps: run.json holds
// at most 1 MiB of guest output (outputCap) and lists bounded by the
// argument limit; trace.txt and test.wasm are held in memory, at most 20
// times the size report warns at (reportWarnBytes); a database over
// execMountMax cannot have been mounted.
var bundleFiles = []bundleFile{
	{name: "run.json", role: roleDoc, max: 16 << 20},
	{name: "trace.txt", role: roleTrace, max: 1 << 30}, // its tie (trace_sha256) is host.ReadTraceFile's
	{name: "test.wasm", role: roleWasm, max: 1 << 30, key: "guest_sha256", sum: func(h host.Header) string { return h.GuestSHA256 }},
	{name: "zoneinfo", role: roleZone, max: execMountMax, key: "zoneinfo_sha256", sum: func(h host.Header) string { return h.Exec["zoneinfo_sha256"] }},
}

// bundleName is the file name of role in bundleFiles.
func bundleName(r bundleRole) string {
	for _, f := range bundleFiles {
		if f.role == r {
			return f.name
		}
	}
	panic(fmt.Sprintf("bundleFiles has no row for role %d", r))
}

// bundleHas reports whether the bundle of a run with header h holds the file
// of role r: every file but the time zone database, which only a run that
// mounted one has.
func bundleHas(r bundleRole, h host.Header) bool {
	return r != roleZone || h.Exec["zoneinfo_sha256"] != ""
}

// hostPathKeys are the header's Exec keys that hold a path on the recording
// machine. scrubHeader blanks them in the bundle's trace.txt: a bundle replays
// from the bundle's own files and the maintainer's checkout.
var hostPathKeys = []string{"dir", "wasm", "zoneinfo_src"}

// scrubHeader is h as the bundle's trace.txt holds it: every hostPathKeys
// value blanked (the key kept) and the replay command, which names the
// recorded trace's path, dropped. Neither is part of the trace hash or of
// what Header.Diff compares.
func scrubHeader(h host.Header) host.Header {
	e := make(map[string]string, len(h.Exec))
	for k, v := range h.Exec {
		e[k] = v
	}
	for _, k := range hostPathKeys {
		if _, ok := e[k]; ok {
			e[k] = ""
		}
	}
	h.Exec, h.Replay = e, ""
	return h
}

// docPkg is the document's pkg: the package's module-relative path from the
// header, "./x" or ".".
func docPkg(h host.Header) string {
	rel := h.Exec["pkg_rel"]
	if rel == "." {
		return rel
	}
	return "./" + rel
}

// pairList renders a key/value list one row a line, quoted, so two lists
// compare equal exactly when their rows do.
func pairList(l []viewer.ReportKV) string {
	var b strings.Builder
	for _, kv := range l {
		fmt.Fprintf(&b, "%q=%q\n", kv.Key, kv.Value)
	}
	return b.String()
}

// splitKV is "k=v" as {k, v}, and a string with no "=" as {s, ""}.
func splitKV(s string) viewer.ReportKV {
	k, v, _ := strings.Cut(s, "=")
	return viewer.ReportKV{Key: k, Value: v}
}

// kvList is a header list (Args, Env) as the document's rows, in recorded
// order; never nil, since the document has no null.
func kvList(l []string) []viewer.ReportKV {
	out := make([]viewer.ReportKV, 0, len(l))
	for _, s := range l {
		out = append(out, splitKV(s))
	}
	return out
}

// execList is the header's Exec map as the document's rows, sorted by key.
func execList(e map[string]string) []viewer.ReportKV {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]viewer.ReportKV, 0, len(keys))
	for _, k := range keys {
		out = append(out, viewer.ReportKV{Key: k, Value: e[k]})
	}
	return out
}

// docHeaderPair is one document field that copies a trace header field. The
// browser renderer cannot parse the header, so the document holds a copy, and
// loadBundle refuses a bundle whose copy differs from trace.txt's header.
type docHeaderPair struct {
	field  string                      // the document's JSON path
	header string                      // the host.Header field it copies (TestDocHeaderPairsCoverHeader)
	doc    func(*viewer.Report) string // the document's value, as text
	hdr    func(host.Header) string    // the header's value, as text
}

// docHeaderPairs is every copy the document holds of the header.
var docHeaderPairs = []docHeaderPair{
	{"pkg", "Exec", func(d *viewer.Report) string { return d.Pkg }, docPkg},
	{"test", "Exec", func(d *viewer.Report) string { return d.Test }, func(h host.Header) string { return h.Exec["test"] }},
	{"seed", "Seed", func(d *viewer.Report) string { return strconv.FormatUint(d.Seed, 10) }, func(h host.Header) string { return strconv.FormatUint(h.Seed, 10) }},
	{"tool.host", "Host", func(d *viewer.Report) string { return d.Tool.Host }, func(h host.Header) string { return h.Host }},
	{"tool.go", "Go", func(d *viewer.Report) string { return d.Tool.Go }, func(h host.Header) string { return h.Go }},
	{"hashes.guest", "GuestSHA256", func(d *viewer.Report) string { return d.Hashes.Guest }, func(h host.Header) string { return h.GuestSHA256 }},
	{"hashes.mount", "Exec", func(d *viewer.Report) string { return d.Hashes.Mount }, func(h host.Header) string { return h.Exec["mount_sha256"] }},
	{"hashes.trace", "TraceSHA256", func(d *viewer.Report) string { return d.Hashes.Trace }, func(h host.Header) string { return h.TraceSHA256 }},
	{"args", "Args", func(d *viewer.Report) string { return pairList(d.Args) }, func(h host.Header) string { return pairList(kvList(h.Args)) }},
	{"exec", "Exec", func(d *viewer.Report) string { return pairList(d.Exec) }, func(h host.Header) string { return pairList(execList(h.Exec)) }},
	{"env", "Env", func(d *viewer.Report) string { return pairList(d.Env) }, func(h host.Header) string { return pairList(kvList(h.Env)) }},
}

// headerNotShown is every host.Header field the document does not copy, with
// the reason (TestDocHeaderPairsCoverHeader: a new header field fails until it
// is paired or listed here).
var headerNotShown = map[string]string{
	"Version":    "the header format's version: the trace file's own bookkeeping",
	"Target":     "always exec:<test> in a bundle (report refuses any other kind); the document has kind and test",
	"Replay":     "a command naming the recorded trace's host path; blanked in the bundle, and the page has its own reproduce block",
	"UDP":        "a cluster-guest marker; mangosim exec never writes it",
	"Plan":       "the fault plan replay needs; it stays in the bundle trace's header, which the page links",
	"Fork":       "snapshot forks belong to the cluster target only; an exec trace has none",
	"Swarm":      "a cluster-target -swarm draw; an exec trace has none",
	"Liveness":   "a cluster-target liveness phase; an exec trace has none",
	"Supervisor": "a cluster-target restart policy; an exec trace has none",
	"Sched":      "metadata the exec list already shows (exec.sched)",
	"Yield":      "a cluster-target -yield percent; an exec trace has none",
	"Streams":    "the random-stream layout, the trace file's own bookkeeping like Version (a rerun checks it, the page does not show it)",
	"Disk":       "the disk model, fixed by the exec fault profile the exec list shows (exec.faults)",
}

// docFromHeader is the part of the document copied from the header of the
// bundle's trace.txt (h, as written: scrubbed, with its trace_sha256).
func docFromHeader(h host.Header) viewer.Report {
	return viewer.Report{
		Pkg:    docPkg(h),
		Test:   h.Exec["test"],
		Seed:   h.Seed,
		Tool:   viewer.ReportTool{Host: h.Host, Go: h.Go},
		Hashes: viewer.ReportHashes{Guest: h.GuestSHA256, Mount: h.Exec["mount_sha256"], Trace: h.TraceSHA256},
		Args:   kvList(h.Args),
		Exec:   execList(h.Exec),
		Env:    kvList(h.Env),
	}
}

// encodeDoc is the document as run.json holds it: indented, keys in struct
// order (format first), no HTML escaping, a final newline.
func encodeDoc(doc *viewer.Report) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// fileRow is the document's row for a bundle file holding b.
func fileRow(name string, b []byte) viewer.ReportFile {
	s := sha256.Sum256(b)
	return viewer.ReportFile{Name: name, SHA256: hex.EncodeToString(s[:]), Size: int64(len(b))}
}

// writeBundle writes the document and data (each role's bytes; a role with
// no entry is not in this bundle) into dir, one file per bundleFiles row. It
// refuses a file over its row's cap before it writes any (R22), so it never
// writes a bundle loadBundle refuses for its size.
func writeBundle(dir string, doc *viewer.Report, data map[bundleRole][]byte) error {
	enc, err := encodeDoc(doc)
	if err != nil {
		return err
	}
	out := map[bundleRole][]byte{roleDoc: enc}
	for _, f := range bundleFiles {
		if b, ok := data[f.role]; ok && f.role != roleDoc {
			out[f.role] = b
		}
		if b, ok := out[f.role]; ok && bundleFits(f, int64(len(b))) != nil {
			return fmt.Errorf("the bundle's %s would be %d bytes; a bundle's %s holds at most %d", f.name, len(b), f.name, f.max)
		}
	}
	for _, f := range bundleFiles {
		if b, ok := out[f.role]; ok {
			if err := os.WriteFile(filepath.Join(dir, f.name), b, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// readBundleFile reads bundle file f of fsys: a regular file (not a link, a
// FIFO, a device or a directory) of at most f.max bytes and, when wantSize >= 0,
// of exactly wantSize bytes. The checks run on fs.Lstat, before the open (R22),
// so a link, a FIFO, a device or a file of the wrong size is refused unread.
// Every read of a bundle file in bundle.go and serve.go goes through it; in
// bundle.go from one call site (TestBundleReadsThroughHelper).
func readBundleFile(fsys fs.FS, f bundleFile, wantSize int64) ([]byte, error) {
	fi, err := fs.Lstat(fsys, f.name)
	if err != nil {
		return nil, fmt.Errorf("bundle file %s: %w", f.name, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("bundle file %s is not a regular file", f.name)
	}
	// At the stat, so an oversized (or sparse) file is refused unread.
	if err := bundleFits(f, fi.Size()); err != nil {
		return nil, err
	}
	if wantSize >= 0 && fi.Size() != wantSize {
		return nil, fmt.Errorf("bundle file %s is %d bytes; the document records %d", f.name, fi.Size(), wantSize)
	}
	r, err := fsys.Open(f.name)
	if err != nil {
		return nil, fmt.Errorf("bundle file %s: %w", f.name, err)
	}
	defer r.Close()
	return readCapped(r, f)
}

// bundleFits is nil when n bytes fit bundle file f (n <= f.max), else the
// refusal.
func bundleFits(f bundleFile, n int64) error {
	if n > f.max {
		return fmt.Errorf("bundle file %s is %d bytes; a bundle's %s holds at most %d", f.name, n, f.name, f.max)
	}
	return nil
}

// readCapped reads r to its end and refuses more than f.max bytes. It reads
// at most f.max+1, so a file that grew after its stat is still bounded.
func readCapped(r io.Reader, f bundleFile) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, f.max+1))
	if err != nil {
		return nil, fmt.Errorf("bundle file %s: %w", f.name, err)
	}
	if err := bundleFits(f, int64(len(b))); err != nil {
		return nil, err
	}
	return b, nil
}

// bundle is a loaded, checked bundle: the one value the replay and, later,
// the server take (R1).
type bundle struct {
	dir   string         // the bundle directory
	doc   *viewer.Report // run.json, read by viewer.DecodeReport
	h     host.Header    // trace.txt's header
	body  []byte         // trace.txt's body, the recorded trace
	trace []byte         // the whole of trace.txt
}

// errNotBundle is wrapped by loadBundle's refusal of a directory with no
// document.
var errNotBundle = errors.New("not a report bundle")

// loadBundle reads and checks the bundle in dir. It reads each file once, in
// bundleFiles order, through readBundleFile, which refuses one that is not a
// regular file (a link, a FIFO, a device, a directory) or is over its row's
// cap. It refuses, in this order: no document; a document
// viewer.DecodeReport refuses (format, unknown or missing fields, value
// rules); a trace.txt that is missing, has no valid header, has a body its
// header's trace_sha256 does not name (host.ReadTraceFile, which is
// trace.txt's tie to its header) or is not an exec trace; a files list that
// does not name exactly the bundleFiles rows this run's bundle holds, in
// table order; a file whose sha256 or size is not the document's (names come
// from the table, never from the document), checked file by file in table
// order, test.wasm and the time zone database each followed by its tie to
// the trace header (guest_sha256, zoneinfo_sha256); a document copy that
// differs from the header (docHeaderPairs); a header target that is not
// exec:<the document's test>; a stored trace cut that fails
// viewer.CheckCut. Files the
// table does not name are ignored.
//
// Every refusal is one line of graphic text: one whose text holds any other
// rune (a parser's error that prints a value as it is) is printed quoted
// (quotedErr). use is the caller's host.TraceUse for trace.txt: a replay or
// a report reruns it (host.TraceForRerun), serve only shows it
// (host.TraceForView).
func loadBundle(dir string, use host.TraceUse) (*bundle, error) {
	b, err := loadBundleChecked(dir, use)
	if err != nil && termSafe(err.Error()) != err.Error() {
		return nil, quotedErr{err}
	}
	return b, err
}

// quotedErr is err with its text quoted (strconv.Quote), keeping errors.Is.
type quotedErr struct {
	err error // the refusal, wrapped as is; Error prints its text quoted
}

func (e quotedErr) Error() string { return strconv.Quote(e.err.Error()) }
func (e quotedErr) Unwrap() error { return e.err }

// checkHeaderGraphic is viewer.CheckGraphic over h as JSON: every field the
// host reads, map keys and values included.
func checkHeaderGraphic(h host.Header) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return err
	}
	return viewer.CheckGraphic(tree, nil)
}

// errHeaderText is parseTraceChecked's refusal of an exec header string that
// is not graphic.
var errHeaderText = errors.New("trace header")

// parseTraceChecked is host.ReadTraceFile plus, for an exec trace,
// checkHeaderGraphic over every header field but Args and Env (RR4). Every
// reader of a trace file outside the bundle decodes through it (replay's file
// form and -from, report, and shrinkCmd before shrink -exec). The checked
// fields are the ones a reader prints: the target, the build identity, the
// exec paths and parameters (shrink -exec, in exec_shrink.go, prints them
// unquoted). Args and Env are the guest's own command line and environment,
// recorded verbatim by mangosim exec, so a tab or a U+200D in an argument is
// ordinary, and no replay or report line prints them raw (report's bundle
// check refuses them, Fix 4; shrink -exec's replay hint and report's
// PlanReplay print the args through shellQuote, which ANSI-C quotes any arg a
// terminal would act on). Its refusal is one line, prefixed "trace header:"
// (errHeaderText). use is host.TraceUse: every caller here reruns the trace
// (replay, report, shrink), so it passes host.TraceForRerun.
func parseTraceChecked(raw []byte, use host.TraceUse) (host.Header, []byte, error) {
	h, body, err := host.ReadTraceFile(raw, use)
	if err != nil || !strings.HasPrefix(h.Target, "exec:") {
		return h, body, err
	}
	printed := h
	printed.Args, printed.Env = nil, nil
	if err := checkHeaderGraphic(printed); err != nil {
		return h, body, fmt.Errorf("%w: %w", errHeaderText, err)
	}
	return h, body, nil
}

// loadBundleChecked is loadBundle without its quoting; use is the caller's
// host.TraceUse for trace.txt.
func loadBundleChecked(dir string, use host.TraceUse) (*bundle, error) {
	b := &bundle{dir: dir}
	listed := 0 // the document's files rows checked so far
	fsys := os.DirFS(dir)
	// Table order: the document, then trace.txt (its header says which
	// other files this bundle holds), then the rest.
	for _, f := range bundleFiles {
		if f.role != roleDoc && !bundleHas(f.role, b.h) {
			continue
		}
		data, err := readBundleFile(fsys, f, -1)
		if f.role == roleDoc && errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w (no %s in %s)", errNotBundle, f.name, dir)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		switch f.role {
		case roleDoc:
			if b.doc, err = viewer.DecodeReport(bytes.NewReader(data)); err != nil {
				return nil, fmt.Errorf("%s: %w", dir, err)
			}
			continue
		case roleTrace:
			if err := b.takeTrace(f, data, use); err != nil {
				return nil, err
			}
		}
		if err := b.checkFile(f, data, listed); err != nil {
			return nil, err
		}
		listed++
	}
	docName, traceName := bundleName(roleDoc), bundleName(roleTrace)
	for _, p := range docHeaderPairs {
		if d, h := p.doc(b.doc), p.hdr(b.h); d != h {
			return nil, fmt.Errorf("%s: %s and %s disagree on %s (%q, %q)", dir, docName, traceName, p.field, d, h)
		}
	}
	// The header's target is printed on every verdict line: it must be the
	// document's test (checked graphic by DecodeReport), so a bundle cannot
	// print a line of its own (RR4).
	if want := "exec:" + displayName(b.doc.Test); b.h.Target != want {
		return nil, fmt.Errorf("%s: %s's target is %q; %s's test makes it %q", dir, traceName, b.h.Target, docName, want)
	}
	if err := viewer.CheckCut(b.doc.Trace, int64(len(b.trace))); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	return b, nil
}

// takeTrace parses trace.txt (f, holding data) into b, after the document:
// a valid header, every string of it graphic, an exec trace, and a document
// files list that names exactly the bundleFiles rows this header's bundle
// holds, in table order. use is the caller's host.TraceUse for the trace.
func (b *bundle) takeTrace(f bundleFile, data []byte, use host.TraceUse) error {
	var err error
	b.trace = data
	if b.h, b.body, err = host.ReadTraceFile(data, use); err != nil {
		return fmt.Errorf("%s: bundle file %s: %w", b.dir, f.name, err)
	}
	// Every string of the header as the host reads it, before any check
	// below or a refusal of the build or mount prints one (RR4).
	if err := checkHeaderGraphic(b.h); err != nil {
		return fmt.Errorf("%s: bundle file %s header: %w", b.dir, f.name, err)
	}
	if !strings.HasPrefix(b.h.Target, "exec:") {
		return fmt.Errorf("%s: bundle file %s is not a mangosim exec trace (target %q)", b.dir, f.name, b.h.Target)
	}
	var want []string
	for _, r := range bundleFiles {
		if r.role != roleDoc && bundleHas(r.role, b.h) {
			want = append(want, r.name)
		}
	}
	var got []string
	for _, r := range b.doc.Files {
		got = append(got, r.Name)
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		return fmt.Errorf("%s: %s's files list is %q; this bundle holds %q", b.dir, bundleName(roleDoc), got, want)
	}
	return nil
}

// checkFile checks bundle file f (data) against the document's files row i,
// then, for a row with a header key, against the trace header's f.key.
// trace.txt has none: takeTrace's host.ReadTraceFile already refused a body
// its header's trace_sha256 does not name.
func (b *bundle) checkFile(f bundleFile, data []byte, i int) error {
	if fileRow(f.name, data) != b.doc.Files[i] {
		return fmt.Errorf("%s: bundle file %s is damaged or was edited (its sha256 or size is not the one %s records)", b.dir, f.name, bundleName(roleDoc))
	}
	if f.role == roleTrace {
		return nil
	}
	s := sha256.Sum256(data)
	if got, want := hex.EncodeToString(s[:]), f.sum(b.h); got != want {
		return fmt.Errorf("%s: bundle file %s is damaged or was edited (the trace header's %s is %q; the file's sha256 is %s)", b.dir, f.name, f.key, want, got)
	}
	return nil
}

// replayBundle replays the bundle in dir (RR2): the recorded (test, seed)
// from the bundle's own trace.txt, test.wasm and time zone database, with the
// package directory found by the exec lookup from the working directory, or
// named by dirPath (-dir, "" = no flag). Exit codes are mangosim replay's for
// an exec trace: 0 passes now, 1 reproduced, 2 refused, 3 differs or not a
// failure.
func replayBundle(dir, dirPath string, policy execHostPolicy, keep *diskkeep.Request, stdout, stderr io.Writer) int {
	rc, _ := reproduceBundleKeep(dir, dirPath, policy, keep, stdout, stderr)
	return keepGuard(keep, rc, stderr)
}

// reproduceBundle is replayBundle, also returning the run's outcome (the zero
// outcome when it is refused before running): report's default bundle check.
func reproduceBundle(dir string, stdout, stderr io.Writer) (int, outcome) {
	return reproduceBundleKeep(dir, "", execHostWarn, nil, stdout, stderr)
}

// reproduceBundleKeep is reproduceBundle with policy and replay's disk capture
// (keep, nil when off): the bundle's own trace is the recorded body, and the
// tree is ended after the verdict (keepRun).
func reproduceBundleKeep(dir, dirPath string, policy execHostPolicy, keep *diskkeep.Request, stdout, stderr io.Writer) (int, outcome) {
	b, err := loadBundle(dir, host.TraceForRerun) // replayBundle and report's bundle check rerun the trace
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %v\n", err)
		return 2, outcome{}
	}
	tr := filepath.Join(dir, bundleName(roleTrace))
	zone := ""
	if bundleHas(roleZone, b.h) {
		zone = filepath.Join(dir, bundleName(roleZone))
	}
	x, err := loadExecRunBundle(tr, b.h, filepath.Join(dir, bundleName(roleWasm)), dirPath, zone, policy, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %v\n", err)
		if errors.Is(err, errBuildDiffers) {
			// Only a build refusal: installing the recording toolchain
			// does not mend a mount or header refusal.
			fmt.Fprintln(stderr, buildHint(b.doc.Tool))
		}
		return 2, outcome{}
	}
	kr := newKeepRun(keep)
	run, err := kr.attach(x, x.h, b.body)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %v\n", termSafeErr(err))
		return 2, outcome{}
	}
	hostNote := printHostWarn(x.hostWarn, stderr)
	machine := osNote(b.doc.Tool, runtime.GOOS, runtime.GOARCH)
	if machine != "" {
		fmt.Fprintf(stdout, "mangosim replay: %s\n", machine)
	}
	rc, oc := replayRun(x.h, b.body, machine, hostNote, run, stdout)
	return kr.finish(rc, stdout, stderr), oc
}

// runOnce is (*execRun).run: one run of the loaded exec test with a plan and
// a crash helper mode. replayRun takes it as a value, so a test drives every
// verdict line through a stub run (RR4).
type runOnce func(context.Context, host.CrashMode, *host.Plan) (*host.Result, outcome)

// appendReplayNote appends "; "+note to line when note is non-empty.
func appendReplayNote(line, note string) string {
	if note == "" {
		return line
	}
	return line + "; " + note
}

// replayRun runs h's exec test once as it was recorded (run): its plan and
// its crash helper mode, both from the header (headerCrashMode; the mode is
// never inferred from the plan: a run under a fault profile recorded a plan
// and ran CrashSeeded), compares
// the trace with body and prints the result: the one verdict printer of both
// replay forms (the bundle, and replayExec for a trace file), with their exit
// codes (replayExecExit), returning the outcome too. A non-empty machine
// (osNote) is appended to the "trace differs" line; a non-empty hostNote
// (host.ReplayHostUnverifiableNote) ends every verdict line, so an identical
// trace never prints an unqualified "reproduced". The target and the
// guest's reason are printed through termSafe.
func replayRun(h host.Header, body []byte, machine, hostNote string, run runOnce, stdout io.Writer) (int, outcome) {
	target := termSafe(h.Target)
	crash, err := headerCrashMode(h)
	if err != nil {
		// loadExecRun refuses such a header first; a stub run gets here.
		fmt.Fprintf(stdout, "mangosim replay: %s seed %d: bad exec header: %v\n", target, h.Seed, err)
		return 2, outcome{}
	}
	r, oc := run(context.Background(), crash, h.Plan)
	want := sha256.Sum256(body)
	if r == nil {
		// Nothing was compared, so this is never "reproduced" (1), not even
		// for a wall timeout: replay-confirmation tooling must not count it.
		fmt.Fprintln(stdout, appendReplayNote(noTraceLine(target, h.Seed, oc), hostNote))
		return 3, oc
	}
	if r.TraceHash != hex.EncodeToString(want[:]) {
		line := fmt.Sprintf("mangosim replay: %s seed %d: trace differs (got %s, want %s); class now %s", target, h.Seed, r.TraceHash, hex.EncodeToString(want[:]), oc.Class)
		line = appendReplayNote(appendReplayNote(line, machine), hostNote)
		fmt.Fprintln(stdout, line)
		return 3, oc
	}
	fmt.Fprintln(stdout, appendReplayNote(identicalLine(target, h.Seed, r.TraceHash, oc), hostNote))
	rc, note := replayExecExit(oc.Class)
	if note != "" {
		fmt.Fprintln(stdout, appendReplayNote(fmt.Sprintf("mangosim replay: %s seed %d: %s", target, h.Seed, note), hostNote))
	}
	return rc, oc
}
