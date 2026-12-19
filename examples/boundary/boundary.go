// Package boundary is a docs companion for the `stable-fail` caveat of
// docs/troubleshooting.md: a test that compares times at an exact boundary
// passes natively, where time.Sleep(d) returns a little after its deadline,
// and fails on every seed under
// `MANGOSIM_CLOCK_STEP=0 MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0 go test -exec
// 'mangosim exec'`, where the virtual clock reads the same twice — the disk
// frozen with the step, since the mtime test's rewrite is a write whose
// default latency moves the clock. At the exec default every clock read is a
// step (1ns) later than the one before, and the same tests pass there. It has no
// planted bug and no non-test code; the five tests in boundary_test.go are
// the whole point, and README.md quotes both runs.
package boundary
