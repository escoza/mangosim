// Package linux holds the real-Linux grounding fixtures (testdata/*.json,
// one per row of docs/grounding.md marked M) and the tests that
// check them against the document.
package linux

import "embed"

// Fixtures is testdata/*.json embedded, so a sim test of another package
// (disk's TestGrounding_*) reads the fixtures also under mangosim exec,
// where only the test's own package directory is on the guest's disk.
//
//go:embed testdata/*.json
var Fixtures embed.FS
