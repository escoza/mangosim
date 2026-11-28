package sim

import (
	"regexp"
	"testing"
)

// milestoneCode is an internal plan or review code (D1, Q5, X3, S1, E2): a
// text a user reads must not show one.
var milestoneCode = regexp.MustCompile(`\b[DQXSE][0-9]+\b`)

// No option's -h text (Doc) holds an internal milestone code.
func TestTableDocsNoMilestoneCodes(t *testing.T) {
	for _, r := range Table {
		if m := milestoneCode.FindString(r.Doc); m != "" {
			t.Errorf("-%s: -h text holds the milestone code %q: %s", r.Flag, m, r.Doc)
		}
	}
}
