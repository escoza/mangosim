package shard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// HashRow is one seed's row of a per-target hash file, the four-column
// `-hashes` format of host/SPEC-trace.md: 'seed trace_sha256 verdict classes'.
// Verdicts and the judge hosts' -hashes write it through HashRows only.
type HashRow struct {
	Seed    uint64   // the seed
	SHA     string   // trace sha256 of the seed's run; "" when the run failed (no trace), the sha when it ran and was judged errored
	Verdict string   // ok, violating, inconclusive or errored (RowVerdict maps a host's names)
	Classes []string // the seed's violation classes, any order; nil = none
}

// RowVerdict is a judge host's verdict name in the hash file's vocabulary:
// clean is ok; known and known-warn (every violation explained by a knownbug
// row) are violating, because a row explains a violation, it does not excuse
// it; violating, inconclusive and errored stay as they are.
func RowVerdict(v string) string {
	switch v {
	case "clean":
		return "ok"
	case "known", "known-warn":
		return "violating"
	}
	return v
}

// HashRows renders rows sorted by seed, one 'seed sha verdict classes' line
// each; the classes are sorted, distinct and comma-joined, "-" when none.
func HashRows(rows []HashRow) string {
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b HashRow) int { return cmp.Compare(a.Seed, b.Seed) })
	var b strings.Builder
	for _, r := range rows {
		cls := slices.Compact(slices.Sorted(slices.Values(r.Classes)))
		joined := strings.Join(cls, ",")
		if joined == "" {
			joined = "-"
		}
		fmt.Fprintf(&b, "%d %s %s %s\n", r.Seed, r.SHA, r.Verdict, joined)
	}
	return b.String()
}
