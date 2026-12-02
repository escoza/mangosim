package probe

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// The page-end probe (../disk/pageend; milestone 0 of the "torn ordered writes" disk-model plan): file a in
// base/ is written to S bytes and fsynced with its directory, then N bytes are appended with one
// write() and the arm decides what follows. The crash states replay builds show which sizes inside
// the append (S, S+N) ext4 and xfs can make durable, and after what. A variant is
// "pe_<arm>_<S>_<N>"; the file is replay's default base/a.
const (
	PageEndPrefix = "pe_"
	PageEndOther  = "b"     // the unrelated file of the g, gself and gmap arms, in base/
	PageEndPage   = 4096    // page and block size of both filesystems under test
	PageEndWait   = 5.5     // wself: seconds between the append and the fsync (commit=5)
	PageEndIdle   = 45.0    // wonly: seconds between the append and the end mark (dirty_expire 30 s)
	PageEndBByte  = 'G'     // the bytes of file b
	PageEndBLen   = 4096    // the bytes written to file b
	pageEndUpper  = 'A'     // appended bytes are upper case, the fsynced prefix lower case
	pageEndMaxLen = 1 << 20 // a cell larger than this is a typo, not a probe
)

// PageEndArms are the arms, in table order:
//
//	self   the append, then fsync a
//	gself  the append, write and fsync b, then fsync a
//	wself  the append, wait PageEndWait, then fsync a
//	g      the append, write and fsync b; no fsync of a
//	none   the append, nothing (negative control: no state inside the append)
//	split  the append as two writes cut at PageEndCut, fsync a after each (positive control:
//	       the cut size must be seen, so the pipeline can see a size inside the append)
//	wonly  the append, no fsync of any file, wait PageEndIdle
//	gmap   the append, sync_file_range(a) (writeback maps a's blocks), then write and fsync b
//	       (positive control for g: a size above the durable page must be seen)
var PageEndArms = []string{"self", "gself", "wself", "g", "none", "split", "wonly", "gmap"}

// PageEndCells are the (S, N) cells: the grounding row's six, then a page-aligned durable end and
// an append of several sectors that stays inside the durable page.
var PageEndCells = [][2]int{
	{57341, 127}, {57341, 6000}, {57320, 127}, {57320, 6000}, {57250, 127}, {57250, 6000},
	{57344, 6000}, {53300, 3000},
}

// PageEndVariant names the variant of arm and cell (s, n).
func PageEndVariant(arm string, s, n int) string {
	return fmt.Sprintf("%s%s_%d_%d", PageEndPrefix, arm, s, n)
}

// ParsePageEnd splits a variant into arm and cell; ok is false for anything that is not a
// PageEndVariant of a known arm with 0 < s, 0 < n and s+n <= pageEndMaxLen (fail closed).
func ParsePageEnd(variant string) (arm string, s, n int, ok bool) {
	rest, found := strings.CutPrefix(variant, PageEndPrefix)
	if !found {
		return "", 0, 0, false
	}
	f := strings.Split(rest, "_")
	if len(f) != 3 {
		return "", 0, 0, false
	}
	known := false
	for _, a := range PageEndArms {
		known = known || a == f[0]
	}
	s, err1 := strconv.Atoi(f[1])
	n, err2 := strconv.Atoi(f[2])
	if !known || err1 != nil || err2 != nil || s <= 0 || n <= 0 || s+n > pageEndMaxLen ||
		PageEndVariant(f[0], s, n) != variant {
		return "", 0, 0, false
	}
	return f[0], s, n, true
}

// IsPageEnd reports whether variant is a page-end probe variant.
func IsPageEnd(variant string) bool { _, _, _, ok := ParsePageEnd(variant); return ok }

// PageEndData returns the S+N bytes a holds after the append: 'a'-'z' by offset for the fsynced
// prefix, 'A'-'Z' by offset for the append, so a zero or stale byte in either part is told apart.
func PageEndData(s, n int) []byte {
	b := make([]byte, s+n)
	for i := range b {
		b[i] = byte('a' + i%26)
		if i >= s {
			b[i] = byte(pageEndUpper + i%26)
		}
	}
	return b
}

// PageEndCut is the split arm's cut: the first page end strictly inside (s, s+n), else the
// middle of the append (53300+3000 has no page end inside it).
func PageEndCut(s, n int) int {
	if c := (s/PageEndPage + 1) * PageEndPage; c < s+n {
		return c
	}
	return s + n/2
}

// ClassifyPageEnd names what a holds (data is PageEndData of the variant's cell): "empty",
// "badprefix" (a byte below min(len, S) is not the fsynced data), "short" (a correct prefix
// shorter than S), "old" (exactly S), "over" (longer than S+N), and for S < len <= S+N what the
// bytes past S are: "data" (the appended bytes), "zero" (all zero), "mixed" (each byte appended
// data or zero, both present), "other". The size itself is replay's size field. An unknown
// variant is "other" (fail closed).
func ClassifyPageEnd(variant string, b []byte) string {
	_, s, n, ok := ParsePageEnd(variant)
	if !ok {
		return "other"
	}
	want := PageEndData(s, n)
	k := min(len(b), s)
	switch {
	case len(b) == 0:
		return "empty"
	case !bytes.Equal(b[:k], want[:k]):
		return "badprefix"
	case len(b) < s:
		return "short"
	case len(b) == s:
		return "old"
	case len(b) > s+n:
		return "over"
	}
	tail, wt := b[s:], want[s:len(b)]
	if bytes.Equal(tail, wt) {
		return "data"
	}
	if bytes.Equal(tail, make([]byte, len(tail))) {
		return "zero"
	}
	for i, c := range tail {
		if c != 0 && c != wt[i] {
			return "other"
		}
	}
	return "mixed"
}
