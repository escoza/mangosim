package main

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/coverage"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/trace"
)

// pairsDir is the fixture of the pair coverage's exec test (TestExecPairsProbe): a
// test that declares two pairs, reaches one (a Put while a flush runs) and
// fails on purpose.
const pairsDir = "testdata/exec/pairs"

// traceBody reads the trace file and returns its body (the header line cut
// off by host.ReadTraceFile).
func traceBody(t *testing.T, file string) []byte {
	t.Helper()
	_, body, err := host.ReadTraceFile([]byte(mustRead(t, file)), host.TraceForView)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return body
}

// markerLines counts the body's guest lines that are pair markers: Event
// lines of one of the five kinds.
func markerLines(body []byte) int {
	kinds := map[string]bool{
		mangosim.KindOpBegin: true, mangosim.KindOpEnd: true, mangosim.KindBgBegin: true,
		mangosim.KindBgEnd: true, mangosim.KindPairWant: true,
	}
	n := 0
	for _, l := range strings.Split(string(body), "\n") {
		ln := trace.Parse(l)
		if w := strings.Fields(ln.Msg); ln.Kind == trace.Guest && strings.HasPrefix(ln.Msg, mangosim.Prefix) && len(w) > 1 && kinds[w[1]] {
			n++
		}
	}
	return n
}

// TestExecPairsProbe: the guest's marker lines reach the trace of a failing
// seed as guest lines, and the coverage analysis reads the pair off that
// trace. The fixture declares Put-while-flush and Get-while-compaction and
// reaches the first only (its Get starts after the flush ended, and no
// compaction ever begins), so every seed's trace holds pr:Put@flush and no
// other pair, and lists both declared pairs. The fixture fails on purpose: a
// passing seed keeps no trace.
func TestExecPairsProbe(t *testing.T) {
	wasm := buildTestWasm(t, pairsDir)
	rc, out, rep := runExec(t, pairsDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"})
	tt := testByName(rep, "TestPairs")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail || len(tt.Seeds) != 2 {
		t.Fatalf("planted failure under mangosim exec: exit %d, %+v; want exit 1, stable-fail over 2 seeds\n%s", rc, tt, out)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsFail || s.FaultsInjected != 0 || s.Baseline != "" || s.Trace == "" {
			t.Errorf("seed %d: %+v, want class fail, no fault injected, no baseline and a trace", s.Seed, s)
			continue
		}
		body := traceBody(t, s.Trace)

		// Step 0: the op.begin lines are guest lines of the trace body.
		begins := 0
		for _, l := range strings.Split(string(body), "\n") {
			if ln := trace.Parse(l); ln.Kind == trace.Guest && strings.HasPrefix(ln.Msg, mangosim.Prefix+mangosim.KindOpBegin) {
				begins++
			}
		}
		if begins == 0 {
			ls := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
			if len(ls) > 20 {
				ls = ls[:20]
			}
			t.Errorf("seed %d: the trace body %s holds no guest line whose message starts %q; its first lines:\n%s",
				s.Seed, s.Trace, mangosim.Prefix+mangosim.KindOpBegin, strings.Join(ls, "\n"))
			continue
		}

		// The analysis of that trace: the pair reached, and the declared ones.
		var prs []string
		for _, k := range coverage.Analyze(body).Keys() {
			if strings.HasPrefix(k, "pr:") {
				prs = append(prs, k)
			}
		}
		if !slices.Equal(prs, []string{"pr:Put@flush"}) {
			t.Errorf("seed %d: pairs %q, want [pr:Put@flush] only (the Get starts after the flush ends)", s.Seed, prs)
		}
		if got, want := coverage.Wants(body), []string{"Get@compaction", "Put@flush"}; !slices.Equal(got, want) {
			t.Errorf("seed %d: Wants %q, want %q", s.Seed, got, want)
		}
		t.Logf("seed %d: trace %s: body of %d bytes, %d of its lines are pair markers", s.Seed, s.Trace, len(body), markerLines(body))
	}
}
