package crashlog

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestCrashLog runs crashtest.RunLog's seeded append and Sync workload
// against the log. It passes natively (no crash is injected) and, with the
// correct log, on every seed under mangosim exec. MANGOSIM_DEMO_BUG names a
// planted bug (nosync, roll-early, nocrc, strict-open, keep-torn-tail), which still passes
// natively and fails under mangosim exec on the seeds that exercise the
// broken rule.
//
// nocrc, strict-open and keep-torn-tail need MANGOSIM_FS=posix, which tears an unsynced
// append at any instant: a run this short ends before ext4, the default,
// writes anything back, so there a lost append is gone whole. The workload's
// MaxValue is 16 KiB, so that most appends are long enough to tear. The 64 KiB
// segments make a roll, and so the roll-early bug, common. docs/detection.md
// counts how often each bug is caught:
//
//	MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/crashlog
//	go test -count=1 ./examples/crashlog
func TestCrashLog(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		t.Fatal(err)
	}
	crashtest.RunLog(t, crashtest.LogWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.LogStore, error) {
		s, err := Open(dir, bug, 64<<10)
		if err != nil {
			return crashtest.LogStore{}, err
		}
		return crashtest.LogStore{Append: s.Append, Records: s.Records, Close: s.Close, Sync: s.Sync}, nil
	}})
}

// TestCrashLogMaintain runs the append-log workload with Maintain wired, so
// the seeded maintenance passes reach the compaction, and the recovery check
// reads what it left. The correct log passes on every seed; with
// MANGOSIM_DEMO_BUG=maintain-no-sync the rewritten segment is renamed
// without its fsync, and a crash after the rename can leave the log short of
// records an acked Sync covers (acked-survives). MANGOSIM_FS=posix shows it;
// ext4, the default, writes the data out at such a rename.
//
//	MANGOSIM_DEMO_BUG=maintain-no-sync MANGOSIM_FS=posix MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestCrashLogMaintain$' ./examples/crashlog
func TestCrashLogMaintain(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		t.Fatal(err)
	}
	crashtest.RunLog(t, crashtest.LogWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.LogStore, error) {
		s, err := Open(dir, bug, 64<<10)
		if err != nil {
			return crashtest.LogStore{}, err
		}
		return crashtest.LogStore{Append: s.Append, Records: s.Records, Close: s.Close, Sync: s.Sync, Maintain: s.Maintain}, nil
	}})
}

// TestCrashLogReopens runs the append-log workload with Maintain wired and
// four clean reopens (LogWorkload.Reopens), so the store is Synced, closed
// and opened again at seeded points, and every reopen's Records is checked
// exactly. The correct log passes on every seed; with
// MANGOSIM_DEMO_BUG=reopen-drops-last the reopen ignores the last whole
// record, which the reopen's own check catches as acked-survives with
// "after clean reopen 1" in the message.
//
//	MANGOSIM_DEMO_BUG=reopen-drops-last MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' -run '^TestCrashLogReopens$' ./examples/crashlog
func TestCrashLogReopens(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		t.Fatal(err)
	}
	crashtest.RunLog(t, crashtest.LogWorkload{MaxValue: 16 << 10, Reopens: 4, Open: func(dir string) (crashtest.LogStore, error) {
		s, err := Open(dir, bug, 64<<10)
		if err != nil {
			return crashtest.LogStore{}, err
		}
		return crashtest.LogStore{Append: s.Append, Records: s.Records, Close: s.Close, Sync: s.Sync, Maintain: s.Maintain}, nil
	}})
}

// TestParseBug checks the eight accepted names and that anything else is
// refused with the whole expected message, which names all six bugs.
func TestParseBug(t *testing.T) {
	for _, s := range []string{"", "nosync", "roll-early", "nocrc", "strict-open", "maintain-no-sync", "reopen-drops-last", "keep-torn-tail"} {
		b, err := ParseBug(s)
		if err != nil {
			t.Fatalf("ParseBug(%q): %v", s, err)
		}
		if string(b) != s {
			t.Fatalf("ParseBug(%q) = %q", s, b)
		}
	}
	const want = `crashlog: unknown bug %q: want one of "", "nosync", "roll-early", "nocrc", "strict-open", "maintain-no-sync", "reopen-drops-last", "keep-torn-tail"`
	for _, s := range []string{"1", "NoSync", "nosync "} {
		_, err := ParseBug(s)
		if err == nil {
			t.Fatalf("ParseBug(%q) accepted it", s)
		}
		if got, exp := err.Error(), fmt.Sprintf(want, s); got != exp {
			t.Errorf("ParseBug(%q) error = %q, want %q", s, got, exp)
		}
	}
}

// TestOpenRejectsSegmentSize checks that Open refuses a non-positive segment
// size with the whole expected message.
func TestOpenRejectsSegmentSize(t *testing.T) {
	dir := t.TempDir()
	_, err := Open(dir, BugNone, 0)
	if err == nil {
		t.Fatal("Open accepted segment size 0")
	}
	want := fmt.Sprintf("crashlog: open %s: segment size 0 is not positive", dir)
	if got := err.Error(); got != want {
		t.Errorf("Open error = %q, want %q", got, want)
	}
}

// TestMissingSegment checks that a gap in the segment indices is an error: the
// log holds no record after a missing segment, so Open refuses with the whole
// expected message.
func TestMissingSegment(t *testing.T) {
	dir := t.TempDir()
	for _, i := range []int{0, 2} {
		if err := os.WriteFile(filepath.Join(dir, segName(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Open(dir, BugNone, 1<<20)
	if err == nil {
		t.Fatal("Open accepted a missing segment")
	}
	want := fmt.Sprintf("crashlog: open %s: segment %s is missing", dir, segName(1))
	if got := err.Error(); got != want {
		t.Errorf("Open error = %q, want %q", got, want)
	}
}

// TestRoundTripAcrossRoll appends records that roll the segment several times,
// reopens the log, and checks that every record is what was appended, both
// before and after one more append.
func TestRoundTripAcrossRoll(t *testing.T) {
	dir := t.TempDir()
	var recs [][]byte
	for i := range 6 {
		recs = append(recs, bytes.Repeat([]byte{byte('a' + i)}, 10+i*7))
	}
	writeAll(t, dir, 64, BugNone, recs)
	if names, err := segmentNames(dir); err != nil || len(names) < 2 {
		t.Fatalf("segmentNames = %q, %v; want at least 2 segments", names, err)
	}
	s, err := Open(dir, BugNone, 64)
	if err != nil {
		t.Fatal(err)
	}
	wantRecords(t, s, recs)
	extra := []byte("after-reopen")
	if err := s.Append(extra); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir, BugNone, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wantRecords(t, s, append(recs, extra))
}

// TestCutTail checks a last segment whose final record is short: the correct
// log drops it and keeps the clean prefix, a later append follows the
// truncated file, strict-open refuses the same tail, and keep-torn-tail
// opens on it but leaves the torn bytes, so an append lands behind them and
// the next Open does not see it.
func TestCutTail(t *testing.T) {
	build := func(t *testing.T) (dir, path string, recs [][]byte) {
		t.Helper()
		dir, recs = t.TempDir(), threeRecords()
		writeAll(t, dir, 1<<20, BugNone, recs)
		path = filepath.Join(dir, segName(0))
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, fi.Size()-3); err != nil {
			t.Fatal(err)
		}
		return dir, path, recs
	}
	t.Run("keeps-prefix", func(t *testing.T) {
		dir, path, recs := build(t)
		s, err := Open(dir, BugNone, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		wantRecords(t, s, recs[:2])
		extra := []byte("after-cut")
		if err := s.Append(extra); err != nil {
			t.Fatal(err)
		}
		if err := s.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := int64(recordLen(recs[0]) + recordLen(recs[1]) + recordLen(extra)); fi.Size() != want {
			t.Fatalf("segment is %d bytes after the append; want %d", fi.Size(), want)
		}
		s, err = Open(dir, BugNone, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		wantRecords(t, s, append(recs[:2], extra))
	})
	t.Run("keep-torn-tail", func(t *testing.T) {
		dir, path, recs := build(t)
		s, err := Open(dir, BugKeepTornTail, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		wantRecords(t, s, recs[:2])
		if err := s.Append([]byte("after-cut")); err != nil {
			t.Fatal(err)
		}
		if err := s.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if cut := int64(recordLen(recs[0]) + recordLen(recs[1]) + recordLen(recs[2]) - 3); fi.Size() != cut+int64(recordLen([]byte("after-cut"))) {
			t.Fatalf("segment is %d bytes after the append; want the torn tail kept and the record behind it", fi.Size())
		}
		s, err = Open(dir, BugKeepTornTail, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		wantRecords(t, s, recs[:2]) // the append behind the torn bytes is lost
	})
	t.Run("strict-open", func(t *testing.T) {
		dir, path, recs := build(t)
		_, err := Open(dir, BugStrictOpen, 1<<20)
		if err == nil {
			t.Fatal("Open accepted a torn tail")
		}
		want := fmt.Sprintf("crashlog: %s: torn record at offset %d", path, recordLen(recs[0])+recordLen(recs[1]))
		if got := err.Error(); got != want {
			t.Errorf("Open error = %q, want %q", got, want)
		}
	})
}

// TestFlippedByte checks a last segment whose final record's payload byte is
// flipped: the correct log drops the record, nocrc keeps it, and strict-open
// refuses it.
func TestFlippedByte(t *testing.T) {
	build := func(t *testing.T) (dir, path string, recs [][]byte, off int) {
		t.Helper()
		dir, recs = t.TempDir(), threeRecords()
		writeAll(t, dir, 1<<20, BugNone, recs)
		path = filepath.Join(dir, segName(0))
		off = recordLen(recs[0]) + recordLen(recs[1]) + lenLen // the last payload's first byte
		flipByte(t, path, off)
		return dir, path, recs, off
	}
	t.Run("drops", func(t *testing.T) {
		dir, _, recs, _ := build(t)
		s, err := Open(dir, BugNone, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		wantRecords(t, s, recs[:2])
	})
	t.Run("nocrc-keeps", func(t *testing.T) {
		dir, _, recs, _ := build(t)
		s, err := Open(dir, BugNoCRC, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		flipped := slices.Clone(recs[2])
		flipped[0] ^= 0xff
		wantRecords(t, s, append(recs[:2], flipped))
	})
	t.Run("strict-open", func(t *testing.T) {
		dir, path, recs, _ := build(t)
		_, err := Open(dir, BugStrictOpen, 1<<20)
		if err == nil {
			t.Fatal("Open accepted a bad tail")
		}
		want := fmt.Sprintf("crashlog: %s: bad record at offset %d", path, recordLen(recs[0])+recordLen(recs[1]))
		if got := err.Error(); got != want {
			t.Errorf("Open error = %q, want %q", got, want)
		}
	})
}

// TestBadRecordShapes builds a log whose last record is malformed in each way
// parseRecords sees — a header cut to fewer than its 4 length bytes, a payload
// short of the length its header declares, a payload byte flipped so the
// checksum fails — and checks each shape against three builds: the correct
// store drops the damaged tail and keeps the clean prefix, nocrc accepts the
// damaged bytes as a record, and strict-open refuses the open. The simulator's
// crash image tears an unsynced append at a page boundary, which leaves exactly
// these shapes, and nocrc's acceptance of the short ones is what makes its bug
// reachable through the user's path.
func TestBadRecordShapes(t *testing.T) {
	recs := threeRecords()
	start := recordLen(recs[0]) + recordLen(recs[1]) // the damaged record's offset
	flipped := slices.Clone(recs[2])
	flipped[0] ^= 0xff
	trunc := func(size int64) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
		}
	}
	shapes := []struct {
		name     string
		damage   func(t *testing.T, path string)
		nocrcRec []byte // the record nocrc returns for the damaged tail
		problem  string // the word strict-open's refusal names the shape with
	}{
		{
			name:     "header-short",
			damage:   trunc(int64(start + 2)), // 2 of the 4 length bytes survive
			nocrcRec: binary.LittleEndian.AppendUint32(nil, uint32(len(recs[2])))[:2],
			problem:  "torn",
		},
		{
			name:     "payload-short",
			damage:   trunc(int64(start + lenLen + len(recs[2]) - 1)), // 9 of the 10 payload bytes survive
			nocrcRec: recs[2][:9],
			problem:  "torn",
		},
		{
			name:     "checksum-wrong",
			damage:   func(t *testing.T, path string) { flipByte(t, path, start+lenLen) },
			nocrcRec: flipped,
			problem:  "bad",
		},
	}
	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			for _, b := range []struct {
				name string
				bug  Bug
			}{{"correct", BugNone}, {"nocrc", BugNoCRC}, {"strict-open", BugStrictOpen}} {
				t.Run(b.name, func(t *testing.T) {
					dir := t.TempDir()
					writeAll(t, dir, 1<<20, BugNone, recs)
					path := filepath.Join(dir, segName(0))
					sh.damage(t, path)
					s, err := Open(dir, b.bug, 1<<20)
					if b.bug == BugStrictOpen {
						if err == nil {
							t.Fatalf("Open accepted a %s last record", sh.name)
						}
						want := fmt.Sprintf("crashlog: %s: %s record at offset %d", path, sh.problem, start)
						if got := err.Error(); got != want {
							t.Errorf("Open error = %q, want %q", got, want)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					defer s.Close()
					want := slices.Clone(recs[:2])
					if b.bug == BugNoCRC {
						want = append(want, sh.nocrcRec)
					}
					wantRecords(t, s, want)
				})
			}
		})
	}
}

// TestEarlierSegmentBad checks that a bad record in a segment that is not the
// last is an error, while nocrc accepts it and keeps reading.
func TestEarlierSegmentBad(t *testing.T) {
	dir := t.TempDir()
	recs := [][]byte{bytes.Repeat([]byte("x"), 40), bytes.Repeat([]byte("y"), 40)}
	writeAll(t, dir, 64, BugNone, recs)
	path := filepath.Join(dir, segName(0))
	flipByte(t, path, lenLen) // the first record's first payload byte
	_, err := Open(dir, BugNone, 64)
	if err == nil {
		t.Fatal("Open accepted a bad record in an earlier segment")
	}
	want := fmt.Sprintf("crashlog: %s: bad record at offset 0", path)
	if got := err.Error(); got != want {
		t.Errorf("Open error = %q, want %q", got, want)
	}
	s, err := Open(dir, BugNoCRC, 64)
	if err != nil {
		t.Fatalf("nocrc Open: %v", err)
	}
	defer s.Close()
	if got, err := s.Records(); err != nil || len(got) != 2 {
		t.Fatalf("nocrc Records = %d records, %v; want 2", len(got), err)
	}
}

// TestTornEarlierSegment checks that a short last record in a segment that is
// not the last ends that segment's records without an error: the next segment
// follows, so the reopen holds the clean prefix and then the later records,
// with a hole between them.
func TestTornEarlierSegment(t *testing.T) {
	dir := t.TempDir()
	recs := [][]byte{bytes.Repeat([]byte("x"), 40), bytes.Repeat([]byte("y"), 40)}
	writeAll(t, dir, 64, BugNone, recs)
	path := filepath.Join(dir, segName(0))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-3); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, BugNone, 64)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	wantRecords(t, s, recs[1:])
}

// TestRollSyncs checks that a roll fsyncs the old segment before the new one,
// so a mutant that drops the old segment's fsync fails here.
func TestRollSyncs(t *testing.T) {
	s, err := Open(t.TempDir(), BugNone, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var synced []string
	s.syncFile = func(f *os.File) error {
		synced = append(synced, filepath.Base(f.Name()))
		return f.Sync()
	}
	for range 2 { // 48 bytes each: the second rolls
		if err := s.Append(bytes.Repeat([]byte("z"), 40)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{segName(0), segName(1)}
	if !slices.Equal(synced, want) {
		t.Fatalf("a roll fsynced %q; want %q (the old segment, then the new one)", synced, want)
	}
}

// TestSyncCallsSyncFile replaces syncFile with a counting fsync: Sync must call
// it once on the current segment; BugNoSync must not call it at all.
func TestSyncCallsSyncFile(t *testing.T) {
	for _, tc := range []struct {
		bug  Bug
		want []string // the segment files Sync must fsync, in order
	}{
		{BugNone, []string{segName(0)}}, {BugNoSync, nil},
	} {
		t.Run(string(tc.bug), func(t *testing.T) {
			s, err := Open(t.TempDir(), tc.bug, 1<<20)
			must(t, err)
			defer s.Close()
			var got []string
			s.syncFile = func(f *os.File) error {
				got = append(got, filepath.Base(f.Name()))
				return f.Sync()
			}
			must(t, s.Append([]byte("rec")))
			must(t, s.Sync())
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Sync fsynced %q; want %q", got, tc.want)
			}
		})
	}
}

// TestAppendClonesInput checks that Append stores its own copy of rec: a caller
// mutation after the append must not reach the stored record.
func TestAppendClonesInput(t *testing.T) {
	s, err := Open(t.TempDir(), BugNone, 1<<20)
	must(t, err)
	defer s.Close()
	rec := []byte("hello")
	must(t, s.Append(rec))
	rec[0] = 'X'
	wantRecords(t, s, [][]byte{[]byte("hello")})
}

// TestRollBoundaries pins the roll condition: the first record goes to
// seg-000000.log however large, a record landing exactly at segSize does not
// roll, and one landing past it rolls to the next segment.
func TestRollBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		segSize int
		recs    [][]byte // the appends, in order
		segs    []string // the segment files the dir must hold afterwards
	}{
		{"oversize-first", 10, [][]byte{bytes.Repeat([]byte("a"), 12)}, []string{segName(0)}},
		{"exact-fit-no-roll", 20, [][]byte{[]byte("ab"), []byte("cd")}, []string{segName(0)}},
		{"one-over-rolls", 20, [][]byte{[]byte("ab"), []byte("cd"), []byte("ef")}, []string{segName(0), segName(1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeAll(t, dir, tc.segSize, BugNone, tc.recs)
			names, err := segmentNames(dir)
			must(t, err)
			if !slices.Equal(names, tc.segs) {
				t.Fatalf("segments = %q; want %q", names, tc.segs)
			}
		})
	}
}

// TestSegIndexAndForeignEntries pins segIndex's name grammar: only the exact
// name segName writes for an index counts, and Open reads only segment files, so
// a foreign file, a wrong-digit name and a directory named like a segment are
// all ignored.
func TestSegIndexAndForeignEntries(t *testing.T) {
	for _, tc := range []struct {
		name string // the file name to parse
		idx  int    // the index it encodes
		ok   bool   // whether segIndex accepts it
	}{
		{segName(0), 0, true}, {segName(42), 42, true}, {segName(999999), 999999, true},
		// segName pads to six digits but prints a wider index in full, so the
		// canonical name of 1000000 has seven.
		{segName(1000000), 1000000, true},
		// strconv.Atoi accepts a sign and extra zeros, and a case-insensitive
		// filesystem may hand back another case, but none of these is the name
		// segName writes for the index; a space is not a number at all.
		{"seg-+00001.log", 0, false}, {"seg--00001.log", 0, false},
		{"seg- 000001.log", 0, false}, {"seg-0000001.log", 0, false},
		{" seg-000001.log", 0, false}, {"seg-000001.log ", 0, false},
		{"SEG-000001.log", 0, false},
		{"", 0, false}, {"seg-00000.log", 0, false}, {"seg-0000000.log", 0, false},
		{"seg-00000a.log", 0, false}, {"seg-000000.txt", 0, false},
		{"log-000000.log", 0, false}, {"seg-000000.log.bak", 0, false},
	} {
		if idx, ok := segIndex(tc.name); idx != tc.idx || ok != tc.ok {
			t.Errorf("segIndex(%q) = %d, %v; want %d, %v", tc.name, idx, ok, tc.idx, tc.ok)
		}
	}
	recs := threeRecords()
	dir := t.TempDir()
	writeAll(t, dir, 1<<20, BugNone, recs)
	for _, name := range []string{"notes.txt", "seg-00001.log"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644))
	}
	must(t, os.Mkdir(filepath.Join(dir, segName(1)), 0o755))
	s, err := Open(dir, BugNone, 1<<20)
	must(t, err)
	defer s.Close()
	wantRecords(t, s, recs)

	// A directory can hold the canonical seg-000001.log and the signed
	// seg-+00001.log that a sign-accepting parser reads as the same index. The
	// signed one is foreign, so Open reads the canonical segments only.
	t.Run("signed-name-alongside-canonical", func(t *testing.T) {
		recs := [][]byte{bytes.Repeat([]byte("a"), 10), bytes.Repeat([]byte("b"), 10)}
		dir := t.TempDir()
		writeAll(t, dir, 20, BugNone, recs) // the second record rolls into seg-000001.log
		must(t, os.WriteFile(filepath.Join(dir, "seg-+00001.log"), []byte("foreign"), 0o644))
		s, err := Open(dir, BugNone, 20)
		must(t, err)
		defer s.Close()
		wantRecords(t, s, recs)
	})
}

// TestNoCRCKeepsFileSize checks that nocrc's Open keeps a short tail's bytes on
// disk: it accepts the damaged tail as a record without truncating the file.
func TestNoCRCKeepsFileSize(t *testing.T) {
	recs := threeRecords()
	start := recordLen(recs[0]) + recordLen(recs[1]) // the damaged record's offset
	for _, tc := range []struct {
		name string
		size int64  // the segment's size after the damage
		tail []byte // the record nocrc returns for the damaged tail
	}{
		{"short-header", int64(start + 2), binary.LittleEndian.AppendUint32(nil, uint32(len(recs[2])))[:2]},
		{"short-payload", int64(start + lenLen + len(recs[2]) - 1), recs[2][:9]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeAll(t, dir, 1<<20, BugNone, recs)
			path := filepath.Join(dir, segName(0))
			must(t, os.Truncate(path, tc.size))
			s, err := Open(dir, BugNoCRC, 1<<20)
			must(t, err)
			defer s.Close()
			fi, err := os.Stat(path)
			must(t, err)
			if fi.Size() != tc.size {
				t.Fatalf("segment is %d bytes after Open; want the %d it held before", fi.Size(), tc.size)
			}
			wantRecords(t, s, append(slices.Clone(recs[:2]), tc.tail))
		})
	}
}

// TestStoreConcurrent checks that concurrent Appends on one store all land, with
// Sync and Records running alongside; run it under -race (crashkv's
// TestStoreConcurrent is the pattern, and Store.mu had no test). It then reopens
// the directory, so it checks what the appends wrote to the files too, not only
// what the live store kept in memory.
func TestStoreConcurrent(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, BugNone, 64)
	must(t, err)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 25 {
				rec := []byte(fmt.Sprintf("g%d-k%d", g, i))
				aerr, serr := s.Append(rec), s.Sync()
				s.Records() // the concurrent read for -race; Records never fails
				if aerr != nil || serr != nil {
					t.Errorf("append %s: %v, sync %v", rec, aerr, serr)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	must(t, s.Sync())
	must(t, s.Close())
	s, err = Open(dir, BugNone, 64)
	must(t, err)
	defer s.Close()
	got, err := s.Records()
	must(t, err)
	want := map[string]bool{}
	for g := range 4 {
		for i := range 25 {
			want[fmt.Sprintf("g%d-k%d", g, i)] = true
		}
	}
	if len(got) != len(want) {
		t.Fatalf("reopened Records returned %d records; want %d", len(got), len(want))
	}
	seen := map[string]bool{}
	next := [4]int{} // each writer's next k, which its records must name in order
	for _, rec := range got {
		name := string(rec)
		if !want[name] {
			t.Fatalf("reopened record %q was not appended by any goroutine", rec)
		}
		if seen[name] {
			t.Fatalf("reopened record %q appears more than once", rec)
		}
		seen[name] = true
		var g, k int
		if _, err := fmt.Sscanf(name, "g%d-k%d", &g, &k); err != nil {
			t.Fatalf("record %q: %v", name, err)
		}
		if k != next[g] {
			t.Fatalf("writer %d's records are out of order: %q came where k=%d was due", g, name, next[g])
		}
		next[g]++
	}
}

// TestMaintainKeepsRecords compacts the current segment: Records is what it
// was, the rewrite is durable over a reopen, and a later append lands in the
// renamed file. With reopen-drops-last, Open ignores the last whole record.
func TestMaintainKeepsRecords(t *testing.T) {
	recs := [][]byte{bytes.Repeat([]byte("a"), 40), bytes.Repeat([]byte("b"), 40), bytes.Repeat([]byte("c"), 40)}
	dir := t.TempDir()
	s, err := Open(dir, BugNone, 1<<20)
	must(t, err)
	for _, rec := range recs {
		must(t, s.Append(rec))
	}
	must(t, s.Sync())
	must(t, s.Maintain())
	wantRecords(t, s, recs)
	must(t, s.Append([]byte("after-maintain")))
	must(t, s.Sync())
	must(t, s.Close())
	s, err = Open(dir, BugNone, 1<<20)
	must(t, err)
	defer s.Close()
	wantRecords(t, s, append(recs, []byte("after-maintain")))
	if ents, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Errorf("the compaction left %s behind", e.Name())
			}
		}
	}
	// The bug: a reopen holds one record less, the last whole one.
	dir = t.TempDir()
	writeAll(t, dir, 1<<20, BugReopenDropsLast, recs)
	s, err = Open(dir, BugReopenDropsLast, 1<<20)
	must(t, err)
	defer s.Close()
	wantRecords(t, s, recs[:len(recs)-1])
}

// threeRecords returns three 10-byte records.
func threeRecords() [][]byte {
	var recs [][]byte
	for i := range 3 {
		recs = append(recs, bytes.Repeat([]byte{byte('a' + i)}, 10))
	}
	return recs
}

// writeAll writes recs to a fresh log in dir and closes it.
func writeAll(t *testing.T, dir string, segSize int, bug Bug, recs [][]byte) {
	t.Helper()
	s, err := Open(dir, bug, segSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if err := s.Append(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// wantRecords checks that s holds want, in order.
func wantRecords(t *testing.T, s *Store, want [][]byte) {
	t.Helper()
	got, err := s.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("Records returned %d records, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("record %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// flipByte inverts the byte at off in the file at path.
func flipByte(t *testing.T, path string, off int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[off] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// recordLen is the length of the record holding rec.
func recordLen(rec []byte) int { return lenLen + len(rec) + crcLen }

// must fatals the test when err is not nil (grounding_test.go's must); never
// call it from a goroutine, where t.Fatal is not allowed.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
