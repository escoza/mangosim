package trace

import (
	"slices"
	"strconv"
	"strings"
)

// The cross-file pick's lines (host FCrossFile, disk.FS.SetCrashPick). A
// host line's Msg is CrossFileWord, one space, then one of three tails
// (CrossFileArmed, CrossFileRefused, CrossFileApplied): the two files as
// strconv.Quote prints them, joined by a comma, then
//   - " armed": the event fired and set the pick for the node's next crash;
//   - ": <reason>, ignored": the pick was refused (a CrossFileReasons entry),
//     at the event (an empty path that resolved to nothing) or at the crash;
//   - ": keep <drawn>-><kept>, b data <what>": the crash applied it; drawn is
//     the journal prefix the crash drew, kept the one it committed, what a
//     CrossFileBData entry.
//
// host prints these tails and every reader parses them through
// ParseCrossFile, so a new reason or outcome reaches every reader at once.
const CrossFileWord = "CROSS-FILE"

// The refusal reasons, in the order the crash checks them (disk.Crash).
const (
	CrossNotTorn  = "not torn"                        // Mode.Torn off, or the filesystem read-only or shut down
	CrossANothing = "a has no unsynced data"          // a names no regular file with unsynced data
	CrossBNothing = "b has nothing pending"           // b has neither a pending journal op nor unsynced data
	CrossBUnlink  = "b's latest op is an unlink"      // the latest journal op on b's name is an unlink
	CrossSame     = "a and b are one file"            // a and b name one inode
	CrossCarry    = "a carry op in the raised prefix" // raising keep would commit a carry rename
	crossIgnored  = ", ignored"                       // every refusal's suffix
	crossKeep     = ": keep "                         // an applied line's separator
	crossBData    = ", b data "                       // an applied line's outcome separator
	crossArmed    = " armed"                          // an armed line's suffix
	crossColon    = ": "                              // a refusal's separator
	crossComma    = ","                               // the file separator
	crossArrow    = "->"                              // drawn -> kept
	crossPrefix   = CrossFileWord + " "               // a line's Msg prefix
	crossMaxKeep  = 1<<31 - 1                         // the largest keep a line may hold
)

// CrossFileReasons is the closed set of refusal reasons.
var CrossFileReasons = []string{CrossNotTorn, CrossANothing, CrossBNothing, CrossBUnlink, CrossSame, CrossCarry}

// The outcomes for b's data on an applied line.
const (
	CrossBKept        = "kept"          // b tore with every coin landed (forced), within its profile's bounds
	CrossBNone        = "none"          // b had no unsynced data: only its journal op was kept
	CrossBNotInFlight = "not in flight" // b's data was not in flight (ext4, xfs): the profile offers no choice
	CrossBBadRange    = "bad range"     // a dirty sector of b is in a bad range: its write cannot land
)

// CrossFileBData is the closed set of b-data outcomes.
var CrossFileBData = []string{CrossBKept, CrossBNone, CrossBNotInFlight, CrossBBadRange}

// CrossFile is ParseCrossFile's result.
type CrossFile struct {
	A, B   string // the two files' paths, unquoted
	Armed  bool   // the event's line: the pick is set; false = a crash line or a refusal
	Reason string // a refusal's reason (CrossFileReasons); "" = not refused
	Drawn  int    // applied: the journal ops the crash drew to keep; 0 otherwise
	Kept   int    // applied: the journal ops it committed (>= Drawn); 0 otherwise
	BData  string // applied: b's data outcome (CrossFileBData); "" otherwise
}

func crossFiles(a, b string) string { return strconv.Quote(a) + crossComma + strconv.Quote(b) }

// CrossFileArmed is the tail of the line the event prints when it sets the
// pick (after CrossFileWord and a space).
func CrossFileArmed(a, b string) string { return crossFiles(a, b) + crossArmed }

// CrossFileRefused is the tail of a refusal's line.
func CrossFileRefused(a, b, reason string) string {
	return crossFiles(a, b) + crossColon + reason + crossIgnored
}

// CrossFileApplied is the tail of an applied pick's crash line.
func CrossFileApplied(a, b string, drawn, kept int, bdata string) string {
	return crossFiles(a, b) + crossKeep + strconv.Itoa(drawn) + crossArrow + strconv.Itoa(kept) + crossBData + bdata
}

// ParseCrossFile reads a host line's Msg as a cross-file line. ok is false
// for any other shape: a missing or unquoted path, a path not in
// strconv.Quote's canonical form, a reason or outcome outside the closed
// sets, a keep that is not a canonical decimal or that has kept < drawn,
// and any trailing or leading byte (checker/SPEC.md invariant 22: refused,
// never read as a near match).
func ParseCrossFile(msg string) (c CrossFile, ok bool) {
	rest, ok := strings.CutPrefix(msg, crossPrefix)
	if !ok {
		return CrossFile{}, false
	}
	a, rest, ok := cutQuoted(rest)
	if !ok {
		return CrossFile{}, false
	}
	if rest, ok = strings.CutPrefix(rest, crossComma); !ok {
		return CrossFile{}, false
	}
	b, rest, ok := cutQuoted(rest)
	if !ok {
		return CrossFile{}, false
	}
	c.A, c.B = a, b
	switch {
	case rest == crossArmed:
		c.Armed = true
		return c, true
	case strings.HasPrefix(rest, crossKeep):
		nums, bdata, found := strings.Cut(rest[len(crossKeep):], crossBData)
		d, k, found2 := strings.Cut(nums, crossArrow)
		drawn, ok1 := canonInt(d)
		kept, ok2 := canonInt(k)
		if !found || !found2 || !ok1 || !ok2 || kept < drawn || !slices.Contains(CrossFileBData, bdata) {
			return CrossFile{}, false
		}
		c.Drawn, c.Kept, c.BData = drawn, kept, bdata
		return c, true
	case strings.HasPrefix(rest, crossColon) && strings.HasSuffix(rest, crossIgnored):
		r := rest[len(crossColon) : len(rest)-len(crossIgnored)]
		if !slices.Contains(CrossFileReasons, r) {
			return CrossFile{}, false
		}
		c.Reason = r
		return c, true
	}
	return CrossFile{}, false
}

// cutQuoted cuts one strconv.Quote'd string off the front of s, requiring
// the canonical form (Quote of the value gives back the same text).
func cutQuoted(s string) (v, rest string, ok bool) {
	q, err := strconv.QuotedPrefix(s)
	if err != nil || q[0] != '"' {
		return "", "", false
	}
	v, err = strconv.Unquote(q)
	if err != nil || strconv.Quote(v) != q {
		return "", "", false
	}
	return v, s[len(q):], true
}

// canonInt reads a canonical non-negative decimal (no sign, no leading
// zero but "0", at most crossMaxKeep).
func canonInt(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > crossMaxKeep || strconv.Itoa(n) != s {
		return 0, false
	}
	return n, true
}
