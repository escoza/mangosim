package checker

import (
	"strings"
	"testing"
	"time"
)

// A harness ack "restart-failed-<op>" (RestartFailedPrefix) is a warning, the
// run being inconclusive; every other unmatched ack stays ack-without-effect.
func TestAckHasEffectRestartFailed(t *testing.T) {
	harness := func(x *tr, atMs int, node int, id string) {
		x.ev(time.Duration(atMs)*ms, node, "ack", "scope", HarnessScope, "id", id)
		if strings.HasPrefix(id, RestartFailedPrefix) {
			backing(x, time.Duration(atMs)*ms, node, 0)
		}
	}

	// restart-failed alone: one warning, no violation
	var rf tr
	harness(&rf, 1, 0, "restart-failed-sync")
	wantViol(t, rf.kit(KitConfig{}))
	wantWarn(t, rf.kit(KitConfig{}), `inconclusive: "restart-failed-sync" (scope "harness") by n0.0@1ms: the server exited at start on an injected disk error`)

	// restart-failed then the client's dump-failed: still one warning, the dump-failed is excused
	var both tr
	harness(&both, 1, 0, "restart-failed-write")
	harness(&both, 2, 1, "dump-failed")
	wantViol(t, both.kit(KitConfig{}))
	wantWarn(t, both.kit(KitConfig{}), "restart-failed-write")

	// the excuse does not depend on the file order
	var rev tr
	harness(&rev, 1, 1, "dump-failed")
	harness(&rev, 2, 0, "restart-failed-open")
	wantViol(t, rev.kit(KitConfig{}))

	// dump-failed alone after an acked put is the old violation (with no acked
	// write it is inconclusive: TestDumpFailedNoAckIsInconclusive)
	var df tr
	df.ev(1*ms, 1, "kv.inv", "id", "c0-0", "op", "put", "key", "k0", "val", "c0-0")
	df.ev(1*ms, 1, "kv.ok", "id", "c0-0")
	harness(&df, 2, 1, "dump-failed")
	wantViol(t, df.kit(KitConfig{}), `ack-without-effect: "dump-failed" (scope "harness") acknowledged`)

	// an unrelated harness ack next to a restart-failed ack stays a violation
	var other tr
	harness(&other, 1, 0, "restart-failed-sync")
	harness(&other, 2, 1, "no-acked-put")
	wantViol(t, other.kit(KitConfig{}), `"no-acked-put" (scope "harness") acknowledged`)

	// an acked put with no effect stays a violation next to a restart-failed ack
	var put tr
	harness(&put, 1, 0, "restart-failed-sync")
	put.ev(2*ms, 1, "ack", "scope", "bbolt", "id", "c0-0")
	wantViol(t, put.kit(KitConfig{}), `"c0-0" (scope "bbolt") acknowledged`)

	// the prefix is the scope-bound id: a restart-failed id in another scope is an ordinary ack
	var sc tr
	sc.ev(1*ms, 0, "ack", "scope", "bbolt", "id", "restart-failed-sync")
	wantViol(t, sc.kit(KitConfig{}), `"restart-failed-sync" (scope "bbolt") acknowledged`)
}

// The restart-failed ack excuses the dump-failed only while the acking
// incarnation is the last of its node. A later incarnation (a spawn or an exit
// line is enough; it need not print an EV line) is judged on its own, so the
// dump-failed becomes a violation. The warning stays.
func TestAckHasEffectRestartFailedLaterIncarnation(t *testing.T) {
	build := func(later string) *KitReport {
		var x tr
		x.ev(1*ms, 0, "ack", "scope", HarnessScope, "id", "restart-failed-sync")
		backing(&x, 1*ms, 0, 0)
		x.b.WriteString(later)
		x.ev(5*ms, 1, "ack", "scope", HarnessScope, "id", "dump-failed")
		return x.kit(KitConfig{})
	}
	for _, line := range []string{
		"0.002000000 n0.1  spawn\n",
		"0.003000000 n0.1  exit 1\n",
		"0.003000000 n0.2  | FATAL open: invalid database\n",
	} {
		r := build(line)
		wantViol(t, r, `ack-without-effect: "dump-failed" (scope "harness") acknowledged`)
		wantWarn(t, r, "restart-failed-sync")
	}
	// a later incarnation of another node does not matter
	wantViol(t, build("0.002000000 n1.1  spawn\n"))
	// the later incarnation hit the EIO too and acked: it is the last one, so
	// the dump-failed is covered again
	r := build("0.002000000 n0.1  | EV ack scope=harness id=restart-failed-open\n0.002000000 n0.1  | FATAL open: input/output error\n0.002000000 n0.1  disk: EIO write\n0.002000000 n0.1  exit 1\n")
	wantViol(t, r)
	wantWarn(t, r, "restart-failed-sync", "restart-failed-open")
	// direct AckHasEffect knows only the events: a later event of the node counts
	evs, _ := ParseEvents([]byte("0.001000000 n0.0  | EV ack scope=harness id=restart-failed-sync\n0.002000000 n0.1  | EV effect scope=x id=y\n0.005000000 n1.0  | EV ack scope=harness id=dump-failed\n"))
	if v, _ := AckHasEffect(evs); len(v) != 1 {
		t.Errorf("AckHasEffect with a later event of the node: want the dump-failed violation, got %q", Texts(v))
	}
}

// Each server line kind the raft checks parse marks the trace as raft on its
// own: a trace whose only raft lines are of one kind must not read as kit-only.
// (Dropping one kind from the token list at checker.go "RaftLines = true" must
// fail here.)
func TestRaftLinesEachServerKind(t *testing.T) {
	for _, kind := range []string{"LEADER", "APPEND", "APPLY", "CHAIN", "DUMP", "LOG", "FSM"} {
		var k tr
		k.ev(1*ms, 1, "kv.inv", "id", "c0", "op", "put", "key", "k", "val", "v")
		k.ev(2*ms, 1, "kv.ok", "id", "c0")
		k.ev(3*ms, 0, "effect", "scope", "kvs", "id", "c0")
		k.ev(4*ms, 1, "ack", "scope", "kvs", "id", "c0")
		k.b.WriteString("0.005000000 n0.0  | " + kind + " 1 1 x y\n")
		rep := Check([]byte(k.b.String()), 1)
		if !rep.RaftLines || rep.KitOnly() {
			t.Errorf("a %s server line: want RaftLines and not KitOnly, got RaftLines=%v", kind, rep.RaftLines)
		}
	}
}

// A kit-only trace (no raft line) shows the kit counts and none of the raft
// counters or raft-only warnings; a trace with a raft line keeps both.
func TestSummaryKitOnlyVsRaft(t *testing.T) {
	var k tr
	k.ev(1*ms, 1, "kv.inv", "id", "c0", "op", "put", "key", "k", "val", "v")
	k.ev(2*ms, 1, "kv.ok", "id", "c0")
	k.ev(3*ms, 0, "effect", "scope", "kvs", "id", "c0")
	k.ev(4*ms, 1, "ack", "scope", "kvs", "id", "c0")
	rep := Check([]byte(k.b.String()), 1)
	if !rep.KitOnly() {
		t.Fatalf("a kit-only trace is not KitOnly: %+v", rep)
	}
	if want := "ops=0 kit_events=4 kit_ops=2"; rep.Summary() != want {
		t.Errorf("kit-only summary %q, want %q", rep.Summary(), want)
	}
	for _, w := range rep.Warnings {
		if strings.Contains(w, "servers dumped their logs") || strings.Contains(w, "no acknowledged writes") {
			t.Errorf("raft-only warning on a kit-only trace: %q", w)
		}
	}
	if !rep.OK() {
		t.Errorf("clean kit trace has violations: %v", Texts(rep.Violations))
	}

	// kit violations still show in the kit-only summary
	var bad tr
	bad.ev(1*ms, 0, "effect", "id", "a").ev(2*ms, 0, "effect", "id", "a")
	if s := Check([]byte(bad.b.String()), 1).Summary(); !strings.HasPrefix(s, "ops=0 kit_events=2 kit_ops=0 VIOLATIONS=1: at-most-once") {
		t.Errorf("kit-only violation summary %q", s)
	}

	// the same events plus one raft line: raft counters and warnings stay
	raft := "0.000000001 n0.0  | LEADER 1\n" + k.b.String()
	rr := Check([]byte(raft), 3)
	if rr.KitOnly() {
		t.Fatal("a trace with a raft line is KitOnly")
	}
	if s := rr.Summary(); !strings.Contains(s, "ok_w=0") || !strings.Contains(s, "lin=") || !strings.Contains(s, "kit_events=4 kit_ops=2") {
		t.Errorf("raft summary lost its counters: %q", s)
	}
	ws := strings.Join(rr.Warnings, "\n")
	if !strings.Contains(ws, "servers dumped their logs") || !strings.Contains(ws, "no acknowledged writes") {
		t.Errorf("raft trace lost its raft warnings: %q", ws)
	}

	// no events and no raft lines: the raft form, as before
	if s := Check(nil, 3).Summary(); !strings.HasPrefix(s, "ops=0 ok_w=0 ok_r=0") {
		t.Errorf("empty trace summary %q", s)
	}
}
