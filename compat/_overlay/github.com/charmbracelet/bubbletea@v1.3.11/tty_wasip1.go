//go:build wasip1

// Added to package tea by mangosim's compat overlay
// (github.com/charmbracelet/bubbletea); not part of the upstream
// distribution. initInput and openInputTTY are upstream's tty_unix.go, byte
// for byte; suspendSupported and suspendProcess are upstream's
// tty_windows.go answer for a platform without the unix terminal (no
// suspend), and on the simulated node they are also right: nothing is a
// terminal (x/term's IsTerminal is false), so initInput does nothing, and
// opening /dev/tty fails with the open error, as it does on any machine
// without one.

package tea

import (
	"fmt"
	"os"

	"github.com/charmbracelet/x/term"
)

func (p *Program) initInput() (err error) {
	// Check if input is a terminal
	if f, ok := p.input.(term.File); ok && term.IsTerminal(f.Fd()) {
		p.ttyInput = f
		p.previousTtyInputState, err = term.MakeRaw(p.ttyInput.Fd())
		if err != nil {
			return fmt.Errorf("error entering raw mode: %w", err)
		}
	}

	if f, ok := p.output.(term.File); ok && term.IsTerminal(f.Fd()) {
		p.ttyOutput = f
	}

	return nil
}

func openInputTTY() (*os.File, error) {
	f, err := os.Open("/dev/tty")
	if err != nil {
		return nil, fmt.Errorf("could not open a new TTY: %w", err)
	}
	return f, nil
}

const suspendSupported = false

func suspendProcess() {}
