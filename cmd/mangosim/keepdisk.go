package main

// replay's disk capture: -keep-disk DIR (and MANGOSIM_KEEP_DISK under
// `go test -exec 'mangosim exec'` with MANGOSIM_REPLAY) writes a failing
// seed's surviving files to DIR while it is replayed (internal/diskkeep). The
// setting is parsed once per command (keepFlags, keepFromEnv) into a
// *diskkeep.Request that each replay kind must Open, or keepGuard refuses the
// run: a kind that drops the request is an error, never a silent no-capture.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/diskkeep"
)

// Names of the two settings, as the user types them.
const (
	keepFlagName    = "-keep-disk"
	keepEnvName     = "MANGOSIM_KEEP_DISK"
	keepEnvBoundVar = "MANGOSIM_KEEP_DISK_MAX_MB"
)

// keepFlags registers replay's two capture flags on fs and returns the
// values; keepFromFlags turns them into the request.
func keepFlags(fs *flag.FlagSet) (dir, maxMB *string) {
	dir = fs.String("keep-disk", "", "experimental: write the replayed seed's surviving files to `DIR` (must not exist, or be empty): one directory per power loss, the failing line and the end of the run, and MANIFEST.json last")
	maxMB = fs.String("keep-disk-max-mb", "", "experimental: with -keep-disk: the most MiB the tree may take (default 1024); a tree over it is an error and has no MANIFEST.json")
	return dir, maxMB
}

// keepFromFlags is the request of the two flags (nil when -keep-disk is not
// given); an error is a usage error, exit 2.
func keepFromFlags(dir, maxMB string) (*diskkeep.Request, error) {
	return diskkeep.Parse(dir, maxMB, keepFlagName)
}

// keepFromEnv is the request of MANGOSIM_KEEP_DISK and
// MANGOSIM_KEEP_DISK_MAX_MB (nil when the first is unset or empty).
func keepFromEnv(getenv func(string) string) (*diskkeep.Request, error) {
	return diskkeep.Parse(getenv(keepEnvName), getenv(keepEnvBoundVar), keepEnvName)
}

// keepGuard is the check at the end of every replay kind: a request that is
// set, was not opened, and did not already end in a refusal (rc 2) was
// dropped by the kind. It exits 2, so a run never claims a capture it did not
// make.
func keepGuard(keep *diskkeep.Request, rc int, stderr io.Writer) int {
	if keep.Used() || rc == 2 {
		return rc
	}
	fmt.Fprintf(stderr, "mangosim replay: %s was not applied by this replay kind: nothing was captured\n", keep.Origin())
	return 2
}

// keepSink is the open capture tree a replay writes to (a *diskkeep.Sink):
// the host's two capture points, the exec trigger's ErrorLine and Close. The
// command holds it through this interface (B4), so it never depends on the
// sink's write state.
type keepSink interface {
	host.DiskSink
	ErrorLine(node int, name string, virtNS int64, line int, trigger string, t disk.Tree)
	Close(traceSHA256 string, reproduced bool) (diskkeep.Summary, error)
}

// finishKeep ends the tree of a replay that ran with sink: the verdict was
// printed already and rc is its exit code. A reproduced run with a whole tree
// prints the success line and keeps rc. A tree that failed (the size bound, a
// write error), or a run that is not the recorded one, leaves DIR without
// MANIFEST.json: the note goes to stderr, and the exit code is 2 for a
// failed tree and the replay's own otherwise (2 when it was 0). A nil sink
// means this kind never opened the request: keepGuard.
func finishKeep(keep *diskkeep.Request, sink keepSink, traceSHA256 string, reproduced bool, rc int, stdout, stderr io.Writer) int {
	if keep == nil {
		return rc
	}
	if sink == nil {
		return keepGuard(keep, rc, stderr)
	}
	sum, err := sink.Close(traceSHA256, reproduced)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim replay: %s: %v; the tree in %s is incomplete (no MANIFEST.json)\n", keep.Origin(), termSafeErr(err), keep.Dir())
		if reproduced || rc == 0 {
			return 2
		}
		return rc
	}
	fmt.Fprintf(stdout, "mangosim replay: %s: kept %d captures (%d files, %d bytes) in %s\n", keep.Origin(), sum.Captures, sum.Files, sum.Bytes, keep.Dir())
	return rc
}

// keepNeedsMarks refuses (before DIR is created) a test binary whose testing
// package does not mark a failing line: without the mark the files cannot be
// taken before the test's cleanup removes them. It fails closed: only a
// binary known to have the marks passes.
func keepNeedsMarks(keep *diskkeep.Request, marks errMarks) error {
	if keep == nil || bool(marks) {
		return nil
	}
	return fmt.Errorf("%s needs a test binary built with Go 1.27 or newer: this one's testing package does not mark a failing line, so the test's files cannot be captured before its cleanup removes them", keep.Origin())
}

// execKeepTap is the tap of an exec replay: power losses and the end go to the
// sink (host.TapFor), and each stdout line is read for the two triggers.
// error-mark takes the first line a t.Error or t.Fatal wrote (it carries
// testing's mark inside a framed stream); hidden-mark takes the first line
// where an escape byte may hide such a mark. The two are taken once each and
// independently: a hidden line never uses up the error-mark capture.
type execKeepTap struct {
	host.DiskTap          // PowerLoss and End: host.TapFor(sink)
	sink         keepSink // the tree the triggers write to

	nodes      map[int]*keepNode // stdout position per node
	gotFail    bool              // error-mark was taken
	gotHidden  bool              // hidden-mark was taken
	hiddenLine int               // the line number hidden-mark was taken at
}

// keepNode is one node's stdout position.
type keepNode struct {
	lines    int  // complete lines seen
	sawFrame bool // a verdict-framing byte was seen: the stream carries marks
}

func newExecKeepTap(sink keepSink) *execKeepTap {
	return &execKeepTap{DiskTap: host.TapFor(sink), sink: sink, nodes: map[int]*keepNode{}}
}

// OutLine implements host.DiskTap. The line aliases a host buffer: it is read
// here and not kept.
func (t *execKeepTap) OutLine(node int, name string, virtNS int64, line []byte, d *disk.FS) {
	n := t.nodes[node]
	if n == nil {
		n = &keepNode{}
		t.nodes[node] = n
	}
	n.lines++
	fr, mark, hidden := errLine(n.sawFrame, string(line))
	n.sawFrame = fr
	if mark && !t.gotFail {
		t.gotFail = true
		t.sink.ErrorLine(node, name, virtNS, n.lines, diskkeep.ErrorMark, d)
	}
	if hidden && !t.gotHidden {
		t.gotHidden = true
		t.hiddenLine = n.lines
		t.sink.ErrorLine(node, name, virtNS, n.lines, diskkeep.HiddenMark, d)
	}
}

// keepRun is one exec replay's capture: the request, the sink opened for the
// run, its tap and what the run reproduced.
type keepRun struct {
	keep       *diskkeep.Request // the setting; nil = no capture
	sink       keepSink          // opened by attach; nil until then
	tap        *execKeepTap      // the sink's tap in the run's host config
	sha        string            // the run's trace hash
	reproduced bool              // the run's trace is the recorded body
}

func newKeepRun(keep *diskkeep.Request) *keepRun {
	return &keepRun{keep: keep}
}

// attach is x.run with the capture on. A nil request is x.run itself. The
// request is refused (no DIR) for a test binary without error marks, then
// opened, and its tap goes into the run's host config. The wrapped run
// records the trace hash and whether it is body.
func (k *keepRun) attach(x *execRun, h host.Header, body []byte) (runOnce, error) {
	if k == nil || k.keep == nil {
		return x.run, nil
	}
	if err := keepNeedsMarks(k.keep, x.marks); err != nil {
		return nil, err
	}
	sink, err := k.keep.Open(diskkeep.RunInfo{Target: h.Target, Seed: h.Seed})
	if err != nil {
		return nil, err
	}
	k.sink = sink
	k.tap = newExecKeepTap(sink)
	x.tap = k.tap
	want := sha256.Sum256(body)
	return func(ctx context.Context, crash host.CrashMode, plan *host.Plan) (*host.Result, outcome) {
		r, oc := x.run(ctx, crash, plan)
		k.reproduced = r != nil && r.TraceHash == hex.EncodeToString(want[:])
		if r != nil {
			k.sha = r.TraceHash
		}
		return r, oc
	}, nil
}

// finish ends the tree after the verdict (finishKeep), and at exit 1 tells
// the user when the failure had no line the tree was taken at: the end of the
// run then holds the files only after the test's cleanup. These two lines
// print at rc 1 only, a failed run that was reproduced.
func (k *keepRun) finish(rc int, stdout, stderr io.Writer) int {
	if k == nil || k.keep == nil {
		return rc
	}
	rc = finishKeep(k.keep, k.sink, k.sha, k.reproduced, rc, stdout, stderr)
	if rc != 1 || k.tap == nil || k.tap.gotFail {
		return rc
	}
	if k.tap.gotHidden {
		fmt.Fprintf(stdout, "mangosim replay: %s: the test failed without an unescaped t.Error or t.Fatal line; %s holds hidden-n0 (taken at stdout line %d, where an ESC may hide a failure mark) and the end of the run, after the test's cleanup\n",
			k.keep.Origin(), k.keep.Dir(), k.tap.hiddenLine)
	} else {
		fmt.Fprintf(stdout, "mangosim replay: %s: the test failed without a t.Error or t.Fatal line (a panic, a bare t.Fail or an exit), so %s holds the end of the run only, after the test's cleanup\n",
			k.keep.Origin(), k.keep.Dir())
	}
	return rc
}

// replayExecKept is replayExecWith with the capture: open gets the keepRun to
// attach (loadExecRun then kr.attach; a stub in tests), and the tree is ended
// after the verdict. A kind that never opened the request is keepGuard's
// refusal.
func replayExecKept(h host.Header, body []byte, keep *diskkeep.Request, open func(*keepRun) (runOnce, string, error), stdout, stderr io.Writer) int {
	kr := newKeepRun(keep)
	rc := replayExecWith(h, body, func() (runOnce, string, error) { return open(kr) }, stdout, stderr)
	return kr.finish(rc, stdout, stderr)
}

// errNoKeepEnv is the refusal of MANGOSIM_KEEP_DISK in a run that is not a
// replay: the setting would be silently ignored.
var errNoKeepEnv = errors.New(keepEnvName + " needs MANGOSIM_REPLAY: without a replay, mangosim exec runs a seed range")
