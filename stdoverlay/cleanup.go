package stdoverlay

import (
	"bytes"
	"fmt"
	"strings"
)

// Cleanup holds a test's fault window closed while the testing package
// removes its t.TempDir directories (EXPERIMENTAL). After a test's function
// returns, testing runs the cleanup t.TempDir registered: one
// removeAll(c.tempDir), whose failure fails the test through
// c.Errorf("TempDir RemoveAll cleanup: %v", err). The removal runs inside the
// test's fault window (before its --- PASS line), so under MANGOSIM_FAULTS an
// injected unlink there fails a test whose own work all succeeded. The set
// wraps that one call in a hold:
//
//   - testing/testing.go: Fix replaces the TempDir cleanup's closure with the
//     block _overlay/cleanup/testing/testing.go, which opens a hold before
//     the removeAll and releases it on every path out (a panic included,
//     through defer). Upstream's Errorf line is kept, so a removal that fails
//     for a reason no fault injected still fails the test.
//   - testing/mangosim_cleanup_wasip1.go (added): the imports
//     mangosim.cleanup_hold and mangosim.cleanup_release (host/arm.go
//     cleanupHold, cleanupRelease), and mangosim.cleanup_set, a host no-op
//     the added file calls always: the host's own testdata guest
//     (host/testdata/setuphold) declares the two hold imports raw, so they
//     cannot identify the set (Set.Detect).
//   - testing/mangosim_cleanup_other.go (added): no-ops off wasip1.
//
// A hold counts no crashtest.Setup call: Result.SetupCalls, SetupHeld and
// SetupBreak, and the report's setup* fields and both summary lines, are as
// for a test that never calls Setup. With MANGOSIM_FAULTS=none it traces
// nothing, and the host keeps the two imports out of SpinYield's count, so a
// run with no fault profile is the run the binary without the set gives
// (host TestCleanupHoldSpinYieldIdentity). The removal itself draws nothing,
// so a fault plan or a replay of the run is exact (host
// TestCleanupHoldHeldRemoveAll).
//
// The closure's text is the same in every pinned release (go1.24.4 to
// go1.27.3), so one block serves all; a new pin needs that re-read, not just
// the hash. The set is identified by its marker import alone (Set.Detect):
// the two hold imports are also declared raw by the host's own testdata
// guest, which builds without the set.
var Cleanup = Set{
	Name: "cleanup",
	Desc: "cleanup overlay",
	Files: []File{
		{Rel: "testing/testing.go", Pins: []Pin{
			pin("82c63860ac61a0e028e6152ef96d7794a6373ec625e1efbc1870b2781a24bc1f", "go1.24.4"),
			pin("7ea0bc471a7d22b6757c68eca689efa0561a0610052545242d866d8039dd1781", "go1.25.0"),
			pin("bb48f8fd36ad46a7d67dfe720dd367a25cdac91739f568830d1b0863ae0255ce", "go1.26.10"),
			pin("8d2437cfdcfb82fd8807e5063783de1d50f70e589e80cad10e17d8ef23f724d9", "go1.27.0"),
			pin("27c59df1832eae458ab8d2d4b6a6252bbd1ea2a3001734910d1ce2decff16f81", "go1.27.3"),
		}},
		{Rel: "testing/mangosim_cleanup_wasip1.go"}, // added
		{Rel: "testing/mangosim_cleanup_other.go"},  // added
	},
	Imports: []string{"mangosim.cleanup_hold", "mangosim.cleanup_release", "mangosim.cleanup_set"},
	Detect:  []string{"mangosim.cleanup_set"},
	Fix:     fixCleanup,
}

const cleanupDesc = "cleanup overlay"

// cleanupAnchor is upstream testing/testing.go's TempDir cleanup closure, the
// whole block fixCleanup replaces: exactly one occurrence per pinned release.
const cleanupAnchor = "\t\t\tc.Cleanup(func() {\n" +
	"\t\t\t\tif err := removeAll(c.tempDir); err != nil {\n" +
	"\t\t\t\t\tc.Errorf(\"TempDir RemoveAll cleanup: %v\", err)\n" +
	"\t\t\t\t}\n" +
	"\t\t\t})\n"

// fixCleanup returns upstream testing/testing.go with src (the replacement
// block, _overlay/cleanup/testing/testing.go) put over the TempDir cleanup
// closure. It fails closed: a closure missing or present more than once, or a
// replacement that does not keep the closure's lines once each (the removal
// and upstream's error report among them) or opens no hold, is an error,
// never a guess.
func fixCleanup(rel string, upstream, src []byte) ([]byte, error) {
	if rel != "testing/testing.go" {
		return src, nil
	}
	fail := func(format string, a ...any) error {
		return fmt.Errorf("stdoverlay: %s: %s; build without the %s", rel, fmt.Sprintf(format, a...), cleanupDesc)
	}
	if n := bytes.Count(upstream, []byte(cleanupAnchor)); n != 1 {
		return nil, fail("%d TempDir cleanup closures, want 1", n)
	}
	if len(src) == 0 || src[len(src)-1] != '\n' {
		return nil, fail("the replacement does not end in a newline")
	}
	for _, line := range []string{
		"\t\t\tc.Cleanup(func() {\n",
		"\t\t\t\tif err := removeAll(c.tempDir); err != nil {\n",
		"\t\t\t\t\tc.Errorf(\"TempDir RemoveAll cleanup: %v\", err)\n",
		"\t\t\t\t}\n",
		"\t\t\t})\n",
	} {
		if n := bytes.Count(src, []byte(line)); n != 1 {
			return nil, fail("the replacement has %d lines %q, want 1 (the removal and the error report kept)", n, strings.TrimSuffix(line, "\n"))
		}
	}
	if !bytes.Contains(src, []byte("mangosimCleanupHold()")) || !bytes.Contains(src, []byte("mangosimCleanupRelease(")) {
		return nil, fail("the replacement opens no hold")
	}
	return bytes.Replace(upstream, []byte(cleanupAnchor), src, 1), nil
}
