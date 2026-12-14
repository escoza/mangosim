package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
)

// Header pins the inputs a trace depends on: a seed replays only against the
// same (guest wasm, host, Go toolchain) triple. It is written as one "#" line
// before the trace body in a trace file. It is NOT part of Result.Trace or
// Result.TraceHash, so run identity (the sha256 of the body) is unchanged.
type Header struct {
	// Version is the header format version, absent (0) at version 1: the
	// highest since of the hard keys the header uses (headerKeys), which
	// Marshal sets. A reader refuses a version above HeaderVersion
	// (CheckTraceVersion).
	Version int `json:"version,omitempty"`
	// Streams is the random-stream layout the run drew with (StreamLayout):
	// which consumer used which seeded stream. Absent (0) is layout 1, the
	// layout of every mangosim 0.1.x trace; every writer of this release
	// sets it (NewHeader, the exec writer), so its headers are version 2.
	// Hard: the same
	// seed gives another run at another layout, so a rerun refuses such a
	// trace (CheckStreams).
	Streams int `json:"streams,omitempty"`
	// GuestSHA256 is the sha256 (hex) of the guest wasm the run executed.
	GuestSHA256 string   `json:"guest_sha256"`
	Host        string   `json:"host"`                   // identity of this binary: HostVersion at record time
	Go          string   `json:"go"`                     // Go toolchain that built the host
	Seed        uint64   `json:"seed"`                   // the run's seed
	Args        []string `json:"args"`                   // CLI args that produced the run
	TraceSHA256 string   `json:"trace_sha256,omitempty"` // sha256 of the body that follows
	// Target says what produced the trace, and so how to replay it. Every
	// writer sets it to the registry targets' names; the driver hosts write
	// their own name (nats, paxi), which the registry does not know, so mangosim
	// replay refuses them; empty is a trace written before the writers set it
	// (before U1) and means the default target, raft. "sim:<name>" = a sim.Scenario
	// run from a Go test, replayed by the go test command in Replay (the
	// test binary is the host), and "exec:<test>" = a mangosim exec run (Exec
	// holds its parameters).
	Target string `json:"target,omitempty"`
	Replay string `json:"replay,omitempty"` // ready-to-run replay command
	// UDP marks a guest that uses UDP APIs: "guest" when its own module calls
	// them, "deps" when only a dependency does. Until X3, Go's wasip1 net
	// drops UDP packets between nodes silently, so a finding from such a run
	// may be an artifact of total packet loss.
	UDP string `json:"udp,omitempty"`
	// Plan is the fault plan of a run started from one (D2), so a replay
	// does not depend on the plan file still being there.
	Plan *Plan `json:"plan,omitempty"`
	// Env is the guest environment of the run (Config.Env), when it is not
	// empty; it is part of the run's identity.
	Env []string `json:"env,omitempty"`
	// Exec holds the mangosim exec run parameters a replay needs beyond Args
	// and Env (target "exec:<test>"): the test, the package directory, the
	// virtual limit, the fault mode. Opaque to the host.
	Exec map[string]string `json:"exec,omitempty"`
	// Fork marks a trace that is a fork of a snapshot (P5), not a seed: a
	// forked run's prefix is another seed's, so it is never counted as a
	// seed anywhere (mangosim hashes, the nightly, shard records).
	Fork *ForkInfo `json:"fork,omitempty"`
	// Swarm is the configuration a -swarm run drew (Q6). Metadata only: Args
	// already hold it as explicit flags, so a replay needs no swarm support.
	Swarm *SwarmChoice `json:"swarm,omitempty"`
	// Liveness is the run's liveness phase with its core (K5); nil = none.
	// Metadata only: Args (-liveness) and Plan already reproduce it.
	Liveness *LivenessSpec `json:"liveness,omitempty"`
	// Supervisor is the run's supervisor restart policy; nil = none.
	// Metadata only: Args (-restart-on-exit) and Plan already reproduce it.
	Supervisor *SupervisorSpec `json:"supervisor,omitempty"`
	// Sched is the run-queue order of a guest built with the stdoverlay
	// "sched" set ("random", "fifo", "pct:<d>" or "pct:<d>/<h>", see
	// ParseSched); empty,
	// and so absent from the header, for a guest without it, which keeps
	// every default trace file byte-identical. Metadata only, like Swarm:
	// Diff does not compare it, because GuestSHA256 already pins the variant
	// and a non-default mode is replayed from where the run recorded it
	// (mangosim exec: Exec["sched"]).
	Sched string `json:"sched,omitempty"`
	// Yield is the run's Config.Yield (the stdoverlay yield set's percent,
	// Q5) when it is not 0; absent otherwise, which keeps every default
	// trace file byte-identical. Metadata only, like Sched: Diff does not
	// compare it, and a replay takes it from where the run recorded it (a
	// raft trace's Args, -yield).
	Yield uint32 `json:"yield,omitempty"`
	// Disk is the run's disk model, disk.Model.String() ("posix+posix",
	// "ext4+linux"), which every writer states (NewHeader). It is absent
	// from a trace written before WP4 PR2, and DiskModel reads an absent
	// field as disk.Strict: such a run started from the zero model, with
	// whatever its recorded Args (or exec profile) selected on top, so a
	// replay seeds strict and then parses those Args, exactly as the run
	// did. Unlike Sched and Yield it is a hard field: Diff and DiffSplit
	// refuse a replay whose model differs from a recorded one.
	Disk string `json:"disk,omitempty"`
}

// ForkInfo says where a forked trace came from: the run of seed Base up to
// the branch point (the first scheduler point at or after At with no node
// in a host wait), then re-seeded with Seed. The same triple Base, At, Seed
// gives the same trace.
type ForkInfo struct {
	Base uint64 `json:"base"` // seed of the run the fork branched from
	At   string `json:"at"`   // the branch point asked for (-branch D), time.Duration.String(), e.g. "2s"; the fork's identity key
	Seed uint64 `json:"seed"` // the fork's re-seed from the branch point on
	// Point is the scheduler point the fork was taken at,
	// time.Duration.String() (e.g. "2.0003s"): At's first such point, or a
	// later one when a host wait (an fsync, a spin wait) moved the branch
	// point there. Every fork written since the move (NewForkHeader) records
	// it; absent in a fork written before, whose point was At's first
	// scheduler point. Informational: (Base, At, Seed) is the identity.
	Point string `json:"point,omitempty"`
}

func (f *ForkInfo) String() string {
	if f == nil {
		return "none"
	}
	s := fmt.Sprintf("base %d at %s seed %d", f.Base, f.At, f.Seed)
	if f.Point != "" && f.Point != f.At {
		s += " (point " + f.Point + ")"
	}
	return s
}

// Equal reports whether f and g describe the same fork (both nil counts).
func (f *ForkInfo) Equal(g *ForkInfo) bool {
	if f == nil || g == nil {
		return f == g
	}
	return *f == *g
}

// NewForkHeader is NewHeader for a fork: seed is the fork's branch seed, at
// the branch point asked for (-branch D) and point the scheduler point the
// fork was taken at (Snapshot.At; ForkInfo.Point).
func NewForkHeader(wasm []byte, base uint64, at, point time.Duration, seed uint64, args []string, m disk.Model) Header {
	h := NewHeader(wasm, seed, args, m)
	h.Fork = &ForkInfo{Base: base, At: at.String(), Seed: seed, Point: point.String()}
	return h
}

const headerPrefix = "# mangosim-trace-header "

// HeaderVersion is the highest trace header version this release reads. What
// it writes is the highest since of the hard keys a header uses (marshal),
// which is 2 for every header this release writes: they all carry the
// since-2 streams key (StreamLayout 2).
const HeaderVersion = 2

// headerKey is one row of headerKeys: a JSON key of Header.
type headerKey struct {
	key   string // the JSON key
	hard  bool   // a reader must not ignore it: it changes what a replay runs or compares; false: a reader may ignore it
	since int    // the header version that introduced the key, 1..HeaderVersion; 0 is not a valid row (TestHeaderKeysTable refuses it)
}

// headerKeys has one row per JSON key of Header (TestHeaderKeysTable). A new
// hard key that an older reader would ignore takes since HeaderVersion+1 and
// raises HeaderVersion; Marshal then writes that version in every header
// that uses the key, and an older release refuses such a file. streams is
// the since-2 key: a header that leaves it out (stream layout 1) stays
// version 1.
var headerKeys = []headerKey{
	{"version", true, 1},
	{"streams", true, 2},
	{"guest_sha256", true, 1},
	{"host", true, 1},
	{"go", true, 1},
	{"seed", true, 1},
	{"args", true, 1},
	{"trace_sha256", true, 1},
	{"target", true, 1},
	{"replay", false, 1},
	{"udp", false, 1},
	{"plan", true, 1},
	{"env", true, 1},
	{"exec", true, 1},
	{"fork", true, 1},
	{"swarm", false, 1},
	{"liveness", false, 1},
	{"supervisor", false, 1},
	{"sched", false, 1},
	{"yield", false, 1},
	{"disk", true, 1},
}

// headerVersion is the version of a header whose JSON object holds the keys
// in present: the highest since among the hard rows present, 1 when none is
// higher.
func headerVersion(rows []headerKey, present map[string]json.RawMessage) int {
	v := 1
	for _, r := range rows {
		if _, ok := present[r.key]; ok && r.hard && r.since > v {
			v = r.since
		}
	}
	return v
}

// HasTraceHeader reports whether b, a trace file or its first line, starts
// with the trace header prefix.
func HasTraceHeader(b []byte) bool {
	return bytes.HasPrefix(b, []byte(headerPrefix))
}

// noTraceHeader is the error for a trace file without a header line.
func noTraceHeader() error {
	return fmt.Errorf("trace has no %q header line (the trace was written by an older mangosim, before traces had a header)", strings.TrimSpace(headerPrefix))
}

// CheckTraceVersion reads the version of a trace header line (a file's first
// line, prefix included) and of the plan it embeds, before anything else in
// the header is decoded, and refuses a file this release cannot read: a
// header version above HeaderVersion, or an embedded plan version above
// maxPlanVersion (the highest plan version this release reads), is a file
// recorded by a newer mangosim; a negative header version is a bad header.
// An absent, 0 or null version is 1. The random-stream layout (Header.Streams) is
// not a version: a rerun checks it (CheckStreams), a view does not.
func CheckTraceVersion(line []byte) error {
	if !HasTraceHeader(line) {
		return noTraceHeader()
	}
	var v struct {
		Version int    `json:"version"` // Header.Version; absent, 0 or null reads as version 1
		Host    string `json:"host"`    // Header.Host, named in the refusal; "" if absent
		Plan    *struct {
			Version int `json:"version"` // Plan.Version; absent, 0 or null is accepted (a hand-built plan)
		} `json:"plan"` // Header.Plan; nil: no embedded plan (absent or null), nothing to check
	}
	if err := json.Unmarshal(line[len(headerPrefix):], &v); err != nil {
		return fmt.Errorf("bad trace header: %w", err)
	}
	if v.Version < 0 {
		return fmt.Errorf("bad trace header: version %d", v.Version)
	}
	if v.Version > HeaderVersion {
		return newerTrace("header", v.Version, HeaderVersion, v.Host)
	}
	if v.Plan != nil && v.Plan.Version > maxPlanVersion {
		return newerTrace("embedded plan", v.Plan.Version, maxPlanVersion, v.Host)
	}
	return nil
}

// CheckStreams refuses a trace recorded with another random-stream layout
// than this host's (StreamLayout): the same seed draws from other streams
// there, so a rerun would compare the recorded trace with a run that never
// happened. A header without the key (Header.Streams 0) was recorded at
// layout 1. A view does not call it: a trace of any layout this release
// reads can be shown.
func (h Header) CheckStreams() error {
	if n := h.streamLayout(); n != StreamLayout {
		return streamLayoutRefusal(n, StreamLayout, h.Host)
	}
	return nil
}

// streamLayout is the random-stream layout h was recorded with: Streams, or
// 1 when the key is absent (0), the layout of every trace before the key.
func (h Header) streamLayout() int {
	if h.Streams == 0 {
		return 1
	}
	return h.Streams
}

// streamLayoutRefusal is CheckStreams' message for a trace that host
// recorded at stream layout recorded, read by a host that draws at layout
// current. The plan for the split gives the wording: the release that
// recorded with the layout, how this mangosim draws, and where to replay.
func streamLayoutRefusal(recorded, current int, host string) error {
	where := fmt.Sprintf("%d", recorded)
	if r := streamLayoutRelease(recorded); r != "" {
		where += " (mangosim " + r + ")"
	}
	draws := "separate streams"
	if current == 1 {
		draws = "one stream" // this host is itself at layout 1: a trace of a later layout came from a build ahead of it
	}
	return fmt.Errorf("trace header: recorded with random-stream layout %s; this mangosim draws the fault plan and the message delays from %s (layout %d), so the seed gives a different run here. Replay it with the release that recorded it (host %s)", where, draws, current, host)
}

// streamLayoutRelease names the mangosim releases that recorded with a
// stream layout, for CheckStreams' refusal: layout 1 is every 0.1.x release.
// "" for a layout no release has recorded with.
func streamLayoutRelease(layout int) string {
	if layout == 1 {
		return "0.1.x"
	}
	return ""
}

// newerTrace is CheckTraceVersion's refusal of a file from a newer release.
func newerTrace(what string, got, reads int, host string) error {
	return fmt.Errorf("trace header: recorded by a newer mangosim (%s version %d, this one reads up to %d); replay it with the release that recorded it (host %s)", what, got, reads, host)
}

// BuildRev, when set at link time (-ldflags "-X go.escoza.com/mangosim/host.BuildRev=<git sha>"),
// is the host version. A build without vcs stamping (a container build with
// -buildvcs=false) can then still be replayed by any build of the same commit.
var BuildRev string

// HostVersion identifies this host binary; hostVersion has the order.
func HostVersion() string {
	bi, _ := debug.ReadBuildInfo()
	return hostVersion(BuildRev, bi, exeDigest)
}

// hostVersion picks the host identity from its sources, the first that is
// set: buildRev (linked in); the vcs revision in bi, "+dirty" when modified
// (stamped by `go build` in a checkout, not by `go run`); bi's main module
// version when it is a release or pseudo-version (a `go install
// <module>@<version>` binary has no vcs revision); else exe(), a digest of
// the executable, so a mismatch is still detected. "(devel)" and "" are not
// versions. bi may be nil (no build info).
func hostVersion(buildRev string, bi *debug.BuildInfo, exe func() string) string {
	if buildRev != "" {
		return buildRev
	}
	if bi != nil {
		rev, dirty := "", ""
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					dirty = "+dirty"
				}
			}
		}
		if rev != "" {
			return rev + dirty
		}
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return exe()
}

// exeDigest is "exe:" and the first 6 bytes of the executable's sha256 in
// hex, or "unknown" when the executable cannot be read.
func exeDigest() string {
	if exe, err := os.Executable(); err == nil {
		if b, err := os.ReadFile(exe); err == nil {
			s := sha256.Sum256(b)
			return "exe:" + hex.EncodeToString(s[:6])
		}
	}
	return "unknown"
}

// NewHeader builds the header for a run of wasm with the given seed and args
// under disk model m: the model the run (or, for a replay's header, the
// replay) runs, which every caller states (there is no default; R1). A probe
// that reads only the build identity (GuestSHA256, Host, Go) passes
// disk.Strict. The module is hashed once per call (ModuleHashes); a process
// that holds a Module calls NewModuleHeader.
func NewHeader(wasm []byte, seed uint64, args []string, m disk.Model) Header {
	return headerOf(moduleSum(wasm), wasm, seed, args, m)
}

// NewModuleHeader is NewHeader for a run of Module mod: the same header, byte
// for byte, with GuestSHA256 the sum Load took, and no hash (ModuleHashes).
// A Module not made by Load is a programmer error (R21) and panics, as the
// other Module entry points refuse it (checkModule): nil with errNilModule,
// the zero value or one whose fields were set by hand with errNotLoaded, so
// no header carries a guest_sha256 of no bytes.
//
// Experimental: as Module.
func NewModuleHeader(mod *Module, seed uint64, args []string, m disk.Model) Header {
	if mod == nil {
		panic(errNilModule)
	}
	if err := checkModule(mod); err != nil {
		panic(err)
	}
	return headerOf(mod.fixedSum, mod.fixedBytes, seed, args, m)
}

// headerOf is the one header builder: sum is the module's sha256 and wasm
// the bytes SchedMode reads the import section of.
func headerOf(sum [32]byte, wasm []byte, seed uint64, args []string, m disk.Model) Header {
	return Header{GuestSHA256: hex.EncodeToString(sum[:]), Host: HostVersion(), Go: runtime.Version(), Seed: seed, Args: args, Sched: SchedMode(wasm), Disk: m.String(), Streams: StreamLayout}
}

// DiskModel is the disk model a replay of h seeds before it parses h's Args:
// the recorded Disk, or disk.Strict when the field is absent (a trace
// written before WP4 PR2 ran from the zero, strict model; never
// disk.DefaultModel, which may have moved since). A Disk that is not a model
// name is an error (ReadTraceFile refuses such a file already).
func (h Header) DiskModel() (disk.Model, error) {
	if h.Disk == "" {
		return disk.Strict, nil
	}
	return disk.ParseModel(h.Disk)
}

// diskDiff is the Diff line for the disk model, "" when they agree. Only a
// recorded model is compared: an absent one (an old trace) names no model
// beyond its Args, which the replay parses on top of disk.Strict as the run
// did, so there is nothing to compare it with (a trace whose Args select
// -fsyncerr linux, as an old -swarm trace's may, is not refused).
func (want Header) diskDiff(got Header) string {
	if want.Disk == "" || want.Disk == got.Disk {
		return ""
	}
	return fmt.Sprintf("disk: trace has %s, this run has %s", want.Disk, got.Disk)
}

// Marshal returns the trace file contents: the header line, then the body.
// It sets Version from the keys the header uses (headerVersion) and writes
// none at version 1, so a version 1 header keeps its bytes.
func (h Header) Marshal(body []byte) []byte {
	return h.marshal(body, headerKeys)
}

// marshal is Marshal with the key table rows.
func (h Header) marshal(body []byte, rows []headerKey) []byte {
	sum := sha256.Sum256(body)
	h.TraceSHA256 = hex.EncodeToString(sum[:])
	h.Version = 0
	j, _ := json.Marshal(h)
	var present map[string]json.RawMessage
	_ = json.Unmarshal(j, &present)
	if v := headerVersion(rows, present); v > 1 {
		h.Version = v
		j, _ = json.Marshal(h)
	}
	out := append([]byte(headerPrefix), j...)
	return append(append(out, '\n'), body...)
}

// TraceUse is what a caller does with a trace file it reads (ReadTraceFile).
// Its one field is unexported, so no package outside host can build a use
// except by naming TraceForRerun or TraceForView: a number, a conversion or
// arithmetic does not compile (R1). The zero value is no use: ReadTraceFile
// refuses it, so a caller that forgets to choose reads nothing. Inside host
// only the two declarations below give useKind a value
// (TestTraceUseConstructors).
type TraceUse struct {
	// useKind is useRerun or useView; 0 is the zero TraceUse, no use.
	useKind uint8
}

const (
	useRerun uint8 = iota + 1 // 0 is the zero TraceUse, which is no use
	useView
)

var (
	// TraceForRerun reads a trace to run its seed again: a replay, a shrink,
	// a resume. A trace recorded at another random-stream layout is refused
	// (Header.CheckStreams).
	TraceForRerun = TraceUse{useKind: useRerun}
	// TraceForView reads a trace to show it, not to run it: any trace this
	// release reads passes, whatever its layout. TestTraceForViewSites
	// lists the files that may choose it.
	TraceForView = TraceUse{useKind: useView}
)

// ReadTraceFile splits a trace file into header and body for use. A file
// with no header is an error: it cannot be checked against a build. The
// version is checked first (CheckTraceVersion), so a file from a newer
// release is reported as newer, not as a bad key or disk model. Then the
// embedded plan's version against its filesystem argument (checkPlanFS, the
// rule ParsePlan applies to a plan file), the disk model and the stream
// layout, which cannot be negative; then, for a rerun, the layout itself
// (Header.CheckStreams). The body is checked last, against the header's
// trace_sha256 (checkBody). A use that is neither TraceForRerun nor
// TraceForView (the zero TraceUse) is an error: nothing is read on it.
func ReadTraceFile(b []byte, use TraceUse) (Header, []byte, error) {
	var h Header
	if use != TraceForRerun && use != TraceForView {
		return h, nil, errors.New("trace use: the zero TraceUse; pass host.TraceForRerun or host.TraceForView")
	}
	line, body, _ := bytes.Cut(b, []byte("\n"))
	if !HasTraceHeader(line) {
		return h, nil, noTraceHeader()
	}
	if err := CheckTraceVersion(line); err != nil {
		return h, nil, err
	}
	if err := json.Unmarshal(line[len(headerPrefix):], &h); err != nil {
		return h, nil, fmt.Errorf("bad trace header: %w", err)
	}
	if h.Plan != nil {
		if err := checkPlanFS(h.Plan.Version, h.Plan.Args); err != nil {
			return h, nil, fmt.Errorf("bad trace header (embedded plan): %w", err)
		}
	}
	if _, err := h.DiskModel(); err != nil {
		return h, nil, fmt.Errorf("bad trace header (written by another mangosim?): %w", err)
	}
	if h.Streams < 0 {
		return h, nil, fmt.Errorf("bad trace header: streams %d", h.Streams)
	}
	if use == TraceForRerun {
		if err := h.CheckStreams(); err != nil {
			return h, nil, err
		}
	}
	if err := checkBody(h, body); err != nil {
		return h, nil, err
	}
	return h, body, nil
}

// checkBody refuses a body whose sha256 is not the header's trace_sha256:
// the file was edited or truncated, so a replay would compare the run with
// bytes no run wrote. Every writer records trace_sha256 (Marshal), so a
// header without it is refused too.
func checkBody(h Header, body []byte) error {
	if h.TraceSHA256 == "" {
		return errors.New("trace header has no trace_sha256: the body cannot be checked (header edited, or not written by mangosim)")
	}
	if s := sha256.Sum256(body); hex.EncodeToString(s[:]) != h.TraceSHA256 {
		return fmt.Errorf("trace body does not match its header (edited or truncated): body sha256 %x, header trace_sha256 %q", s, h.TraceSHA256)
	}
	return nil
}

// HostRelation classifies how the host identity of a trace header compares
// with the replaying build's (Header.HostRelation).
type HostRelation uint8

const (
	// HostSame: the two host identities are equal and well formed and
	// neither is "unknown" (including two equal "exe:..." binary digests, and
	// two equal "rev+dirty" strings, a documented limit).
	HostSame HostRelation = iota
	// HostDiffers: the two host identities differ and both are source
	// identities (a release version, a pseudo-version, a VCS revision,
	// rev+dirty, or a linked BuildRev).
	HostDiffers
	// HostUnverifiable: the host identity cannot prove whether the builds
	// match: either side is "unknown", or they differ and at least one side
	// is an executable digest ("exe:" and 12 lowercase hex).
	HostUnverifiable
	// HostMalformed: at least one side is no form HostVersion writes (absent,
	// null or empty, "exe:" without exactly 12 lowercase hex, or a source
	// identity holding a byte outside [0-9A-Za-z.+_:/-]). A build difference,
	// never "unverifiable": DiffBuild refuses it.
	HostMalformed
)

// hostIDKind classifies one Header.Host string once (R3).
type hostIDKind uint8

const (
	hostIDMalformed hostIDKind = iota // no form HostVersion writes; the zero value fails closed
	hostIDUnknown                     // "unknown"
	hostIDDigest                      // "exe:" and 12 lowercase hex (exeDigest)
	hostIDSource                      // release version, pseudo-version, VCS revision, rev+dirty or BuildRev
)

// hostDigestHex is the length of the hex part of an "exe:" digest: the first
// 6 bytes of the executable's sha256 (exeDigest).
const hostDigestHex = 12

// parseHostID classifies s into one of the forms hostVersion writes:
// "unknown"; "exe:" and exactly 12 lowercase hex (exeDigest); or a non-empty
// source identity of hostSourceByte bytes (a BuildRev, a VCS revision with
// "+dirty", a release or pseudo-version). Anything else, the empty
// string (an absent or null "host") included, is hostIDMalformed.
func parseHostID(s string) hostIDKind {
	switch {
	case s == "unknown":
		return hostIDUnknown
	case strings.HasPrefix(s, "exe:"):
		d := s[len("exe:"):]
		if len(d) != hostDigestHex {
			return hostIDMalformed
		}
		for i := 0; i < len(d); i++ {
			if c := d[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return hostIDMalformed
			}
		}
		return hostIDDigest
	case s == "":
		return hostIDMalformed
	}
	for i := 0; i < len(s); i++ {
		if !hostSourceByte(s[i]) {
			return hostIDMalformed
		}
	}
	return hostIDSource
}

// hostSourceByte reports whether c may appear in a source identity: the
// bytes of viewer's versionTokenRE ([0-9A-Za-z.+_:/-]), the rule a report
// bundle's tool.host already meets, so a trace header and its bundle
// document accept the same host values.
func hostSourceByte(c byte) bool {
	switch {
	case '0' <= c && c <= '9', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		return true
	}
	return strings.IndexByte(".+_:/-", c) >= 0
}

// hostVal formats a Header.Host value for diff and warning text: "(empty)"
// for "", quoted when it is malformed so its bytes show, else as is.
func hostVal(s string) string {
	switch {
	case s == "":
		return "(empty)"
	case parseHostID(s) == hostIDMalformed:
		return strconv.Quote(s)
	}
	return s
}

// HostRelation compares want.Host with got.Host: HostMalformed when either
// is malformed (parseHostID); HostUnverifiable when either is "unknown";
// HostSame when they are equal; HostDiffers when they differ and both are
// source identities; HostUnverifiable otherwise (they differ and at least one
// side is an "exe:..." digest).
func (want Header) HostRelation(got Header) HostRelation {
	wk, gk := parseHostID(want.Host), parseHostID(got.Host)
	if wk == hostIDMalformed || gk == hostIDMalformed {
		return HostMalformed
	}
	if wk == hostIDUnknown || gk == hostIDUnknown {
		return HostUnverifiable
	}
	if want.Host == got.Host {
		return HostSame
	}
	if wk == hostIDSource && gk == hostIDSource {
		return HostDiffers
	}
	return HostUnverifiable
}

// diffKind tags one field difference of Header.diffFields so Diff, DiffSplit
// and DiffBuild are views over one comparison (R3).
type diffKind uint8

const (
	diffAlwaysHard diffKind = iota // guest_sha256, fork, disk: hard for every caller
	diffGo                         // go toolchain: hard for exec, soft for raft/sim
	diffHostDiff                   // host (HostDiffers): hard for exec, soft for raft/sim
	diffHostUnver                  // host (HostUnverifiable): soft for exec unless strict, soft for raft/sim
	diffHostBad                    // host (HostMalformed): hard for exec, soft for raft/sim (as any host difference)
)

// diffField is one differing header field in canonical order.
type diffField struct {
	line string   // formatted "<field>: trace has ..., this build/run has ..." line
	kind diffKind // how callers classify this difference
}

// diffFields compares want and got once, in canonical field order
// (guest_sha256, host, go, fork, disk), classifying host via HostRelation.
func (want Header) diffFields(got Header) []diffField {
	var out []diffField
	if want.GuestSHA256 != got.GuestSHA256 {
		out = append(out, diffField{fmt.Sprintf("guest_sha256: trace has %s, this build has %s", want.GuestSHA256, got.GuestSHA256), diffAlwaysHard})
	}
	switch want.HostRelation(got) {
	case HostDiffers:
		out = append(out, diffField{fmt.Sprintf("host: trace has %s, this build has %s", hostVal(want.Host), hostVal(got.Host)), diffHostDiff})
	case HostUnverifiable:
		out = append(out, diffField{fmt.Sprintf("host: trace has %s, this build has %s", hostVal(want.Host), hostVal(got.Host)), diffHostUnver})
	case HostMalformed:
		out = append(out, diffField{fmt.Sprintf("host: trace has %s, this build has %s (not a host identity mangosim writes)", hostVal(want.Host), hostVal(got.Host)), diffHostBad})
	}
	if want.Go != got.Go {
		out = append(out, diffField{fmt.Sprintf("go: trace has %s, this build has %s", want.Go, got.Go), diffGo})
	}
	if !want.Fork.Equal(got.Fork) {
		out = append(out, diffField{fmt.Sprintf("fork: trace has %s, this run has %s", want.Fork, got.Fork), diffAlwaysHard})
	}
	if l := want.diskDiff(got); l != "" {
		out = append(out, diffField{l, diffAlwaysHard})
	}
	return out
}

// Diff lists the build-identity fields (guest, host, Go), the fork and a
// recorded disk model that differ between the trace's header (want) and the
// current build and run (got). Empty means the seed can be replayed here.
func (want Header) Diff(got Header) []string {
	var d []string
	for _, f := range want.diffFields(got) {
		d = append(d, f.line)
	}
	return d
}

// DiffSplit is Diff split by what a difference means. hard lists what makes a
// replay meaningless: another guest (a different program under test), a
// different fork or a different recorded disk model. soft lists the host and Go toolchain, which are the mangosim
// that ran the trace, not the program under test: a changed host very often
// leaves every trace byte-identical, and when it does not, the trace itself
// says so. A replay may go ahead on soft differences, as long as it reports
// whether the trace matched (see HostChange).
func (want Header) DiffSplit(got Header) (hard, soft []string) {
	for _, f := range want.diffFields(got) {
		if f.kind == diffAlwaysHard {
			hard = append(hard, f.line)
		} else {
			soft = append(soft, f.line)
		}
	}
	return hard, soft
}

// DiffBuild is Diff split for callers (mangosim exec replay, bundle replay and
// shrink -exec) that refuse every proven build difference (guest_sha256,
// HostDiffers, Go toolchain, fork or recorded disk model) and a malformed host
// (HostMalformed), and treat only an unverifiable host (HostUnverifiable) as
// soft. unverifiable is the "host: ..."
// line when HostRelation is HostUnverifiable, or "" otherwise.
func (want Header) DiffBuild(got Header) (hard []string, unverifiable string) {
	for _, f := range want.diffFields(got) {
		if f.kind == diffHostUnver {
			unverifiable = f.line
		} else {
			hard = append(hard, f.line)
		}
	}
	return hard, unverifiable
}

// HostChange describes how the host build that is replaying (got) differs
// from the one that wrote the trace (want), for a replay report: for example
// "host changed from exe:aaaa to exe:bbbb". Empty when the host and the Go toolchain are
// the same.
func (want Header) HostChange(got Header) string {
	var p []string
	if want.HostRelation(got) != HostSame {
		if want.Host != got.Host {
			p = append(p, fmt.Sprintf("host changed from %s to %s", hostVal(want.Host), hostVal(got.Host)))
		} else if parseHostID(want.Host) == hostIDMalformed {
			p = append(p, fmt.Sprintf("host is %s on both sides (not a host identity mangosim writes)", hostVal(want.Host)))
		} else {
			p = append(p, fmt.Sprintf("host is %s on both sides (unverifiable)", hostVal(want.Host)))
		}
	}
	if want.Go != got.Go {
		p = append(p, fmt.Sprintf("Go toolchain changed from %s to %s", want.Go, got.Go))
	}
	return strings.Join(p, ", ")
}

// StrictHostEnv, when set to a non-empty value other than "0", makes a replay
// that runs inside a go test binary (sim.Run scenarios) refuse a host or Go
// difference, as -strict-host does for mangosim replay and raftsim -replay.
const StrictHostEnv = "MANGOSIM_STRICT_HOST"

// StrictHost reports whether StrictHostEnv is set.
func StrictHost() bool {
	v := os.Getenv(StrictHostEnv)
	return v != "" && v != "0"
}

// ReplayHostWarning is the line printed before a replay that goes ahead on a
// host or Go difference.
func ReplayHostWarning(file, change string) string {
	return fmt.Sprintf("warning: this mangosim differs from the one that wrote %s (%s). Replaying anyway; the result says whether the trace still matches. Pass -strict-host to refuse instead.", file, change)
}

// ReplayHostUnverifiableWarning is the line printed before an exec replay or
// shrink that goes ahead when the host identity cannot be checked
// (Header.HostRelation == HostUnverifiable). detail is the "host: ..." line
// from Header.DiffBuild.
func ReplayHostUnverifiableWarning(file, detail string) string {
	return fmt.Sprintf("warning: cannot verify that this mangosim matches the one that wrote %s (%s). Replaying anyway; the result says whether the trace still matches. Pass -strict-host to refuse instead.", file, detail)
}

// ReplayHostUnverifiableNote is appended to a replay's verdict line when the
// host identity could not be checked (Header.HostRelation ==
// HostUnverifiable), so an identical trace is never an unqualified "reproduced"
// and a differing trace carries the same caveat.
const ReplayHostUnverifiableNote = "the mangosim that recorded the trace could not be identified"

// ReplayHostIdentical is appended to a "trace identical" report when the host
// changed: the recorded run is reproduced by this host too.
func ReplayHostIdentical(change string) string {
	return fmt.Sprintf(" despite the change (%s): it did not affect this trace", change)
}

// ReplayHostDiffers is the report of a replay whose trace differs while the
// host changed: nothing was reproduced, and the cause may be mangosim.
func ReplayHostDiffers(file, change string) string {
	return fmt.Sprintf("replay: trace DIFFERS from %s, and %s, so this may be a mangosim behaviour change, not your bug. NOT REPRODUCED: anything reported above is from this run, not the recorded one. Replay with the mangosim that wrote the trace (same commit) to tell the two apart.", file, change)
}

// ReplayChecksNote is said, in place of "reproduced" or "as recorded", about
// the violations of a replay whose trace is identical but whose host changed.
// Checkers run in the host and the header records no verdict, so after a host
// change the checks themselves may differ from the recording's: a violation
// here is this mangosim's, and is not known to be the recorded one.
const ReplayChecksNote = "trace identical (the system did the same thing); violations above come from this mangosim's checks and were not compared with the recording"
