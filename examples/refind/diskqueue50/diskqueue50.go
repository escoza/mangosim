// Package diskqueue50 re-finds github.com/nsqio/go-diskqueue issue 50 with
// crashtest.CrashRecover: after a power loss a channel queue whose meta.dat
// was never renamed into place starts empty although its data file holds
// acknowledged messages, because go-diskqueue treats a missing meta.dat as an
// empty queue (diskqueue.go:131-133, 458-461 in v1.1.0).
package diskqueue50

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	diskqueue "github.com/nsqio/go-diskqueue"
)

// NumMsgs is how many messages the workload moves from the topic to the channel.
const NumMsgs = 6

// Arm is the workload's one variable step: whether the channel's meta.dat
// exists before the first message reaches the channel.
type Arm bool

const (
	// BugArm leaves the channel's meta.dat to the channel's Close after the
	// last message, so a power loss before it finds no channel meta.dat.
	BugArm Arm = true
	// AfterArm creates and dir-syncs an empty channel meta.dat first.
	// retrieveMetaData then reads it as stale (writePos below the data file's
	// size) and salvages the data file (diskqueue.go:476-497), so a missing
	// meta.dat cannot happen.
	AfterArm Arm = false
)

// String returns the arm's name, "bug" or "after".
func (a Arm) String() string {
	if a {
		return "bug"
	}
	return "after"
}

const (
	topic   = "topic"
	channel = "channel"

	// ingest is the documented durable setting for a queue that is written:
	// github.com/nsqio/go-diskqueue v1.1.0 diskqueue.go:76-77 documents
	// syncEvery, the number of writes per fsync, and syncTimeout, the
	// duration of time per fsync (nsqd's `-sync-every 1` fsyncs every
	// message). deferred is a sync the ioLoop never reaches on its own (one
	// fsync per 1<<20 writes or per hour): a sync at a moment the caller did
	// not choose would persist the topic's read position, or rename the
	// channel's meta.dat, out of the order Transfer relies on.
	ingestEvery   int64         = 1
	ingestTimeout time.Duration = 2 * time.Second
	deferredEvery int64         = 1 << 20
	deferredTime  time.Duration = time.Hour

	maxFileSize int64 = 1 << 20 // far above the workload, so every queue keeps data file 0
	minMsgSize  int32 = 1
	maxMsgSize  int32 = 1 << 10
)

func newQueue(name, dir string, every int64, timeout time.Duration) diskqueue.Interface {
	return diskqueue.New(name, dir, maxFileSize, minMsgSize, maxMsgSize, every, timeout, quietLog)
}

func quietLog(diskqueue.LogLevel, string, ...interface{}) {}

// dataFile is go-diskqueue's name of the fileNum-th data file of queue name
// (diskqueue.go:535-537).
func dataFile(name string, fileNum int64) string {
	return fmt.Sprintf("%s.diskqueue.%06d.dat", name, fileNum)
}

// syncDir fsyncs dir, which commits its pending renames and creates.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncChannelData makes the channel's data file durable for the caller: the
// fsync of the file the channel wrote, then of the directory. go-diskqueue
// offers no fsync of a queue's data without its meta.dat rename (sync does
// both, diskqueue.go:432-450), and the topic's next persist would commit that
// rename, so the caller syncs the data file itself.
func syncChannelData(dir string) error {
	f, err := os.Open(filepath.Join(dir, dataFile(channel, 0)))
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return syncDir(dir)
}

// Transfer moves NumMsgs messages from a topic queue to a channel queue in
// dir and calls ack for each one once it is durable. The handoff is
// crash-safe on the caller's side, so a lost acknowledged message can only
// come from the channel's missing meta.dat (issue 50). Per message:
//
//  1. topic: Put and wait for its sync, which fsyncs the data file and
//     renames meta.dat into place. On the first message a directory fsync
//     makes that first rename durable (persistMetaData never fsyncs the
//     directory). Only then is the message acknowledged; Close afterwards
//     persists the metadata again.
//  2. The topic is reopened and the message read. Its read position moves in
//     memory only: this topic instance never syncs on its own.
//  3. channel: Put, then syncChannelData. The message is durable in the
//     channel before the topic's read position can be. The channel's own
//     sync stays deferred to its Close after the last message: it would
//     rename meta.dat here, and the topic's persist in step 4 (its temp-file
//     fsync commits the journal) would make that rename durable, which
//     closes the issue 50 window for a crash-safe caller.
//  4. The topic's Close persists its read position past the message.
//
// A power loss between steps 3 and 4 leaves the message in both queues. From
// step 4 on it lives only in the channel's data file, named by a meta.dat
// that does not exist yet (BugArm) or is stale (AfterArm).
// createMeta creates an empty channel meta.dat durably: Close persists it,
// and the directory fsync makes that first rename durable.
func createMeta(dir string) error {
	if err := newQueue(channel, dir, deferredEvery, deferredTime).Close(); err != nil {
		return fmt.Errorf("close the empty channel: %w", err)
	}
	return syncDir(dir)
}

func Transfer(dir string, arm Arm, ack func(msg string)) error {
	if arm == AfterArm {
		if err := createMeta(dir); err != nil {
			return fmt.Errorf("create %s meta.dat: %w", channel, err)
		}
	}
	cq := newQueue(channel, dir, deferredEvery, deferredTime)
	for i := 0; i < NumMsgs; i++ {
		m := fmt.Sprintf("msg-%02d", i)
		tq := newQueue(topic, dir, ingestEvery, ingestTimeout)
		if err := tq.Put([]byte(m)); err != nil {
			return fmt.Errorf("topic put %s: %w", m, err)
		}
		tq.Depth() // waits for the topic's sync
		if i == 0 {
			// The first meta.dat rename is durable only once a later fsync
			// commits it: make it durable before the first acknowledgment.
			if err := syncDir(dir); err != nil {
				return fmt.Errorf("sync %s after the topic's first meta.dat rename: %w", dir, err)
			}
		}
		ack(m)
		if err := tq.Close(); err != nil {
			return fmt.Errorf("topic close after put %s: %w", m, err)
		}

		tq = newQueue(topic, dir, deferredEvery, deferredTime)
		got := <-tq.ReadChan()
		if string(got) != m {
			return fmt.Errorf("topic read %q, want %s", got, m)
		}
		if err := cq.Put(got); err != nil {
			return fmt.Errorf("channel put %s: %w", m, err)
		}
		if err := syncChannelData(dir); err != nil {
			return fmt.Errorf("sync channel data after put %s: %w", m, err)
		}
		if err := tq.Close(); err != nil {
			return fmt.Errorf("topic close after read %s: %w", m, err)
		}
	}
	if err := cq.Close(); err != nil {
		return fmt.Errorf("channel close: %w", err)
	}
	return nil
}

// drain reads q into got until it yields nothing for 100 ms.
func drain(q diskqueue.Interface, got map[string]bool) {
	for {
		select {
		case m := <-q.ReadChan():
			got[string(m)] = true
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

// Lost reopens the topic and the channel in dir, drains both, and returns
// the messages of acked that neither yields.
func Lost(dir string, acked []string) ([]string, error) {
	got := map[string]bool{}
	for _, name := range []string{topic, channel} {
		q := newQueue(name, dir, ingestEvery, ingestTimeout)
		drain(q, got)
		if err := q.Close(); err != nil {
			return nil, fmt.Errorf("close %s after recovery: %w", name, err)
		}
	}
	var lost []string
	for _, m := range acked {
		if !got[m] {
			lost = append(lost, m)
		}
	}
	return lost, nil
}
