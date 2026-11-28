package check

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/mangosim"
)

// tb builds a synthetic trace of the guest's events at increasing times.
type tb struct {
	b strings.Builder
	t time.Duration
}

func (t *tb) at() string {
	t.t += time.Millisecond
	return fmt.Sprintf("%d.%09d", int64(t.t/time.Second), int64(t.t%time.Second))
}

func (t *tb) ev(node int, kind string, kv ...any) *tb {
	fmt.Fprintf(&t.b, "%s n%d.0  | %s\n", t.at(), node, mangosim.Format(kind, kv...))
	return t
}

func (t *tb) say(node int, s string) *tb {
	fmt.Fprintf(&t.b, "%s n%d.0  | %s\n", t.at(), node, s)
	return t
}

func (t *tb) exit(node, code int) *tb {
	fmt.Fprintf(&t.b, "%s n%d.0  exit %d\n", t.at(), node, code)
	return t
}

func (t *tb) bytes() []byte { return []byte(t.b.String()) }

// put is one put the client got an answer for. Its ack is held by the guest
// until the dump has decided (see ackAll), so it is not emitted here.
func (t *tb) put(id, key string) *tb {
	t.ev(1, "kv.inv", "id", id, "op", "put", "key", key, "val", id)
	return t.ev(1, "kv.ok", "id", id)
}

// undecided is the guest's marker emitted when the client starts: an ack
// that only the dump's outcome (dumped or failed) can match.
func (t *tb) undecided() *tb {
	return t.ev(1, "ack", "scope", "harness", "id", "dump-undecided")
}

// decided closes the marker, as the guest does after the dump's outcome.
func (t *tb) decided() *tb {
	return t.ev(1, "effect", "scope", "harness", "id", "dump-undecided")
}

// ackAll releases the held acks of a dump that ran.
func (t *tb) ackAll(ids ...string) *tb {
	for _, id := range ids {
		t.ev(1, "ack", "scope", "badger", "id", id)
	}
	return t
}

// finalReads are the two gets after the dump, returning the last value of each key.
func (t *tb) finalReads() *tb {
	t.ev(1, "kv.inv", "id", "f-0", "op", "get", "key", "k0").ev(1, "kv.ok", "id", "f-0", "val", "c0-0")
	return t.ev(1, "kv.inv", "id", "f-1", "op", "get", "key", "k1").ev(1, "kv.ok", "id", "f-1", "val", "c1-0")
}

// started is the workload part common to every cell: server up, the client's
// "dump-undecided" marker at its start, and two puts the client got answers for.
func started() *tb {
	t := &tb{}
	t.say(0, "SERVER up sync true memtable 1048576").undecided()
	return t.put("c0-0", "k0").put("c1-0", "k1")
}

// dumped finishes the workload as a server that was up at the dump: the reopen
// found both entries.
func dumped(t *tb) *tb {
	t.ev(0, "effect", "scope", "badger", "id", "c0-0").ev(0, "effect", "scope", "badger", "id", "c1-0")
	t.say(1, "CLIENT dump journal=2")
	t.ackAll("c0-0", "c1-0").decided().finalReads()
	return t
}

// failed finishes the workload as a client that gave up on the dump: the final
// reads cannot be checked (they fail), and the held acks are dropped.
func failed(t *tb, retries int) *tb {
	for i := 0; i < retries; i++ {
		t.say(1, fmt.Sprintf("CLIENT dump retry %d 0 dial error", i))
	}
	t.say(1, "CLIENT dump FAILED puts 2 acked 2")
	return t.ev(1, "ack", "scope", "harness", "id", "dump-failed").decided()
}

// clean is a correct run: the server up at the dump and at the stop.
func clean() *tb {
	t := dumped(started())
	t.say(1, "CLIENT DONE puts 2 acked 2 gets 2")
	return t.exit(1, 0)
}

func TestCleanTrace(t *testing.T) {
	r := Check(clean().exit(0, 137).bytes(), Config{})
	if !r.OK() || len(r.Warnings) != 0 {
		t.Fatalf("clean trace flagged: %s %v", r.Summary(), r.Violations)
	}
	want := Stats{Puts: 2, Acked: 2, AckedSeen: 2, Gets: 2, Done: true, Effects: 2, Dumped: true}
	if r.Stats != want {
		t.Fatalf("stats %+v, want %+v", r.Stats, want)
	}
}

func hasClass(r *Report, class string) bool {
	for _, c := range r.Classes() {
		if c == class {
			return true
		}
	}
	return false
}

// count is the number of violations of one class.
func count(r *Report, class string) int {
	n := 0
	for _, v := range r.Violations {
		if v.Class() == class {
			n++
		}
	}
	return n
}

// Durability: an acked put missing from the journal after recovery.
func TestAckedPutLost(t *testing.T) {
	tr := started()
	tr.ev(0, "effect", "scope", "badger", "id", "c1-0") // c0-0 is gone
	tr.say(1, "CLIENT dump journal=1").ackAll("c0-0", "c1-0").decided()
	tr.say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0)
	r := Check(tr.bytes(), Config{})
	if !hasClass(r, "ack-without-effect") {
		t.Fatalf("lost acked put not flagged: %v", r.Violations)
	}
	if len(r.Violations) != 1 || !strings.Contains(r.Violations[0].Text(), "c0-0") {
		t.Fatalf("want exactly c0-0 flagged, got %v", r.Violations)
	}
}

// The state matrix. The server is up, down or restarting at the dump (19 s) and
// at the run stop (20 s); the client prints the dump result, a failure, or
// nothing; DONE is printed or not. Each cell is a trace the guest can produce.
// The rule: durability must have been observed (a dump ran) to count a lost
// put; if it was not, the run is bad once, as harness-incomplete, never once
// per acked put.
func TestStateMatrix(t *testing.T) {
	for _, tc := range []struct {
		name string
		tr   *tb
		// want violation count per class; any class not listed must be absent.
		want map[string]int
		// dumpFailed is Stats.DumpFailed.
		dumpFailed bool
	}{
		{name: "up at dump, up at stop", tr: clean().exit(0, 137), want: map[string]int{}},
		{name: "up at dump, restarting at stop (dump already done)",
			tr: clean().exit(0, 137).say(0, "SERVER up sync true memtable 1048576"), want: map[string]int{}},
		{name: "restarting at dump, back within the window",
			tr: func() *tb {
				t := started()
				t.say(1, "CLIENT dump retry 0 0 dial error").say(1, "CLIENT dump retry 1 0 timeout")
				dumped(t).say(1, "CLIENT DONE puts 2 acked 2 gets 2")
				return t.exit(1, 0)
			}(),
			want: map[string]int{}},
		{name: "down at dump (killed again, no restart exit): failed, DONE printed",
			tr:         failed(started(), 3).say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0),
			want:       map[string]int{"ack-without-effect": 1, "harness-incomplete": 1},
			dumpFailed: true},
		{name: "down at dump: failed, run stopped before DONE",
			tr:         failed(started(), 3),
			want:       map[string]int{"ack-without-effect": 1, "harness-incomplete": 1},
			dumpFailed: true},
		{name: "does not reopen: server exits 1 on each restart, dump fails",
			tr:         failed(started().exit(0, 1).exit(0, 1), 3).say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0),
			want:       map[string]int{"ack-without-effect": 1, "harness-incomplete": 1, "restart failure": 2},
			dumpFailed: true},
		{name: "undecided: the client never reached a result",
			tr:   started(),
			want: map[string]int{"ack-without-effect": 1, "harness-incomplete": 1, "vacuous run": 1}},
		{name: "undecided, but the client printed DONE (cannot happen: no dump line)",
			tr:   started().say(1, "CLIENT DONE puts 2 acked 2 gets 0").exit(1, 0),
			want: map[string]int{"ack-without-effect": 1, "harness-incomplete": 1}},
		{name: "dump ran, no DONE (run stopped during the final reads)",
			tr: func() *tb {
				t := started()
				t.ev(0, "effect", "scope", "badger", "id", "c0-0").ev(0, "effect", "scope", "badger", "id", "c1-0")
				return t.say(1, "CLIENT dump journal=2").ackAll("c0-0", "c1-0").decided()
			}(),
			want: map[string]int{"vacuous run": 1}},
		{name: "dump ran, but the acks were never released",
			tr: func() *tb {
				t := started()
				t.ev(0, "effect", "scope", "badger", "id", "c0-0").ev(0, "effect", "scope", "badger", "id", "c1-0")
				t.say(1, "CLIENT dump journal=2").decided().finalReads()
				return t.say(1, "CLIENT DONE puts 2 acked 2 gets 2").exit(1, 0)
			}(),
			want: map[string]int{"harness-incomplete": 1}},
		{name: "no put acked, dump ran",
			tr: func() *tb {
				t := &tb{}
				t.say(0, "SERVER up sync true memtable 1048576").undecided()
				t.say(1, "CLIENT dump journal=0").decided()
				t.ev(1, "ack", "scope", "harness", "id", "no-acked-put")
				return t.say(1, "CLIENT DONE puts 3 acked 0 gets 0").exit(1, 0)
			}(),
			want: map[string]int{"ack-without-effect": 1, "vacuous run": 1}},
		{name: "no put acked, dump failed",
			tr: func() *tb {
				t := &tb{}
				t.say(0, "SERVER up sync true memtable 1048576").undecided()
				t.say(1, "CLIENT dump FAILED puts 3 acked 0")
				t.ev(1, "ack", "scope", "harness", "id", "dump-failed").decided()
				t.ev(1, "ack", "scope", "harness", "id", "no-acked-put")
				return t.say(1, "CLIENT DONE puts 3 acked 0 gets 0").exit(1, 0)
			}(),
			want:       map[string]int{"ack-without-effect": 2, "vacuous run": 1, "harness-incomplete": 1},
			dumpFailed: true},
		{name: "empty trace", tr: &tb{}, want: map[string]int{"vacuous run": 1}},
		// Run stops at time t (-stop before the client's end). The marker is
		// open from the client's start, so every cut before the dump's outcome
		// is one kit ack-without-effect (dump-undecided), and the acks already
		// in the trace (kv.ok) make it harness-incomplete too.
		{name: "stop before the first ack",
			tr: (&tb{}).say(0, "SERVER up sync true memtable 1048576").undecided().
				ev(1, "kv.inv", "id", "c0-0", "op", "put", "key", "k0", "val", "c0-0"),
			want: map[string]int{"ack-without-effect": 1, "vacuous run": 1}},
		{name: "stop during the dump: journal read, client has no answer yet",
			tr:   started().ev(0, "effect", "scope", "badger", "id", "c0-0").ev(0, "effect", "scope", "badger", "id", "c1-0"),
			want: map[string]int{"ack-without-effect": 1, "harness-incomplete": 1, "vacuous run": 1}},
		{name: "stop during the release of the held acks",
			tr: func() *tb {
				t := started()
				t.ev(0, "effect", "scope", "badger", "id", "c0-0").ev(0, "effect", "scope", "badger", "id", "c1-0")
				return t.say(1, "CLIENT dump journal=2").ackAll("c0-0")
			}(),
			want: map[string]int{"ack-without-effect": 1, "harness-incomplete": 1, "vacuous run": 1}},
		{name: "client end line under-reports the acks in the trace",
			tr: func() *tb {
				t := started().put("c2-0", "k9") // a key the final reads do not read
				t.ev(0, "effect", "scope", "badger", "id", "c0-0").ev(0, "effect", "scope", "badger", "id", "c1-0")
				t.say(1, "CLIENT dump journal=2").ackAll("c0-0", "c1-0").decided().finalReads()
				return t.say(1, "CLIENT DONE puts 3 acked 2 gets 2").exit(1, 0)
			}(),
			want: map[string]int{"harness-incomplete": 2}},
	} {
		r := Check(tc.tr.bytes(), Config{})
		got := map[string]int{}
		for _, c := range r.Classes() {
			got[c] = count(r, c)
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) { // fmt sorts map keys
			t.Errorf("%s:\n  classes %v\n  want    %v\n  violations %q", tc.name, got, tc.want, r.Violations)
		}
		if r.Stats.DumpFailed != tc.dumpFailed {
			t.Errorf("%s: Stats.DumpFailed = %v, want %v", tc.name, r.Stats.DumpFailed, tc.dumpFailed)
		}
		if r.OK() != (len(tc.want) == 0) {
			t.Errorf("%s: OK() = %v with %d expected classes", tc.name, r.OK(), len(tc.want))
		}
	}
}

// A failed dump with many acked puts is one ack violation, not one per put:
// the nutsdb harness once reported 672 per-put violations, an artifact (the server
// never reopened, so nothing was observed).
func TestDownAtDumpIsOneViolationNotN(t *testing.T) {
	tr := &tb{}
	tr.say(0, "SERVER up sync true memtable 1048576").undecided()
	for i := 0; i < 50; i++ {
		tr.put(fmt.Sprintf("c0-%d", i), "k0")
	}
	tr.say(1, "CLIENT dump FAILED puts 50 acked 50").ev(1, "ack", "scope", "harness", "id", "dump-failed").decided()
	tr.say(1, "CLIENT DONE puts 50 acked 50 gets 0").exit(1, 0)
	r := Check(tr.bytes(), Config{})
	if n := count(r, "ack-without-effect"); n != 1 {
		t.Fatalf("%d ack-without-effect violations for a dump that never ran, want 1: %q", n, r.Violations)
	}
	if !hasClass(r, "harness-incomplete") || r.OK() {
		t.Fatalf("a dump that never ran must be bad and harness-incomplete: %s", r.Summary())
	}
	if r.Stats.Acked != 50 || !r.Stats.DumpFailed || r.Stats.Effects != 0 {
		t.Fatalf("stats %+v", r.Stats)
	}
}

// A run that did nothing must not pass (the harness is checked too). Each cause
// has its own wording, so a run that reaches the wrong branch is also caught.
func TestVacuousRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		tr   []byte
		text string
	}{
		"empty":         {nil, "never printed CLIENT DONE"},
		"server only":   {(&tb{}).say(0, "SERVER up sync true memtable 1048576").bytes(), "never printed CLIENT DONE"},
		"no client end": {(&tb{}).put("c0-0", "k0").ev(0, "effect", "scope", "badger", "id", "c0-0").bytes(), "never printed CLIENT DONE"},
		"nothing acked": {(&tb{}).say(1, "CLIENT DONE puts 3 acked 0 gets 4").exit(1, 0).bytes(), "no put was acknowledged"},
	} {
		r := Check(tc.tr, Config{})
		found := false
		for _, v := range r.Violations {
			found = found || (v.Class() == "vacuous run" && strings.Contains(v.Text(), tc.text))
		}
		if r.OK() || !found {
			t.Errorf("%s: not flagged vacuous with %q: %s %v", name, tc.text, r.Summary(), r.Violations)
		}
	}
}

// The guest's harness acks (no effect ever recorded) arrive as ack violations.
func TestHarnessAcks(t *testing.T) {
	for _, id := range []string{"dump-failed", "no-acked-put"} {
		tr := clean()
		tr.ev(1, "ack", "scope", "harness", "id", id)
		r := Check(tr.bytes(), Config{})
		if !hasClass(r, "ack-without-effect") {
			t.Errorf("%s not flagged: %v", id, r.Violations)
		}
	}
}

// A final read that disagrees with every acked put is not linearizable.
func TestStaleFinalRead(t *testing.T) {
	tr := &tb{}
	tr.put("c0-0", "k0").undecided()
	tr.ev(0, "effect", "scope", "badger", "id", "c0-0")
	tr.say(1, "CLIENT dump journal=1").ackAll("c0-0").decided()
	tr.ev(1, "kv.inv", "id", "f-0", "op", "get", "key", "k0").ev(1, "kv.ok", "id", "f-0") // 404 after an acked put
	tr.say(1, "CLIENT DONE puts 1 acked 1 gets 1").exit(1, 0)
	if r := Check(tr.bytes(), Config{}); !hasClass(r, "kv linearizability") {
		t.Fatalf("read of a missing key after an acked put not flagged: %v", r.Violations)
	}
}

func TestExits(t *testing.T) {
	for _, tc := range []struct {
		node, code int
		want       string // "" = no violation
	}{
		{0, 137, ""}, {0, 0, ""}, {1, 0, ""},
		{0, 1, "restart failure"}, {0, 2, "restart failure"},
		{1, 1, "client crash"},
	} {
		r := Check(clean().exit(tc.node, tc.code).bytes(), Config{})
		if tc.want == "" && !readsClean(r) {
			t.Errorf("exit %d on n%d not clean: %s", tc.code, tc.node, r.Summary())
		}
		if tc.want != "" && !hasClass(r, tc.want) {
			t.Errorf("exit %d on n%d: want %q, got %v", tc.code, tc.node, tc.want, r.Violations)
		}
	}
}
