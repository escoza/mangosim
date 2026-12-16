//go:build wasip1

// Added to package termenv by mangosim's compat overlay
// (github.com/muesli/termenv); not part of the upstream distribution. This
// is upstream's termenv_js.go (js), byte for byte below the constraint,
// under the wasip1 constraint: at this release the API is package-level
// functions, and js is the release's only answer for a platform with no
// unix terminal.

package termenv

func colorProfile() Profile {
	return ANSI256
}

func foregroundColor() Color {
	// default gray
	return ANSIColor(7)
}

func backgroundColor() Color {
	// default black
	return ANSIColor(0)
}
