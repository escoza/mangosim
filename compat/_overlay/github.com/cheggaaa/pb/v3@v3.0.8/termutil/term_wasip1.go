// mangosim build overlay (compat, reach fix C): cheggaaa/pb v3.0.8 has a
// termutil file per OS (linux, the BSDs, Solaris, Windows, Plan 9, appengine)
// and none for wasip1, so term.go does not build: lockEcho, unlockEcho and
// unlockSignals have no definition. A simulated node has no terminal. This is
// upstream's answer where it has none to ask (term_appengine.go, MIT like the
// package): TerminalWidth fails with its error, "Not supported", and lockEcho
// fails the same way, so RawModeOn returns an error and never claims a raw
// mode it did not set. unlockSignals is term_x.go's list, which catchTerminate
// listens on only after a RawModeOn that succeeded. pb itself calls
// TerminalWidth alone (pb.go).

//go:build wasip1

package termutil

import (
	"errors"
	"os"
	"syscall"
)

var errNotSupported = errors.New("Not supported")

var unlockSignals = []os.Signal{
	os.Interrupt, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGKILL,
}

// TerminalWidth returns width of the terminal, which is not supported.
func TerminalWidth() (int, error) {
	return 0, errNotSupported
}

func lockEcho() error {
	return errNotSupported
}

func unlockEcho() error {
	return errNotSupported
}
