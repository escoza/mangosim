package host

import "go.escoza.com/mangosim/disk"

// DiskTap is what Config.DiskTap holds: a reader the host shows a node's disk
// to at the capture points, so a replay can keep a failing seed's files.
// The host calls it right after each power loss (the crashed node's disk,
// after its "disk crash:" line), at each complete line of a node's stdout or
// stderr (fd 1 and 2 share the output buffer; after the line is traced) and
// once at the end of a run that finishes (every node's disk). The calls draw
// nothing, write no trace row and read no clock, so a tap never changes the
// trace of a run that finishes; a tap may only read the disk it is handed
// (disk.FS.Walk) and must not keep or change the bytes or the line it is
// handed, which alias the host's buffers. The methods run on the host's
// goroutines inside the run, one at a time: an implementation needs no lock,
// but must not be shared between two runs.
type DiskTap interface {
	// PowerLoss is called with the crashed node's disk right after a power
	// loss is applied (after Crash, so every file's bytes are its durable
	// bytes) and after the node's "disk crash:" trace line. It is the state
	// recovery reads: the next incarnation's recovery rewrites it. It runs on
	// the live path (after the process's teardown) and on the down path (no
	// process) alike.
	PowerLoss(node int, name string, virtNS int64, d *disk.FS)
	// OutLine is called for each complete line of a node's stdout or stderr
	// (fd 1 and 2 share the output buffer), after the line is traced. line
	// has no newline and aliases the host's buffer: a tap must not keep or
	// change it. An unterminated tail flushed at the node's exit is not
	// passed on.
	OutLine(node int, name string, virtNS int64, line []byte, d *disk.FS)
	// End is called once at the end of a run that finishes, with every
	// node's disk in the page cache view: names[i] names disks[i]. A run
	// that is stopped before its end gets no call.
	End(names []string, virtNS int64, disks []*disk.FS)
}

// DiskSink is the capture half of a DiskTap without OutLine: PowerLoss and
// End over disk.Tree, which *disk.FS implements. internal/diskkeep.Sink has
// exactly these two methods (its Tree is disk.Tree), so a *diskkeep.Sink is a
// DiskSink and host needs no import of that package.
type DiskSink interface {
	PowerLoss(node int, name string, virtNS int64, t disk.Tree)
	End(names []string, virtNS int64, ts []disk.Tree)
}

// TapFor adapts a DiskSink (a *diskkeep.Sink) to a DiskTap for a run whose
// captures are the power-loss and end points only, as a raft, bundle or sim:
// replay: PowerLoss and End go to the sink and stdout lines are ignored (an
// exec replay's tap reads the lines itself). TapFor(nil) is nil: no tap.
func TapFor(s DiskSink) DiskTap {
	if s == nil {
		return nil
	}
	return &sinkTap{s: s}
}

// sinkTap is TapFor's DiskTap over a DiskSink.
type sinkTap struct {
	s DiskSink // the sink the power-loss and end captures go to; never nil
}

func (t *sinkTap) PowerLoss(node int, name string, virtNS int64, d *disk.FS) {
	t.s.PowerLoss(node, name, virtNS, d)
}

// OutLine ignores the line: a raft, bundle or sim: replay captures at the
// power-loss and end points only.
func (t *sinkTap) OutLine(int, string, int64, []byte, *disk.FS) {}

func (t *sinkTap) End(names []string, virtNS int64, disks []*disk.FS) {
	ts := make([]disk.Tree, len(disks))
	for i, d := range disks {
		ts[i] = d
	}
	t.s.End(names, virtNS, ts)
}
