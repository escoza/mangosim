package check

// Two-server rows for serverExits' unread end (check.go:848-849): a torn node
// outranks a fail-stopped one whichever node holds it and in either trace
// order, and an up node never hides either. Every earlier row used
// Config{Servers: 1}, so the fold at check.go:912-917 was untested; these rows
// kill N3-N3e (the #1904 review's survivors). TestCheckUnreadTwoServers runs
// the whole Check, so the unread warning and the violation set are pinned
// word for word, not by prefix or Contains.

import (
	"fmt"
	"slices"
	"testing"
)

// nodeKind is the set of lines one server node leaves in the fixture.
type nodeKind int

const (
	upNode      nodeKind = iota // SERVER up and no exit line
	stoppedNode                 // injected eio fault, FAILSTOP, restart-failed ack, exit 1
	tornNode                    // injected eio inside Open, panic, exit 2
)

// node writes node k's lines (as "n<k>.0") for kind into tr, using the
// package's trace builders: tornExit (check_test.go) for the open-teardown
// panic and stopExit for the excused fail-stop.
func node(t *testing.T, tr *tb, k int, kind nodeKind) {
	t.Helper()
	who := fmt.Sprintf("n%d.0", k)
	switch kind {
	case upNode:
		tr.say(who, "SERVER up nosync false")
	case stoppedNode:
		tr.stopExit(who)
	case tornNode:
		tr.tornExit(who)
	default:
		t.Fatalf("node: unknown kind %d", kind)
	}
}

// tornBad is the whole message serverExits builds for a teardown panic
// (check.go:892), filled with the row's literal who and exit instant. The
// fixture's panic text is tornExit's first panic line, and its stack carries
// no goroutine block, so the raising site is the unread-frame fallback.
const tornBad = "open-teardown-panic: %s panicked at %ss inside pebble.Open, or after its open path named an injected disk error, raised at an unread frame with panic text %q (an Open that fails must return its error, not panic)"

// tornText is the panic text tornExit prints on its first panic line.
const tornText = "runtime error: invalid memory address or nil pointer dereference [recovered]"

// TestServerExitsUnreadTwoServers pins the unread end's priority fold with
// Servers: 2: endTorn if any node's incarnation at the cutoff ended in
// open-teardown-panic, else endStopped if any node fail-stopped, else endUp.
// Each torn row's one bad message is compared whole.
func TestServerExitsUnreadTwoServers(t *testing.T) {
	type row struct {
		name   string   // subtest name
		n0, n1 nodeKind // node 0's and node 1's lines
		want   end      // serverExits' folded unread end
		// badWho and badAt are the torn node's identity and its exit instant
		// when the row has a torn node ("" = no bad message expected). The
		// instant is where node() writes that exit in the row's trace order.
		badWho, badAt string
	}
	rows := []row{
		{"R1 torn then stopped", tornNode, stoppedNode, endTorn, "n0.0", "0.005000000"},
		{"R2 stopped then torn", stoppedNode, tornNode, endTorn, "n1.0", "0.009000000"},
		{"R3 up then stopped", upNode, stoppedNode, endStopped, "", ""},
		{"R4 torn then up", tornNode, upNode, endTorn, "n0.0", "0.005000000"},
		{"R5 both up", upNode, upNode, endUp, "", ""},
		{"R6 both stopped", stoppedNode, stoppedNode, endStopped, "", ""},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			tr := &tb{}
			node(t, tr, 0, tc.n0)
			node(t, tr, 1, tc.n1)
			var msgs []string
			bad := func(f string, a ...any) { msgs = append(msgs, fmt.Sprintf(f, a...)) }
			got, _ := (&Report{}).serverExits(tr.bytes(), Config{Servers: 2}, bad)
			if got != tc.want {
				t.Fatalf("unread = %d, want %d", got, tc.want)
			}
			var want []string
			if tc.badWho != "" {
				want = []string{fmt.Sprintf(tornBad, tc.badWho, tc.badAt, tornText)}
			}
			if !slices.Equal(msgs, want) {
				t.Fatalf("bad = %q, want %q", msgs, want)
			}
		})
	}

	// G: R1's trace with Servers: 1 folds only node 0 (torn); node 1 is then a
	// client and does not count. A fixture that wrote both nodes' lines on n0
	// would leave node 0 stopped last and fail here (and R3).
	t.Run("G node 1 is a client at Servers 1", func(t *testing.T) {
		tr := &tb{}
		node(t, tr, 0, tornNode)
		node(t, tr, 1, stoppedNode)
		got, _ := (&Report{}).serverExits(tr.bytes(), Config{Servers: 1}, func(string, ...any) {})
		if got != endTorn {
			t.Fatalf("unread = %d, want endTorn", got)
		}
	})
}

// TestCheckUnreadTwoServers runs the whole Check on the two-server traces: the
// unread warning is the endTorn/endStopped text word for word, and the
// violation classes are exactly the teardown class (C1, C2) or none (C3, C4).
// C2 and C3 are the rows a one-server fold cannot pass.
func TestCheckUnreadTwoServers(t *testing.T) {
	// The warning Check builds from the unread end (check.go:1026-1031). The
	// fixture acks three writes, so both texts name 3 acked writes.
	const (
		tornWarn = "inconclusive: the last server incarnation died in pebble.Open's teardown (open-teardown-panic) and was not restarted before the dump; durability of the 3 acked writes was not observed"
		stopWarn = "inconclusive: the server fail-stopped on an injected disk error and did not come back before the dump; durability of the 3 acked writes was not observed"
	)
	for _, tc := range []struct {
		name     string
		n0, n1   nodeKind
		warn     string
		classes  []string // the exact violation classes, first-occurrence order
		failStop int      // fail-stopped nodes
	}{
		{"C1 torn then stopped", tornNode, stoppedNode, tornWarn, []string{"open-teardown-panic"}, 1},
		{"C2 stopped then torn", stoppedNode, tornNode, tornWarn, []string{"open-teardown-panic"}, 1},
		{"C3 up then stopped", upNode, stoppedNode, stopWarn, nil, 1},
		{"C4 both stopped", stoppedNode, stoppedNode, stopWarn, nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &tb{}
			node(t, tr, 0, tc.n0)
			node(t, tr, 1, tc.n1)
			// The client's three acked writes (started's workload), then the
			// client giving up on the dump (cell A's tail).
			tr.ev(cl, "ack", "scope", "harness", "id", "dump-undecided")
			tr.write("c0-0", "k0", false).write("c1-0.0", "k1", false).write("c1-0.1", "k2", false)
			tr.dumpFailed()
			r := Check(tr.bytes(), Config{Servers: 2})
			if want := []string{tc.warn}; !slices.Equal(r.Warnings, want) {
				t.Errorf("warnings = %q, want %q", r.Warnings, want)
			}
			if got := r.Classes(); !slices.Equal(got, tc.classes) {
				t.Errorf("classes = %q, want %q (%v)", got, tc.classes, r.Violations)
			}
			if r.Stats.FailStops != tc.failStop {
				t.Errorf("fail-stops = %d, want %d", r.Stats.FailStops, tc.failStop)
			}
		})
	}
}
