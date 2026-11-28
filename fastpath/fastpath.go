// Package fastpath routes hot pure functions of a guest's standard library to
// native host code: SHA-256 block compression and CRC-32
// (IEEE and Castagnoli). It has two halves:
//
//   - the guest half, a `go build -overlay` of two standard-library files
//     (Write): crypto/internal/fips140/sha256's sha256block_noasm.go and
//     hash/crc32's crc32_otherarch.go. Each calls a mangosim.* wasm import for
//     inputs at or above a size threshold and keeps the upstream generic code
//     below it. Nothing else in the standard library changes. The sha256 of
//     the two upstream files, and of two more that the overlay relies on
//     (Deps), is checked first, so a Go release that edits any of them is
//     refused rather than mis-patched.
//   - the host half (SHA256.Block, CRC32Update), which host exports
//     as mangosim.sha256_block and mangosim.crc32_update.
//
// The host functions are pure: their result depends only on their
// arguments, never on host state, time, or CPU features (SHA-NI, AVX2 and
// the generic code give the same bits), so a guest built with the overlay
// produces the same trace as one built without it, only faster. A guest
// built with the overlay needs a host that exports the two imports
// (host does); without the overlay nothing changes.
//
// The guest half is the set stdoverlay.Fastpath: the overlay mechanics
// (pins, the overlay JSON, a shadow GOROOT for a toolchain beneath
// GOMODCACHE, which the go command refuses to overlay) live in
// stdoverlay, and Write, Files and Deps here are that set. A shadow
// GOROOT builds -trimpath output byte-identical to the real one
// (TestShadowGorootSameBytes).
//
// Measurements and thresholds: SPEC.md in this directory.
package fastpath

import (
	"bytes"
	"fmt"

	"go.escoza.com/mangosim/stdoverlay"
)

// File is one replaced or pinned standard-library file.
type File = stdoverlay.File

// Files are the replaced files (stdoverlay.Fastpath.Files).
var Files = stdoverlay.Fastpath.Files

// Deps are upstream files that are not replaced but whose contents the
// overlay and the host rely on, so they are pinned as well
// (stdoverlay.Fastpath.Deps, whose doc says why each one is pinned).
var Deps = stdoverlay.Fastpath.Deps

// Imports are the mangosim.* wasm imports the replaced files call
// ("mangosim.sha256_block"; stdoverlay.Fastpath.Imports, which TestPins checks
// against the sources). host exports each one and leaves them out of
// Config.SpinYield's call count (host/spinyield.go noSpinCount), so the
// overlay does not change a trace with the knob on.
var Imports = stdoverlay.Fastpath.Imports

// Build is what Write produced. Run Go (not whatever "go" is on PATH) with
// Env added to the environment and Flags added to `go build`:
//
//	env $Env GOOS=wasip1 GOARCH=wasm $Go build $Flags ...
type Build = stdoverlay.Build

// Options of Write.
type Options struct {
	Go     string   // go command (default "go" on PATH)
	Dir    string   // directory whose go.mod picks the toolchain (default ".")
	Env    []string // extra environment for the go command
	Shadow bool     // use a shadow GOROOT even if GOROOT is not under GOMODCACHE (tests)
	// HostMin, if non-zero, replaces the size threshold (bytes) of both
	// files, for measuring the host-call overhead (SPEC.md). 1 sends every
	// call to the host.
	HostMin int
}

const hostMinLine = "const hostMin = 64\n"

// Write writes the overlay under out (out/files, out/overlay.json and, if
// needed, out/goroot) for the toolchain that o.Go selects in o.Dir. It
// refuses (an error, nothing written) a toolchain in which any file of Files
// or Deps is not one of the pinned versions. It is stdoverlay.Write of the
// set stdoverlay.Fastpath, with HostMin applied through Options.Edit.
func Write(o Options, out string) (Build, error) {
	so := stdoverlay.Options{Go: o.Go, Dir: o.Dir, Env: o.Env, Shadow: o.Shadow}
	if o.HostMin != 0 {
		so.Edit = func(_ stdoverlay.Set, rel string, src []byte) ([]byte, error) {
			if !bytes.Contains(src, []byte(hostMinLine)) {
				return nil, fmt.Errorf("%s: no %q", rel, hostMinLine)
			}
			return bytes.Replace(src, []byte(hostMinLine), []byte(fmt.Sprintf("const hostMin = %d\n", o.HostMin)), 1), nil
		}
	}
	return stdoverlay.Write(so, out, stdoverlay.Fastpath)
}
