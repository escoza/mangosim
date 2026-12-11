package checker

import (
	"strings"
	"testing"
)

// A lost fsync line with a path= tail (the form a later host PR emits) is the
// same amnesia cause as the pathless 0.3.x line: the violation is tagged and
// Report.Amnesia quotes the fault line verbatim (internal spaces kept). A
// malformed path= tail, or an EIO line whose quoted path holds "LOST", is no
// cause: the violation is untagged and Report.Amnesia is empty. The pathless
// row is the control: it passes on the reader before path= was accepted.
func TestAmnesiaLostFsyncWithPath(t *testing.T) {
	cases := []struct {
		name      string // subtest name
		fault     string // host fault line text
		wantCause bool   // true: the violation is tagged and Report.Amnesia names the fault
	}{
		{"pathless control", "disk: fsync ino=3 LOST", true},
		{"plain path", "disk: fsync ino=3 LOST path=data/MANIFEST", true},
		{"space in path", `disk: fsync ino=3 LOST path="tmp/log 1.db"`, true},
		{"double space preserved", `disk: fsync ino=3 LOST path="tmp/a  b"`, true},
		{"LOST keyword in path", `disk: fsync ino=3 LOST path="tmp/fake LOST"`, true},
		{"root path", "disk: fsync ino=3 LOST path=/", true},
		{"bare path=", "disk: fsync ino=3 LOST path=", false},
		{"non-canonical quoted plain path", `disk: fsync ino=3 LOST path="plain"`, false},
		{"unquoted path with a space", "disk: fsync ino=3 LOST path=a b", false},
		{"EIO with LOST in path is not lost fsync", `disk: EIO fsync ino=3 path="x LOST"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Check([]byte(strings.Join(amnesiaRun(tc.fault, emptyBoot), "\n")), 3)
			vs := smsViolations(r)
			if len(vs) != 1 {
				t.Fatalf("got %d sms violations, want 1: %v", len(vs), vs)
			}
			if got := tagged(vs[0]); got != tc.wantCause {
				t.Fatalf("tagged=%v, want %v: %s", got, tc.wantCause, vs[0])
			}
			if !tc.wantCause {
				if len(r.Amnesia) != 0 {
					t.Fatalf("Amnesia = %q, want none", r.Amnesia)
				}
				return
			}
			want := "injected fault n0 " + tc.fault + " at 0s, then disk crash: "
			if len(r.Amnesia) != 1 || !strings.Contains(r.Amnesia[0], want) {
				t.Fatalf("Amnesia = %q, want one entry holding %q", r.Amnesia, want)
			}
		})
	}
}
