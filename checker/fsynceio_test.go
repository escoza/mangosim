package checker

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// fsyncEIOTrace is a kit trace in which server n0 takes the given host lines
// (each "<time> <who> <text>") and client n1 acks put c0-1 at 2.0 s (kv.ok)
// and releases its kit ack at 5.0 s with no effect, as badger's guest does.
func fsyncEIOTrace(lines ...string) []byte {
	base := []string{
		"0.000000000 n0.0  spawn",
		"0.000000000 n1.0  spawn",
		"1.900000000 n1.0  | EV kv.inv id=c0-1 op=put key=k0 val=c0-1",
		"2.000000000 n1.0  | EV kv.ok id=c0-1",
		"5.000000000 n1.0  | EV ack scope=badger id=c0-1",
	}
	all := append(lines, base...)
	// The checker reads lines in trace order; sort by time text (all the
	// times here have the same width).
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && all[j][:11] < all[j-1][:11]; j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	return []byte(strings.Join(all, "\n") + "\n")
}

const ackLoss = `ack-without-effect: "c0-1" (scope "badger") acknowledged by n1.0@5s but no effect was ever recorded`

// ackLossText is the one ack-without-effect text of CheckKit under mode.
func ackLossText(t *testing.T, tr []byte, mode disk.FsyncErrMode) string {
	t.Helper()
	r := CheckKit(tr, KitConfig{FsyncErr: mode})
	var got []string
	for _, v := range r.Violations {
		if v.Class() == "ack-without-effect" {
			got = append(got, v.Text())
		}
	}
	if len(got) != 1 {
		t.Fatalf("ack-without-effect violations = %q, want one", got)
	}
	return got[0]
}

// TestFsyncEIOMark pins the clause: which fsync EIO line it names, and every
// case that must leave the text unmarked (SPEC.md invariant 26).
func TestFsyncEIOMark(t *testing.T) {
	const mem = "1.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem"
	const memClause = ", after an fsync EIO on n0.0 at 1.000000000s path=data/00001.mem"
	linux := disk.FsyncErrLinux
	for _, c := range []struct {
		name  string
		mode  disk.FsyncErrMode
		lines []string
		want  string // the clause; "" = unmarked
	}{
		{"linux, EIO before the ack", linux, []string{mem}, memClause},
		{"posix", disk.FsyncErrPosix, []string{mem}, ""},
		{"unknown mode", disk.FsyncErrMode(7), []string{mem}, ""},
		{"pending errseq form", linux, []string{"1.000000000 n0.0  disk: fsync ino=9 EIO (pending errseq) path=data/00001.mem"}, memClause},
		{"quoted path", linux, []string{`1.000000000 n0.0  disk: EIO fsync ino=9 path="data/a b.mem"`}, `, after an fsync EIO on n0.0 at 1.000000000s path="data/a b.mem"`},
		{"EIO after the kv.ok, before the released ack", linux, []string{"3.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem"}, ""},
		{"EIO at the kv.ok's instant", linux, []string{"2.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem"}, ""},
		{"EIO on the acking node", linux, []string{"1.000000000 n1.0  disk: EIO fsync ino=9 path=data/00001.mem"}, ""},
		{"no path (old trace)", linux, []string{"1.000000000 n0.0  disk: EIO fsync ino=9"}, ""},
		{"another op", linux, []string{"1.000000000 n0.0  disk: EIO write ino=9 off=0 len=4 landed=0 path=data/00001.mem"}, ""},
		{"another errno", linux, []string{"1.000000000 n0.0  disk: ENOSPC fsync ino=9 path=data/00001.mem"}, ""},
		{"trailing text after the path", linux, []string{"1.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem x"}, ""},
		{"non-digit ino", linux, []string{"1.000000000 n0.0  disk: EIO fsync ino=9a path=data/00001.mem"}, ""},
		{"guest line spelling it", linux, []string{"1.000000000 n0.0  | disk: EIO fsync ino=9 path=data/00001.mem"}, ""},
		{"line trace.Parse refuses (one space after the node)", linux, []string{"1.000000000 n0.0 disk: EIO fsync ino=9 path=data/00001.mem"}, ""},
		{"restart between EIO and ack", linux, []string{mem, "1.500000000 n0.1  spawn"}, ""},
		// The incarnation's instant is its first line: n0.1 also logs after
		// the ack, which must not hide the restart before it.
		{"restart before the ack, more lines after it", linux, []string{mem, "1.500000000 n0.1  spawn", "2.500000000 n0.1  | up"}, ""},
		{"restart at the ack's instant", linux, []string{mem, "2.000000000 n0.1  spawn"}, ""},
		{"restart after the ack", linux, []string{mem, "2.500000000 n0.1  spawn"}, memClause},
		{"latest EIO named (sst last)", linux, []string{
			"0.500000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem",
			"1.000000000 n0.0  disk: EIO fsync ino=4 path=data/000002.sst",
		}, ", after an fsync EIO on n0.0 at 1.000000000s path=data/000002.sst"},
		{"latest EIO named (mem last)", linux, []string{
			"0.500000000 n0.0  disk: EIO fsync ino=4 path=data/000002.sst",
			mem,
		}, memClause},
		{"later EIO after the ack ignored", linux, []string{mem, "2.500000000 n0.0  disk: EIO fsync ino=4 path=data/000002.sst"}, memClause},
	} {
		got := ackLossText(t, fsyncEIOTrace(c.lines...), c.mode)
		if want := ackLoss + c.want; got != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
	}
	// The zero KitConfig (checker.Check) never marks.
	r := CheckKit(fsyncEIOTrace(mem), KitConfig{})
	for _, v := range r.Violations {
		if strings.Contains(v.Text(), "after an fsync EIO") {
			t.Errorf("zero KitConfig marked: %q", v.Text())
		}
	}
}

// TestFsyncEIOMarkHarnessAck: a harness-scope ack is never marked.
func TestFsyncEIOMarkHarnessAck(t *testing.T) {
	tr := []byte("0.000000000 n0.0  spawn\n" +
		"1.000000000 n0.0  disk: EIO fsync ino=9 path=data/00001.mem\n" +
		"2.000000000 n1.0  | EV kv.inv id=c0-1 op=put key=k0 val=c0-1\n" +
		"2.100000000 n1.0  | EV kv.ok id=c0-1\n" +
		"5.000000000 n1.0  | EV ack scope=harness id=dump-failed\n")
	r := CheckKit(tr, KitConfig{FsyncErr: disk.FsyncErrLinux})
	n := 0
	for _, v := range r.Violations {
		if v.Class() == "ack-without-effect" {
			n++
			if strings.Contains(v.Text(), "after an fsync EIO") {
				t.Errorf("harness ack marked: %q", v.Text())
			}
		}
	}
	if n != 1 {
		t.Errorf("%d ack-without-effect violations, want 1: %v", n, r.Violations)
	}
}
