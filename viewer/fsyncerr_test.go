package viewer

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// TestHeaderFsyncErr: the header's disk key selects the kit's fsync EIO
// clause (checker SPEC.md invariant 26); anything else is posix (no clause).
func TestHeaderFsyncErr(t *testing.T) {
	for _, c := range []struct {
		first string
		want  disk.FsyncErrMode
	}{
		{headerPrefix + `{"seed":1,"disk":"ext4+linux"}`, disk.FsyncErrLinux},
		{headerPrefix + `{"seed":1,"disk":"xfs+btrfs"}`, disk.FsyncErrLinux},
		{headerPrefix + `{"seed":1,"disk":"ext4+posix"}`, disk.FsyncErrPosix},
		{headerPrefix + `{"seed":1}`, disk.FsyncErrPosix},
		{headerPrefix + `{"seed":1,"disk":"ext4+weird"}`, disk.FsyncErrPosix},
		{headerPrefix + `{"disk":`, disk.FsyncErrPosix},
		{`0.000000000 n0.0  spawn`, disk.FsyncErrPosix},
	} {
		if got := headerFsyncErr([]string{c.first}); got != c.want {
			t.Errorf("%q: %v, want %v", c.first, got, c.want)
		}
	}
	if got := headerFsyncErr(nil); got != disk.FsyncErrPosix {
		t.Errorf("no lines: %v", got)
	}
}

// TestParseFsyncEIOClause: Parse passes the header's model to the checker, so
// a linux trace's ack-without-effect hit carries the clause and the same body
// under a posix header does not.
func TestParseFsyncEIOClause(t *testing.T) {
	body := "0.000000000 n0.0  spawn\n" +
		"0.000000000 n1.0  spawn\n" +
		"1.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem\n" +
		"1.900000000 n1.0  | EV kv.inv id=c0-1 op=put key=k0 val=c0-1\n" +
		"2.000000000 n1.0  | EV kv.ok id=c0-1\n" +
		"5.000000000 n1.0  | EV ack scope=badger id=c0-1\n"
	for _, c := range []struct {
		model string
		want  bool
	}{{"ext4+linux", true}, {"ext4+posix", false}} {
		m := Parse([]byte(headerPrefix+`{"seed":1,"disk":"`+c.model+`"}`+"\n"+body), "t")
		found, marked := false, false
		for _, h := range m.Hits {
			if h.Kind == "ack-without-effect" {
				found = true
				marked = marked || strings.Contains(h.Msg, ", after an fsync EIO on n0.0 at 1.000000000s path=data/00001.mem")
			}
		}
		if !found || marked != c.want {
			t.Errorf("%s: ack-without-effect found=%v marked=%v, want marked=%v; hits %+v", c.model, found, marked, c.want, m.Hits)
		}
	}
}
