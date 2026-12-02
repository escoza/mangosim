package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime/debug"

	"go.escoza.com/mangosim/host"
)

// versionUsage is the one line `mangosim version` prints on -h, and on
// stderr with exit 2 for a flag it does not have or an argument.
const versionUsage = "usage: mangosim version  (no arguments; mangosim -version prints the same line)"

// versionCmd is `mangosim version`: it prints one line (versionLine) and
// returns 0, also for -h; a flag it does not have or any argument gets 2
// and the usage on stderr. `mangosim -version` (main) runs it too.
func versionCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, versionUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	bi, ok := debug.ReadBuildInfo()
	fmt.Fprintln(stdout, versionLine(host.BuildRev, bi, ok))
	return 0
}

// versionLine is the line `mangosim version` prints for a binary with the
// build info debug.ReadBuildInfo returned (ok false: none) and buildRev, the
// value linked into host.BuildRev ("" = nothing; a parameter, as in
// host.hostVersion, so no test writes the global):
// `mangosim <module version> <build revision> <go version> <GOOS>/<GOARCH>`.
// A fact the binary does not carry prints as a word and is no error:
// "(devel)" for the module version, "unknown" for the build revision (go
// run, a test binary) or the Go version.
func versionLine(buildRev string, bi *debug.BuildInfo, ok bool) string {
	t := reportToolOf(bi, ok)
	module, gov := t.ModuleVersion, t.Go
	if module == "" {
		module = "(devel)"
	}
	if gov == "" {
		gov = "unknown"
	}
	return fmt.Sprintf("mangosim %s %s %s %s/%s", module, buildRevision(buildRev, bi, ok), gov, t.OS, t.Arch)
}

// buildRevision names the build, the first source that is set, in the order
// of host.HostVersion: buildRev (the caller passes host.BuildRev), the version linked in with
// -ldflags "-X go.escoza.com/mangosim/host.BuildRev=<version>" (a release
// build: scripts/release_build.sh and the Dockerfile, which stamp no vcs
// facts), whole; else the vcs.revision Go stamped on the binary (ok false:
// it has no build info): its first 12 characters (a shorter one whole) and
// "+dirty" when vcs.modified is "true"; "unknown" without a vcs.revision.
func buildRevision(buildRev string, bi *debug.BuildInfo, ok bool) string {
	if buildRev != "" {
		return buildRev
	}
	var rev, modified string
	if ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				modified = s.Value
			}
		}
	}
	if rev == "" {
		return "unknown"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if modified == "true" {
		rev += "+dirty"
	}
	return rev
}
