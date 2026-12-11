package crashkv

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
	"go.escoza.com/mangosim/mangosim/knob"
)

// TestCrashKV runs crashtest.RunKV's seeded put and delete workload against
// the store. It passes natively (no crash is injected) and, with the correct
// store, on every seed under mangosim exec. MANGOSIM_DEMO_BUG names a planted
// bug (nosync, delete-nosync, nocrc, strict-open), which still passes natively
// and fails under mangosim exec on the seeds that exercise the broken rule.
//
// The workload's MaxValue is 16 KiB, well above a 4 KiB page: the simulator's
// ext4 crash model tears an unsynced append only at a page boundary, so with
// the default 512-byte values most appends cannot tear and nocrc and
// strict-open are almost never caught. With these settings and
// MANGOSIM_SEEDS=1:50, every planted bug fails on its own rule and the
// correct store passes:
//
//	MANGOSIM_DEMO_BUG=nosync MANGOSIM_SEEDS=1:50 go test -count=1 -timeout 0 -exec 'mangosim exec' ./examples/crashkv
//	go test -count=1 ./examples/crashkv
func TestCrashKV(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		t.Fatal(err)
	}
	chunk := knob.Choice("read-chunk", defaultChunk, 16<<10, 64<<10, 256<<10, 1<<20)
	crashtest.RunKV(t, crashtest.KVWorkload{MaxValue: 16 << 10, Open: func(dir string) (crashtest.KVStore, error) {
		s, err := Open(dir, bug, chunk)
		if err != nil {
			return crashtest.KVStore{}, err
		}
		return crashtest.KVStore{Put: s.Put, Delete: s.Delete, Get: s.Get, Close: s.Close}, nil
	}})
}

// TestCrashKVClients runs crashtest.RunKV's workload with four clients on a
// group-commit store. MANGOSIM_DEMO_BUG=group-ack plants the bug that acks
// the last appended record instead of the last synced one; it still passes
// natively and fails under mangosim exec only on the seeds whose goroutine
// order puts a writer between the syncer's fsync and the notifier's ack.
func TestCrashKVClients(t *testing.T) {
	bug := BugNone
	if os.Getenv("MANGOSIM_DEMO_BUG") == string(BugGroupAck) {
		bug = BugGroupAck
	}
	crashtest.RunKV(t, crashtest.KVWorkload{MaxValue: 16 << 10, Clients: 4, Open: func(dir string) (crashtest.KVStore, error) {
		s, err := OpenGroup(dir, bug)
		if err != nil {
			return crashtest.KVStore{}, err
		}
		return crashtest.KVStore{Put: s.Put, Delete: s.Delete, Get: s.Get, Close: s.Close}, nil
	}})
}

// TestParseBug checks the seven accepted names and that anything else is
// refused with a message that names all six bugs.
func TestParseBug(t *testing.T) {
	for _, s := range []string{"", "nosync", "delete-nosync", "nocrc", "strict-open", "chunk-split", "group-ack"} {
		b, err := ParseBug(s)
		if err != nil {
			t.Fatalf("ParseBug(%q): %v", s, err)
		}
		if string(b) != s {
			t.Fatalf("ParseBug(%q) = %q", s, b)
		}
	}
	for _, s := range []string{"1", "NoSync", "nosync "} {
		_, err := ParseBug(s)
		if err == nil {
			t.Fatalf("ParseBug(%q) accepted it", s)
		}
		want := `crashkv: unknown bug "` + s + `": want one of "", "nosync", "delete-nosync", "nocrc", "strict-open", "chunk-split", "group-ack"`
		if got := err.Error(); got != want {
			t.Errorf("ParseBug(%q) error = %q; want %q", s, got, want)
		}
	}
}

// TestStoreRoundTrip checks that puts, an overwrite and deletes, including a
// delete of an absent key, are what a reopen sees.
func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, BugNone, defaultChunk)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"a", "1"}, {"b", "2"}, {"a", "3"}} {
		if err := s.Put([]byte(kv[0]), []byte(kv[1])); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"b", "c"} {
		if err := s.Delete([]byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	if v, found, err := s.Get([]byte("a")); err != nil || !found || string(v) != "3" {
		t.Fatalf("after delete: Get(a) = %q, %v, %v; want 3, true, nil", v, found, err)
	}
	for _, key := range []string{"b", "c"} {
		if v, found, err := s.Get([]byte(key)); err != nil || found {
			t.Fatalf("after delete: Get(%s) = %q, %v, %v; want absent", key, v, found, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir, BugNone, defaultChunk)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, found, err := s.Get([]byte("a")); err != nil || !found || string(v) != "3" {
		t.Fatalf("after reopen: Get(a) = %q, %v, %v; want 3, true, nil", v, found, err)
	}
	for _, key := range []string{"b", "c"} {
		if v, found, err := s.Get([]byte(key)); err != nil || found {
			t.Fatalf("after reopen: Get(%s) = %q, %v, %v; want absent", key, v, found, err)
		}
	}
}

// TestStoreTornTail checks how each bug's Open treats a torn last record: the
// correct store drops it, BugNoCRC keeps the short value, and BugStrictOpen
// fails. A whole last record with a flipped value byte is torn for every bug
// that checks the checksum.
func TestStoreTornTail(t *testing.T) {
	bugs := []struct {
		name string
		bug  Bug
	}{
		{"none", BugNone},
		{"nosync", BugNoSync},
		{"delete-nosync", BugDeleteNoSync},
		{"nocrc", BugNoCRC},
		{"strict-open", BugStrictOpen},
	}
	t.Run("cut-value", func(t *testing.T) {
		for _, tc := range bugs {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				keys, values := writeThree(t, dir)
				cutTail(t, filepath.Join(dir, "log"))
				s, err := Open(dir, tc.bug, defaultChunk)
				if tc.bug == BugStrictOpen {
					if err == nil {
						t.Fatalf("Open accepted a torn tail")
					}
					if !strings.Contains(err.Error(), "torn record") {
						t.Fatalf("Open error %q does not hold \"torn record\"", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if tc.bug == BugNoCRC {
					defer s.Close()
					want := values[2][:len(values[2])-3]
					if v, found, err := s.Get(keys[2]); err != nil || !found || !bytes.Equal(v, want) {
						t.Fatalf("Get(%s) = %q, %v, %v; want %q", keys[2], v, found, err, want)
					}
					for i := range 2 {
						if v, found, _ := s.Get(keys[i]); !found || !bytes.Equal(v, values[i]) {
							t.Fatalf("Get(%s) = %q, %v; want %q", keys[i], v, found, values[i])
						}
					}
					return
				}
				for i := range 2 {
					if v, found, _ := s.Get(keys[i]); !found || !bytes.Equal(v, values[i]) {
						t.Fatalf("Get(%s) = %q, %v; want %q", keys[i], v, found, values[i])
					}
				}
				if _, found, _ := s.Get(keys[2]); found {
					t.Fatalf("Get(%s) found a dropped record", keys[2])
				}
				wantSize := int64(recordLen(keys[0], values[0]) + recordLen(keys[1], values[1]))
				fi, err := os.Stat(filepath.Join(dir, "log"))
				if err != nil {
					t.Fatal(err)
				}
				if fi.Size() != wantSize {
					t.Fatalf("log is %d bytes after Open; want %d (two records)", fi.Size(), wantSize)
				}
				if err := s.Put([]byte("key-4"), []byte("after")); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = Open(dir, BugNone, defaultChunk)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				if v, found, _ := s.Get([]byte("key-4")); !found || string(v) != "after" {
					t.Fatalf("after reopen: Get(key-4) = %q, %v; want \"after\", true", v, found)
				}
			})
		}
	})
	t.Run("flipped-value", func(t *testing.T) {
		for _, tc := range bugs {
			if tc.bug == BugNoCRC {
				continue
			}
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				keys, values := writeThree(t, dir)
				off := recordLen(keys[0], values[0]) + recordLen(keys[1], values[1]) + headerLen + len(keys[2])
				flipByte(t, filepath.Join(dir, "log"), off)
				s, err := Open(dir, tc.bug, defaultChunk)
				if tc.bug == BugStrictOpen {
					if err == nil || !strings.Contains(err.Error(), "torn record") {
						t.Fatalf("Open = %v; want a torn record error", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				for i := range 2 {
					if v, found, _ := s.Get(keys[i]); !found || !bytes.Equal(v, values[i]) {
						t.Fatalf("Get(%s) = %q, %v; want %q", keys[i], v, found, values[i])
					}
				}
				if _, found, _ := s.Get(keys[2]); found {
					t.Fatalf("Get(%s) found a torn record", keys[2])
				}
			})
		}
	})
}

// TestStoreChunkSplit checks that BugChunkSplit treats a record that crosses
// a multiple of the read chunk as torn, while the correct store and a chunk
// no record crosses keep every record.
func TestStoreChunkSplit(t *testing.T) {
	const chunk = 16 << 10
	// The first record ends inside the first 16 KiB chunk, and the second
	// starts there and crosses the chunk's end.
	keys := [][]byte{[]byte("k0"), []byte("k1"), []byte("k2")}
	values := [][]byte{bytes.Repeat([]byte("a"), 10000), bytes.Repeat([]byte("b"), 10000), []byte("c")}
	firstEnd := recordLen(keys[0], values[0])
	secondEnd := firstEnd + recordLen(keys[1], values[1])
	all := secondEnd + recordLen(keys[2], values[2])
	if firstEnd >= chunk || secondEnd <= chunk {
		t.Fatalf("test log: first record ends at %d and second at %d; the second must cross %d", firstEnd, secondEnd, chunk)
	}
	allEntries := map[string][]byte{"k0": values[0], "k1": values[1], "k2": values[2]}
	cases := []struct {
		name  string
		bug   Bug
		chunk int
		want  map[string][]byte
		size  int
	}{
		{"chunk-split", BugChunkSplit, chunk, map[string][]byte{"k0": values[0]}, firstEnd},
		{"none", BugNone, chunk, allEntries, all},
		{"wide-chunk", BugChunkSplit, 1 << 20, allEntries, all},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir, BugNone, defaultChunk)
			if err != nil {
				t.Fatal(err)
			}
			for i := range keys {
				if err := s.Put(keys[i], values[i]); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(dir, tc.bug, tc.chunk)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !maps.EqualFunc(s.entries, tc.want, bytes.Equal) {
				got, want := slices.Sorted(maps.Keys(s.entries)), slices.Sorted(maps.Keys(tc.want))
				t.Fatalf("entries = %v; want %v", got, want)
			}
			fi, err := os.Stat(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Size() != int64(tc.size) {
				t.Fatalf("log is %d bytes after Open; want %d", fi.Size(), tc.size)
			}
		})
	}
}

// TestOpenChunkNotPositive checks that Open refuses a read chunk of 0 or
// below for every bug, before it creates the log, and that a chunk of 1 still
// opens a log whose records all cross it.
func TestOpenChunkNotPositive(t *testing.T) {
	cases := []struct {
		bug   Bug
		chunk int
	}{
		{BugChunkSplit, 0},
		{BugChunkSplit, -1},
		{BugNone, 0},
		{BugGroupAck, -1},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q/%d", string(tc.bug), tc.chunk), func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir, tc.bug, tc.chunk)
			if s != nil {
				s.Close()
				t.Fatalf("Open(%q, %d) returned a store; want nil", string(tc.bug), tc.chunk)
			}
			name := filepath.Join(dir, "log")
			want := "crashkv: open " + name + ": read chunk " + strconv.Itoa(tc.chunk) + " is not positive"
			if err == nil || err.Error() != want {
				t.Fatalf("Open(%q, %d) error = %v; want %q", string(tc.bug), tc.chunk, err, want)
			}
			if _, statErr := os.Stat(name); !os.IsNotExist(statErr) {
				t.Fatalf("Open(%q, %d) touched %s before refusing: stat error = %v", string(tc.bug), tc.chunk, name, statErr)
			}
		})
	}
	t.Run("chunk-one", func(t *testing.T) {
		dir := t.TempDir()
		s, err := Open(dir, BugNone, defaultChunk)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Put([]byte("k"), []byte("v")); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = Open(dir, BugChunkSplit, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if len(s.entries) != 0 {
			t.Fatalf("entries = %v; want none", slices.Sorted(maps.Keys(s.entries)))
		}
		fi, err := os.Stat(filepath.Join(dir, "log"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() != 0 {
			t.Fatalf("log is %d bytes after Open; want 0", fi.Size())
		}
	})
}

// TestStoreChunkSplitBoundary checks that BugChunkSplit keeps a record that
// ends exactly on a chunk multiple and drops a record that ends a byte past
// one.
func TestStoreChunkSplitBoundary(t *testing.T) {
	const chunk = 16 << 10
	keys := [][]byte{[]byte("k0"), []byte("k1"), []byte("k2")}
	v1 := bytes.Repeat([]byte("b"), 100)
	v2 := []byte("c")
	// v0 makes the first record end exactly on the chunk boundary.
	v0 := bytes.Repeat([]byte("a"), chunk-recordLen(keys[0], nil))
	if got := recordLen(keys[0], v0); got != chunk {
		t.Fatalf("first record is %d bytes; want %d", got, chunk)
	}
	// long makes it end one byte past the boundary, so it crosses.
	long := append(slices.Clone(v0), 'a')
	all := recordLen(keys[0], v0) + recordLen(keys[1], v1) + recordLen(keys[2], v2)
	allEntries := map[string][]byte{"k0": v0, "k1": v1, "k2": v2}
	cases := []struct {
		name string
		v0   []byte
		want map[string][]byte
		size int
	}{
		{"ends-on-boundary", v0, allEntries, all},
		{"one-past-boundary", long, map[string][]byte{}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := Open(dir, BugNone, defaultChunk)
			if err != nil {
				t.Fatal(err)
			}
			values := [][]byte{tc.v0, v1, v2}
			for i := range keys {
				if err := s.Put(keys[i], values[i]); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(dir, BugChunkSplit, chunk)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !maps.EqualFunc(s.entries, tc.want, bytes.Equal) {
				got, want := slices.Sorted(maps.Keys(s.entries)), slices.Sorted(maps.Keys(tc.want))
				t.Fatalf("entries = %v; want %v", got, want)
			}
			fi, err := os.Stat(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Size() != int64(tc.size) {
				t.Fatalf("log is %d bytes after Open; want %d", fi.Size(), tc.size)
			}
		})
	}
}

// TestStoreConcurrent checks that concurrent Puts on one store all land; run
// it under -race.
func TestStoreConcurrent(t *testing.T) {
	s, err := Open(t.TempDir(), BugNone, defaultChunk)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 50 {
				key := []byte(fmt.Sprintf("g%d-k%d", g, i))
				if err := s.Put(key, key); err != nil {
					t.Errorf("Put(%s): %v", key, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	for g := range 4 {
		for i := range 50 {
			key := []byte(fmt.Sprintf("g%d-k%d", g, i))
			if v, found, err := s.Get(key); err != nil || !found || !bytes.Equal(v, key) {
				t.Fatalf("Get(%s) = %q, %v, %v; want %q, true, nil", key, v, found, err, key)
			}
		}
	}
}

// TestStoreGroupConcurrent checks that concurrent Puts on one group store all
// land; run it under -race.
func TestStoreGroupConcurrent(t *testing.T) {
	s, err := OpenGroup(t.TempDir(), BugNone)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 50 {
				key := []byte(fmt.Sprintf("g%d-k%d", g, i))
				if err := s.Put(key, key); err != nil {
					t.Errorf("Put(%s): %v", key, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	for g := range 4 {
		for i := range 50 {
			key := []byte(fmt.Sprintf("g%d-k%d", g, i))
			if v, found, err := s.Get(key); err != nil || !found || !bytes.Equal(v, key) {
				t.Fatalf("Get(%s) = %q, %v, %v; want %q, true, nil", key, v, found, err, key)
			}
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestStoreGroupAcksAfterSync checks that a group Put returns only after the
// notifier acked a sequence the syncer issued: synced never passes issued,
// and the Put's own record is acked when it returns.
func TestStoreGroupAcksAfterSync(t *testing.T) {
	s, err := OpenGroup(t.TempDir(), BugNone)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	for i := range 100 {
		key := []byte(fmt.Sprintf("k%d", i))
		if err := s.Put(key, key); err != nil {
			t.Fatalf("Put(%s): %v", key, err)
		}
		s.mu.Lock()
		synced, issued, last := s.synced, s.issued, s.last
		s.mu.Unlock()
		if synced > issued {
			t.Fatalf("after Put(%s): synced=%d > issued=%d", key, synced, issued)
		}
		if synced != last {
			t.Fatalf("after Put(%s): synced=%d, last=%d; Put returned before its record was acked", key, synced, last)
		}
	}
}

// TestOpenGroupRefusesBug checks that OpenGroup refuses every bug that
// applies to Open only, with a message that names the bug.
func TestOpenGroupRefusesBug(t *testing.T) {
	for _, bug := range []Bug{BugNoSync, BugDeleteNoSync, BugNoCRC, BugStrictOpen, BugChunkSplit} {
		t.Run(string(bug), func(t *testing.T) {
			s, err := OpenGroup(t.TempDir(), bug)
			if err == nil {
				s.Close()
				t.Fatalf("OpenGroup(%q) = nil error; want a refusal", bug)
			}
			want := fmt.Sprintf("crashkv: OpenGroup: bug %q applies to Open only", bug)
			if got := err.Error(); got != want {
				t.Fatalf("OpenGroup(%q) error = %q; want %q", bug, got, want)
			}
		})
	}
}

// writeThree writes three puts with the correct store and returns their keys
// and values.
func writeThree(t *testing.T, dir string) (keys, values [][]byte) {
	t.Helper()
	s, err := Open(dir, BugNone, defaultChunk)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		key := []byte(fmt.Sprintf("key-%d", i+1))
		value := bytes.Repeat([]byte{byte('a' + i)}, 10)
		if err := s.Put(key, value); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
		values = append(values, value)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return keys, values
}

// cutTail cuts the log so the last record's value is 3 bytes short.
func cutTail(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-int64(crcLen)-3); err != nil {
		t.Fatal(err)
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

// recordLen is the length of a record holding key and value.
func recordLen(key, value []byte) int { return headerLen + len(key) + len(value) + crcLen }
