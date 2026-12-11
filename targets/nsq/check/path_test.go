package check

import (
	"strings"
	"testing"
)

// eioPathTails are the path= tails a host EIO line may carry: good ones (a
// canonical trace.FormatPath token) keep the line's excuse, bad ones (bare,
// non-canonical, a bad escape, a control byte, trailing text) drop it, as a
// malformed line backs nothing (fail closed).
//
// The last three good rows are strconv.Quote's escapes inside a quoted path:
// `\"` (a quote in the path), `\\` (a backslash, in a path quoted for its
// space: a lone backslash is not quoted, so `"a\\b"` is a bad row) and `\n`
// (a newline). Both eioReadRE and eioFsyncRE take any escape in a quoted path
// and leave the canonical judgment to CutPath: a reader that ends the quote
// at `\"` matches no EIO line and drops the excuse.
var eioPathTails = []struct {
	tail string // appended to the host EIO line ("" = the pathless 0.3.x line)
	good bool   // the excuse holds
}{
	{"", true},
	{" path=data/t.diskqueue.000000.dat", true},
	{` path="tmp/log 1.db"`, true},
	{` path="tmp/fake LOST"`, true},
	{" path=/", true},
	{` path=""`, true},
	{` path="a\"b"`, true},
	{` path="a\\ b"`, true},
	{` path="a\nb"`, true},
	{` path="plain"`, false},
	{` path="a\\b"`, false},
	{` path="a\qb"`, false},
	{" path=a\x00b", false},
	{" path=", false},
	{" path=data/a extra", false},
	// FormatPath quotes a path holding a quote, so a bare token with one is
	// not a canonical tail.
	{` path=a"b`, false},
	// A bare token ending in a quote breaks the same rule: FormatPath quotes
	// the path, and a quote is never part of a bare token.
	{` path=a"`, false},
	// A closing quote ends the token; bytes after it are trailing text, not
	// the same path.
	{` path="a"b`, false},
	// path= with no token backs nothing: a separator alone is not a path.
	{" path= ", false},
	// The tail is one path token: a second separator is trailing text.
	{" path=a path=b", false},
}

// Rule 5 (read EIO) on seed 100617's real trace: its host EIO read line with
// each path tail. The pathless row is the control (the count the unedited
// trace excuses, which must be non-zero), so a bad row's 0 is not vacuous.
func TestEIOReadWithAndWithoutPath(t *testing.T) {
	ls := load(t, "read-eio-100617")
	eioL := lineOf(ls, "disk: EIO read ino=4")
	const why = " data file (input/output error)"
	control := excusedWith(Check(join(ls), Config{Servers: 1}), why)
	if control == 0 {
		t.Fatalf("control: seed 100617's read error must be excused")
	}
	for _, c := range eioPathTails {
		r := Check(join(replace(ls, "disk: EIO read ino=4", eioL+c.tail)), Config{Servers: 1})
		want := 0
		if c.good {
			want = control
		}
		if got := excusedWith(r, why); got != want {
			t.Errorf("tail %q: want %d read-excused; got %d (%s)", c.tail, want, got, r.Summary())
		}
	}
}

// Rule 6 (fsync EIO) on the B2 trace (TestFsyncEIOAnchors): its host EIO
// fsync line with each path tail. The pathless row is the control.
func TestEIOFsyncWithAndWithoutPath(t *testing.T) {
	ls := fsyncB2(dropLines(load(t, "power-loss"), "failed to put msg"), fsyncB2In, f0B2, f0B2)
	eioL := lineOf(ls, "disk: EIO fsync ino=4")
	if strings.Contains(eioL, " path=") {
		t.Fatalf("fixture's EIO line already has a path: %q", eioL)
	}
	for _, c := range eioPathTails {
		r := Check(join(replace(ls, "disk: EIO fsync ino=4", eioL+c.tail)), Config{Servers: 1})
		excused := len(r.Excused) == 1 && excusedWith(r, "failed at 5.690518650s") == 1 && violations(r, "ack-without-effect") == 0
		kept := len(r.Excused) == 0 && violations(r, "ack-without-effect") == 1
		if (c.good && !excused) || (!c.good && !kept) {
			t.Errorf("tail %q: want excused %v; got %v / %v", c.tail, c.good, r.Violations, r.Excused)
		}
	}
}
