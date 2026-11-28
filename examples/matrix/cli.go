package matrix

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// cliEnv builds the mangosim CLI once and each guest once per -std set, into a
// private directory. The zero value is ready; Close removes the directory.
type cliEnv struct {
	mu       sync.Mutex        // guards the fields below
	dir      string            // private build directory, created on first use
	mangosim string            // path of the built mangosim binary, "" before the first build
	guests   map[string]string // guest + "\x00" + std -> wasm path
}

// moduleRoot is the mangosim module root: tests run in examples/matrix.
const moduleRoot = "../.."

func runIn(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Close removes the build directory.
func (e *cliEnv) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dir != "" {
		os.RemoveAll(e.dir)
		e.dir, e.mangosim, e.guests = "", "", nil
	}
}

// build returns the path of the wasm guest built with std, building the CLI
// first if it is not built yet.
func (e *cliEnv) build(guest, std string) (cli, wasm string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dir == "" {
		if e.dir, err = os.MkdirTemp("", "matrix-"); err != nil {
			return "", "", err
		}
		e.guests = map[string]string{}
	}
	if e.mangosim == "" {
		bin := filepath.Join(e.dir, "mangosim")
		if out, err := runIn(moduleRoot, "go", "build", "-o", bin, "./cmd/mangosim"); err != nil {
			return "", "", fmt.Errorf("go build ./cmd/mangosim: %w\n%s", err, out)
		}
		e.mangosim = bin
	}
	key := guest + "\x00" + std
	if w, ok := e.guests[key]; ok {
		return e.mangosim, w, nil
	}
	w := filepath.Join(e.dir, fmt.Sprintf("guest-%d.wasm", len(e.guests)))
	if out, err := runIn(moduleRoot, e.mangosim, "build", "-o", w, "-std", std, guest); err != nil {
		return "", "", fmt.Errorf("mangosim build -std %s %s: %w\n%s", std, guest, err, out)
	}
	e.guests[key] = w
	return e.mangosim, w, nil
}

var (
	cliSweepLine = regexp.MustCompile(`diverged=(\d+) \[([0-9 ]*)\]`)
	cliOneLine   = regexp.MustCompile(`trace_sha256=[0-9a-f]{64} .* diverged=(true|false)`)
)

// cliCounts runs the PathCLI arm of r over seeds 1..b (the CLI sweeps from 1,
// so r.Seeds[0] must be 1). It fails closed: output without the summary line
// is an error, not zero seeds.
func (e *cliEnv) cliCounts(r Row, arm Arm) (Counts, error) {
	spec := r.CLI
	std, flags := spec.Std, spec.Flags
	if arm == Off {
		std, flags = spec.OffStd, spec.OffFlags
	}
	cli, wasm, err := e.build(spec.Guest, std)
	if err != nil {
		return Counts{}, err
	}
	n := int(r.Seeds[1])
	args := append(cliBase(spec, wasm, arm), flags...)
	args = append(args, "-sweep", strconv.Itoa(n), "-j", "2")
	out, err := runIn(moduleRoot, cli, args...)
	if err != nil {
		return Counts{}, fmt.Errorf("mangosim %v: %w\n%s", args, err, out)
	}
	m := cliSweepLine.FindStringSubmatch(out)
	if m == nil {
		return Counts{}, fmt.Errorf("no sweep summary in output:\n%s", out)
	}
	c := Counts{Runs: n}
	for _, f := range strings.Fields(m[2]) {
		s, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return Counts{}, fmt.Errorf("sweep summary seed %q: %w", f, err)
		}
		c.Violating = append(c.Violating, s)
	}
	if want, _ := strconv.Atoi(m[1]); want != len(c.Violating) {
		return Counts{}, fmt.Errorf("summary says diverged=%d but lists %v", want, c.Violating)
	}
	return c, nil
}

// cliOne runs the on arm of r on one seed and reports whether it diverged.
func (e *cliEnv) cliOne(r Row, seed uint64) (bool, error) {
	spec := r.CLI
	cli, wasm, err := e.build(spec.Guest, spec.Std)
	if err != nil {
		return false, err
	}
	args := append(cliBase(spec, wasm, On), spec.Flags...)
	args = append(args, "-seed", strconv.FormatUint(seed, 10))
	out, err := runIn(moduleRoot, cli, args...)
	if err != nil {
		return false, fmt.Errorf("mangosim %v: %w\n%s", args, err, out)
	}
	m := cliOneLine.FindStringSubmatch(out)
	if m == nil {
		return false, fmt.Errorf("no run summary in output:\n%s", out)
	}
	return m[1] == "true", nil
}

// cliBase is the mangosim argv shared by every run of a row.
func cliBase(spec *CLISpec, wasm string, arm Arm) []string {
	a := []string{"-wasm", wasm, "-mode", "raw", "-nodes", strconv.Itoa(spec.Nodes), "-stop", spec.Stop, "-args", "-id {id}"}
	if arm == Fixed {
		a = append(a, spec.FixedArg)
	}
	return a
}
