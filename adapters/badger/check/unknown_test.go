package check

import (
	"fmt"
	"strings"
	"testing"
)

// unknown is one put whose outcome the client never learned (an error or a
// timeout): kv.inv then kv.info, and no ack, whether or not the server applied it.
func (t *tb) unknown(id, key string) *tb {
	t.ev(1, "kv.inv", "id", id, "op", "put", "key", key, "val", id)
	return t.ev(1, "kv.info", "id", id)
}

// An unknown put is not an acked put: it gets no ack and no durability demand,
// whether the reopen found it (u-1) or not (u-2), and the harness counters
// still agree (2 acked of 4 puts). Mutant C1, counting kv.info as acked in
// kvOKRE, makes AckedSeen 4 against the client's 2 (harness-incomplete). The
// lost acked put c0-0 is still flagged, alone, next to the unknown ones.
func TestUnknownPutIsNotAcked(t *testing.T) {
	build := func(lose bool) *tb {
		tr := started()
		tr.unknown("u-1", "k2").unknown("u-2", "k2")
		n := 3
		if lose {
			n = 2
		} else {
			tr.ev(0, "effect", "scope", "badger", "id", "c0-0")
		}
		tr.ev(0, "effect", "scope", "badger", "id", "c1-0").ev(0, "effect", "scope", "badger", "id", "u-1") // u-1 applied, u-2 not
		tr.say(1, fmt.Sprintf("CLIENT dump journal=%d", n))
		tr.ackAll("c0-0", "c1-0").decided().finalReads()
		tr.say(1, "CLIENT DONE puts 4 acked 2 gets 2")
		return tr.exit(1, 0).exit(0, 137)
	}
	r := Check(build(false).bytes(), Config{})
	if !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("unknown puts flagged on a clean run: %s %v", r.Summary(), r.Violations)
	}
	want := Stats{Puts: 4, Acked: 2, AckedSeen: 2, Gets: 2, Done: true, Effects: 3, Dumped: true}
	if r.Stats != want {
		t.Fatalf("stats %+v, want %+v (an unknown put counted as acked?)", r.Stats, want)
	}
	r = Check(build(true).bytes(), Config{})
	if count(r, "ack-without-effect") != 1 || len(r.Violations) != 1 || !strings.Contains(r.Violations[0].Text(), "c0-0") {
		t.Fatalf("want exactly the lost acked put c0-0 flagged next to the unknown puts, got %v", r.Violations)
	}
	if r.Stats.AckedSeen != 2 {
		t.Fatalf("AckedSeen %d, want 2", r.Stats.AckedSeen)
	}
}
