package checker

import "testing"

// Item 3 (raft checker fail-open): a lost fsync returns OK and leaves the page
// cache intact (disk/persist.go:98-104, host/fs.go:651-662), and a plain kill
// keeps the page cache (host/node.go:184). Without a subsequent power loss
// ("disk crash:" on that node), a lost fsync cannot change what a restarted
// store reads, so storeRules must not exempt the node on a lost fsync alone.
func storeLostFsyncTrace(lost bool) []byte {
	ls := []string{openLine("n0.0")}
	if lost {
		ls = append(ls, hostLine(1, "n0.0", "disk: fsync ino=5 LOST"))
	}
	ls = append(ls,
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	)
	return storeTrace(ls...)
}

// Bug test (item 3): a lost fsync followed only by a plain kill (no power loss)
// must not exempt the restarted server's recovery panic. Fails on origin/main.
func TestStoreRecoveryLostFsyncNoPowerLoss(t *testing.T) {
	wantOne(t, storeRules(storeLostFsyncTrace(true), 3), "store recovery: n0.1 exited 2")
}

// Positive control (item 3): the same trace without the lost fsync line is flagged.
func TestStoreRecoveryLostFsyncControl(t *testing.T) {
	wantOne(t, storeRules(storeLostFsyncTrace(false), 3), "store recovery: n0.1 exited 2")
}

// A lost fsync followed by a power loss ("disk crash:") on the same node breaks
// the storage contract (durable state can revert on reboot), so a recovery
// failure after that crash stays exempt.
func TestStoreRecoveryLostFsyncWithPowerLossExempt(t *testing.T) {
	tr := storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", "disk: fsync ino=5 LOST"),
		hostLine(2, "n0.0", "KILL (power loss)"),
		hostLine(2, "n0.0", "exit 137"),
		hostLine(2, "n0.0", "disk crash: sectors kept 0/1, journal ops kept 0/0, files 1"),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	)
	wantNone(t, storeRules(tr, 3))
}

// Boundary cases for lost-fsync + power-loss exemption in storeRules.
func TestStoreRecoveryLostFsyncCrashBoundaries(t *testing.T) {
	const crash = "disk crash: sectors kept 0/1, journal ops kept 0/0, files 1"
	const lost = "disk: fsync ino=5 LOST"

	// A power loss BEFORE the lost fsync did not drop the later lost fsync's
	// data; a plain kill after the lost fsync keeps the page cache.
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", "KILL (power loss)"),
		hostLine(1, "n0.0", "exit 137"),
		hostLine(1, "n0.0", crash),
		line(2, "n0.1", "STORE kind=wal first=1 last=5"),
		hostLine(3, "n0.1", lost),
		hostLine(4, "n0.1", "KILL"),
		hostLine(4, "n0.1", "exit 137"),
		line(5, "n0.2", "panic: sealed segment has no index block"),
		hostLine(5, "n0.2", "exit 2"),
	), 3), "store recovery: n0.2 exited 2")

	// A power loss on another node (n1) does not realize n0's lost fsync.
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", lost),
		hostLine(1.5, "n1.0", crash),
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	), 3), "store recovery: n0.1 exited 2")

	// A power loss AFTER the restart's panic cannot excuse it.
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", lost),
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
		hostLine(4, "n0.1", crash),
	), 3), "store recovery: n0.1 exited 2")

	// A guest line cannot forge a host "disk crash:" line.
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", lost),
		line(1.5, "n0.0", crash),
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	), 3), "store recovery: n0.1 exited 2")

	// A power loss with no prior lost fsync does not exempt n0.1's recovery
	// failure.
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(2, "n0.0", "KILL (power loss)"),
		hostLine(2, "n0.0", "exit 137"),
		hostLine(2, "n0.0", crash),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	), 3), "store recovery: n0.1 exited 2")

	// A lost fsync on another node (n1) combined with a power loss on n0 must
	// not excuse n0.1's recovery failure (kills if len(lostFsync) > 0).
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n1.0", lost),
		hostLine(2, "n0.0", "KILL (power loss)"),
		hostLine(2, "n0.0", "exit 137"),
		hostLine(2, "n0.0", crash),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	), 3), "store recovery: n0.1 exited 2")

	// A non-crash host "disk <word>" line (valid host word "disk", not
	// "disk crash:") after a lost fsync must not exempt n0.1 (kills dropping
	// f[3] == "crash:").
	wantOne(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", lost),
		hostLine(1.5, "n0.0", "disk cross-file: /a -> /b"),
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "panic: sealed segment has no index block"),
		hostLine(3, "n0.1", "exit 2"),
	), 3), "store recovery: n0.1 exited 2")

	// A non-disk host "<word> crash:" line (valid host words "KILL" and
	// "disk:", not "disk crash:") after a lost fsync must not exempt n0.1
	// (kills dropping f[2] == "disk").
	for _, near := range []string{
		"KILL crash: deferred",
		"disk: crash: non-power-loss",
	} {
		wantOne(t, storeRules(storeTrace(
			openLine("n0.0"),
			hostLine(1, "n0.0", lost),
			hostLine(1.5, "n0.0", near),
			hostLine(2, "n0.0", "KILL"),
			hostLine(2, "n0.0", "exit 137"),
			line(3, "n0.1", "panic: sealed segment has no index block"),
			hostLine(3, "n0.1", "exit 2"),
		), 3), "store recovery: n0.1 exited 2")
	}

	// A lost fsync followed by a plain kill keeps the dirty page in page cache;
	// a later power loss on the next incarnation CAN drop that unsynced page,
	// so n0.2 after that power loss is exempt.
	wantNone(t, storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", lost),
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "STORE kind=wal first=1 last=5"),
		hostLine(4, "n0.1", "KILL (power loss)"),
		hostLine(4, "n0.1", "exit 137"),
		hostLine(4, "n0.1", crash),
		line(5, "n0.2", "panic: sealed segment has no index block"),
		hostLine(5, "n0.2", "exit 2"),
	), 3))
}

// Item 3b: an EIO on n0.0, a clean restart n0.1 that opens and runs, a plain
// kill, then n0.2 fails. Kept exempt by design: a real EIO can leave latent
// on-disk damage that n0.1 never reads at Open (raft-wal wal.go:145-194 only
// calls RecoverTail on the unsealed tail and reads sealed segments lazily in
// segment/reader.go:129-150; bbolt db.go:1141-1161 validates only meta0/meta1
// on open, not interior pages), so n0.2 can legitimately hit n0.0's damage.
func TestStoreRecoveryEIOTwoIncarnationsBackExempt(t *testing.T) {
	got := storeRules(storeTrace(
		openLine("n0.0"),
		hostLine(1, "n0.0", "disk: EIO write ino=5 off=0 len=8"),
		hostLine(2, "n0.0", "KILL"),
		hostLine(2, "n0.0", "exit 137"),
		line(3, "n0.1", "STORE kind=wal first=1 last=9"),
		hostLine(5, "n0.1", "KILL"),
		hostLine(5, "n0.1", "exit 137"),
		line(6, "n0.2", "panic: sealed segment has no index block"),
		hostLine(6, "n0.2", "exit 2"),
	), 3)
	wantNone(t, got)
}
