package main

import "testing"

// diskTraceTexts is every disk fault trace string of host/fs.go (the Sprintf
// formats are "disk: EIO %s", "disk: ENOSPC %s", "disk: EROFS %s",
// "disk: fsync ino=%d LOST" and "disk: fsync ino=%d EIO (pending errseq)").
var diskTraceTexts = []string{
	"disk: EIO write /data/wal",
	"disk: ENOSPC write /data/wal",
	"disk: EROFS create /data/new",
	"disk: fsync ino=7 EIO (pending errseq)",
	"disk: fsync ino=7 LOST",
}

func TestIsDiskFaultText(t *testing.T) {
	for _, s := range diskTraceTexts {
		if !isDiskFaultText(s) {
			t.Errorf("%q: not recognised as a disk fault", s)
		}
	}
	// An allowlist: anything else stays a non-fault, so a true non-fault
	// line is never counted as an injected error.
	for _, s := range []string{
		"", "disk:", "disk: ", "disk: EIOX write", "disk: EACCES open /x",
		"disk: fsync", "disk: fsync ino=7", "disk: fsync ino=7 OK",
		"disk: fsync 7 EIO", "disk: fsync ino=7 LOSTX",
		"exit 1", "| disk: EIO write /x", "xdisk: EIO write", "net: EIO",
	} {
		if isDiskFaultText(s) {
			t.Errorf("%q: recognised as a disk fault", s)
		}
	}
}

func TestGuestLinesDiskFaultBeforeFail(t *testing.T) {
	for _, d := range diskTraceTexts {
		before := "0.000000001 n0.0         | === RUN   TestX\n" +
			"0.000000002 n0.0         " + d + "\n" +
			"0.000000003 n0.0         | --- FAIL: TestX (0.00s)\n" +
			"0.000000004 n0.0         exit 1\n"
		if _, _, _, fault, _ := guestLines([]byte(before)); !fault {
			t.Errorf("%q before FAIL: faultBeforeFail false", d)
		}
		// negative: a disk line after the failure does not excuse it
		after := "0.000000001 n0.0         | --- FAIL: TestX (0.00s)\n" +
			"0.000000002 n0.0         " + d + "\n" +
			"0.000000003 n0.0         exit 1\n"
		if _, _, _, fault, _ := guestLines([]byte(after)); fault {
			t.Errorf("%q after FAIL: faultBeforeFail true", d)
		}
		// negative: a child guest's disk line is not the test binary's
		child := "0.000000002 n0.0/p4      " + d + "\n" +
			"0.000000003 n0.0         exit 0\n"
		if _, _, _, fault, _ := guestLines([]byte(child)); fault {
			t.Errorf("%q from a child guest: faultBeforeFail true", d)
		}
	}
	unknown := "0.000000002 n0.0         disk: EACCES open /x\n0.000000003 n0.0         exit 0\n"
	if _, _, _, fault, _ := guestLines([]byte(unknown)); fault {
		t.Error("unknown disk line counted as a fault")
	}
}

// TestRollupFailsClosed: a stable-pass needs at least one seed and every
// seed a known passing class; empty or unknown input is never a pass, and a
// deterministic test failure is stable-fail.
func TestRollupFailsClosed(t *testing.T) {
	pass := execRecord{Class: clsPass}
	fail := execRecord{Class: clsFail, Reason: "exit 1 after --- FAIL"}
	for _, tc := range []struct {
		name string
		recs []execRecord
		want string
	}{
		{"all pass", []execRecord{pass, pass}, rollStablePass},
		{"no seeds", nil, rollInconclusive},
		{"empty class", []execRecord{{}}, rollInconclusive},
		{"unknown class", []execRecord{{Class: "bogus"}, pass}, rollInconclusive},
		{"fail beats unknown", []execRecord{fail, {Class: "bogus"}}, rollStableFail},
		{"deterministic fail", []execRecord{fail, fail}, rollStableFail},
	} {
		if got, _ := rollup(tc.recs); got != tc.want {
			t.Errorf("%s: rollup = %s, want %s", tc.name, got, tc.want)
		}
	}
}
