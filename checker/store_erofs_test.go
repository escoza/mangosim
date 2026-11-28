package checker

import (
	"strings"
	"testing"
)

// Regression tests for the "store recovery" false positive under fs-readonly
// found by the bug hunt at 634f089: EROFS is an injected disk error too.

// fs-readonly: after a "disk: EROFS" line the restarted node's fail-stop is
// how raft reacts to an injected disk error, so it is not "store recovery".
func TestStoreRecoveryEROFSExempt(t *testing.T) {
	for _, d := range []string{"disk: EROFS fd_write", "disk: EROFS write ino=5 off=0 len=8 landed=0", "disk: EROFS fsync ino=5"} {
		tr := strings.Join([]string{
			"0.000000000 n0.0  spawn",
			"0.010000000 n0.0  | STORE kind=wal",
			"1.000000000 n0.0  KILL",
			"1.000000000 n0.0  exit 137",
			"1.500000000 n0.1  spawn",
			"1.510000000 n0.1  | STORE kind=wal",
			"2.000000000 n0.1  fs-readonly until the end",
			"2.100000000 n0.1  " + d,
			"2.100000000 n0.1  | panic: write wal: read-only file system",
			"2.100000000 n0.1  exit 2",
			"",
		}, "\n")
		if v := storeRules([]byte(tr), 3); len(v) != 0 {
			t.Errorf("%s: false positive: %q", d, Texts(v))
		}
		if r := Check([]byte(tr), 3); !r.OK() {
			t.Errorf("%s: Check flagged: %q", d, Texts(r.Violations))
		}
	}
}

// A restart that fails with no exempt disk error on that node before the
// failure is still a "store recovery" violation: no disk line at all, a fault
// line that injected nothing, EROFS on another node, or EROFS after the panic.
func TestStoreRecoveryNotExempt(t *testing.T) {
	head := []string{
		"0.000000000 n0.0  spawn",
		"0.010000000 n0.0  | STORE kind=wal",
		"1.000000000 n0.0  KILL",
		"1.000000000 n0.0  exit 137",
		"1.500000000 n0.1  spawn",
		"1.510000000 n0.1  | STORE kind=wal",
	}
	fail := []string{
		"2.100000000 n0.1  | panic: sealed segment has no index block",
		"2.100000000 n0.1  exit 2",
	}
	for name, mid := range map[string][]string{
		"none":       nil,
		"fault-only": {"2.000000000 n0.1  fs-readonly until the end"},
		"other-node": {"2.000000000 n1.0  disk: EROFS fd_write"},
		"after":      nil, // EROFS appended after the fail-stop below
	} {
		lines := append(append(append([]string{}, head...), mid...), fail...)
		if name == "after" {
			lines = append(lines, "2.200000000 n0.1  disk: EROFS fd_write")
		}
		tr := []byte(strings.Join(lines, "\n") + "\n")
		wantOne(t, storeRules(tr, 3), "store recovery: n0.1 exited 2 after a restart, with no disk error injected on n0")
		if r := Check(tr, 3); r.OK() {
			t.Errorf("%s: Check did not flag the failed restart", name)
		}
	}
}
