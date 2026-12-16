package crashtest

import (
	"fmt"
	"strings"
	"testing"
)

// logScript builds a hand-made append-log history with fake crash marks: each
// call reads the mark, makes its disk operations (the mark advances by disk),
// and returns (the mark is read again).
type logScript struct {
	m       *logModel // the model under test
	mark    int64     // the fake crash mark: candidates so far
	records [][]byte  // the record of each append, by record number - 1
}

// newLogScript returns an empty script; atSync: durability is at Sync.
func newLogScript(atSync bool) *logScript {
	s := &logScript{}
	s.m = newLogModel(7, func() int64 { return s.mark }, atSync)
	return s
}

// app records an append that makes disk candidates and returns err.
func (s *logScript) app(disk int64, err error) *logScript {
	o, rec := s.m.append(64)
	s.records = append(s.records, rec)
	s.mark += disk
	o.done(err)
	return s
}

// sync records a Sync that makes disk candidates and returns err.
func (s *logScript) sync(disk int64, err error) *logScript {
	o := s.m.h.sync()
	s.mark += disk
	o.done(err)
	return s
}

// verdict checks the store holding records at cut c and returns the failing
// rule and detail, "" for a pass.
func (s *logScript) verdict(t *testing.T, c cut, records [][]byte) (rule, detail string) {
	t.Helper()
	vs := s.m.check(c, records)
	if len(vs) > 1 {
		t.Errorf("%d violations, want at most one: %v", len(vs), vs)
	}
	v, ok := failing(vs)
	if !ok {
		return "", ""
	}
	if !strings.HasPrefix(v.String(), v.rule+": "+v.subject+": ") {
		t.Errorf("violation line %q does not start with its rule and subject", v)
	}
	return v.rule, v.detail
}

// cell is one row of a log matrix: what the reopened store holds and the
// verdict it must get.
type cell struct {
	name    string   // the matrix column
	records [][]byte // what the reopened store returned, in order
	rule    string   // the failing rule, "" for a pass
	detail  string   // the whole detail string; "" for a pass
}

// checkCell asserts that x's records at cut c get its rule and whole detail.
func (s *logScript) checkCell(t *testing.T, c cut, x cell) {
	t.Helper()
	rule, detail := s.verdict(t, c, x.records)
	if rule != x.rule {
		t.Errorf("%s: verdict %q, want %q", x.name, rule, x.rule)
	}
	if detail != x.detail {
		t.Errorf("%s: detail %q, want %q", x.name, detail, x.detail)
	}
}

// flippedByte returns b with one body bit flipped, so it is not a whole value.
func flippedByte(b []byte) []byte {
	c := append([]byte(nil), b...)
	c[kvHeaderLen+3] ^= 0x40
	return c
}

// logMatrixCells builds the rows of the log state matrix on s, whose four
// appends are records 1 to 4: what the reopened store holds and the whole
// detail it must get. crash is c.String() of the matrix cut and acked is
// appendName of append 2, the last acked append (A=2).
func logMatrixCells(s *logScript, crash, acked string) []cell {
	r := s.records
	loss := func(n int) string {
		return fmt.Sprintf("holds %d records, want at least 2: %s is acked; %s", n, acked, crash)
	}
	decode := func(err string) string {
		return fmt.Sprintf("holds bytes no append wrote (%s); %s", err, crash)
	}
	foreign := func(id valueID) string {
		return fmt.Sprintf("holds a record of another log or run (gen %d, seed %d, client %d, key %d); %s", id.gen, id.seed, id.client, id.key, crash)
	}
	never := func(version uint32) string {
		return fmt.Sprintf("holds record number %d, which the workload never appended; %s", version, crash)
	}
	return []cell{
		{"none", nil, RuleAckedSurvives, loss(0)},
		{"r1", r[:1], RuleAckedSurvives, loss(1)},
		{"r1 r2", r[:2], "", ""},
		{"r1 r2 r3", r[:3], "", ""},
		{"r1 r2 r3 r4", r[:4], RulePrefixConsistency, fmt.Sprintf("holds record 4, whose append had not started; %s", crash)},
		{"r1 r3", [][]byte{r[0], r[2]}, RulePrefixConsistency, fmt.Sprintf("holds record 3 where record 2 belongs (a hole: a record before it is missing); %s", crash)},
		{"r1 r1 r2", [][]byte{r[0], r[0], r[1]}, RulePrefixConsistency, fmt.Sprintf("holds record 1 where record 2 belongs (a duplicate or a reorder); %s", crash)},
		{"r2 r1", [][]byte{r[1], r[0]}, RulePrefixConsistency, fmt.Sprintf("holds record 2 where record 1 belongs (a hole: a record before it is missing); %s", crash)},
		{"r1 r2 r1", [][]byte{r[0], r[1], r[0]}, RulePrefixConsistency, fmt.Sprintf("holds record 1 where record 3 belongs (a duplicate or a reorder); %s", crash)},
		{"r1 r2 torn r3", [][]byte{r[0], r[1], flippedByte(r[2])}, RulePrefixConsistency, decode("checksum mismatch")},
		{"r1 truncated", [][]byte{r[0][:len(r[0])-1]}, RulePrefixConsistency, decode("63 bytes, its header says 64")},
		{"r1 r2 foreign", [][]byte{r[0], r[1], []byte("hello, world")}, RulePrefixConsistency, decode("12 bytes, shorter than any value")},
		{"r1 r2 other run", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen, seed: 8, client: logClient, key: logKey, version: 3}, 64)}, RulePrefixConsistency, foreign(valueID{gen: kvGen, seed: 8, client: logClient, key: logKey})},
		{"r1 r2 other gen", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen + 1, seed: 7, client: logClient, key: logKey, version: 3}, 64)}, RulePrefixConsistency, foreign(valueID{gen: kvGen + 1, seed: 7, client: logClient, key: logKey})},
		{"r1 r2 other client", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen, seed: 7, client: 1, key: logKey, version: 3}, 64)}, RulePrefixConsistency, foreign(valueID{gen: kvGen, seed: 7, client: 1, key: logKey})},
		{"r1 r2 other key", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen, seed: 7, client: logClient, key: 1, version: 3}, 64)}, RulePrefixConsistency, foreign(valueID{gen: kvGen, seed: 7, client: logClient, key: 1})},
		{"r1 r2 version 99", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen, seed: 7, client: logClient, key: logKey, version: 99}, 64)}, RulePrefixConsistency, never(99)},
		{"r1 r2 version 0", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen, seed: 7, client: logClient, key: logKey, version: 0}, 64)}, RulePrefixConsistency, never(0)},
		// The bound is len(appends): record 5 of a 4-append log is never
		// appended, not a hole.
		{"r1 r2 version 5", [][]byte{r[0], r[1], encodeValue(valueID{gen: kvGen, seed: 7, client: logClient, key: logKey, version: 5}, 64)}, RulePrefixConsistency, never(5)},
		// A malformed record past S is judged by the decode, not by the
		// started test.
		{"r1 r2 r3 foreign past S", [][]byte{r[0], r[1], r[2], []byte("hello, world")}, RulePrefixConsistency, decode("12 bytes, shorter than any value")},
		// The zero-filled tail of a crash mid-append is a decode failure.
		{"r1 r2 r3 zero tail", [][]byte{r[0], r[1], r[2], make([]byte, 4096)}, RulePrefixConsistency, decode("no value header")},
	}
}

// TestLogStateMatrix is the log state matrix on a history without Sync and one
// with it. The first four appends and a crash after candidate 5 (without Sync)
// or 6 (with it) leave A=2 and S=3: records 1 and 2 are acked and record 3
// started. Each cell is what the reopened store holds and its whole detail.
func TestLogStateMatrix(t *testing.T) {
	histories := []struct {
		name  string     // the history
		s     *logScript // its script
		k     int64      // the crash candidate
		crash string     // c.String() of the cut
		acked string     // appendName of append 2
	}{
		// H1: appends 0-2, 2-4, 4-6, 6-8; crash at k=5.
		{"H1", newLogScript(false).app(2, nil).app(2, nil).app(2, nil).app(2, nil), 5, "crash after candidate 5", "append 2 (began after candidate 2, acked at 4)"},
		// H1s: appends 0-2, 2-4, Sync 4-5, appends 5-7, 7-9; crash at k=6.
		{"H1s", newLogScript(true).app(2, nil).app(2, nil).sync(1, nil).app(2, nil).app(2, nil), 6, "crash after candidate 6", "append 2 (began after candidate 2, acked at 5)"},
	}
	for _, h := range histories {
		c := cut{crashed: true, k: h.k}
		for _, x := range logMatrixCells(h.s, h.crash, h.acked) {
			t.Run(h.name+"/"+x.name, func(t *testing.T) {
				h.s.checkCell(t, c, x)
			})
		}
	}
	// H1s with k=4: the Sync has not returned, so A=0 and S=2.
	s := newLogScript(true).app(2, nil).app(2, nil).sync(1, nil).app(2, nil).app(2, nil)
	for _, x := range []cell{
		{"none", nil, "", ""},
		{"r1", s.records[:1], "", ""},
		{"r1 r2", s.records[:2], "", ""},
		{"r1 r2 r3", s.records[:3], RulePrefixConsistency, "holds record 3, whose append had not started; crash after candidate 4"},
	} {
		t.Run("H1s k=4/"+x.name, func(t *testing.T) {
			s.checkCell(t, cut{crashed: true, k: 4}, x)
		})
	}
}

// TestLogMarkBoundaries pins the mark arithmetic at its boundary on H1.
func TestLogMarkBoundaries(t *testing.T) {
	// appends 0-2, 2-4, 4-6, 6-8.
	s := newLogScript(false).app(2, nil).app(2, nil).app(2, nil).app(2, nil)
	for _, x := range []struct {
		name    string   // the row
		k       int64    // the crash candidate
		records [][]byte // what the reopened store returned
		rule    string   // the failing rule, "" for a pass
		detail  string   // the whole detail, "" for a pass
	}{
		// k=4: A=2, S=2.
		{"k=4 r1", 4, s.records[:1], RuleAckedSurvives, "holds 1 records, want at least 2: append 2 (began after candidate 2, acked at 4) is acked; crash after candidate 4"},
		{"k=4 r1 r2", 4, s.records[:2], "", ""},
		{"k=4 r1 r2 r3", 4, s.records[:3], RulePrefixConsistency, "holds record 3, whose append had not started; crash after candidate 4"},
		// k=3: A=1, S=2.
		{"k=3 none", 3, nil, RuleAckedSurvives, "holds 0 records, want at least 1: append 1 (began after candidate 0, acked at 2) is acked; crash after candidate 3"},
		{"k=3 r1", 3, s.records[:1], "", ""},
		{"k=3 r1 r2", 3, s.records[:2], "", ""},
		{"k=3 r1 r2 r3", 3, s.records[:3], RulePrefixConsistency, "holds record 3, whose append had not started; crash after candidate 3"},
	} {
		t.Run(x.name, func(t *testing.T) {
			s.checkCell(t, cut{crashed: true, k: x.k}, cell{x.name, x.records, x.rule, x.detail})
		})
	}
}

// TestLogAckedAtCrashWithoutDisk: an append that made no disk operation and
// returned at k began and is acked: its record may be there, and must be.
func TestLogAckedAtCrashWithoutDisk(t *testing.T) {
	s := newLogScript(false).app(2, nil).app(0, nil) // appends 0-2, 2-2
	crash := cut{crashed: true, k: 2}
	if rule, detail := s.verdict(t, crash, s.records); rule != "" {
		t.Errorf("r1 r2: got %q %q, want a pass", rule, detail)
	}
	if rule, _ := s.verdict(t, crash, s.records[:1]); rule != RuleAckedSurvives {
		t.Errorf("r1: verdict %q, want %q", rule, RuleAckedSurvives)
	}
}

// TestLogNoCrashExact: with no crash the store must hold every record whose
// append returned nil, so exactly r1 to r4 passes.
func TestLogNoCrashExact(t *testing.T) {
	s := newLogScript(false).app(2, nil).app(2, nil).app(2, nil).app(2, nil)
	for _, x := range []cell{
		{"r1 r2 r3 r4", s.records[:4], "", ""},
		{"r1 r2 r3", s.records[:3], RuleAckedSurvives, "holds 3 records, want at least 4: append 4 (began after candidate 6, acked at 8) is acked; no crash"},
	} {
		t.Run(x.name, func(t *testing.T) {
			s.checkCell(t, cut{}, x)
		})
	}
}

// TestLogErroredAppendUnknown: an append that returned an error is never
// acked and its outcome is unknown, so the state before it and the state with
// it both pass. A further append is a workload bug and panics.
func TestLogErroredAppendUnknown(t *testing.T) {
	// appends 1 and 2 return nil, append 3 returns an error.
	s := newLogScript(false).app(2, nil).app(2, nil).app(2, errStore)
	for _, x := range []cell{
		{"r1 r2", s.records[:2], "", ""},
		{"r1 r2 r3", s.records[:3], "", ""},
		{"r1", s.records[:1], RuleAckedSurvives, "holds 1 records, want at least 2: append 2 (began after candidate 2, acked at 4) is acked; no crash"},
	} {
		t.Run(x.name, func(t *testing.T) {
			s.checkCell(t, cut{}, x)
		})
	}
	defer func() {
		if r := recover(); r != "crashtest: append after an append that did not return nil" {
			t.Errorf("append after an errored append: recover() = %v, want the panic", r)
		}
	}()
	s.m.append(64)
}

// TestLogAppendAfterUnfinished: an append after one that failed or has not
// returned is a workload bug and panics, whether the unfinished append is the
// first or a later one.
func TestLogAppendAfterUnfinished(t *testing.T) {
	const want = "crashtest: append after an append that did not return nil"
	pending := newLogScript(false)
	pending.m.append(64) // record 1, left pending: the store call has not returned
	for _, x := range []struct {
		name string     // the unfinished first append
		s    *logScript // its script
	}{
		{"after pending", pending},
		{"after failed first", newLogScript(false).app(2, errStore)},
	} {
		t.Run(x.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != want {
					t.Errorf("append after %s: recover() = %v, want %q", x.name, r, want)
				}
			}()
			x.s.m.append(64)
		})
	}
}

// TestLogFailedSyncNoCrash: with durability at Sync and no crash, appends that
// had returned and were unacked when a Sync failed are not acked (the store
// refused their durability) until a later Sync succeeds.
func TestLogFailedSyncNoCrash(t *testing.T) {
	// appends 1 and 2 return nil, then a Sync fails.
	s := newLogScript(true).app(2, nil).app(2, nil).sync(1, errStore)
	for _, x := range []cell{
		{"none", nil, "", ""},
		{"r1", s.records[:1], "", ""},
		{"r1 r2", s.records[:2], "", ""},
	} {
		t.Run("failed Sync/"+x.name, func(t *testing.T) {
			s.checkCell(t, cut{}, x)
		})
	}
	// A later append and a successful Sync ack all three appends.
	s.app(2, nil).sync(1, nil)
	for _, x := range []cell{
		{"r1 r2 r3", s.records[:3], "", ""},
		{"r1 r2", s.records[:2], RuleAckedSurvives, "holds 2 records, want at least 3: append 3 (began after candidate 5, acked at 8) is acked; no crash"},
	} {
		t.Run("after Sync/"+x.name, func(t *testing.T) {
			s.checkCell(t, cut{}, x)
		})
	}
}

// TestLogAppendName: an append is named by record number and marks, with the
// ack only when it is acked.
func TestLogAppendName(t *testing.T) {
	o := &op{version: 3, before: 4, ack: 6}
	if got, want := appendName(o), "append 3 (began after candidate 4, acked at 6)"; got != want {
		t.Errorf("acked append name = %q, want %q", got, want)
	}
	o.ack = noAck
	if got, want := appendName(o), "append 3 (began after candidate 4)"; got != want {
		t.Errorf("unacked append name = %q, want %q", got, want)
	}
}
