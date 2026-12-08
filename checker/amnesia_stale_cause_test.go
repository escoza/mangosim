package checker

import "testing"

// item7Trace reproduces suspect 7a (verify-raft 2026-12-05): a.cause[node]
// outlives a clean recovery. n0.0 has a lost fsync and a power loss that
// dropped files; n0.1 boots and RECOVERs its state, applies index 5, and is
// then killed plainly (no disk crash: a kill keeps the page cache). n0.2
// boots empty: a store bug, not the lost fsync, so its state machine safety
// violation must stay untagged.
func item7Trace(fault string) []string {
	h := CmdHash("k0", "0.1")
	ls := []string{hostLn(0, "n0.0", fault)}
	ls = append(ls, base()...)
	ls = append(ls, hostLn(2, "n0.0", "KILL (power loss)"), hostLn(2, "n0.0", crashLost),
		line(2.1, "n0.1", "RECOVER snap=0 first=1 last=5"),
		line(2.2, "n0.1", "APPLY 5 2 "+h),
		hostLn(2.5, "n0.1", "KILL"), hostLn(2.5, "n0.1", "exit 137"),
		line(2.6, "n0.2", "APPEND 1 1 1 bd1e6aba"), line(2.6, "n0.2", "APPEND 2 1 1 bc1e6927"),
		line(3, "n0.2", "APPLY 5 3 bb"))
	return ls
}

// Stale amnesia cause from n0.0 must not tag n0.2's empty boot after n0.1
// recovered cleanly and was killed without a disk crash.
func TestAmnesiaStaleCauseAfterCleanRecovery(t *testing.T) {
	r := check(t, item7Trace(lostFsync)...)
	v := smsViolations(r)
	if len(v) == 0 {
		t.Fatalf("no state machine safety violation: %q", Texts(r.Violations))
	}
	if len(r.Amnesia) != 0 {
		t.Fatalf("stale cause recorded amnesia: %q", r.Amnesia)
	}
	for _, s := range v {
		if tagged(s) {
			t.Fatalf("n0.2's empty boot after a clean recovery and a plain kill is tagged node-amnesia: %q", s)
		}
	}
}

// Positive control: the same trace without the lost fsync: untagged.
func TestAmnesiaStaleCauseControl(t *testing.T) {
	r := check(t, item7Trace("disk: other")...)
	v := smsViolations(r)
	if len(v) == 0 {
		t.Fatalf("control: no state machine safety violation: %q", Texts(r.Violations))
	}
	for _, s := range v {
		if tagged(s) {
			t.Fatalf("control tagged: %q", s)
		}
	}
}

// Boundaries for clearing and consuming amnesia.cause across recovery lines,
// raftguest STORE lines, APPLY, APPEND (>1 and 1), and a second real crash.
func TestAmnesiaCauseClearedBoundaries(t *testing.T) {
	h := CmdHash("k0", "0.1")
	afterCrash := func(mid ...string) []string {
		ls := []string{hostLn(0, "n0.0", lostFsync)}
		ls = append(ls, base()...)
		ls = append(ls, hostLn(2, "n0.0", "KILL (power loss)"), hostLn(2, "n0.0", crashLost))
		return append(ls, mid...)
	}
	n2Empty := []string{
		hostLn(2.5, "n0.1", "KILL"), hostLn(2.5, "n0.1", "exit 137"),
		line(2.6, "n0.2", "APPEND 1 1 1 bd1e6aba"),
		line(3, "n0.2", "APPLY 5 3 bb"),
	}
	cases := []struct {
		name        string   // subtest description
		lines       []string // full trace lines
		wantAmnesia int      // expected len(Report.Amnesia)
		wantTagged  bool     // whether state machine safety violation is tagged
	}{
		{
			"RECOVER alone clears cause",
			afterCrash(append([]string{line(2.1, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5")}, n2Empty...)...),
			0, false,
		},
		{
			"STORE last=5 clears cause (raftguest)",
			afterCrash(append([]string{line(2.1, "n0.1", "STORE kind=wal first=1 last=5")}, n2Empty...)...),
			0, false,
		},
		{
			"STORE last=1 boundary clears cause",
			afterCrash(append([]string{line(2.1, "n0.1", "STORE kind=wal first=1 last=1")}, n2Empty...)...),
			0, false,
		},
		{
			"STORE last=0 keeps cause (empty boot tagged)",
			afterCrash(line(2.1, "n0.1", "STORE kind=wal first=0 last=0"), line(2.1, "n0.1", "APPEND 1 1 2 1c2b7f0a"), line(3, "n0.1", "APPLY 5 3 bb")),
			1, true,
		},
		{
			"APPLY alone clears cause",
			afterCrash(append([]string{line(2.2, "n0.1", "APPLY 5 2 "+h)}, n2Empty...)...),
			0, false,
		},
		{
			"APPEND idx>1 alone clears cause",
			afterCrash(append([]string{line(2.2, "n0.1", "APPEND 6 2 0 aabbccdd")}, n2Empty...)...),
			0, false,
		},
		{
			"APPEND 1 consumes cause so later empty boot is not a second amnesia event",
			afterCrash(append([]string{line(2.1, "n0.1", "APPEND 1 1 1 bd1e6aba")}, n2Empty...)...),
			1, true,
		},
		{
			"second real lost-fsync crash after clean recovery is tagged",
			afterCrash(
				line(2.1, "n0.1", "RECOVER snap=0 last=5 term=2 commit=5"),
				hostLn(2.2, "n0.1", lostFsync),
				hostLn(2.5, "n0.1", "KILL (power loss)"), hostLn(2.5, "n0.1", crashLost),
				line(2.6, "n0.2", "APPEND 1 1 1 bd1e6aba"),
				line(3, "n0.2", "APPLY 5 3 bb"),
			),
			1, true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, tc.lines...)
			v := smsViolations(r)
			if len(v) == 0 {
				t.Fatalf("no state machine safety violation: %q", Texts(r.Violations))
			}
			if len(r.Amnesia) != tc.wantAmnesia {
				t.Fatalf("Amnesia = %q (len %d), want len %d", r.Amnesia, len(r.Amnesia), tc.wantAmnesia)
			}
			for _, s := range v {
				if tagged(s) != tc.wantTagged {
					t.Fatalf("tagged=%v, want %v: %q", tagged(s), tc.wantTagged, s)
				}
			}
		})
	}
}
