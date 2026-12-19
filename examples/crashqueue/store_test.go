package crashqueue

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestCrashQueue runs crashtest.RunQueue with DurablePop on and MaxValue 16 KiB
// so unsynced pushes cross a 4 KiB page and can tear on power loss.
func TestCrashQueue(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	must(t, err)
	crashtest.RunQueue(t, crashtest.QueueWorkload{DurablePop: true, MaxValue: 16 << 10, Open: func(dir string) (crashtest.QueueStore, error) {
		s, err := Open(dir, bug)
		if err != nil {
			return crashtest.QueueStore{}, err
		}
		return crashtest.QueueStore{Push: s.Push, Pop: s.Pop, Close: s.Close, Sync: s.Sync}, nil
	}})
}

// TestParseBug checks the seven valid names and that invalid names list them all.
func TestParseBug(t *testing.T) {
	for _, s := range []string{"", "nosync", "pop-nosync", "nocrc", "strict-open", "maintain-no-sync", "reopen-drops-last", "keep-torn-tail"} {
		if b, err := ParseBug(s); err != nil || string(b) != s {
			t.Fatalf("ParseBug(%q) = (%q, %v), want (%q, nil)", s, b, err, s)
		}
	}
	const want = `crashqueue: unknown bug %q: want one of "", "nosync", "pop-nosync", "nocrc", "strict-open", "maintain-no-sync", "reopen-drops-last", "keep-torn-tail"`
	for _, s := range []string{"1", "NoSync", "nosync "} {
		if _, err := ParseBug(s); err == nil || err.Error() != fmt.Sprintf(want, s) {
			t.Errorf("ParseBug(%q) err = %v, want %q", s, err, fmt.Sprintf(want, s))
		}
	}
}

// TestCrashQueueMaintain runs the queue workload with DurablePop on and
// Maintain wired, so the seeded maintenance passes reach the compaction, and
// the workload's judged pops and the recovery drain read what it left. The
// correct queue passes on every seed; with MANGOSIM_DEMO_BUG=maintain-no-sync
// the rewritten data is renamed without its fsync, and a crash after the
// rename can leave the queue short of messages an acked Sync covers
// (acked-survives). MANGOSIM_FS=posix shows it; ext4, the default, writes the
// data out at such a rename.
//
//	MANGOSIM_DEMO_BUG=maintain-no-sync MANGOSIM_FS=posix MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestCrashQueueMaintain$' ./examples/crashqueue
func TestCrashQueueMaintain(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	must(t, err)
	crashtest.RunQueue(t, crashtest.QueueWorkload{DurablePop: true, MaxValue: 16 << 10, Open: func(dir string) (crashtest.QueueStore, error) {
		s, err := Open(dir, bug)
		if err != nil {
			return crashtest.QueueStore{}, err
		}
		return crashtest.QueueStore{Push: s.Push, Pop: s.Pop, Close: s.Close, Sync: s.Sync, Maintain: s.Maintain}, nil
	}})
}

// TestCrashQueueReopens runs the queue workload with DurablePop on, Maintain
// wired, and four clean reopens (QueueWorkload.Reopens): at each, the store is
// Synced, closed and opened again, and the pops that follow are judged against
// the model with no crash. The correct queue passes on every seed; with
// MANGOSIM_DEMO_BUG=reopen-drops-last the reopen ignores the last whole
// record, and the rule the judged pops name depends on what the workload does
// next: a pop that returns the message after the lost one names
// prefix-consistency (a hole), and one that finds the queue empty short of it
// names acked-survives. When the dropped record was already delivered, the
// store's popped count can end up one too low, and a later pop then returns
// a message an earlier pop took: no-resurrection. Every failing seed names
// one of the three; a seed passes when no later pop or drain shows the drop.
//
//	MANGOSIM_DEMO_BUG=reopen-drops-last MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestCrashQueueReopens$' ./examples/crashqueue
func TestCrashQueueReopens(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	must(t, err)
	crashtest.RunQueue(t, crashtest.QueueWorkload{DurablePop: true, MaxValue: 16 << 10, Reopens: 4, Open: func(dir string) (crashtest.QueueStore, error) {
		s, err := Open(dir, bug)
		if err != nil {
			return crashtest.QueueStore{}, err
		}
		return crashtest.QueueStore{Push: s.Push, Pop: s.Pop, Close: s.Close, Sync: s.Sync, Maintain: s.Maintain}, nil
	}})
}

// TestRoundTrip checks push, sync, reopen and FIFO pop order natively for every bug.
func TestRoundTrip(t *testing.T) {
	msgs := [][]byte{[]byte("first"), []byte("second"), []byte("third")}
	for _, b := range []Bug{BugNone, BugNoSync, BugPopNoSync, BugNoCRC, BugStrictOpen} {
		t.Run("bug="+string(b), func(t *testing.T) {
			dir := t.TempDir()
			writeMsgs(t, dir, b, msgs)
			drainOpen(t, dir, b, msgs...)
		})
	}
}

// TestMaintainKeepsMessages compacts the data file: the unpopped messages are
// what they were, in order, over a reopen, a later push lands in the renamed
// file, and no temporary file is left behind. With reopen-drops-last, Open
// ignores the last whole record.
func TestMaintainKeepsMessages(t *testing.T) {
	msgs := [][]byte{[]byte("first"), []byte("second"), []byte("third")}
	dir := t.TempDir()
	s := mustOpen(t, dir, BugNone)
	for _, m := range msgs {
		must(t, s.Push(m))
	}
	must(t, s.Sync())
	must(t, s.Maintain())
	must(t, s.Push([]byte("after-maintain")))
	must(t, s.Sync())
	must(t, s.Close())
	drainOpen(t, dir, BugNone, append(msgs, []byte("after-maintain"))...)
	ents, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("the compaction left %s behind", e.Name())
		}
	}
	// The bug: a reopen holds one message less, the last whole one.
	dir = t.TempDir()
	writeMsgs(t, dir, BugReopenDropsLast, msgs)
	s = mustOpen(t, dir, BugReopenDropsLast)
	defer s.Close()
	for _, w := range msgs[:len(msgs)-1] {
		wantPop(t, s, w)
	}
	if got, ok, err := s.Pop(); err != nil || ok {
		t.Fatalf("Pop() = (%q, %v, %v), want empty", got, ok, err)
	}
}

// TestTornTail checks truncation on torn/bad tails, BugNoCRC acceptance, and BugStrictOpen refusal.
func TestTornTail(t *testing.T) {
	msgs := [][]byte{bytes.Repeat([]byte("a"), 10), bytes.Repeat([]byte("b"), 10), bytes.Repeat([]byte("c"), 10)}
	start := recLen(msgs[0]) + recLen(msgs[1])
	flipped := append([]byte{msgs[2][0] ^ 0xff}, msgs[2][1:]...)
	flip := func(p string) error {
		b, err := os.ReadFile(p)
		if err == nil {
			b[start+lenLen] ^= 0xff
			err = os.WriteFile(p, b, 0o644)
		}
		return err
	}
	shapes := []struct {
		name  string             // damaged-tail case name; non-empty
		cut   func(string) error // mutates data file in place; non-nil
		nocrc []byte             // tail record BugNoCRC accepts; may be empty
		prob  string             // problem word BugStrictOpen reports; non-empty
	}{
		{"header-short", func(p string) error { return os.Truncate(p, int64(start+2)) }, []byte{}, "torn"},
		{"payload-short", func(p string) error { return os.Truncate(p, int64(start+lenLen+9)) }, msgs[2][:9], "torn"},
		{"bad-crc", flip, flipped, "bad"},
	}
	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			prep := func() (string, string) {
				dir := t.TempDir()
				writeMsgs(t, dir, BugNone, msgs)
				p := filepath.Join(dir, "data")
				must(t, sh.cut(p))
				return dir, p
			}
			dir, p := prep()
			s := mustOpen(t, dir, BugNone)
			extra := []byte("after-cut")
			must(t, s.Push(extra))
			must(t, s.Sync())
			must(t, s.Close())
			if fi, err := os.Stat(p); err != nil || fi.Size() != int64(start+recLen(extra)) {
				t.Fatalf("data stat = (%v, %v), want size %d", fi, err, start+recLen(extra))
			}
			drainOpen(t, dir, BugNone, msgs[0], msgs[1], extra)
			dir, _ = prep()
			drainOpen(t, dir, BugNoCRC, msgs[0], msgs[1], sh.nocrc)
			dir, p = prep()
			want := fmt.Sprintf("crashqueue: %s: %s record at offset %d", p, sh.prob, start)
			if _, err := Open(dir, BugStrictOpen); err == nil || err.Error() != want {
				t.Fatalf("Open error = %v, want %q", err, want)
			}
		})
	}
}

// TestTornEveryCut truncates the third record at every cut from start (the
// whole record gone) to one byte short of its end, so every torn length is
// checked, not only the header-short and payload-short shapes. A cut inside
// the record is torn, not bad, so the strict store must name it "torn".
func TestTornEveryCut(t *testing.T) {
	msgs := [][]byte{bytes.Repeat([]byte("a"), 10), bytes.Repeat([]byte("b"), 10), bytes.Repeat([]byte("c"), 10)}
	start := recLen(msgs[0]) + recLen(msgs[1])
	end := start + recLen(msgs[2])
	for c := start; c < end; c++ {
		t.Run(fmt.Sprintf("cut=%d", c), func(t *testing.T) {
			prep := func() (string, string) {
				dir := t.TempDir()
				writeMsgs(t, dir, BugNone, msgs)
				p := filepath.Join(dir, "data")
				must(t, os.Truncate(p, int64(c)))
				return dir, p
			}
			dir, p := prep()
			drainOpen(t, dir, BugNone, msgs[0], msgs[1])
			if fi, err := os.Stat(p); err != nil || fi.Size() != int64(start) {
				t.Fatalf("data stat = (%v, %v), want size %d", fi, err, start)
			}
			dir, p = prep()
			if c == start { // no partial record: the strict store opens and pops
				drainOpen(t, dir, BugStrictOpen, msgs[0], msgs[1])
				return
			}
			want := fmt.Sprintf("crashqueue: %s: torn record at offset %d", p, start)
			if _, err := Open(dir, BugStrictOpen); err == nil || err.Error() != want {
				t.Fatalf("Open(strict) error = %v, want %q", err, want)
			}
		})
	}
}

// TestHeadPersists checks Pop only advances in-memory head until Sync, and synced head survives reopen.
func TestHeadPersists(t *testing.T) {
	dir := t.TempDir()
	msgs := [][]byte{[]byte("m1"), []byte("m2"), []byte("m3")}
	writeMsgs(t, dir, BugNone, msgs)
	s := mustOpen(t, dir, BugNone)
	wantPop(t, s, msgs[0])
	must(t, s.Close()) // no Sync: persisted head stays 0
	s = mustOpen(t, dir, BugNone)
	wantPop(t, s, msgs[0])
	must(t, s.Sync())
	must(t, s.Close())
	if raw, err := os.ReadFile(filepath.Join(dir, "head")); err != nil || len(raw) != headLen || binary.LittleEndian.Uint64(raw) != 1 {
		t.Fatalf("head file = %x (%v), want uint64(1)", raw, err)
	}
	drainOpen(t, dir, BugNone, msgs[1], msgs[2])
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustOpen(t *testing.T, dir string, bug Bug) *Store {
	t.Helper()
	s, err := Open(dir, bug)
	must(t, err)
	return s
}

func writeMsgs(t *testing.T, dir string, bug Bug, msgs [][]byte) {
	t.Helper()
	s := mustOpen(t, dir, bug)
	for _, m := range msgs {
		must(t, s.Push(m))
	}
	must(t, s.Sync())
	must(t, s.Close())
}

func wantPop(t *testing.T, s *Store, want []byte) {
	t.Helper()
	if got, ok, err := s.Pop(); err != nil || !ok || !bytes.Equal(got, want) {
		t.Fatalf("Pop() = (%q, %v, %v), want (%q, true, nil)", got, ok, err, want)
	}
}

func drainOpen(t *testing.T, dir string, bug Bug, want ...[]byte) {
	t.Helper()
	s := mustOpen(t, dir, bug)
	for _, w := range want {
		wantPop(t, s, w)
	}
	if got, ok, err := s.Pop(); err != nil || ok {
		t.Fatalf("Pop() = (%q, %v, %v), want empty", got, ok, err)
	}
	must(t, s.Close())
}

func recLen(msg []byte) int { return lenLen + len(msg) + crcLen }
