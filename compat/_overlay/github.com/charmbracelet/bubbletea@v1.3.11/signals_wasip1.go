//go:build wasip1

// Added to package tea by mangosim's compat overlay
// (github.com/charmbracelet/bubbletea); not part of the upstream
// distribution. This is upstream's signals_windows.go shape (windows does
// not implement SIGWINCH), and on the simulated node it is also right: the
// host delivers no signals, so there is no resize to listen for.

package tea

// listenForResize is not available on wasip1 because the simulation does
// not deliver signals, SIGWINCH included.
func (p *Program) listenForResize(done chan struct{}) {
	close(done)
}
