package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/trace"
)

// eventLineSplitDir is the exec fixture for TestExecEventLineSplit.
const eventLineSplitDir = "testdata/exec/eventlinesplit"

// pairsRequiredLine returns the summary's "pairs required:" line, or "" when
// none was printed.
func pairsRequiredLine(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "mangosim exec: pairs required:") {
			return l
		}
	}
	return ""
}

// guestMessages parses every trace.Guest line in body and returns its message.
func guestMessages(body []byte) []string {
	var out []string
	for _, l := range strings.Split(string(body), "\n") {
		if ln := trace.Parse(l); ln.Kind == trace.Guest {
			out = append(out, ln.Msg)
		}
	}
	return out
}

// TestExecEventLineSplit verifies F1 (split end, newline-later end, one-write
// control), F1b (split begin, one-write control), F2 (newline in a later
// write), B1 (unmarked echoed "EV " does not invent an event), marker
// stripping from trace/coverage, and B2 (shared cross-fd buffer matches
// origin/main). Every row runs twice and must give the same result both times.
func TestExecEventLineSplit(t *testing.T) {
	wasm := buildTestWasm(t, eventLineSplitDir)
	rows := []struct {
		name     string // fixture test name
		wantExit int    // expected mangosim exec exit code under MANGOSIM_PAIRS_REQUIRE=1
		wantSum  string // exact pairs summary line
		wantReq  string // exact pairs required line; "" = none
	}{
		{
			name:     "TestSplitEnd",
			wantExit: 1,
			wantSum:  "mangosim exec:   pairs TestSplitEnd: 0 seen, 0 of 1 declared; never overlapped: Get@flush",
			wantReq:  "mangosim exec: pairs required: TestSplitEnd: never overlapped: Get@flush",
		},
		{
			name:     "TestOneWriteEnd",
			wantExit: 1,
			wantSum:  "mangosim exec:   pairs TestOneWriteEnd: 0 seen, 0 of 1 declared; never overlapped: Get@flush",
			wantReq:  "mangosim exec: pairs required: TestOneWriteEnd: never overlapped: Get@flush",
		},
		{
			name:     "TestSplitEndNoNewline",
			wantExit: 1,
			wantSum:  "mangosim exec:   pairs TestSplitEndNoNewline: 0 seen, 0 of 1 declared; never overlapped: Get@flush",
			wantReq:  "mangosim exec: pairs required: TestSplitEndNoNewline: never overlapped: Get@flush",
		},
		{
			name:     "TestSplitBegin",
			wantExit: 0,
			wantSum:  "mangosim exec:   pairs TestSplitBegin: 1 seen, 1 of 1 declared",
			wantReq:  "",
		},
		{
			name:     "TestOneWriteBegin",
			wantExit: 0,
			wantSum:  "mangosim exec:   pairs TestOneWriteBegin: 1 seen, 1 of 1 declared",
			wantReq:  "",
		},
		{
			name:     "TestNewlineLater",
			wantExit: 0,
			wantSum:  "mangosim exec:   pairs TestNewlineLater: 1 seen, 1 of 1 declared",
			wantReq:  "",
		},
		{
			name:     "TestEchoInvent",
			wantExit: 1,
			wantSum:  "mangosim exec:   pairs TestEchoInvent: 0 seen, 0 of 1 declared; never overlapped: Get@flush",
			wantReq:  "mangosim exec: pairs required: TestEchoInvent: never overlapped: Get@flush",
		},
		{
			name:     "TestBulkReemit",
			wantExit: 0,
			wantSum:  "mangosim exec:   pairs TestBulkReemit: 1 seen, 1 of 1 declared",
			wantReq:  "",
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			var prevRC int
			var prevSum, prevReq string
			for rep := 0; rep < 2; rep++ {
				env := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_PAIRS_REQUIRE": "1"}
				rc, out, _ := runExec(t, eventLineSplitDir, wasm, env, "-test.run=^"+r.name+"$")
				sum := pairSummaryLine(out, r.name)
				req := pairsRequiredLine(out)
				if rc != r.wantExit || sum != r.wantSum || req != r.wantReq {
					t.Fatalf("rep %d: rc=%d sum=%q req=%q; want rc=%d sum=%q req=%q\n%s",
						rep, rc, sum, req, r.wantExit, r.wantSum, r.wantReq, out)
				}
				if rep == 0 {
					prevRC, prevSum, prevReq = rc, sum, req
				} else if rc != prevRC || sum != prevSum || req != prevReq {
					t.Errorf("rep %d differed from rep 0: (%d,%q,%q) vs (%d,%q,%q)",
						rep, rc, sum, req, prevRC, prevSum, prevReq)
				}
			}
		})
	}

	t.Run("TestSplitEndStdoutTrace", func(t *testing.T) {
		for rep := 0; rep < 2; rep++ {
			env := map[string]string{"MANGOSIM_SEEDS": "1:2"}
			rc, out, repDoc := runExec(t, eventLineSplitDir, wasm, env, "-test.run=^TestSplitEndStdoutTrace$")
			tt := testByName(repDoc, "TestSplitEndStdoutTrace")
			if rc != 1 || tt == nil || len(tt.Seeds) != 2 {
				t.Fatalf("rep %d: rc=%d tt=%+v\n%s", rep, rc, tt, out)
			}
			for _, s := range tt.Seeds {
				body := traceBody(t, s.Trace)
				if bytes.Contains(body, []byte{'\x1e'}) {
					t.Errorf("rep %d seed %d: marker byte 0x1e reached trace body:\n%q", rep, s.Seed, body)
				}
				msgs := guestMessages(body)
				doneIdx := slices.Index(msgs, "[db] flush done")
				evIdx := slices.Index(msgs, "EV bg.end name=flush")
				if doneIdx < 0 || evIdx < 0 || evIdx < doneIdx {
					t.Errorf("rep %d seed %d: want [db] flush done before EV bg.end name=flush; guest lines: %q", rep, s.Seed, msgs)
				}
				if got := coverage.Analyze(body).Pairs(); len(got) != 0 {
					t.Errorf("rep %d seed %d: pairs %q, want none (Get runs after flush)", rep, s.Seed, got)
				}
			}
		}
	})

	t.Run("TestSharedBufferCrossFDTrace", func(t *testing.T) {
		for rep := 0; rep < 2; rep++ {
			env := map[string]string{"MANGOSIM_SEEDS": "1:2"}
			rc, out, repDoc := runExec(t, eventLineSplitDir, wasm, env, "-test.run=^TestSharedBufferCrossFDTrace$")
			tt := testByName(repDoc, "TestSharedBufferCrossFDTrace")
			if rc != 1 || tt == nil || len(tt.Seeds) != 2 {
				t.Fatalf("rep %d: rc=%d tt=%+v\n%s", rep, rc, tt, out)
			}
			for _, s := range tt.Seeds {
				body := traceBody(t, s.Trace)
				msgs := guestMessages(body)
				warnIdx := slices.Index(msgs, "[app] warn")
				okIdx := slices.Index(msgs, "ok")
				if warnIdx < 0 || okIdx < 0 || okIdx < warnIdx {
					t.Errorf("rep %d seed %d: want [app] warn before ok (shared buffer as on origin/main); guest lines: %q", rep, s.Seed, msgs)
				}
			}
		}
	})

	t.Run("TestBulkReemitTrace", func(t *testing.T) {
		wantEvents := []string{
			"EV bg.begin name=flush",
			"EV op.begin name=Put",
			"EV op.end name=Put",
			"EV bg.end name=flush",
			"EV op.begin name=Get",
			"EV op.end name=Get",
		}
		for rep := 0; rep < 2; rep++ {
			env := map[string]string{"MANGOSIM_SEEDS": "1:2"}
			rc, out, repDoc := runExec(t, eventLineSplitDir, wasm, env, "-test.run=^TestBulkReemitTrace$")
			tt := testByName(repDoc, "TestBulkReemitTrace")
			if rc != 1 || tt == nil || len(tt.Seeds) != 2 {
				t.Fatalf("rep %d: rc=%d tt=%+v\n%s", rep, rc, tt, out)
			}
			for _, s := range tt.Seeds {
				body := traceBody(t, s.Trace)
				if bytes.Contains(body, []byte{'\x1e'}) {
					t.Errorf("rep %d seed %d: marker byte 0x1e reached trace body:\n%q", rep, s.Seed, body)
				}
				msgs := guestMessages(body)
				prev := -1
				for _, ev := range wantEvents {
					idx := slices.Index(msgs, ev)
					if idx < 0 || idx <= prev {
						t.Errorf("rep %d seed %d: missing or out-of-order %q (idx=%d prev=%d); guest lines: %q", rep, s.Seed, ev, idx, prev, msgs)
						break
					}
					prev = idx
				}
				if got := coverage.Analyze(body).Pairs(); !slices.Equal(got, []string{"Put@flush"}) {
					t.Errorf("rep %d seed %d: pairs %q, want [Put@flush]", rep, s.Seed, got)
				}
			}
		}
	})
}
