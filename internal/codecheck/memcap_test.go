package codecheck

// MemPages caller guard (B2, R1): every
// non-test file outside host/ whose code names MemPages (an identifier, so a
// comment or a string does not count) sets a guest memory cap, and a cap hit
// (host.Result.MemCapHit) must reach a verdict, or the run that hit it reads
// as clean. memPagesCallers is the complete table: each caller names the
// files that turn the hit into a verdict, each of which must name one of
// memCapReaders in its code, or is exempt with a reason.

import (
	"go/ast"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
)

// memPagesRow says how one caller's cap hit reaches a verdict.
type memPagesRow struct {
	readers []string // slash paths of the files that read the hit into a verdict; nil when exempt
	exempt  string   // why the caller needs no reader; "" when readers is set
}

// memPagesCallers is the complete caller table: file -> its row.
var memPagesCallers = map[string]memPagesRow{
	// RaftOptions.MemMiB (raftsim, sweep, replay, shrink, nightly, guide,
	// sim.Run): scenario.check sets Report.HostBound, shard.FromRun and the
	// runner's seal record it, sim.Run adds shard.MemCapReasons.
	"sim/table.go": {readers: []string{"raftguest/scenario/scenario.go", "shard/runner.go", "sim/sim.go"}},
	// natsim's settle and seed runs: the reasons become warnings that keep
	// the seed from clean (driver.ExitCode).
	"adapters/nats/scenario/scenario.go": {readers: []string{"adapters/nats/cmd/natsim/seed.go"}},
	// The bare mode's run, sweep and warm-up: kvTally (exit 2 for one run,
	// inconclusive seeds for a sweep).
	"cmd/mangosim/main.go":  {readers: []string{"cmd/mangosim/kv.go"}},
	"cmd/mangosim/kv.go":    {readers: []string{"cmd/mangosim/kv.go"}}, // the sweep's warm-up copies mk's cap; its result is discarded, every seed goes through add
	"cmd/mangosim/bench.go": {exempt: "speed only, prints no verdict; a capped bench measures a dying guest (follow-up)"},
	// mangosim exec sets no cap; its tests do (execTestMemPages), so their
	// rows fill a small guest. classify makes a capped seed inconclusive, or
	// a fail when the test had already failed.
	"cmd/mangosim/exec_run.go": {readers: []string{"cmd/mangosim/exec_classify.go"}},
}

// memCapReaders are the identifiers a reader file must name: the hit itself,
// its reasons, or the two #1445 carriers of it.
var memCapReaders = []string{"MemCapHit", "MemCapReasons", "FromRun", "HostBound"}

// fileIdents returns, per non-test file of tr, the set of identifier names
// its code uses.
func fileIdents(tr tree) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, dir := range tr.dirs() {
		p := tr[dir]
		for _, f := range p.Files {
			ids := map[string]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					ids[id.Name] = true
				}
				return true
			})
			out[p.FileName(f)] = ids
		}
	}
	return out
}

// checkMemPages returns one message per problem: a vacuous scan, a caller
// with no row, a stale row, a row that is neither or both of exempt and
// read, and a reader file missing or naming none of memCapReaders.
func checkMemPages(idents map[string]map[string]bool, table map[string]memPagesRow) []string {
	if len(idents) == 0 {
		return []string{"the scan saw 0 non-test .go files: the walk root is wrong and the check passes vacuously"}
	}
	var msgs []string
	var callers []string
	for f, ids := range idents {
		if ids["MemPages"] && !strings.HasPrefix(f, "host/") {
			callers = append(callers, f)
		}
	}
	sort.Strings(callers)
	for _, f := range callers {
		if _, ok := table[f]; !ok {
			msgs = append(msgs, f+": names MemPages (sets a guest memory cap) and has no memPagesCallers row; name the files that read host.Result.MemCapHit into a verdict, or exempt it with a reason")
		}
	}
	rows := make([]string, 0, len(table))
	for f := range table {
		rows = append(rows, f)
	}
	sort.Strings(rows)
	for _, f := range rows {
		r := table[f]
		switch {
		case !idents[f]["MemPages"] || strings.HasPrefix(f, "host/"):
			msgs = append(msgs, "memPagesCallers row no longer names a caller; delete it: "+f)
		case (len(r.readers) == 0) == (r.exempt == ""):
			msgs = append(msgs, f+": a row has readers or an exemption, exactly one")
		}
		for _, rd := range r.readers {
			ok := false
			for _, id := range memCapReaders {
				ok = ok || idents[rd][id]
			}
			if !ok {
				msgs = append(msgs, f+": reader "+rd+" names none of "+strings.Join(memCapReaders, ", ")+" in its code")
			}
		}
	}
	return msgs
}

// TestMemPagesCallers checks the whole module against memPagesCallers.
func TestMemPagesCallers(t *testing.T) {
	root := filepath.Join("..", "..")
	rows := memPagesCallers
	if exporttree.Exported(t) {
		rows = map[string]memPagesRow{}
		for _, f := range shippedRows(t, true, root, slices.Sorted(maps.Keys(memPagesCallers)), func(k string) string { return k }) {
			rows[f] = memPagesCallers[f]
		}
	}
	for _, m := range checkMemPages(fileIdents(loadTree(t, root)), rows) {
		t.Error(m)
	}
}

// TestMemPagesScan runs the scan and the check on testdata/memcap: an
// unlisted caller, a reader naming the hit only in a comment and a string
// (first or last of two readers), a row with both a reader and an
// exemption, a row with neither, and a stale row fail; a caller whose two
// readers name the first and the last of memCapReaders, MemPages in a
// string, and the host package pass. An empty scan fails as vacuous.
func TestMemPagesScan(t *testing.T) {
	ids := fileIdents(loadTree(t, filepath.Join("testdata", "memcap")))
	got := checkMemPages(ids, map[string]memPagesRow{
		"b/listed.go": {readers: []string{"b/reader.go", "c/read.go"}},
		"c/ok.go":     {readers: []string{"c/read.go", "c/bound.go"}},
		"e/gone.go":   {exempt: "stale"},
		"f/both.go":   {readers: []string{"c/read.go"}, exempt: "both"},
		"g/none.go":   {},
		"h/two.go":    {readers: []string{"c/read.go", "b/reader.go"}},
	})
	want := []string{
		"a/caller.go: names MemPages (sets a guest memory cap) and has no memPagesCallers row; name the files that read host.Result.MemCapHit into a verdict, or exempt it with a reason",
		"b/listed.go: reader b/reader.go names none of MemCapHit, MemCapReasons, FromRun, HostBound in its code",
		"memPagesCallers row no longer names a caller; delete it: e/gone.go",
		"f/both.go: a row has readers or an exemption, exactly one",
		"g/none.go: a row has readers or an exemption, exactly one",
		"h/two.go: reader b/reader.go names none of MemCapHit, MemCapReasons, FromRun, HostBound in its code",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("messages\n got: %q\nwant: %q", got, want)
	}
	if msgs := checkMemPages(nil, nil); len(msgs) != 1 || !strings.Contains(msgs[0], "vacuously") {
		t.Errorf("empty scan: %q", msgs)
	}
}
