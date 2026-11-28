// Package boundary is a docs companion for the `stable-fail` caveat of
// docs/troubleshooting.md: a test that compares times at an exact
// boundary passes natively, where time.Sleep(d) returns a little after its
// deadline, and fails on every seed under `go test -exec 'mangosim exec'`, where
// the virtual clock is exactly on the deadline when the sleep returns. It has
// no planted bug and no non-test code; the two tests in boundary_test.go are
// the whole point, and README.md quotes both runs.
package boundary
