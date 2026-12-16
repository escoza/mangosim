package compat_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
)

// termlibGuest calls the three libraries the 2026-12-16 terminal round
// serves, at their newest pinned versions, and prints one line per answer.
// It runs with TERM set, as a program on a machine whose terminal type is
// configured, and under the host its stdout is not a terminal and no
// clipboard tool exists on the disk, so every answer is the library's own
// no-terminal or no-clipboard one; the same program pins the overlay files'
// exported shape (the X7 build gate is what holds the older two versions of
// each library).
const termlibGuest = `package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"
)

type quitModel struct{}

func (quitModel) Init() tea.Cmd { return tea.Quit }
func (quitModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return quitModel{}, tea.Quit }
func (quitModel) View() string { return "" }

func main() {
	s, err := clipboard.ReadAll()
	fmt.Printf("T clipboard read empty=%v unsupported=%v flag=%v\n", s == "", strings.Contains(fmt.Sprint(err), "No clipboard utilities"), clipboard.Unsupported)
	err = clipboard.WriteAll("x")
	fmt.Printf("T clipboard write unsupported=%v flag=%v\n", strings.Contains(fmt.Sprint(err), "No clipboard utilities"), clipboard.Unsupported)

	o := termenv.NewOutput(os.Stdout)
	noop, verr := termenv.EnableVirtualTerminalProcessing(io.Discard)
	p := o.ColorProfile()
	fmt.Printf("T termenv profile=%v env=%v fg=%v bg=%v vtp=%v err=%v styled=%v\n",
		p == termenv.Ascii,
		o.EnvColorProfile() == termenv.Ascii,
		o.ForegroundColor() != nil,
		o.BackgroundColor() != nil,
		noop != nil && noop() == nil, verr == nil,
		!strings.Contains(p.String("x").Foreground(termenv.ANSIColor(7)).String(), "\x1b"))

	t := tea.NewProgram(quitModel{}, tea.WithOutput(io.Discard))
	m, err := t.Run()
	fmt.Printf("T bubbletea initial-model=%v tty=%v err=%v\n", m == tea.Model(quitModel{}),
		strings.Contains(fmt.Sprint(err), "could not open a new TTY"), err != nil)
}
`

// termlibRun runs the built guest under the host with TERM set: a terminal
// type is configured, but the output is not a terminal, so the colour
// profile must come from termenv's isTTY check, not from the environment.
func termlibRun(t *testing.T, wasm []byte) *host.Result {
	t.Helper()
	cfg := host.Config{RunSpec: host.RunSpec{Seed: 1, Nodes: 1, StopAt: 1500 * time.Millisecond,
		Net: host.DefaultNet(), Env: []string{"TERM=xterm-256color"}}}
	r, err := host.Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestTerminalLibrariesUnderHost: built through compat.PrepareGuest (the path
// of mangosim build -o), the guest reads and writes no clipboard, sees the
// no-terminal colour profile although TERM says colour, and a bubbletea
// program reports the no-terminal error beside its initial model: every answer is
// upstream's own for such a machine, and nothing succeeds that did not
// happen.
func TestTerminalLibrariesUnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module termlibprobe\n\ngo 1.24\n\nrequire (\n\tgithub.com/atotto/clipboard v0.1.4\n\tgithub.com/charmbracelet/bubbletea v1.3.11" +
			"\n\tgithub.com/muesli/termenv v0.16.0\n)\n",
		"main.go": termlibGuest,
	})
	goRun(t, dir, "mod", "tidy")
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	// The build list also carries golang.org/x/sys (any-version entry), the
	// three libraries' shared dependency.
	if p.Note != "" || len(appliedOf(p, "github.com/atotto/clipboard")) != 1 ||
		len(appliedOf(p, "github.com/muesli/termenv")) != 1 || len(appliedOf(p, "github.com/charmbracelet/bubbletea")) != 1 {
		t.Fatalf("PrepareGuest: note %q, applied %v, skipped %v", p.Note, p.Applied, p.Skipped)
	}
	r := termlibRun(t, trimBuild(t, dir, p.Flags(), "."))
	want := []string{
		"T clipboard read empty=true unsupported=true flag=true",
		"T clipboard write unsupported=true flag=true",
		"T termenv profile=true env=true fg=true bg=true vtp=true err=true styled=true",
		"T bubbletea initial-model=true tty=true err=true",
	}
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), r.Trace)
	}
}

// termenvV011Guest is the package-level API of termenv v0.11.0, the release
// whose overlay needs no isTTY of its own: upstream's ColorProfile checks
// isTTY before it calls the overlay's colorProfile. Under the host, with a
// TERM set and a stdout that is not a terminal, the answer is Ascii all the
// same, and the colour the Ascii profile converts to is the plain NoColor.
const termenvV011Guest = `package main

import (
	"fmt"

	"github.com/muesli/termenv"
)

func main() {
	p := termenv.ColorProfile()
	fmt.Printf("T termenv011 profile=%v env=%v fgplain=%v\n",
		p == termenv.Ascii,
		termenv.EnvColorProfile() == termenv.Ascii,
		p.Convert(termenv.ANSIColor(7)).Sequence(false) == "")
}
`

// TestTermenvV011UnderHost: the package-level API at v0.11.0 under the host,
// with the same TERM set and no terminal, as TestTerminalLibrariesUnderHost
// has for the method API of v0.16.0.
func TestTermenvV011UnderHost(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module termenv011\n\ngo 1.24\n\nrequire github.com/muesli/termenv v0.11.0\n",
		"main.go": termenvV011Guest,
	})
	goRun(t, dir, "mod", "tidy")
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	if p.Note != "" || len(appliedOf(p, "github.com/muesli/termenv")) != 1 {
		t.Fatalf("PrepareGuest: note %q, applied %v, skipped %v", p.Note, p.Applied, p.Skipped)
	}
	r := termlibRun(t, trimBuild(t, dir, p.Flags(), "."))
	want := []string{
		"T termenv011 profile=true env=true fgplain=true",
	}
	if got := xsysLines(r.Trace); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), r.Trace)
	}
}

// The pins of the terminal round, per family: the upstream file each entry
// mirrors and its sha256, asserted independently of Modules, the way
// TestAzblobPin does. A pin removed or moved to another file or version
// refuses the overlay with a note naming the file.
var termlibPins = []struct {
	path, ver, share string            // share is the version whose overlay directory holds the files
	pin              map[string]string // upstream relative path -> sha256
}{
	{"github.com/atotto/clipboard", "v0.1.4", "",
		map[string]string{"clipboard_unix.go": "c3c123edf5697462020b0c4fb8613657f36824d3bbb7f49d307de20b12f99f4a"}},
	{"github.com/atotto/clipboard", "v0.1.3", "v0.1.4",
		map[string]string{"clipboard_unix.go": "0a68f34fa3287385c7a2a4cdd72aec45a46e3d4d0f28c983f39dcd75d648c268"}},
	{"github.com/atotto/clipboard", "v0.1.2", "v0.1.4",
		map[string]string{"clipboard_unix.go": "0a68f34fa3287385c7a2a4cdd72aec45a46e3d4d0f28c983f39dcd75d648c268"}},
	{"github.com/muesli/termenv", "v0.16.0", "",
		map[string]string{"termenv_other.go": "588465e5e4d62a40d7ff6f9911149bb95f17d07a5079fd6935647508493e4146",
			"termenv_unix.go": "839457e5779118df7a919a7c5067e91f98e81f9f08b7fd482e31aabbb8f3a3a9"}},
	{"github.com/muesli/termenv", "v0.15.2", "",
		map[string]string{"termenv_other.go": "588465e5e4d62a40d7ff6f9911149bb95f17d07a5079fd6935647508493e4146",
			"termenv_unix.go": "4697812c96f426c8c41ef8a51f8b088b364368707e3c2e4f40cab50f0ae77189"}},
	{"github.com/muesli/termenv", "v0.11.0", "",
		map[string]string{"termenv_js.go": "af57f729ad1ee9ce79a0a4e852cfaeb3766e87f8fa33d8564cf17d210a91befb"}},
	{"github.com/charmbracelet/bubbletea", "v1.3.11", "",
		map[string]string{"tty_unix.go": "1206fdac0fc2d6940ec957f4c530638df2b6611de4a123cfdb99375bd7545f3f",
			"signals_unix.go": "3954426922ae0a399a29769ed8e85ace7c451f33bb835b7009336ed086e65bf3"}},
	{"github.com/charmbracelet/bubbletea", "v1.1.0", "v1.3.11",
		map[string]string{"tty_unix.go": "1206fdac0fc2d6940ec957f4c530638df2b6611de4a123cfdb99375bd7545f3f",
			"signals_unix.go": "3954426922ae0a399a29769ed8e85ace7c451f33bb835b7009336ed086e65bf3"}},
	{"github.com/charmbracelet/bubbletea", "v1.0.0", "v1.3.11",
		map[string]string{"tty_unix.go": "1206fdac0fc2d6940ec957f4c530638df2b6611de4a123cfdb99375bd7545f3f",
			"signals_unix.go": "3954426922ae0a399a29769ed8e85ace7c451f33bb835b7009336ed086e65bf3"}},
}

// TestTermlibPins: every terminal-round entry pins exactly the file its
// overlay mirrors, at the bytes of its own release, and a wrong sha refuses
// the overlay instead of patching upstream.
func TestTermlibPins(t *testing.T) {
	for _, c := range termlibPins {
		t.Run(c.path+"@"+c.ver, func(t *testing.T) {
			i := pebbleEntry(t, c.path, c.ver)
			saved := compat.Modules[i]
			if !slices.Equal(saved.Add, termlibAdd(c.path)) || saved.Share != c.share {
				t.Fatalf("entry: add %v share %q, want add %v share %q", saved.Add, saved.Share, termlibAdd(c.path), c.share)
			}
			if !maps.Equal(saved.Pin, c.pin) {
				t.Fatalf("pin = %v, want %v", saved.Pin, c.pin)
			}
			dir := x7Module(t, c.path, c.ver, c.path)
			bad := saved
			bad.Pin = map[string]string{}
			for f := range c.pin {
				bad.Pin[f] = strings.Repeat("0", 64)
			}
			compat.Modules[i] = bad
			defer func() { compat.Modules[i] = saved }()

			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if len(appliedOf(p, c.path)) != 0 || !strings.Contains(p.Note, "upstream sha256") {
				t.Errorf("wrong sha: applied %d, note %q", len(appliedOf(p, c.path)), p.Note)
			}
		})
	}
}

// TestTermlibMutants plants one wrong version of each behaviour the
// terminal-round entries claim and shows the guest run that holds the honest
// overlay failing on it: a ColorProfile that answers from the environment
// without the isTTY check — the pre-fix answer, colour codes for a program
// whose output is not a terminal — and a clipboard that leaves Unsupported
// false.
func TestTermlibMutants(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads and builds third-party modules for wasip1")
	}
	for _, c := range []struct {
		name, file, old, new, wantRow string // wantRow: the honest overlay's own line
	}{
		{"termenv-profile-ignores-tty",
			"_overlay/github.com/muesli/termenv@v0.16.0/termenv_wasip1.go",
			"func (o *Output) ColorProfile() Profile {\n\tif !o.isTTY() {\n\t\treturn Ascii\n\t}\n",
			"func (o *Output) ColorProfile() Profile {\n",
			"T termenv profile=true env=true fg=true bg=true vtp=true err=true styled=true"},
		{"clipboard-unsupported-stays-false",
			"_overlay/github.com/atotto/clipboard@v0.1.4/clipboard_wasip1.go",
			"func init() {\n\tUnsupported = true\n}\n",
			"",
			"T clipboard read empty=true unsupported=true flag=true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			src, err := os.ReadFile(c.file)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(src), c.old) {
				t.Fatalf("plant %s: no single %q in %s", c.name, c.old, c.file)
			}
			compat.WithOverlayFiles(t, fstest.MapFS{
				c.file: &fstest.MapFile{Data: []byte(strings.Replace(string(src), c.old, c.new, 1))},
			})
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"go.mod": "module termlibprobe\n\ngo 1.24\n\nrequire (\n\tgithub.com/atotto/clipboard v0.1.4\n\tgithub.com/charmbracelet/bubbletea v1.3.11" +
					"\n\tgithub.com/muesli/termenv v0.16.0\n)\n",
				"main.go": termlibGuest,
			})
			goRun(t, dir, "mod", "tidy")
			p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
			if p.Note != "" {
				t.Fatalf("PrepareGuest: %+v", p)
			}
			r := termlibRun(t, trimBuild(t, dir, p.Flags(), "."))
			got := xsysLines(r.Trace)
			if slices.Contains(got, c.wantRow) {
				t.Fatalf("mutant %s survived: %q still holds: lines %q", c.name, c.wantRow, got)
			}
		})
	}
}

// termlibAdd is the overlay file list of a terminal-round entry, what the
// table in X7.md says each adds.
func termlibAdd(path string) []string {
	switch path {
	case "github.com/atotto/clipboard":
		return []string{"clipboard_wasip1.go"}
	case "github.com/muesli/termenv":
		return []string{"termenv_wasip1.go"}
	}
	return []string{"tty_wasip1.go", "signals_wasip1.go"}
}
