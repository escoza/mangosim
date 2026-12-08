package checker

import (
	"strings"
	"testing"
)

// The store rules read "STORE kind=", "STOREERR", the host's "disk:" lines
// and the "panic:" / "exit" lines of a restarted server. Each rule has a trace
// where it fires and one where it stays silent.

func storeTrace(lines ...string) []byte {
	return []byte(strings.Join(lines, "\n") + "\n")
}

func openLine(who string) string { return line(0, who, "STORE kind=wal first=0 last=0") }

func hostLine(t float64, who, msg string) string {
	return strings.Replace(line(t, who, ""), " | ", " "+msg, 1)
}

func wantOne(t *testing.T, got []Violation, sub string) {
	t.Helper()
	if len(got) != 1 || !strings.Contains(got[0].Text(), sub) {
		t.Fatalf("want one violation containing %q, got %q", sub, Texts(got))
	}
}

func wantNone(t *testing.T, got []Violation) {
	t.Helper()
	if len(got) != 0 {
		t.Fatalf("want no violation, got %q", Texts(got))
	}
}

// raft-wal #32: after a failed write every later append is refused by the
// store itself ("logic"), not by the disk.
func TestStoreAppendRefusedFires(t *testing.T) {
	tr := storeTrace(
		openLine("n1.0"),
		hostLine(7.0, "n1.0", "disk: ENOSPC write ino=5 off=10192 len=48 landed=24"),
		line(7.0, "n1.0", "STOREERR 220 220 io write /data/raft/x.wal: No space left on device"),
		line(7.1, "n1.0", "STOREERR 220 222 logic non-monotonic append to segment with BaseIndex=1. Entry index 220, expected 221"),
		line(7.2, "n1.0", "STOREERR 220 222 logic non-monotonic append to segment with BaseIndex=1. Entry index 220, expected 221"),
	)
	got := storeRules(tr, 3)
	wantOne(t, got, "store append refused: n1.0 StoreLogs failed 2 times")
	if !strings.Contains(got[0].Text(), "first StoreLogs [220..222] at 7.1") || !strings.Contains(got[0].Text(), "disk error on the node before it was at 7.0") {
		t.Fatalf("message lacks the first refusal or the last disk error: %q", got[0].Text())
	}
	// The report carries it as a violation.
	r := Check(tr, 3)
	if r.OK() {
		t.Fatalf("Check did not flag the refused append: %s", r.Summary())
	}
}

func TestStoreAppendRefusedSilent(t *testing.T) {
	// A disk failure alone (an errno: "io") is the disk's doing, not the store's.
	wantNone(t, storeRules(storeTrace(
		openLine("n1.0"),
		hostLine(7.0, "n1.0", "disk: ENOSPC write ino=5 off=0 len=48 landed=0"),
		line(7.0, "n1.0", "STOREERR 220 220 io write x.wal: No space left on device"),
		line(7.1, "n1.0", "STOREERR 220 220 io write x.wal: No space left on device"),
	), 3))
	// No "STORE kind=" line (the in-repo store, other guests): never flagged.
	wantNone(t, storeRules(storeTrace(
		line(7.1, "n1.0", "STOREERR 220 222 logic non-monotonic append"),
	), 3))
	// A trace without any store line at all.
	wantNone(t, storeRules(storeTrace(base()...), 3))
	// A refusal on a node that is not a server (a client) is ignored.
	wantNone(t, storeRules(storeTrace(
		openLine("n0.0"),
		line(7.1, "n3.0", "STOREERR 1 1 logic refused"),
	), 3))
}

// raft-wal #31: a crash alone leaves a store the restarted server cannot open.
func TestStoreRecoveryFires(t *testing.T) {
	tr := storeTrace(
		openLine("n2.0"),
		hostLine(9.28, "n2.0", "exit 137"),
		openLine("n2.1")[:0]+line(9.61, "n2.1", "panic: sealed segment has no index block"),
		hostLine(9.61, "n2.1", "exit 2"),
	)
	wantOne(t, storeRules(tr, 3), "store recovery: n2.1 exited 2 after a restart, with no disk error injected on n2: panic: sealed segment has no index block at 9.61")
	if r := Check(tr, 3); r.OK() {
		t.Fatalf("Check did not flag the failed restart: %s", r.Summary())
	}
	// A FATAL line and exit code 1 count the same way.
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		line(5, "n0.1", "FATAL cannot open store"),
		hostLine(5, "n0.1", "exit 1"),
	), 3), "store recovery: n0.1 exited 1")
}

func TestStoreRecoverySilent(t *testing.T) {
	panicExit := func(who string, t float64) []string {
		return []string{line(t, who, "panic: sealed segment has no index block"), hostLine(t, who, "exit 2")}
	}
	// The first incarnation failing is not a restart.
	wantNone(t, storeRules(storeTrace(append([]string{openLine("n2.0")}, panicExit("n2.0", 3)...)...), 3))
	// A restart that opens and runs; the kill itself (exit 137) is not a failure.
	wantNone(t, storeRules(storeTrace(
		openLine("n2.0"), hostLine(9.28, "n2.0", "exit 137"),
		line(9.61, "n2.1", "STORE kind=wal first=54 last=137"),
	), 3))
	// After an injected disk error a fail-stop is how raft reacts: EIO, ENOSPC
	// and a pending-errseq fsync EIO each exempt the node. A lost fsync returns
	// OK and leaves the page cache intact, so without a subsequent power loss
	// ("disk crash:") it does not exempt a plain-kill restart
	// (TestStoreRecoveryLostFsyncNoPowerLoss, TestStoreRecoveryLostFsyncWithPowerLossExempt).
	for _, d := range []string{
		"disk: EIO write ino=5 off=0 len=8",
		"disk: ENOSPC write ino=5 off=0 len=8 landed=0",
		"disk: fsync ino=5 EIO (pending errseq)",
	} {
		wantNone(t, storeRules(storeTrace(append([]string{openLine("n2.0"), hostLine(8, "n2.0", d)},
			panicExit("n2.1", 9)...)...), 3))
	}
	// A disk error on another node does not exempt this one.
	wantOne(t, storeRules(storeTrace(append([]string{openLine("n2.0"), hostLine(8, "n1.0", "disk: EIO write ino=5 off=0 len=8")},
		panicExit("n2.1", 9)...)...), 3), "store recovery: n2.1")
	// No "STORE kind=" line: not a real store, not checked.
	wantNone(t, storeRules(storeTrace(panicExit("n2.1", 9)...), 3))
	// A client node (index >= servers) is not a server.
	wantNone(t, storeRules(storeTrace(append([]string{openLine("n0.0")}, panicExit("n3.1", 9)...)...), 3))
}

// A server that prints FATAL at its first boot, with no injected disk error,
// never ran: the run is a violation, not a clean one with warnings.
func TestGuestFatalFires(t *testing.T) {
	tr := storeTrace(
		line(0.1, "n1.0", "FATAL -bug nostablesync needs -store file: the bolt store cannot plant it"),
	)
	got := guestFatalRules(tr, 3)
	wantOne(t, got, "guest fatal: n1.0 exited at 0.100000000 in its first incarnation")
	if !strings.Contains(got[0].Text(), "FATAL -bug nostablesync needs -store file") {
		t.Fatalf("message lacks the guest text: %q", got[0].Text())
	}
	r := Check(tr, 3)
	if r.OK() {
		t.Fatalf("Check did not flag the fatal server: %s", r.Summary())
	}
	// A disk error injected on another node does not exempt this one.
	wantOne(t, guestFatalRules(storeTrace(
		hostLine(0.05, "n2.0", "disk: EIO write ino=5 off=0 len=8"),
		line(0.1, "n1.0", "FATAL boom"),
	), 3), "guest fatal: n1.0")
	// A disk error AFTER the FATAL on the same node does not exempt it: the
	// fault did not cause an exit that came first.
	wantOne(t, guestFatalRules(storeTrace(
		line(0.1, "n1.0", "FATAL boom"),
		hostLine(0.2, "n1.0", "disk: EIO write ino=5 off=0 len=8"),
	), 3), "guest fatal: n1.0")
	// Every server that dies is named, once.
	if got := guestFatalRules(storeTrace(
		line(0.1, "n0.0", "FATAL a"), line(0.1, "n1.0", "FATAL b"), line(0.2, "n1.0", "FATAL b again"),
	), 3); len(got) != 2 {
		t.Fatalf("want 2 violations, got %q", got)
	}
}

func TestGuestFatalSilent(t *testing.T) {
	// A fail-stop after an injected disk error is how raft reacts. A lost fsync
	// returns OK and leaves the page cache intact (and incarnation 0 has seen no
	// power loss), so it does not exempt incarnation 0 (TestGuestFatalLostFsyncNoExemption).
	for _, d := range []string{
		"disk: EIO write ino=5 off=0 len=8",
		"disk: ENOSPC write ino=5 off=0 len=8 landed=0",
		"disk: fsync ino=5 EIO (pending errseq)",
	} {
		wantNone(t, guestFatalRules(storeTrace(hostLine(0.05, "n1.0", d), line(0.1, "n1.0", "FATAL x")), 3))
	}
	// A restart is storeRules' business, not this rule's.
	// Every incarnation after the first, not only the first restart.
	for _, who := range []string{"n1.1", "n1.2", "n1.7"} {
		wantNone(t, guestFatalRules(storeTrace(line(5, who, "FATAL cannot open store")), 3))
	}
	// A client node is not a server; other lines that merely contain FATAL are not the exit line.
	wantNone(t, guestFatalRules(storeTrace(
		line(0.1, "n3.0", "FATAL client gave up"),
		line(0.1, "n1.0", "LOG FATAL in a raft message"),
	), 3))
	// A clean trace.
	wantNone(t, guestFatalRules(storeTrace(base()...), 3))
}
