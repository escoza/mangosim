package main

import (
	"strings"

	"go.escoza.com/mangosim/host"
)

// noExecHint is the report's hint for a test binary built without the exec
// set whose failing output shows os/exec failing the way the stock wasip1
// library does.
const noExecHint = `std overlay: none for os/exec; build the test binary with eval "$(mangosim env)" so that exec.Command runs child guests`

// looksLikeNoExec reports whether the output of a non-passing run has a
// stock wasip1 os/exec failure: lookPath finds nothing ("exec: x:
// executable file not found in $PATH"), or StartProcess is ENOSYS
// ("fork/exec x: function not implemented").
func looksLikeNoExec(out []string) bool {
	for _, l := range out {
		if strings.Contains(l, "executable file not found in $PATH") ||
			(strings.Contains(l, "fork/exec ") && strings.Contains(l, "function not implemented")) {
			return true
		}
	}
	return false
}

// selfMarker is the content of /mangosim/self.wasm on the simulated disk. The
// host never reads it: a spawn of host.SelfExe runs the parent's own module.
// The file only has to exist so that exec.LookPath (a stat on the simulated
// disk) finds the path os.Args[0] names.
const selfMarker = "mangosim exec: the test binary itself (host.SelfExe); the host runs the parent's own module for this path\n"

// execSelf is what a test binary that can spawn child guests (built with
// the stdoverlay exec set: it imports mangosim.proc_spawn) needs from the run:
// argv[0] = host.SelfExe, so that exec.Command(os.Args[0], ...) is the Go
// helper-process pattern, and the marker file for it, after the package
// files so their inode numbers are those of a run without it. A binary
// without the set gets argv[0] "guest" and no marker, as before X5, so its
// traces are byte-identical. mangosim exec and mangosim replay both call it, so
// a replay runs the same configuration as the run.
func execSelf(imp map[string]bool, files []host.File) (argv0 string, out []host.File) {
	if !hasExecSet(imp) {
		return "", files
	}
	out = append(append([]host.File(nil), files...),
		host.File{Path: "/mangosim", Dir: true},
		host.File{Path: host.SelfExe, Data: []byte(selfMarker)})
	return host.SelfExe, out
}
