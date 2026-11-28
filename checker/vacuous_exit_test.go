package checker

import (
	"strings"
	"testing"
)

// An exit 2 that an injected disk error on the same incarnation already
// preceded (at or before the exit's time) is a fail-stop, not a usage
// error: bbolt panics at boot when its first write gets the injected error
// (raft-x2 -store=bolt, seed 150007 of the 2026-11-12 sweep: "disk: EIO
// write ..." then "panic: failed to save current term: write
// /data/raft/raft.db: I/O error" then "exit 2"), and the run stays judged.
// A lost fsync never exempts (it reports success to the guest, so it cannot
// be the cause of a boot panic). A fault on another node, or another
// incarnation of the same node (either direction), did not hit this
// process; a fault after the exit cannot be its cause; a fault line or
// exit line whose time does not parse cannot show the ordering (even a
// fault at t=0): those exits stay vacuous, as does one with no fault line
// at all.
func TestVacuousExitAfterDiskFault(t *testing.T) {
	eio := func(at float64, who string) string {
		return hostLine(at, who, "disk: EIO write ino=4 off=65536 len=65536 landed=0")
	}
	cases := []struct {
		name string
		ls   []string
		want bool // an "exited 2" vacuous reason is wanted
	}{
		{"fault then exit 2 of the same incarnation", []string{eio(0.5, "n2.0"), hostLine(0.6, "n2.0", "exit 2")}, false},
		{"fault at the exit's own time", []string{eio(0.5, "n2.0"), hostLine(0.5, "n2.0", "exit 2")}, false},
		{"an earlier fault of the same incarnation", []string{eio(0.1, "n2.0"), eio(0.5, "n2.0"), hostLine(0.6, "n2.0", "exit 2")}, false},
		{"a fault of the same incarnation both before and after the exit (earliest wins)", []string{eio(0.4, "n2.0"), hostLine(0.5, "n2.0", "exit 2"), eio(0.6, "n2.0")}, false},
		{"a lost fsync does not exempt (it reported success)", []string{hostLine(0.4, "n2.0", "disk: fsync ino=3 LOST"), hostLine(0.5, "n2.0", "exit 2")}, true},
		{"a pending-errseq fsync EIO counts", []string{hostLine(0.4, "n2.0", "disk: fsync ino=3 EIO (pending errseq)"), hostLine(0.5, "n2.0", "exit 2")}, false},
		{"fault on another node", []string{eio(0.5, "n1.0"), hostLine(0.6, "n2.0", "exit 2")}, true},
		{"fault on another incarnation of the node", []string{eio(0.5, "n2.1"), hostLine(0.6, "n2.0", "exit 2")}, true},
		{"fault on the earlier incarnation (n2.0) does not exempt a restarted one (n2.1)", []string{eio(0.4, "n2.0"), hostLine(0.5, "n2.1", "exit 2")}, true},
		{"fault after the exit", []string{hostLine(0.5, "n2.0", "exit 2"), eio(0.6, "n2.0")}, true},
		{"fault line only after the exit, one before it on n2.1", []string{eio(0.4, "n2.1"), hostLine(0.5, "n2.0", "exit 2"), eio(0.6, "n2.0")}, true},
		{"no disk line at all", []string{hostLine(0.6, "n2.0", "exit 2")}, true},
		{"a crash line is not a fault line", []string{hostLine(0.4, "n2.0", "disk: crash sectors kept 0/0"), hostLine(0.6, "n2.0", "exit 2")}, true},
		{"malformed fault time", []string{"0.400000000x n2.0  disk: EIO write ino=4 off=65536 len=65536 landed=0", hostLine(0.6, "n2.0", "exit 2")}, true},
		{"malformed exit time", []string{eio(0.5, "n2.0"), "0.600000000x n2.0  exit 2"}, true},
		{"malformed exit time, fault at t=0 (an unparseable exit reads as no time, never 0)", []string{eio(0, "n2.0"), "0.600000000x n2.0  exit 2"}, true},
		{"guest cannot print the fault line", []string{line(0.5, "n2.0", "disk: EIO write ino=4 off=65536 len=65536 landed=0"), hostLine(0.6, "n2.0", "exit 2")}, true},
		{"not a fault text", []string{hostLine(0.4, "n2.0", "disk: EIOX write ino=4"), hostLine(0.6, "n2.0", "exit 2")}, true},
	}
	for _, c := range cases {
		r := check(t, append(append([]string(nil), base()...), c.ls...)...)
		var got []string
		for _, v := range r.Vacuous {
			if strings.Contains(v, "exited 2") {
				got = append(got, v)
			}
		}
		if (len(got) > 0) != c.want {
			t.Errorf("%s: exit-2 vacuous reasons = %q, want present: %v", c.name, got, c.want)
		}
	}
}

// The exemption keeps a truly misused run vacuous: every node exits 2 on a
// flag error and no disk fault is injected, and an ops==0 run whose only
// node fails at boot keeps VacuousNoOps (the workload guard is independent
// of why a node died).
func TestVacuousExitAfterDiskFaultKeepsGuards(t *testing.T) {
	vacuousIn(t, check(t,
		line(0, "n0.0", "flag provided but not defined: -nosuchflag"),
		hostLine(0, "n0.0", "exit 2"),
	), VacuousNoOps, "n0.0 exited 2 at 0s")
}
