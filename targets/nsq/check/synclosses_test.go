package check

import (
	"strings"
	"testing"
)

// syncLosses' own binding, which readLost does not show on its own
// (TestCaveatsSyncLostEdges covers what it excuses): a failed sync of a file
// that is not a data file of t binds no event, even with a zero read and a
// jump of that file (readLost's fileAt name check rejects that file too, so
// only the event shows the filter); and with two servers an event's power
// losses are its own node's (wentIntoFile excuses nothing in a run of two
// servers, so again only the event shows it). The trace is
// TestCaveatsSyncLostEdges's B2 shape.
func TestSyncLossesBinding(t *testing.T) {
	const f0 = "/data/t.diskqueue.000000.dat"
	// b2 is the trace for the failed sync, zero read and jump of file;
	// before and after are lines put before the EIO line at 3s and before
	// the plain kill's restart at 5s.
	b2 := func(file, before, after string) []byte {
		ls := []string{
			"1.000000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened " + f0,
			"2.000000000 n9.0  | EV pub.ok id=a",
			before,
			"3.000000000 n0.0  disk: EIO fsync ino=4",
			"3.000000000 n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync " + file + ": input/output error",
			"4.000000000 n0.0  KILL",
			after,
			"5.000000000 n0.1  spawn",
			"6.000000000 n0.1  KILL (power loss)",
			"7.000000000 n0.2  spawn",
			"8.000000000 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)",
			"8.000000000 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of " + file + " - invalid message read size (0)",
			"8.000000000 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as " + file + ".bad",
			"10.000000000 n9.0  | CLIENT dump drained after 3",
		}
		return lines(ls...)
	}
	// own reports whether syncs is the one event of n0's failed sync at 3s,
	// with n0's power loss at 6s after it and none before it.
	own := func(syncs []syncLoss) bool {
		return len(syncs) == 1 && syncs[0].node == 0 && syncs[0].when == "3.000000000" &&
			syncs[0].power.node == 0 && syncs[0].power.when == "6.000000000" && syncs[0].since == -1
	}
	if s := newCaveats(b2(f0, "", ""), 1).syncs; !own(s) {
		t.Errorf("control: the B2 shape: want n0's one event, got %+v", s)
	}
	if s := newCaveats(b2("/data/x.dat", "", ""), 1).syncs; len(s) != 0 {
		t.Errorf("a failed sync, zero read and jump of /data/x.dat: want no event, got %+v", s)
	}
	if s := newCaveats(b2(strings.Replace(f0, ".000000.", ".000001.", 1), "", ""), 1).syncs; len(s) != 1 {
		t.Errorf("control: t's next data file: want one event, got %+v", s)
	}
	// n1's power losses before and after n0's failed sync, both before n0's
	// own power loss.
	if s := newCaveats(b2(f0, "2.500000000 n1.0  KILL (power loss)", "4.500000000 n1.0  KILL (power loss)"), 2).syncs; !own(s) {
		t.Errorf("two servers, n1's power losses around n0's failed sync: want n0's power loss at 6s and none before, got %+v", s)
	}
}

// syncLosses binds since to the latest power loss of the sync's node at or
// before the failed sync and power to the earliest after it, whatever the
// order of the kill lines in the trace: every subset of six kill lines (two
// servers), in every order, against an oracle over their times. A plain
// kill and the other server's power loss never bind.
func TestSyncLossesKillOrder(t *testing.T) {
	const f0 = "/data/t.diskqueue.000000.dat"
	type kl struct {
		line  string // the kill line
		power bool   // a power loss of n0, the sync's node
		at    int64  // its time, ns
	}
	kls := []kl{
		{"1.000000000 n0.0  KILL (power loss)", true, 1e9},
		{"2.000000000 n0.0  KILL (power loss)", true, 2e9},
		{"2.500000000 n0.0  KILL", false, 25e8},
		{"2.800000000 n1.0  KILL (power loss)", false, 28e8},
		{"6.000000000 n0.1  KILL (power loss)", true, 6e9},
		{"6.500000000 n0.2  KILL (power loss)", true, 65e8},
	}
	const syncAt = int64(3e9)
	trace := func(ks []kl) []byte {
		ls := []string{
			"1.000000000 n0.0  | nsqd INFO: DISKQUEUE(t): writeOne() opened " + f0,
			"3.000000000 n0.0  disk: EIO fsync ino=4",
			"3.000000000 n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync " + f0 + ": input/output error",
		}
		for _, k := range ks {
			ls = append(ls, k.line)
		}
		ls = append(ls,
			"7.000000000 n0.3  spawn",
			"8.000000000 n0.3  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of "+f0+" - invalid message read size (0)",
			"8.000000000 n0.3  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as "+f0+".bad",
			"10.000000000 n9.0  | CLIENT dump drained after 3")
		return lines(ls...)
	}
	// perms calls f with every order of ks[:n] (Heap's algorithm).
	var perms func(ks []kl, n int, f func([]kl))
	perms = func(ks []kl, n int, f func([]kl)) {
		if n <= 1 {
			f(ks)
			return
		}
		for i := 0; i < n; i++ {
			perms(ks, n-1, f)
			j := 0
			if n%2 == 0 {
				j = i
			}
			ks[j], ks[n-1] = ks[n-1], ks[j]
		}
	}
	runs := 0
	for mask := 0; mask < 1<<len(kls); mask++ {
		var sub []kl
		since, power := int64(-1), int64(-1)
		for i, k := range kls {
			if mask&(1<<i) == 0 {
				continue
			}
			sub = append(sub, k)
			switch {
			case !k.power:
			case k.at <= syncAt:
				since = max(since, k.at)
			case power < 0 || k.at < power:
				power = k.at
			}
		}
		perms(sub, len(sub), func(ks []kl) {
			runs++
			got := newCaveats(trace(ks), 2).syncs
			order := make([]string, len(ks))
			for i, k := range ks {
				order[i] = k.line
			}
			switch {
			case power < 0 && len(got) != 0:
				t.Errorf("kills %q: no power loss after the sync, want no event, got %+v", order, got)
			case power >= 0 && (len(got) != 1 || got[0].since != since || got[0].power.at != power):
				t.Errorf("kills %q: want since %d and power %d, got %+v", order, since, power, got)
			}
		})
	}
	if runs != 1957 {
		t.Fatalf("ran %d orders, want 1957 (every order of every subset of 6)", runs)
	}
}

// zeroRead looks past a zero read that no jump line of its incarnation saves:
// on node 0 after t=5s, the first zero read of f (incarnation 1) has no .bad
// jump, the second (incarnation 2) has one, so the second is the answer. The
// rows before it check each filter on its own.
func TestZeroReadSkipsUnsavedReads(t *testing.T) {
	const f = "/data/t.diskqueue.000000.dat"
	z := func(off int, when string, node, inc int, queue, file string) syncLine {
		return syncLine{off: off, when: when, node: node, inc: inc, queue: queue, file: file}
	}
	zeros := []syncLine{
		z(10, "4.000000000", 0, 0, topicQueue, f), // at or before t
		z(20, "6.000000000", 1, 1, topicQueue, f), // another node
		z(30, "6.000000000", 0, 1, "other", f),    // another queue
		z(40, "6.000000000", 0, 1, topicQueue, f+"x"),
		z(50, "6.000000000", 0, 1, topicQueue, f), // first match, never saved
		z(60, "7.000000000", 0, 2, topicQueue, f), // saved by the jump at 70
	}
	jumps := []syncLine{
		z(45, "6.000000000", 0, 1, topicQueue, f+".bad"), // before the read at 50
		z(65, "7.000000000", 0, 1, topicQueue, f),        // not the .bad file
		z(70, "7.000000000", 0, 2, topicQueue, f+".bad"),
	}
	got, ok := zeroRead(zeros, jumps, 0, f, 5e9)
	if !ok || got.off != 60 {
		t.Fatalf("zeroRead = %+v, %v; want the read at off 60", got, ok)
	}
	if got, ok := zeroRead(zeros, jumps[:2], 0, f, 5e9); ok {
		t.Fatalf("without the saving jump, zeroRead = %+v; want none", got)
	}
}
