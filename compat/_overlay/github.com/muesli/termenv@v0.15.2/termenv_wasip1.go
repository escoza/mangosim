//go:build wasip1

// Added to package termenv by mangosim's compat overlay
// (github.com/muesli/termenv); not part of the upstream distribution. A
// simulated node is a Linux machine, so ColorProfile below is this release's
// termenv_unix.go (byte for byte below the constraint, under the wasip1
// constraint; its body calls only isTTY and environ, which build for
// wasip1): the answer a Linux process gets, Ascii first when the output is
// not a terminal, then what GOOGLE_CLOUD_SHELL, COLORTERM and TERM say. Its
// TERM switch is narrower than v0.16.0's, which is why this release has its
// own overlay directory. The three functions after it are this release's
// termenv_other.go (js, plan9, aix), byte for byte below the constraint (the
// same bytes v0.16.0 pins): the defaults of a platform with no terminal to
// ask.

package termenv

import (
	"io"
	"strings"
)

// ColorProfile returns the supported color profile:
// Ascii, ANSI, ANSI256, or TrueColor.
func (o *Output) ColorProfile() Profile {
	if !o.isTTY() {
		return Ascii
	}

	if o.environ.Getenv("GOOGLE_CLOUD_SHELL") == "true" {
		return TrueColor
	}

	term := o.environ.Getenv("TERM")
	colorTerm := o.environ.Getenv("COLORTERM")

	switch strings.ToLower(colorTerm) {
	case "24bit":
		fallthrough
	case "truecolor":
		if strings.HasPrefix(term, "screen") {
			// tmux supports TrueColor, screen only ANSI256
			if o.environ.Getenv("TERM_PROGRAM") != "tmux" {
				return ANSI256
			}
		}
		return TrueColor
	case "yes":
		fallthrough
	case "true":
		return ANSI256
	}

	switch term {
	case "xterm-kitty", "wezterm":
		return TrueColor
	case "linux":
		return ANSI
	}

	if strings.Contains(term, "256color") {
		return ANSI256
	}
	if strings.Contains(term, "color") {
		return ANSI
	}
	if strings.Contains(term, "ansi") {
		return ANSI
	}

	return Ascii
}

func (o Output) foregroundColor() Color {
	// default gray
	return ANSIColor(7)
}

func (o Output) backgroundColor() Color {
	// default black
	return ANSIColor(0)
}

// EnableVirtualTerminalProcessing enables virtual terminal processing on
// Windows for w and returns a function that restores w to its previous state.
// On non-Windows platforms, or if w does not refer to a terminal, then it
// returns a non-nil no-op function and no error.
func EnableVirtualTerminalProcessing(w io.Writer) (func() error, error) {
	return func() error { return nil }, nil
}
