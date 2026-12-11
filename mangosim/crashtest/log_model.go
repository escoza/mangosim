package crashtest

import (
	"fmt"
	"strconv"
)

// The log model: the appends the workload made, in call order, and the check
// of what the reopened store holds against them.
//
// The log has one appender and one sequence, so its calls form one sequence:
// record n is the n-th append, and the store must hold a prefix of the
// records whose appends started. The header of each record says which record
// it is, so the check can name a hole, a duplicate or a foreign record.

// opAppend is a log Append of one record. Its value is set apart from
// model.go's iota block, so this file adds a kind without editing that one.
const opAppend opKind = 16

const (
	logClient uint32 = 0 // the client in every record's header: the log has one appender
	logKey    uint32 = 0 // the key index in every record's header: the log is one sequence
)

// logModel is the append-log reference model of one workload.
type logModel struct {
	h       *history // every call, with the marks; h.mu guards appends too
	seed    uint64   // the workload seed, in every record's header
	appends []*op    // in call order: appends[i] wrote record i+1 (its op.version)
}

// newLogModel returns an empty model of a workload with seed whose store
// calls read marks from mark; atSync: durability is at Sync.
func newLogModel(seed uint64, mark func() int64, atSync bool) *logModel {
	return &logModel{h: newHistory(mark, atSync), seed: seed}
}

// append records an Append of one record that is about to be made, and
// returns it with the record to append (size bytes, at least kvMinValue).
// The workload ends at the first store error, so an append after one that
// failed or has not returned is a workload bug.
func (m *logModel) append(size int) (*op, []byte) {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	if n := len(m.appends); n > 0 && m.appends[n-1].state != opOK {
		panic("crashtest: append after an append that did not return nil")
	}
	o := m.h.beginLocked(opAppend)
	o.version = uint32(len(m.appends) + 1)
	m.appends = append(m.appends, o)
	return o, encodeValue(valueID{gen: kvGen, seed: m.seed, client: logClient, key: logKey, version: o.version}, size)
}

// check judges records (what the reopened store returned, in order) at cut
// c, and returns the first violation alone. A record holding bytes no append
// wrote is judged before any loss, since a log holding them has no
// meaningful loss verdict. The log shape has no remove operation, so check
// never returns RuleNoResurrection.
func (m *logModel) check(c cut, records [][]byte) []violation {
	m.h.mu.Lock()
	defer m.h.mu.Unlock()
	var acked, started int // record numbers of the last acked and last started append; 0: none
	for i, o := range m.appends {
		if c.acked(o) {
			acked = i + 1
		}
		if c.started(o) {
			started = i + 1
		}
	}
	bad := func(pos int, format string, args ...any) []violation {
		return []violation{{
			rule:    RulePrefixConsistency,
			subject: fmt.Sprintf("log record %06d", pos),
			detail:  fmt.Sprintf(format, args...) + "; " + c.String(),
		}}
	}
	for i, b := range records {
		pos := i + 1
		id, err := decodeValue(b)
		if err != nil {
			return bad(pos, "holds bytes no append wrote (%v)", err)
		}
		if id.gen != kvGen || id.seed != m.seed || id.client != logClient || id.key != logKey {
			return bad(pos, "holds a record of another log or run (gen %d, seed %d, client %d, key %d)", id.gen, id.seed, id.client, id.key)
		}
		if id.version == 0 || uint64(id.version) > uint64(len(m.appends)) {
			return bad(pos, "holds record number %d, which the workload never appended", id.version)
		}
		if uint64(id.version) > uint64(pos) {
			return bad(pos, "holds record %d where record %d belongs (a hole: a record before it is missing)", id.version, pos)
		}
		if uint64(id.version) < uint64(pos) {
			return bad(pos, "holds record %d where record %d belongs (a duplicate or a reorder)", id.version, pos)
		}
		if pos > started {
			return bad(pos, "holds record %d, whose append had not started", id.version)
		}
	}
	if len(records) < acked {
		return []violation{{
			rule:    RuleAckedSurvives,
			subject: "log",
			detail:  fmt.Sprintf("holds %d records, want at least %d: %s is acked", len(records), acked, appendName(m.appends[acked-1])) + "; " + c.String(),
		}}
	}
	return nil
}

// appendName names o for a message: record number and marks. (*op).String is
// not used: it prints delete for every kind that is not a put.
func appendName(o *op) string {
	s := "append " + strconv.FormatUint(uint64(o.version), 10)
	s += " (began after candidate " + strconv.FormatInt(o.before, 10)
	if o.ack != noAck {
		s += ", acked at " + strconv.FormatInt(o.ack, 10)
	}
	return s + ")"
}
