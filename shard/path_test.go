package shard

import (
	"slices"
	"testing"
)

// badRangeRows are FBadRange host messages with and without a path= token:
// want is whether the line opens a bad-range window. A quoted path holding
// " until " must not turn a "cleared" line into a window, and a malformed
// line (no range after the path, an empty ino or path) opens none and must
// not panic.
var badRangeRows = []struct {
	msg  string // trace message
	want bool   // the line is a window open
}{
	{"BAD RANGE ino=2 [0,512) until 1s", true},
	{"BAD RANGE ino=2 path=data/MANIFEST [0,512) until 1s", true},
	{`BAD RANGE ino=2 path="tmp/a until b" [0,512) until 1s`, true},
	{`BAD RANGE ino=2 path="tmp/a until b" [0,512) cleared`, false},
	{"BAD RANGE ino=2 [0,512) cleared", false},
	{"BAD RANGE ino=2 path=data/MANIFEST [0,512) cleared", false},
	{"BAD RANGE ino=2 no such regular file, ignored", false},
	{`BAD RANGE path="data/a until b": no such regular file, ignored`, false},
	{"BAD RANGE ino=2 path=x", false},
	{"BAD RANGE ino=2 path=", false},
	{"BAD RANGE ino= [0,1) until 1s", false},
	{`BAD RANGE ino=2 path="tmp/a"[0,512) until 1s`, false},
}

func TestBadRangeUntilWithPath(t *testing.T) {
	for _, tc := range badRangeRows {
		if got := isBadRangeUntil(tc.msg); got != tc.want {
			t.Errorf("isBadRangeUntil(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}

// The same rows through Analyze, the reader's real call site: a node's host
// line counts FaultBadRange exactly when it is a window open.
func TestAnalyzeBadRangeWithPath(t *testing.T) {
	for _, tc := range badRangeRows {
		c := Analyze([]byte("1.000000000 n0.0  " + tc.msg + "\n"))
		if got := slices.Contains(c.Kinds, FaultBadRange); got != tc.want {
			t.Errorf("Analyze(%q): bad-range counted %v, want %v (%+v)", tc.msg, got, tc.want, c)
		}
	}
}
