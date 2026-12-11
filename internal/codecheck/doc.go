// Package codecheck holds parse-only repository checks, run as ordinary
// tests, each ratcheted by a baseline file here:
//
//   - fieldcomments_test.go: every struct field has a comment (C1-C3),
//     baseline fieldcomments_baseline.txt.
//   - specs_test.go: the spec pilot listed in spec_pilot.txt (D1, D4, B3,
//     A3): sections present, Covers entries declared, exported surface
//     covered (baseline spec_covers_baseline.txt), registries tested.
//   - concretedeps_test.go: concrete cross-package dependencies (B1, B4),
//     baseline concrete_deps_baseline.txt, one "# why:" reason per line. A
//     data record (a type that passes shape rule S: its field types,
//     resolved at any depth through the module's named types, reach no
//     unexported field and no chan, func, interface, sync or sync/atomic
//     type; other standard-library and outside types are opaque) is listed
//     once in
//     concrete_deps_records.txt, and a stable declaration of
//     docs/compatibility.md is exempt; edges to either do not count. Rows
//     with a public package on either side are a closed table.
//   - deadcode_test.go: functions no main or no test reaches, found by a
//     pinned deadcode (B3): deadcode_allow.txt, one "# why:" reason per
//     line, and the generated deadcode_nomain_baseline.txt (keys only).
//   - thirdparty_test.go: third_party/README.md classifies exactly the
//     overlay files (derived with a Copyright or SPDX line, derived without
//     one, or mangosim's own), each row's licence is its directory's, every
//     directory is named and holds a LICENSE, NOTICEs and the MPL Exhibit A
//     list match. No baseline: the README is the allowlist.
//
// The first three parse only and need no build. deadcode_test.go builds: it
// builds golang.org/x/tools/cmd/deadcode at a pinned version with `go build
// -o` into a temporary directory, from the module cache first and from the
// network only when the cache lacks the tool, then loads the packages of
// every module of the tree.
//
// Every other file here is named by its kind (*_baseline.txt,
// *_records.txt, *_allow.txt) or is in keepFiles
// (TestBaselineFilesClassified). lint.sh runs them. Regenerate a baseline
// only to record a deliberate change: go test ./internal/codecheck -run
// <TestName> -update.
package codecheck
