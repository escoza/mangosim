package checker

// Tests on real recorded traces (testdata/corpus/traces, see the corpus README): the sweep traces of
// the 2026-11-04 etcdraft-full sweep that triage found to be checker false positives or fault-model
// artifacts. Check runs on the trace itself, so the verdict is the checker's real one on that run.

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// realTrace returns the decompressed trace testdata/corpus/traces/<name>.trace.gz.
func realTrace(t *testing.T, name string) []byte {
	t.Helper()
	return gunzipFile(t, filepath.Join("..", "testdata", "corpus", "traces", name+".trace.gz"))
}

// gunzipFile is the content of a gzipped trace fixture.
func gunzipFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Seeds 26973 and 83807: n0 had a lost fsync (-lostfsync, beyond the storage contract), then a power
// loss that dropped its files, and n0.1 booted empty. The violations whose evidence names n0.1 (its
// applies, chain heads, dump, or an ack it returned after the boot) are tagged; the rest stay untagged,
// among them 83807's "term 3 won by n1.0 and n2.1" (n0.1's vote is not in the trace) and 26973's
// linearizability violation (it names no node). So neither seed is amnesia-only: its summary says
// untagged>0. Seed 36690 had only an honest EIO on a directory fsync, which the store must handle (its
// bug, fixed by PR #342): no amnesia, every violation untagged. The counts include "leader completeness"
// (rule L, SPEC.md invariant 8): 26 indices on 26973 (66-91, applied by n0.0 at term 3, stored at term 4
// by n1.1: none tagged, n0.0 applied before its boot and n1.1 is honest), 2 on 36690 (59, 60) and 59 on
// 83807 (55 tagged, by n0.1 at term 4 after its boot); the first classes are unchanged.
func TestRealTraceAmnesiaTagged(t *testing.T) {
	for _, tc := range []struct {
		name            string
		viol            int    // violations the sweep recorded
		first           string // the first violation's class
		amnesia         string // Report.Amnesia[0]; "" = none
		tagged          int    // violations with the tag
		taggedEx, plain string // a violation that must be there tagged ("" = skip), one untagged
	}{
		{"etcdraft-s26973", 234, "state machine safety", "n0.1 booted empty at 13.013s after n0.0 applied index 91 (persisted state lost; " +
			"injected fault n0 disk: fsync ino=3 LOST at 0s, then disk crash: sectors kept 0/0, journal ops kept 0/3, files 0 at 12.446s)", 103,
			"acked write lost: k1=2.19 at index 66, final log of n0 has (t4,811c9dc5) [node-amnesia: n0.1 at 13.013s]",
			"linearizability: history of 161 ops is not linearizable"},
		{"etcdraft-s36690", 22, "state machine safety", "", 0, "",
			"state machine safety: index 59 applied as (t4,7c6b37d3) by n0.1 and (t5,2f7d6b87) by n1.2"},
		{"etcdraft-s83807", 334, "election safety", "n0.1 booted empty at 9.731s after n0.0 applied index 83 (persisted state lost; " +
			"injected fault n0 disk: fsync ino=3 LOST at 0s, then disk crash: sectors kept 0/0, journal ops kept 0/3, files 0 at 9.549s)", 195,
			"state machine safety: index 24 applied as (t2,f26f5776) by n1.0 and (t3,0385e1e0) by n0.1 [node-amnesia: n0.1 at 9.731s]",
			"election safety: term 3 won by n1.0 and n2.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(realTrace(t, tc.name), 3)
			if len(r.Violations) != tc.viol || r.Classes()[0] != tc.first {
				t.Fatalf("%d violations, first class %q; want %d, %q", len(r.Violations), r.Classes()[0], tc.viol, tc.first)
			}
			if (tc.amnesia == "" && len(r.Amnesia) != 0) || (tc.amnesia != "" && (len(r.Amnesia) != 1 || r.Amnesia[0] != tc.amnesia)) {
				t.Fatalf("Amnesia = %q, want [%q]", r.Amnesia, tc.amnesia)
			}
			n, seen := 0, map[string]bool{}
			for _, v := range r.Violations {
				seen[v.Text()] = true
				if tagged(v.Text()) {
					n++
				}
			}
			if n != tc.tagged {
				t.Fatalf("%d tagged, want %d", n, tc.tagged)
			}
			if tc.taggedEx != "" && !seen[tc.taggedEx] {
				t.Fatalf("no tagged %q", tc.taggedEx)
			}
			if !seen[tc.plain] {
				t.Fatalf("no untagged %q", tc.plain)
			}
			want := fmt.Sprintf(" amnesia_tagged=%d untagged=%d ", tc.tagged, tc.viol-tc.tagged)
			got := r.Summary()
			if strings.Contains(got, " amnesia_tagged=") != (tc.amnesia != "") || (tc.amnesia != "" && !strings.Contains(got, want)) {
				t.Fatalf("summary %.200s..., want %q", got, want)
			}
		})
	}
}

// Seed 150007 of the 2026-11-12 raft-x2 -store=bolt sweep (sw-raftx2-bolt-1112): the
// host injects "disk: EIO write" on n2.0 at t=0, bbolt panics at boot ("failed to save
// current term: write /data/raft/raft.db: I/O error") and n2.0 exits 2 at 2ms, before
// the first client op (2.004s). That exit is a fail-stop after an injected disk fault,
// not a usage error: the run stays judged — the remaining cluster served the workload
// (ops=580, lin=Ok). On the vacuous rule that counts any pre-first-op exit 2, this
// trace was an errored run (45 of 3600 seeds of that sweep); it must not be one.
func TestRealTraceBoltBootFailStopIsJudged(t *testing.T) {
	tr := realTrace(t, "raftx2-bolt-s150007")
	for _, want := range []string{
		"0.000000000 n2.0  disk: EIO write ino=4 off=65536 len=65536 landed=0\n",
		"0.002000000 n2.0  exit 2\n",
	} {
		if !bytes.Contains(tr, []byte(want)) {
			t.Fatalf("trace has no %q (the fixture is not the recorded run)", want)
		}
	}
	r := Check(tr, 3)
	if len(r.Vacuous) != 0 {
		t.Fatalf("vacuous %q, want none: the boot fail-stop is not a usage error", r.Vacuous)
	}
	if len(r.Inconclusive()) != 0 {
		t.Fatalf("inconclusive %q, want none: the run is judged", r.Inconclusive())
	}
	if r.Ops != 580 || !r.OK() {
		t.Fatalf("ops=%d ok=%v, want 580 and a clean verdict; %s", r.Ops, r.OK(), r.Summary())
	}
}

// The same real trace with the injected fault removed (83807 without its "fsync ino=3 LOST" line) is a
// true violation with no amnesia: the same 334 violations, none tagged.
func TestRealTraceWithoutFaultIsUntagged(t *testing.T) {
	tr := realTrace(t, "etcdraft-s83807")
	const lost = "0.000000000 n0.0  disk: fsync ino=3 LOST\n"
	if !bytes.Contains(tr, []byte(lost)) {
		t.Fatalf("trace has no %q", lost)
	}
	r := Check(bytes.Replace(tr, []byte(lost), nil, 1), 3)
	if len(r.Violations) != 334 || len(r.Amnesia) != 0 {
		t.Fatalf("%d violations, amnesia %q; want 334 and none", len(r.Violations), r.Amnesia)
	}
	for _, v := range r.Violations {
		if strings.Contains(v.Text(), amnesiaTag) {
			t.Fatalf("tagged without the fault: %q", v.Text())
		}
	}
}

// Seed 80479: after the heal every put of the window went to n2, outside the core and paused until
// 25 s; each timed out. The client never asked the core, so the run is inconclusive, not "client stuck".
// The same trace with one of those puts sent to the core (n1) instead, and timing out the same way, is
// a client that asked the core and got no ack: still "client stuck".
func TestRealTraceLivenessPutsOutsideCore(t *testing.T) {
	tr := realTrace(t, "etcdraft-s80479")
	r := Check(tr, 3)
	if len(r.Violations) != 0 || r.Liveness == nil || r.Liveness.Kind != "" {
		t.Fatalf("violations %q, liveness %+v", Texts(r.Violations), r.Liveness)
	}
	want := "liveness: client sent its puts in [14s, 20s] only to servers outside the core (n2): none reached the core, no progress to expect"
	if got := r.Inconclusive(); len(got) != 1 || got[0] != want {
		t.Fatalf("Inconclusive = %q, want [%q]", got, want)
	}
	const put = "16.907782343 n3.0  | H inv 191 24 put k1 0.23 n2\n"
	if !bytes.Contains(tr, []byte(put)) {
		t.Fatalf("trace has no %q", put)
	}
	r = Check(bytes.Replace(tr, []byte(put), []byte(strings.Replace(put, " n2\n", " n1\n", 1)), 1), 3)
	if len(r.Violations) != 1 || r.Liveness.Kind != "client stuck" || len(r.Inconclusive()) != 0 {
		t.Fatalf("put to the core that timed out: violations %q, liveness %+v", Texts(r.Violations), r.Liveness)
	}
	if !strings.HasPrefix(r.Violations[0].Text(), "liveness: client stuck within 6s of 14s: core n0,n1 applied up to index 109 (was 107)") {
		t.Fatalf("violation %q", r.Violations[0].Text())
	}
}

// Traces recorded before the clear line keep their verdicts: none of the
// four corpus traces has one, so the window stays [At, At+Bound] and Check
// returns what it returned before the line existed. Seeds 26973, 36690 and
// 83807 all have a phase and progressed inside it (Kind "", no reason, no
// liveness violation, the recorded TimeToProgress); 80479's recorded
// inconclusive verdict is byte-identical to TestRealTraceLivenessPutsOutside
// Core's.
func TestLivenessClearOldTrace(t *testing.T) {
	progress := map[string]time.Duration{ // the runs' recorded TimeToProgress from At
		"etcdraft-s26973": 4003035636 * time.Nanosecond,
		"etcdraft-s36690": 1518526047 * time.Nanosecond,
		"etcdraft-s83807": 2870101280 * time.Nanosecond,
	}
	for _, name := range []string{"etcdraft-s26973", "etcdraft-s36690", "etcdraft-s83807", "etcdraft-s80479"} {
		t.Run(name, func(t *testing.T) {
			tr := realTrace(t, name)
			if bytes.Contains(tr, []byte("LIVENESS clear")) {
				t.Fatal("the recorded trace has a clear line")
			}
			r := Check(tr, 3)
			if r.Liveness == nil {
				t.Fatal("no liveness phase parsed")
			}
			if r.Liveness.Clear != 0 {
				t.Fatalf("Clear = %v without a clear line", r.Liveness.Clear)
			}
			if v := liveViolations(r); len(v) != 0 {
				t.Fatalf("a liveness violation on an old trace: %q", v)
			}
			if name == "etcdraft-s80479" {
				if r.Liveness.Kind != "" {
					t.Fatalf("Kind %q, want the recorded inconclusive", r.Liveness.Kind)
				}
				want := "liveness: client sent its puts in [14s, 20s] only to servers outside the core (n2): none reached the core, no progress to expect"
				if got := r.Inconclusive(); len(got) != 1 || got[0] != want {
					t.Fatalf("Inconclusive = %q, want [%q]", got, want)
				}
				return
			}
			if r.Liveness.Kind != "" || len(r.Liveness.Inconclusive) != 0 {
				t.Fatalf("the recorded result changed: %+v", r.Liveness)
			}
			if got := r.Liveness.TimeToProgress; got != progress[name] {
				t.Fatalf("TimeToProgress = %v, want %v: the window must stay [At, At+Bound]", got, progress[name])
			}
		})
	}
}

// Seed 7798 (etcdraft, -liveness -fs ext4, recorded on this change's host):
// the isolate cut [0] heals at 14 s, but its last held core retransmits (the
// conn=14 chain) land only at 16.853935160 s, the heal's To 16.650452789 s
// plus the 203.482371 ms latency. The core (n0,n2) can talk from there, so
// the window is [16.85393516s, 22.85393516s] and the client, done at
// 21.460168858 s, is excused. Deleting the line returns the pre-clear
// verdict, which measured the core from the heal: "leader without commit"
// at index 157 (the pre-14s baseline), the false positive this change fixes.
func TestRealTraceLivenessClear7798(t *testing.T) {
	tr := realTrace(t, "etcdraft-s7798-ext4")
	const clear = "14.000000000 sim   LIVENESS clear at 16.85393516s (core links clear)\n"
	if !bytes.Contains(tr, []byte(clear)) {
		t.Fatalf("trace has no %q", clear)
	}
	r := Check(tr, 3)
	if len(r.Violations) != 0 || r.Liveness == nil || r.Liveness.Clear != 16853935160*time.Nanosecond {
		t.Fatalf("violations %q, liveness %+v", Texts(r.Violations), r.Liveness)
	}
	want := "liveness: client finished (CLIENT DONE at 21.460168858s) before the bound 22.85393516s: no progress to expect"
	if got := r.Inconclusive(); len(got) != 1 || got[0] != want {
		t.Fatalf("Inconclusive = %q, want [%q]", got, want)
	}
	// Without the line the window is [14s, 20s] again and the verdict is
	// the recorded false positive, verbatim.
	r = Check(bytes.Replace(tr, []byte(clear), nil, 1), 3)
	wantV := "liveness: leader without commit within 6s of 14s: core n0,n2 had leader n0.0 (term 9) but applied nothing past index 157"
	if len(r.Violations) != 1 || r.Violations[0].Text() != wantV {
		t.Fatalf("without the clear line: violations %q, want [%q]", Texts(r.Violations), wantV)
	}
}

// Seed 200621 (etcdraft-full, the -partdrop liveness arm, recorded on this
// change's host): partition [2] heals at 14 s, but both core directions still
// carry a -partdrop resend chain behind the cut — n2->n1 on conn 2 due
// 19.44 s, and n1->n2 on conn 20 (a separate connection with its own chain,
// trace line 2072: "resend 60B n1->n2 still cut, next due 19.8s") due 19.8 s
// — so the core (n1,n2) is clear only from 19.8 s and the trace ends at
// 21.346144412 s, before the shifted bound 25.8 s: inconclusive. Deleting the
// line returns the pre-clear "leader without commit" at index 46, measured
// from the heal the core could not use.
func TestRealTraceLivenessClear200621(t *testing.T) {
	tr := realTrace(t, "etcdraftfull-s200621")
	const clear = "14.000000000 sim   LIVENESS clear at 19.8s (core links clear)\n"
	if !bytes.Contains(tr, []byte(clear)) {
		t.Fatalf("trace has no %q", clear)
	}
	r := Check(tr, 3)
	if len(r.Violations) != 0 || r.Liveness == nil || r.Liveness.Clear != 19800000000*time.Nanosecond {
		t.Fatalf("violations %q, liveness %+v", Texts(r.Violations), r.Liveness)
	}
	want := "liveness: trace ends at 21.346144412s, before the bound 25.8s: the run cannot show whether the core progressed"
	if got := r.Inconclusive(); len(got) != 1 || got[0] != want {
		t.Fatalf("Inconclusive = %q, want [%q]", got, want)
	}
	// Without the line the window is [14s, 20s] again and the verdict is
	// the recorded false positive, verbatim.
	r = Check(bytes.Replace(tr, []byte(clear), nil, 1), 3)
	wantV := "liveness: leader without commit within 6s of 14s: core n1,n2 had leader n2.0 (term 2) but applied nothing past index 46"
	if len(r.Violations) != 1 || r.Violations[0].Text() != wantV {
		t.Fatalf("without the clear line: violations %q, want [%q]", Texts(r.Violations), wantV)
	}
}

// "acked write lost everywhere" (checkAckedEverywhere) is silent on every pinned trace: the
// corpus traces of testdata/corpus/traces and the vacuous fixtures (no dump at all: the rule
// does not judge them). A hit here is a false alarm of the rule on a recorded run, or a golden
// that moved; neither may land unnoticed (the offline spike before the rule was written found none).
func TestRealTraceNoAckedEverywhere(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "testdata", "corpus", "traces", "*.trace.gz"))
	if err != nil || len(files) < 8 {
		t.Fatalf("pinned traces: %d (%v)", len(files), err)
	}
	traces := map[string][]byte{}
	for _, f := range files {
		traces[filepath.Base(f)] = gunzipFile(t, f)
	}
	for _, f := range []string{"raft.txt", "etcdraft.txt"} {
		b, err := os.ReadFile(filepath.Join("testdata", "vacuous", f))
		if err != nil {
			t.Fatal(err)
		}
		traces["vacuous/"+f] = b
	}
	for name, tr := range traces {
		r := Check(tr, 3)
		for _, v := range r.Violations {
			if Class(v.Text()) == "acked write lost everywhere" {
				t.Errorf("%s: %q", name, v.Text())
			}
		}
		for _, u := range r.Unreadable {
			if strings.Contains(u, "no final log holds it") {
				t.Errorf("%s: %q", name, u)
			}
		}
	}
}
