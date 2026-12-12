package crashqueue

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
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

// TestParseBug checks the five valid names and that invalid names list them all.
func TestParseBug(t *testing.T) {
	for _, s := range []string{"", "nosync", "pop-nosync", "nocrc", "strict-open"} {
		if b, err := ParseBug(s); err != nil || string(b) != s {
			t.Fatalf("ParseBug(%q) = (%q, %v), want (%q, nil)", s, b, err, s)
		}
	}
	const want = `crashqueue: unknown bug %q: want one of "", "nosync", "pop-nosync", "nocrc", "strict-open"`
	for _, s := range []string{"1", "NoSync", "nosync "} {
		if _, err := ParseBug(s); err == nil || err.Error() != fmt.Sprintf(want, s) {
			t.Errorf("ParseBug(%q) err = %v, want %q", s, err, fmt.Sprintf(want, s))
		}
	}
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
