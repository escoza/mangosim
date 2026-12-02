package compat_test

import (
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/compat"
)

// termGuest uses the X8 blocker 3 entries and the terminal packages that
// need none: speakeasy.Ask (the speakeasy entry), go-kit/log/term.IsTerminal
// (the go-kit/log entry), golang.org/x/term and mattn/go-isatty (their own
// fallback files for wasip1). moby/term needs the x/sys overlay's Termios
// flags (its term_unix.go and termios_unix.go build for wasip1): its
// IsTerminal and DisableEcho, the calls argoproj/argo-cd, crossplane/crossplane
// and gravitational/teleport reach, answer as isatty's does.
const termGuest = `package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/bgentry/speakeasy"
	kitterm "github.com/go-kit/log/term"
	"github.com/mattn/go-isatty"
	mobyterm "github.com/moby/term"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func main() {
	pw, err := speakeasy.FAsk(io.Discard, "password: ")
	fmt.Printf("T speakeasy pw=%q err=%q\n", pw, err)
	fmt.Printf("T kit=%v xterm=%v isatty=%v\n", kitterm.IsTerminal(os.Stdout), term.IsTerminal(1), isatty.IsTerminal(1))
	_, err = term.ReadPassword(0)
	fmt.Printf("T readpassword err=%v\n", err != nil)
	fd := os.Stdin.Fd()
	err = mobyterm.DisableEcho(fd, &mobyterm.State{})
	fmt.Printf("T moby=%v mobyecho=%v\n", mobyterm.IsTerminal(fd), errors.Is(err, unix.ENOTTY))
}
`

// TestTerminalEntriesUnderHost: built through compat.PrepareGuest (the path
// of mangosim build -o), the guest finds no terminal and no stty, and gets the
// errors upstream gives on a Linux machine without them; nothing succeeds.
func TestTerminalEntriesUnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module termprobe\n\ngo 1.24\n\nrequire (\n\tgithub.com/bgentry/speakeasy v0.2.0\n\tgithub.com/go-kit/log v0.2.1" +
			"\n\tgithub.com/mattn/go-isatty v0.0.20\n\tgithub.com/moby/term v0.5.2\n\tgolang.org/x/sys v0.49.0\n\tgolang.org/x/term v0.47.0\n)\n",
		"main.go": termGuest,
	})
	goRun(t, dir, "mod", "tidy")
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	if ap := pinned(p.Applied); p.Note != "" || len(ap) != 2 {
		t.Fatalf("PrepareGuest: note %q, applied %v, skipped %v", p.Note, ap, p.Skipped)
	}
	r := xsysRun(t, trimBuild(t, dir, p.Flags(), "."), 1)
	want := []string{
		`T speakeasy pw="" err="stty binary not found:\n\texec: \"stty\": executable file not found in $PATH"`,
		"T kit=false xterm=false isatty=false",
		"T readpassword err=true",
		"T moby=false mobyecho=true",
	}
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), r.Trace)
	}
}
