package crashtest

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// errStore is a store call's error in the hand-built histories.
var errStore = errors.New("store: injected")

// script builds a hand-made KV history on one key (index 1, client 0) with
// fake crash marks: each call reads the mark, makes its disk operations
// (the mark advances by disk), and returns (the mark is read again).
type script struct {
	m    *kvModel // the model under test
	mark int64    // the fake crash mark: candidates so far
	vals [][]byte // the value of each put, by version - 1
}

// newScript returns an empty script; atSync: durability is at Sync.
func newScript(atSync bool) *script {
	s := &script{}
	s.m = newKVModel(7, func() int64 { return s.mark }, atSync)
	return s
}

// put records a put on key 1 that makes disk candidates and returns err.
func (s *script) put(disk int64, err error) *script {
	o, v := s.m.put(0, 1, 64)
	s.vals = append(s.vals, v)
	s.mark += disk
	o.done(err)
	return s
}

// del records a delete on key 1 that makes disk candidates and returns err.
func (s *script) del(disk int64, err error) *script {
	o := s.m.del(0, 1)
	s.mark += disk
	o.done(err)
	return s
}

// sync records a Sync that makes disk candidates and returns err.
func (s *script) sync(disk int64, err error) *script {
	o := s.m.h.sync()
	s.mark += disk
	o.done(err)
	return s
}

// read is what the reopened store returns for key 1.
type read struct {
	name  string // the matrix column
	found bool   // false: absent
	v     []byte // the bytes; meaningful when found
}

// verdict checks the store holding r at cut c and returns the failing
// rule, "" for a pass.
func (s *script) verdict(t *testing.T, c cut, r read) string {
	t.Helper()
	vs, err := s.m.check(c, func(key []byte) ([]byte, bool, error) {
		if string(key) != "k000001" {
			t.Errorf("get(%q), want only k000001", key)
		}
		return r.v, r.found, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) > 1 {
		t.Errorf("%d violations on one key: %v", len(vs), vs)
	}
	v, ok := failing(vs)
	if !ok {
		return ""
	}
	if !strings.HasPrefix(v.String(), v.rule+": key k000001: ") {
		t.Errorf("violation line %q does not start with its rule and key", v)
	}
	return v.rule
}

// absent is the read of an absent key.
func absent() read { return read{name: "absent"} }

// value is the read of put version n's value, named for the matrix column.
func (s *script) value(n int, name string) read {
	return read{name: name, found: true, v: s.vals[n-1]}
}

// neverWritten are the reads of bytes no put wrote to key 1, given a script
// whose put version 1 is the one torn or copied.
func neverWritten(s *script) []read {
	torn := append([]byte(nil), s.vals[0]...)
	torn[kvHeaderLen+3] ^= 0x40
	other := encodeValue(valueID{gen: kvGen, seed: 7, client: 0, key: 2, version: 1}, 64)
	otherRun := encodeValue(valueID{gen: kvGen, seed: 8, client: 0, key: 1, version: 1}, 64)
	otherGen := encodeValue(valueID{gen: kvGen + 1, seed: 7, client: 0, key: 1, version: 1}, 64)
	otherClient := encodeValue(valueID{gen: kvGen, seed: 7, client: 1, key: 1, version: 1}, 64)
	unwritten := encodeValue(valueID{gen: kvGen, seed: 7, client: 0, key: 1, version: 99}, 64)
	versionZero := encodeValue(valueID{gen: kvGen, seed: 7, client: 0, key: 1, version: 0}, 64)
	return []read{
		{"never written: foreign bytes", true, []byte("hello, world")},
		{"never written: empty", true, []byte{}},
		{"never written: torn body", true, torn},
		{"never written: truncated", true, s.vals[0][:len(s.vals[0])-1]},
		{"never written: another key's value", true, other},
		{"never written: another run's value", true, otherRun},
		{"never written: another generator's value", true, otherGen},
		{"never written: another client's value", true, otherClient},
		{"never written: a version no put wrote", true, unwritten},
		{"never written: version 0", true, versionZero},
	}
}

// TestKVStateMatrix is the KV state matrix, 3 rows by 6 columns, without
// and with Sync: per row a hand-built history on one key whose last acked
// call at the crash is none, a put or a delete; per
// column what the reopened store holds. Each call makes its disk
// operations between its two marks; the comment on each row gives the
// marks (before-after) and the crash point k.
func TestKVStateMatrix(t *testing.T) {
	const pc, as, nr = RulePrefixConsistency, RuleAckedSurvives, RuleNoResurrection
	type cell struct {
		r    read
		want string
	}
	rows := []struct {
		name  string
		s     *script
		k     int64
		cells func(s *script) []cell
	}{
		{
			// put v1 0-2 (started, not acked), put v2 2-4 (not started); k=1.
			"none", newScript(false).put(2, nil).put(2, nil), 1,
			func(s *script) []cell {
				return []cell{{absent(), ""}, {s.value(1, "a newer started value"), ""}, {s.value(2, "a not-started value"), pc}}
			},
		},
		{
			// put v1 0-2, put v2 2-4 (acked), put v3 4-6 (started), put v4 6-8 (not started); k=5.
			"put", newScript(false).put(2, nil).put(2, nil).put(2, nil).put(2, nil), 5,
			func(s *script) []cell {
				return []cell{{absent(), as}, {s.value(2, "the acked value"), ""}, {s.value(1, "an older value"), as}, {s.value(3, "a newer started value"), ""}, {s.value(4, "a not-started value"), pc}}
			},
		},
		{
			// put v1 0-2 (acked), delete 2-4 (started, not acked), put v2 4-6 (not started); k=3.
			"put, then a started delete", newScript(false).put(2, nil).del(2, nil).put(2, nil), 3,
			func(s *script) []cell {
				return []cell{{absent(), ""}, {s.value(1, "the acked value"), ""}, {s.value(2, "a not-started value"), pc}}
			},
		},
		{
			// put v1 0-2, delete 2-4 (acked), put v2 4-6 (started), put v3 6-8 (not started); k=5.
			"delete", newScript(false).put(2, nil).del(2, nil).put(2, nil).put(2, nil), 5,
			func(s *script) []cell {
				return []cell{{absent(), ""}, {s.value(1, "an older value"), nr}, {s.value(2, "a newer started value"), ""}, {s.value(3, "a not-started value"), pc}}
			},
		},
		{
			// Sync: put v1 0-1 (started), put v2 1-2 (not started), Sync 2-4; k=1.
			"none, Sync", newScript(true).put(1, nil).put(1, nil).sync(2, nil), 1,
			func(s *script) []cell {
				return []cell{{absent(), ""}, {s.value(1, "a newer started value"), ""}, {s.value(2, "a not-started value"), pc}}
			},
		},
		{
			// Sync: put v1 0-1, Sync 1-3 (acks v1), put v2 3-4, put v3 4-5, Sync 5-7 (acks v2, v3),
			// put v4 7-8 (returned at k but no Sync: started, not acked), put v5 8-9 (not started); k=8.
			"put, Sync", newScript(true).put(1, nil).sync(2, nil).put(1, nil).put(1, nil).sync(2, nil).put(1, nil).put(1, nil), 8,
			func(s *script) []cell {
				return []cell{{absent(), as}, {s.value(3, "the acked value"), ""}, {s.value(2, "an older value"), as}, {s.value(4, "a newer started value"), ""}, {s.value(5, "a not-started value"), pc}}
			},
		},
		{
			// Sync: put v1 0-1, Sync 1-2 (acks v1), delete 2-3 (returned, not synced: started, not acked),
			// put v2 3-4 (not started); k=3.
			"put, then an unsynced delete, Sync", newScript(true).put(1, nil).sync(1, nil).del(1, nil).put(1, nil), 3,
			func(s *script) []cell {
				return []cell{{absent(), ""}, {s.value(1, "the acked value"), ""}, {s.value(2, "a not-started value"), pc}}
			},
		},
		{
			// Sync: put v1 0-1, Sync 1-2, delete 2-3, Sync 3-4 (acks the delete), put v2 4-5 (started),
			// put v3 5-6 (not started); k=5.
			"delete, Sync", newScript(true).put(1, nil).sync(1, nil).del(1, nil).sync(1, nil).put(1, nil).put(1, nil), 5,
			func(s *script) []cell {
				return []cell{{absent(), ""}, {s.value(1, "an older value"), nr}, {s.value(2, "a newer started value"), ""}, {s.value(3, "a not-started value"), pc}}
			},
		},
	}
	for _, row := range rows {
		cells := row.cells(row.s)
		for _, r := range neverWritten(row.s) {
			cells = append(cells, cell{r, pc})
		}
		for _, x := range cells {
			t.Run(row.name+"/"+x.r.name, func(t *testing.T) {
				if got := row.s.verdict(t, cut{crashed: true, k: row.k}, x.r); got != x.want {
					t.Errorf("k=%d, store holds %s: verdict %q, want %q", row.k, x.r.name, got, x.want)
				}
			})
		}
	}
}

// TestKVMarkBoundaries pins the two comparisons of the mark arithmetic at
// their boundary: a call acked at exactly k is acked (its disk operations
// are all at or below k), one acked at k+1 is not; a call that began at
// exactly k has not started (its first disk operation would be k+1), one
// that began at k-1 has. TestKVAckedAtCrashWithoutDisk has the one exception.
func TestKVMarkBoundaries(t *testing.T) {
	// put v1 0-2, put v2 2-4.
	s := newScript(false).put(2, nil).put(2, nil)
	for _, tt := range []struct {
		k    int64
		r    read
		want string
	}{
		{4, s.value(1, "v1"), RuleAckedSurvives},     // v2 acked at 4 = k: v1 is an older value
		{3, s.value(1, "v1"), ""},                    // v2 acked at 4 = k+1: not acked, v1 is the acked value
		{4, s.value(2, "v2"), ""},                    // the boundary call's own value
		{2, s.value(2, "v2"), RulePrefixConsistency}, // v2 began at 2 = k: not started
		{3, s.value(2, "v2"), ""},                    // v2 began at 2 = k-1: started
		{2, absent(), RuleAckedSurvives},             // v1 acked at 2 = k
		{1, absent(), ""},                            // v1 acked at 2 = k+1
	} {
		if got := s.verdict(t, cut{crashed: true, k: tt.k}, tt.r); got != tt.want {
			t.Errorf("k=%d, store holds %s: verdict %q, want %q", tt.k, tt.r.name, got, tt.want)
		}
	}
}

// TestKVAckedAtCrashWithoutDisk: a call that made no disk operation and
// returned at k returned before the power went, so it began and is acked:
// its own state passes, and losing it is a violation. A call that began at k
// and returned later, or is not acked, had not started.
func TestKVAckedAtCrashWithoutDisk(t *testing.T) {
	crash := cut{crashed: true, k: 2}
	// put v1 0-2, put v2 2-2.
	s := newScript(false).put(2, nil).put(0, nil)
	for _, tt := range []struct {
		r    read
		want string
	}{
		{s.value(2, "v2"), ""},
		{s.value(1, "v1"), RuleAckedSurvives},
		{absent(), RuleAckedSurvives},
	} {
		if got := s.verdict(t, crash, tt.r); got != tt.want {
			t.Errorf("acked at k, store holds %s: verdict %q, want %q", tt.r.name, got, tt.want)
		}
	}
	// Durability at Sync: put v1 0-2, put v2 2-2, Sync 2-3: v2 is acked at 3.
	y := newScript(true).put(2, nil).put(0, nil).sync(1, nil)
	if got := y.verdict(t, crash, y.value(2, "v2")); got != RulePrefixConsistency {
		t.Errorf("returned at k, acked at k+1, store holds v2: verdict %q, want %q", got, RulePrefixConsistency)
	}
	// The Sync makes no disk operation either, so v2 is acked at k.
	z := newScript(true).put(2, nil).put(0, nil).sync(0, nil)
	if got := z.verdict(t, crash, z.value(2, "v2")); got != "" {
		t.Errorf("acked at k by a Sync, store holds v2: verdict %q, want pass", got)
	}
	// A put that returned an error at k is never acked.
	e := newScript(false).put(2, nil).put(0, errStore)
	if got := e.verdict(t, crash, e.value(2, "v2")); got != RulePrefixConsistency {
		t.Errorf("failed at k, store holds v2: verdict %q, want %q", got, RulePrefixConsistency)
	}
}

// TestKVAbsentAfterAnyStartedDelete: a key whose last acked call is a put
// may be absent if any started call after it is a delete, the last of the
// window included, not only the first.
func TestKVAbsentAfterAnyStartedDelete(t *testing.T) {
	// put v1 0-1 (acked), put v2 1-2, put v3 2-3, delete 3-4, put v4 4-5; k=4 or 3.
	s := newScript(false).put(1, nil).put(1, nil).put(1, nil).del(1, nil).put(1, nil)
	for _, tt := range []struct {
		k    int64
		want string
	}{
		{1, RuleAckedSurvives}, // v1 acked, nothing after it started
		{2, RuleAckedSurvives}, // v2 acked, no delete started
		{3, RuleAckedSurvives}, // v3 acked at 3, the delete began at 3: not started
		{4, ""},                // v3 acked; the delete is acked at 4: absent is the acked state
	} {
		if got := s.verdict(t, cut{crashed: true, k: tt.k}, absent()); got != tt.want {
			t.Errorf("k=%d, store holds nothing: verdict %q, want %q", tt.k, got, tt.want)
		}
	}
	// Sync: put v1 0-1, Sync 1-2 (acks v1), put v2 2-3, delete 3-4, put v3 4-5; k=5: the
	// delete, the second started call after the acked one, makes absent pass.
	y := newScript(true).put(1, nil).sync(1, nil).put(1, nil).del(1, nil).put(1, nil)
	if got := y.verdict(t, cut{crashed: true, k: 5}, absent()); got != "" {
		t.Errorf("Sync, a started delete second in the window: verdict %q, want pass", got)
	}
}

// TestKVNoCrashExact: with no crash the window is the calls after the last
// one that returned nil, so the store must hold exactly that call's state;
// with Sync the same holds before any Sync, since nothing was lost.
func TestKVNoCrashExact(t *testing.T) {
	for _, atSync := range []bool{false, true} {
		noCrash := cut{}
		s := newScript(atSync).put(1, nil).put(1, nil)
		for _, tt := range []struct {
			r    read
			want string
		}{
			{s.value(2, "the last put"), ""},
			{s.value(1, "an older put"), RuleAckedSurvives},
			{absent(), RuleAckedSurvives},
		} {
			if got := s.verdict(t, noCrash, tt.r); got != tt.want {
				t.Errorf("Sync=%v, no crash, store holds %s: verdict %q, want %q", atSync, tt.r.name, got, tt.want)
			}
		}
		d := newScript(atSync).put(1, nil).del(1, nil)
		if got := d.verdict(t, noCrash, d.value(1, "the deleted put")); got != RuleNoResurrection {
			t.Errorf("Sync=%v, no crash, a deleted value read back: verdict %q, want %q", atSync, got, RuleNoResurrection)
		}
		if got := d.verdict(t, noCrash, absent()); got != "" {
			t.Errorf("Sync=%v, no crash, deleted key absent: verdict %q, want pass", atSync, got)
		}
	}
}

// TestKVErroredCallUnknown: a call that returned an error is never acked,
// with a crash or without one: both its outcome and the state before it
// pass, and it does not make an older state a violation.
func TestKVErroredCallUnknown(t *testing.T) {
	for _, atSync := range []bool{false, true} {
		for _, c := range []cut{{}, {crashed: true, k: 99}} {
			// put v1 0-2 (acked, synced when atSync), put v2 2-4 returns an error.
			p := newScript(atSync).put(2, nil)
			if atSync {
				p.sync(1, nil)
			}
			p.put(2, errStore)
			for _, tt := range []struct {
				r    read
				want string
			}{
				{p.value(1, "the acked put"), ""},
				{p.value(2, "the errored put"), ""},
				{absent(), RuleAckedSurvives},
			} {
				if got := p.verdict(t, c, tt.r); got != tt.want {
					t.Errorf("Sync=%v, %s, store holds %s: verdict %q, want %q", atSync, c, tt.r.name, got, tt.want)
				}
			}
			d := newScript(atSync).put(2, nil)
			if atSync {
				d.sync(1, nil)
			}
			d.del(2, errStore)
			for _, r := range []read{d.value(1, "the acked put"), absent()} {
				if got := d.verdict(t, c, r); got != "" {
					t.Errorf("Sync=%v, %s, after an errored delete the store holds %s: verdict %q, want pass", atSync, c, r.name, got)
				}
			}
		}
	}
}

// TestKVSyncAcks: with durability at Sync, a call is acked at the return
// mark of the first later Sync that succeeds, and only if it had returned
// before that Sync began; a Sync that fails acks nothing.
func TestKVSyncAcks(t *testing.T) {
	crash := func(k int64) cut { return cut{crashed: true, k: k} }
	// put v1 0-1, Sync 1-3 fails, Sync 3-5 succeeds.
	s := newScript(true).put(1, nil).sync(2, errStore)
	if got := s.verdict(t, crash(3), absent()); got != "" {
		t.Errorf("a failed Sync acked the put: verdict %q, want pass", got)
	}
	s.sync(2, nil)
	if got := s.verdict(t, crash(4), absent()); got != "" {
		t.Errorf("the put was acked before its Sync returned (k=4, Sync returned at 5): verdict %q, want pass", got)
	}
	if got := s.verdict(t, crash(5), absent()); got != RuleAckedSurvives {
		t.Errorf("the put was not acked by the Sync that returned at 5 = k: verdict %q, want %q", got, RuleAckedSurvives)
	}
	// A put that returns while a Sync runs is not covered by that Sync:
	// Sync begins at 0, put v1 0-1, the Sync returns at 3.
	c := newScript(true)
	o := c.m.h.sync()
	c.put(1, nil)
	c.mark += 2
	o.done(nil)
	if got := c.verdict(t, crash(3), absent()); got != "" {
		t.Errorf("a Sync acked a put that returned after it began: verdict %q, want pass", got)
	}
	// The next Sync, 3-4, acks it.
	c.sync(1, nil)
	if got := c.verdict(t, crash(4), absent()); got != RuleAckedSurvives {
		t.Errorf("the Sync after the one the put overlapped did not ack it: verdict %q, want %q", got, RuleAckedSurvives)
	}
	// Without Sync a put is acked at its own return mark.
	n := newScript(false).put(1, nil)
	if got := n.verdict(t, crash(1), absent()); got != RuleAckedSurvives {
		t.Errorf("no Sync, put returned at 1 = k: verdict %q, want %q", got, RuleAckedSurvives)
	}
}

// TestKVFailedSyncNoCrash: with durability at Sync and no crash, a call
// that had returned and was unacked when a Sync failed is not acked (the
// store refused its durability) until a later Sync succeeds. A run with no
// failed Sync stays exact (TestKVNoCrashExact).
func TestKVFailedSyncNoCrash(t *testing.T) {
	noCrash := cut{}
	for _, tt := range []struct {
		name string
		s    *script
		r    func(s *script) read
		want string
	}{
		// put v1, Sync fails: losing v1 or keeping it passes.
		{"put, failed Sync, absent", newScript(true).put(0, nil).sync(0, errStore), func(*script) read { return absent() }, ""},
		{"put, failed Sync, v1", newScript(true).put(0, nil).sync(0, errStore), func(s *script) read { return s.value(1, "v1") }, ""},
		// put v1, Sync, delete, Sync fails: v1 back or absent passes.
		{"put, Sync, delete, failed Sync, v1", newScript(true).put(1, nil).sync(1, nil).del(0, nil).sync(0, errStore), func(s *script) read { return s.value(1, "v1") }, ""},
		{"put, Sync, delete, failed Sync, absent", newScript(true).put(1, nil).sync(1, nil).del(0, nil).sync(0, errStore), func(*script) read { return absent() }, ""},
		// put v1, Sync, put v2, Sync fails: v1 is still acked.
		{"put, Sync, put, failed Sync, v1", newScript(true).put(1, nil).sync(1, nil).put(1, nil).sync(1, errStore), func(s *script) read { return s.value(1, "v1") }, ""},
		{"put, Sync, put, failed Sync, v2", newScript(true).put(1, nil).sync(1, nil).put(1, nil).sync(1, errStore), func(s *script) read { return s.value(2, "v2") }, ""},
		{"put, Sync, put, failed Sync, absent", newScript(true).put(1, nil).sync(1, nil).put(1, nil).sync(1, errStore), func(*script) read { return absent() }, RuleAckedSurvives},
		// A later successful Sync acks the call again.
		{"put, failed Sync, Sync, absent", newScript(true).put(1, nil).sync(1, errStore).sync(1, nil), func(*script) read { return absent() }, RuleAckedSurvives},
		// A call made after the failure is exact again.
		{"put, failed Sync, put, v2", newScript(true).put(1, nil).sync(1, errStore).put(1, nil), func(s *script) read { return s.value(2, "v2") }, ""},
		{"put, failed Sync, put, v1", newScript(true).put(1, nil).sync(1, errStore).put(1, nil), func(s *script) read { return s.value(1, "v1") }, RuleAckedSurvives},
		{"put, failed Sync, put, absent", newScript(true).put(1, nil).sync(1, errStore).put(1, nil), func(*script) read { return absent() }, RuleAckedSurvives},
		// Only a failed Sync unsyncs: a failed put leaves the put before it exact.
		{"put, failed put, absent", newScript(true).put(1, nil).put(1, errStore), func(*script) read { return absent() }, RuleAckedSurvives},
		// Without durability at Sync a failed Sync changes nothing.
		{"no Sync durability, put, failed Sync, absent", newScript(false).put(1, nil).sync(1, errStore), func(*script) read { return absent() }, RuleAckedSurvives},
	} {
		if got := tt.s.verdict(t, noCrash, tt.r(tt.s)); got != tt.want {
			t.Errorf("%s, no crash: verdict %q, want %q", tt.name, got, tt.want)
		}
	}
	// A put that returns while the failing Sync runs (not covered by it) is
	// unacked when it fails: Sync begins, put v1 returns, the Sync fails.
	w := newScript(true)
	s := w.m.h.sync()
	w.put(1, nil)
	s.done(errStore)
	if got := w.verdict(t, noCrash, absent()); got != "" {
		t.Errorf("put returned during a failed Sync, store lost it, no crash: verdict %q, want pass", got)
	}
}

// TestKVOverlappingSyncsEarliestAck: two Syncs cover the same call and
// return out of mutex order: one reads return mark base+3, the other reads
// base+5 and may take the lock first. The call is acked at the earliest
// successful Sync, base+3, in either lock order. The fake mark is set before
// each done to what that Sync read before it locked.
func TestKVOverlappingSyncsEarliestAck(t *testing.T) {
	crash := func(k int64) cut { return cut{crashed: true, k: k} }
	for _, laterFirst := range []bool{true, false} {
		for _, del := range []bool{false, true} {
			s := newScript(true).put(1, nil) // put v1 0-1
			base := int64(0)
			lost, rule := absent(), RuleAckedSurvives
			if del { // Sync 1-2 acks v1, delete 2-3
				s.sync(1, nil).del(1, nil)
				base = 2
				lost, rule = s.value(1, "the deleted put"), RuleNoResurrection
			}
			early, late := s.m.h.sync(), s.m.h.sync()
			order, marks := []*op{early, late}, []int64{base + 3, base + 5}
			if laterFirst {
				order, marks = []*op{late, early}, []int64{base + 5, base + 3}
			}
			for i, o := range order {
				s.mark = marks[i]
				o.done(nil)
			}
			name := fmt.Sprintf("later Sync locks first=%v, delete=%v", laterFirst, del)
			if got := s.verdict(t, crash(base+2), lost); got != "" {
				t.Errorf("%s, crash after %d, before either Sync returned: verdict %q, want pass", name, base+2, got)
			}
			for _, k := range []int64{base + 3, base + 4, base + 5} {
				if got := s.verdict(t, crash(k), lost); got != rule {
					t.Errorf("%s, crash after %d (earliest Sync returned at %d): verdict %q, want %q", name, k, base+3, got, rule)
				}
			}
		}
	}
}

// TestReviewOverlapGapOne (the k1r2 review probe): overlapping Syncs return
// one candidate apart, at 4 and at 3, the later one locking first; the put
// is acked at 3, the earliest covering Sync's return, so a crash at 3 that
// loses it is acked-survives. The marks of TestKVOverlappingSyncsEarliestAck
// are two apart, which does not tell `after < c.ack` from `after < c.ack-1`
// in done's earliest-ack update: with returns one apart, the Sync that
// returns at 3 must lower an ack of 4.
func TestReviewOverlapGapOne(t *testing.T) {
	s := newScript(true).put(1, nil)
	early, late := s.m.h.sync(), s.m.h.sync()
	s.mark = 4
	late.done(nil)
	s.mark = 3
	early.done(nil)
	if got := s.verdict(t, cut{crashed: true, k: 3}, absent()); got != RuleAckedSurvives {
		t.Errorf("crash after 3: verdict %q, want acked-survives", got)
	}
}

// TestKVCheckKeysSortedWide: check reads keys in index order across the
// whole uint32 range, whatever order they were first used in. A subtracting
// comparator wraps on a 32-bit int, so run it with GOARCH=386 as well.
func TestKVCheckKeysSortedWide(t *testing.T) {
	keys := []uint32{0, 1500000000, 0x80000001, 3000000000, 0xffffffff}
	want := []string{"k000000", "k1500000000", "k2147483649", "k3000000000", "k4294967295"}
	for _, order := range [][]int{{0, 1, 2, 3, 4}, {4, 3, 2, 1, 0}, {1, 3, 0, 4, 2}, {2, 4, 1, 0, 3}} {
		var mark int64
		m := newKVModel(1, func() int64 { return mark }, false)
		for _, i := range order {
			o, _ := m.put(0, keys[i], 40)
			mark++
			o.done(nil)
		}
		var got []string
		if _, err := m.check(cut{}, func(key []byte) ([]byte, bool, error) {
			got = append(got, string(key))
			return nil, false, nil
		}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("first used in order %v: keys read = %q, want %q", order, got, want)
		}
	}
}

// TestKVCheckKeysSorted: check reads every used key once, in key index
// order, and returns one violation per bad key, sorted.
func TestKVCheckKeysSorted(t *testing.T) {
	var mark int64
	m := newKVModel(3, func() int64 { return mark }, false)
	for _, key := range []uint32{12, 3, 7, 3} {
		o, _ := m.put(0, key, 40)
		mark++
		o.done(nil)
	}
	var got []string
	vs, err := m.check(cut{}, func(key []byte) ([]byte, bool, error) {
		got = append(got, string(key))
		return nil, false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"k000003", "k000007", "k000012"}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys read = %q, want %q", got, want)
	}
	var lines []string
	for _, v := range vs {
		lines = append(lines, v.rule+" "+v.subject)
	}
	if want := []string{"acked-survives key k000003", "acked-survives key k000007", "acked-survives key k000012"}; !reflect.DeepEqual(lines, want) {
		t.Errorf("violations = %q, want %q", lines, want)
	}
}

// TestKVCheckGetError: an error from get stops the check and names the key.
func TestKVCheckGetError(t *testing.T) {
	s := newScript(false).put(1, nil)
	_, err := s.m.check(cut{}, func([]byte) ([]byte, bool, error) { return nil, false, errStore })
	if !errors.Is(err, errStore) || !strings.Contains(err.Error(), "Get(k000001) after recovery") {
		t.Errorf("check error = %v, want one wrapping the store's and naming the key", err)
	}
}

// TestKVCheckGetErrorCrashed: at a crashed cut a get error is one
// readable-after-crash violation of its key, the check reads on to the next
// key, and no error comes back. The detail carries the error and the cut.
func TestKVCheckGetErrorCrashed(t *testing.T) {
	var mark int64
	m := newKVModel(7, func() int64 { return mark }, false)
	o1, _ := m.put(0, 3, 40)
	mark++
	o1.done(nil)
	o2, _ := m.put(0, 5, 40)
	mark++
	o2.done(nil)
	var got []string
	vs, err := m.check(cut{crashed: true, k: 2}, func(key []byte) ([]byte, bool, error) {
		got = append(got, string(key))
		return nil, false, errStore
	})
	if err != nil {
		t.Fatalf("check error = %v, want none: the error is a violation at a crashed cut", err)
	}
	if want := []string{"k000003", "k000005"}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys read = %q, want %q: the check goes on past the error", got, want)
	}
	if len(vs) != 2 {
		t.Fatalf("violations = %v, want one per key", vs)
	}
	for i, v := range vs {
		want := []string{"k000003", "k000005"}[i]
		if v.rule != RuleReadableAfterCrash || v.subject != "key "+want ||
			!strings.Contains(v.detail, errStore.Error()) || !strings.Contains(v.detail, "crash after candidate 2") {
			t.Errorf("violation %d = %+v, want readable-after-crash of key %s naming the error and the cut", i, v, want)
		}
	}
}

// TestKVValueRoundTrip: a value decodes to its id at every size, is at
// least kvMinValue bytes, differs between versions, and any one flipped
// byte, a cut or an extension makes it undecodable.
func TestKVValueRoundTrip(t *testing.T) {
	id := valueID{gen: kvGen, seed: 1 << 40, client: 3, key: 9, version: 2}
	for _, size := range []int{0, kvMinValue - 1, kvMinValue, 100, 4096} {
		v := encodeValue(id, size)
		if len(v) != max(size, kvMinValue) {
			t.Errorf("size %d: len %d", size, len(v))
		}
		if got, err := decodeValue(v); err != nil || got != id {
			t.Errorf("size %d: decode = %+v, %v; want %+v", size, got, err, id)
		}
		for i := range v {
			b := append([]byte(nil), v...)
			b[i] ^= 1
			if _, err := decodeValue(b); err == nil {
				t.Errorf("size %d: byte %d flipped still decodes", size, i)
			}
		}
		if _, err := decodeValue(v[:len(v)-1]); err == nil {
			t.Errorf("size %d: a value one byte short decodes", size)
		}
		if _, err := decodeValue(append(v, 0)); err == nil {
			t.Errorf("size %d: a value one byte long decodes", size)
		}
	}
	a, b := encodeValue(id, 100), encodeValue(valueID{gen: kvGen, seed: 1 << 40, client: 3, key: 9, version: 3}, 100)
	if string(a[kvHeaderLen:96]) == string(b[kvHeaderLen:96]) {
		t.Error("two versions of a key have the same body")
	}
}

// TestKVDecodeErrors: decodeValue names why bytes are not a value, checked
// in this order: too short, no header, a length its header does not say,
// a checksum mismatch; the reason is in the prefix-consistency message.
func TestKVDecodeErrors(t *testing.T) {
	v := encodeValue(valueID{gen: kvGen, seed: 7, client: 0, key: 1, version: 1}, 64)
	flipped := append([]byte(nil), v...)
	flipped[40] ^= 1
	for _, tt := range []struct {
		name string
		b    []byte
		want string
	}{
		{"short", v[:kvMinValue-1], "32 bytes, shorter than any value"},
		{"foreign", []byte(strings.Repeat("x", 64)), "no value header"},
		{"truncated", v[:63], "63 bytes, its header says 64"},
		{"extended", append(append([]byte(nil), v...), 0), "65 bytes, its header says 64"},
		{"torn body", flipped, "checksum mismatch"},
	} {
		_, err := decodeValue(tt.b)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%s: decode error %v, want %q", tt.name, err, tt.want)
		}
	}
	s := newScript(false).put(1, nil)
	vs, err := s.m.check(cut{}, func([]byte) ([]byte, bool, error) { return flipped, true, nil })
	if err != nil || len(vs) != 1 || vs[0].String() != "prefix-consistency: key k000001: holds bytes no put wrote (checksum mismatch); no crash" {
		t.Errorf("check = %v, %v; want one prefix-consistency line naming the checksum", vs, err)
	}
}

// TestKVKeyOneClient: a key written by a second client is a workload bug
// (the per-key sequence the check relies on would not exist): it panics.
func TestKVKeyOneClient(t *testing.T) {
	m := newKVModel(1, func() int64 { return 0 }, false)
	m.put(0, 4, 40)
	m.del(0, 4)
	defer func() {
		if r := recover(); r != "crashtest: key 4 written by two clients" {
			t.Errorf("second client's put: recover() = %v, want the two-clients panic", r)
		}
	}()
	m.put(1, 4, 40)
}

// TestHistoryConcurrent: clients on disjoint keys record calls from their
// own goroutines; the check sees every call (run it with -race).
func TestHistoryConcurrent(t *testing.T) {
	var mu sync.Mutex
	var mark int64
	m := newKVModel(5, func() int64 { mu.Lock(); defer mu.Unlock(); mark++; return mark }, false)
	var wg sync.WaitGroup
	for c := range uint32(4) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 25 {
				o, _ := m.put(c, c*100+uint32(i%5), 50)
				o.done(nil)
			}
		}()
	}
	wg.Wait()
	if len(m.h.ops) != 100 || len(m.used) != 20 {
		t.Fatalf("recorded %d calls on %d keys, want 100 on 20", len(m.h.ops), len(m.used))
	}
	held := map[string][]byte{}
	for _, k := range m.used {
		held[string(k.name)] = encodeValue(valueID{gen: kvGen, seed: 5, client: k.client, key: k.index, version: k.puts}, 50)
	}
	vs, err := m.check(cut{}, func(key []byte) ([]byte, bool, error) { return held[string(key)], true, nil })
	if err != nil || len(vs) != 0 {
		t.Errorf("check = %v, %v; want no violation", vs, err)
	}
}

// TestCutOf reads the cut of a CrashRecover handle.
func TestCutOf(t *testing.T) {
	if got := cutOf(&Crash{k: 4}); got != (cut{}) {
		t.Errorf("no crash: cut = %+v", got)
	}
	if got := cutOf(&Crash{crashed: true, k: 4}); got != (cut{crashed: true, k: 4}) {
		t.Errorf("crash after 4: cut = %+v", got)
	}
	if got := fmt.Sprint(cut{crashed: true, k: 4}, "; ", cut{}); got != "crash after candidate 4; no crash" {
		t.Errorf("cut strings = %q", got)
	}
}
