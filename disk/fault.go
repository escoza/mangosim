package disk

import (
	"time"
)

// ---- injected errors and delays ----

// SetPicks makes op k (counted from 0 since New, see FS.ops) return
// picks[k] instead of its drawn outcome: OK suppresses an injected error,
// EIO or ENOSPC forces one. The draws are made as without picks (the
// draws that follow an op's error draw, a write's landed prefix and an
// fsync's lost-fsync coin, are keyed on the drawn outcome), so a pick
// shifts no later draw on this disk, with one exception: forcing ENOSPC on
// a write that allocates a block and drew OK takes the landed-prefix draw
// the drawn ENOSPC would have taken. A draw that depends on the disk's
// contents (a torn crash's) follows the contents the picked op changed. A
// forced error the op cannot take (ENOSPC on a read or a non-allocating op,
// EIO on a cached read) is dropped. Hook sees the pick; SetMode keeps it.
func (fs *FS) SetPicks(picks map[int]Errno) {
	fs.picks = nil
	if len(picks) > 0 {
		fs.picks = make(map[int]Errno, len(picks))
		for k, e := range picks {
			fs.picks[k] = e
		}
	}
}

// Ops is the number of fault-eligible ops since New (the next op's ordinal).
func (fs *FS) Ops() int { return fs.ops }

// Picked is the pick of the op in progress (the one whose Hook call is
// running: ordinal Ops()-1), and whether it has one. A Hook that replaces
// outcomes (host.Arm's plan) uses it to honour the pick over its own.
func (fs *FS) Picked() (Errno, bool) {
	e, ok := fs.picks[fs.ops-1]
	return e, ok
}

// TakeLastOp returns the ordinal of the latest op that returned an injected
// EIO or ENOSPC (drawn, picked or from Hook) and forgets it; ok is false when
// there is none (the latest error came from a persistent fault state, or
// was already taken).
func (fs *FS) TakeLastOp() (op int, ok bool) {
	op, ok = fs.last-1, fs.last > 0
	fs.last = 0
	return op, ok
}

// SetMode replaces the mode's injected-error and latency knobs (EIOProb,
// ENOSPCProb, LostFsyncProb, FsyncLat, ReadLat, WriteLat, OpLat, FsyncErr)
// from now on; the sector size and the crash model stay. A zero probability
// or latency draws nothing, so a disk whose knobs are switched on mid-run
// consumed no randomness before.
func (fs *FS) SetMode(m Mode) {
	fs.mode.EIOProb, fs.mode.ENOSPCProb, fs.mode.LostFsyncProb, fs.mode.FsyncLat = m.EIOProb, m.ENOSPCProb, m.LostFsyncProb, m.FsyncLat
	fs.mode.ReadLat, fs.mode.WriteLat, fs.mode.OpLat = m.ReadLat, m.WriteLat, m.OpLat
	fs.mode.FsyncErr = m.FsyncErr
}

// fault draws the injected error for one op. draw says whether the ENOSPC
// coin is tossed, at the sites that always tossed it before the block rule
// (every write, a growing truncate, an Allocate whose range extends the
// file or touches a hole), so the random stream stays the old one; space
// says whether the op can take ENOSPC (it allocates a block, needsSpace).
// It draws nothing when both probabilities are zero.
func (fs *FS) fault(draw, space bool) Errno {
	e, _ := fs.faultDrawn(draw, space)
	return e
}

// faultDrawn is fault that also returns what the draw chose, before picks
// and Hook replaced it (WriteAt's landed-prefix draw depends on it). An
// ENOSPC the op cannot take (drawn, picked or forced by Hook: the op
// allocates no block) is dropped to OK after Hook: counted nowhere, no
// fault recorded (fs.last stays 0), as a pick the op cannot take always was.
func (fs *FS) faultDrawn(draw, space bool) (e, drawn Errno) {
	op := fs.ops
	fs.ops++
	fs.last = 0
	if fs.mode.EIOProb > 0 && fs.rng.Float64() < fs.mode.EIOProb {
		drawn = EIO
	} else if draw && fs.mode.ENOSPCProb > 0 && fs.rng.Float64() < fs.mode.ENOSPCProb {
		drawn = ENOSPC
	}
	e = drawn
	if p, ok := fs.picks[op]; ok {
		e = p
	}
	if fs.Hook != nil {
		e = fs.Hook(e, true, space)
	}
	if e == ENOSPC && !space {
		e = OK
	}
	switch e {
	case EIO:
		fs.Stats.EIOs++
		fs.last = op + 1
	case ENOSPC:
		fs.Stats.ENOSPCs++
		fs.last = op + 1
	}
	return e, drawn
}

// SyncBegin starts an fsync of in and returns how long it takes: uniform in
// [lat/2, 3lat/2) where lat is Mode.FsyncLat times scale (scale <= 1 means
// normal; the host passes a larger scale during a slow-disk fault). When
// FsyncLat is zero and scale is <= 1 it is the profile's fixed device time
// (fsProfile.syncCost: 1 ms on ext4 and xfs, 0 on posix) and consumes no
// randomness; an explicit FsyncLat and a slow-disk window draw as before
// and never add the cost on top.
// While the fsync waits (d > 0) its file's writes are in flight, so a torn
// crash may tear it (FS.inFlight, rule 2); Sync ends the wait. A teardown
// that abandons the fsync before Sync (a child process's kill, the run's
// end; a node's plain kill waits for the Sync, host Sim.kill) leaves the
// mark until the next Sync or Crash of the file: a lax over-reach (docs/grounding.md D16). It draws what
// SyncDelay drew, which it replaces.
func (fs *FS) SyncBegin(in *Inode, scale int) time.Duration {
	d := fs.syncDelay(scale)
	if fs.mode.FsyncLat == 0 && scale <= 1 {
		d = fs.prof().syncCost // syncDelay drew nothing and gave 0 here
	}
	if d > 0 && !in.Dir {
		in.syncAt = fs.now()
		if in.syncAt == 0 {
			in.syncAt = 1 // 0 means none
		}
	}
	return d
}

// syncDelay is SyncBegin's drawn part: callDelay of Mode.FsyncLat under
// scale, 0 with no draw at FsyncLat 0 and scale <= 1 (where SyncBegin
// charges the profile's syncCost instead).
func (fs *FS) syncDelay(scale int) time.Duration {
	return fs.callDelay(fs.mode.FsyncLat, scale)
}

// scaledLat is lat under a slow window's scale: lat x scale when scale > 1,
// a lat of 0 counting as 1 ms there (so a slow window slows a disk whose
// latency knob is off), lat itself otherwise. slow-disk (fsync) and slow-io
// (the other calls) share it. It draws nothing.
func scaledLat(lat time.Duration, scale int) time.Duration {
	if scale > 1 {
		if lat == 0 {
			lat = time.Millisecond
		}
		lat *= time.Duration(scale)
	}
	return lat
}

// CallDelay returns how long one disk call takes: uniform in [lat/2, 3lat/2)
// where lat is the call's Mode latency (ReadLat for a read, WriteLat for a
// write, OpLat for a metadata call) under the node's slow-io scale
// (scaledLat; 1 = none). The host draws it once per call, at the entry of
// its wrapper, and blocks on it via diskWait, the way syncDelay serves
// SyncBegin. It is zero, and consumes no randomness, when lat is zero and
// scale <= 1. It draws what callDelay drew.
func (fs *FS) CallDelay(lat time.Duration, scale int) time.Duration {
	return fs.callDelay(lat, scale)
}

// callDelay is CallDelay's body: uniform in [l/2, 3l/2) for l =
// scaledLat(lat, scale), nothing (and no draw) at l <= 0.
func (fs *FS) callDelay(lat time.Duration, scale int) time.Duration {
	lat = scaledLat(lat, scale)
	if lat <= 0 {
		return 0
	}
	return lat/2 + time.Duration(fs.rng.Int64N(int64(lat)))
}

// WriteBegin starts a data write of in and returns how long the call takes:
// uniform in [lat/2, 3lat/2) where lat is Mode.WriteLat under the node's
// slow-io scale (callDelay; 1 = none). It is zero, and consumes no
// randomness, when WriteLat is zero and scale <= 1. While the write
// waits (d > 0) its file's writes are in flight for a torn crash under ext4
// and XFS (inFlight, rule 2), as an fsync wait's are (SyncBegin); WriteEnd
// ends the wait. A teardown that abandons the write before WriteEnd (a
// deferred kill's death, the run's end) leaves the mark until the next
// write or crash of the file: the same lax over-reach an abandoned fsync's
// syncAt has (docs/grounding.md D16). It draws what callDelay drew.
func (fs *FS) WriteBegin(in *Inode, scale int) time.Duration {
	d := fs.callDelay(fs.mode.WriteLat, scale)
	if d > 0 && !in.Dir {
		in.writeAt = fs.now()
		if in.writeAt == 0 {
			in.writeAt = 1 // 0 means none
		}
	}
	return d
}

// WriteEnd ends a write's latency wait: it clears the in-flight mark
// WriteBegin set (Inode.writeAt). It draws nothing.
func (fs *FS) WriteEnd(in *Inode) { in.writeAt = 0 }
