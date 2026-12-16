package main

// The ignored-setting warning (docs/exec.md, "Settings this command ignores"):
// at the start of a run, mangosim exec prints one stderr line for every
// MANGOSIM_ name its environment holds that it does not use, and says so
// once. MANGOSIM_YIELD under `go test -exec 'mangosim exec'` was the case
// that cost two 500-seed sweeps: nothing reads it here, and nothing said so.
// The lines go to stderr before any run output, the way planGuest's
// warnings do, and they change no verdict, exit code, report field or trace.
// Which name warns how is envSetting.exec (envvars.go): the table is the one
// source, and TestEnvVars refuses a row that does not say.

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// execIgnoredMax is the most unused-setting lines execIgnoredEnv returns
// before its count line: a run with more says the rest in one line, not one
// each.
const execIgnoredMax = 5

// execEnvWord is the word every setting name starts with, before its
// underscore. The prefix itself is never held in a string literal: the
// setting scan refuses a literal that ends in an underscore (TestEnvVars
// reads it as the start of a name built at run time), so a name is matched by
// the word and the byte after it (execEnvName).
const execEnvWord = "MANGOSIM"

// execEnvName reports whether name is a MANGOSIM_ name: the word, an
// underscore, and at least one character after them.
func execEnvName(name string) bool {
	return strings.HasPrefix(name, execEnvWord) && len(name) > len(execEnvWord)+1 && name[len(execEnvWord)] == '_'
}

// execIgnoredDistance is the largest edit distance at which a known setting
// is offered as "did you mean" for an unknown name.
const execIgnoredDistance = 2

// execEnvRow is the envSettings row of name, or nil when the table has none.
// The table is sorted by name (TestEnvVars), so the lookup is binary.
func execEnvRow(name string) *envSetting {
	if i, ok := slices.BinarySearchFunc(envSettings, name, func(v envSetting, n string) int {
		return strings.Compare(v.name, n)
	}); ok {
		return &envSettings[i]
	}
	return nil
}

// execIgnoredEnv returns the warning lines for the MANGOSIM_ names of environ
// (NAME=VALUE strings, execEdge.environ) that mangosim exec does not use: one
// line per name, in name order, at most execIgnoredMax of them, then, only
// when names were left out, one line with how many. A name the table marks
// execReads or execQuiet never warns; execWarns warns as a setting of another
// command; execUnknown and every name off the table warn as unknown, with
// "did you mean" naming the setting exec reads that stands strictly nearer
// than every other and within execIgnoredDistance of it (execIgnoredSuggest).
// Each name warns once, however often environ repeats it. environ may be nil
// (a nil edge: nothing to enumerate), and the result is then nil.
func execIgnoredEnv(environ []string) []string {
	seen := map[string]bool{}
	var names []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !execEnvName(name) || seen[name] {
			continue
		}
		seen[name] = true
		row := execEnvRow(name)
		if row != nil && (row.exec == execReads || row.exec == execQuiet) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	var lines []string
	for i, name := range names {
		if i == execIgnoredMax {
			lines = append(lines, fmt.Sprintf("mangosim exec: warning: %d further unused %s_ names", len(names)-execIgnoredMax, execEnvWord))
			break
		}
		lines = append(lines, execIgnoredLine(name))
	}
	return lines
}

// execIgnoredLine is the warning line for one unused name: what it is (a
// setting of another command, or unknown here) and, for an unknown name, the
// near setting execIgnoredSuggest offers, if it offers one.
func execIgnoredLine(name string) string {
	if row := execEnvRow(name); row != nil && row.exec == execWarns {
		if row.instead != "" {
			return fmt.Sprintf("mangosim exec: warning: %s has no effect under mangosim exec (%s)", name, row.instead)
		}
		return fmt.Sprintf("mangosim exec: warning: %s has no effect under mangosim exec", name)
	}
	if mean := execIgnoredSuggest(name); mean != "" {
		return fmt.Sprintf("mangosim exec: warning: unknown setting %s (did you mean %s?)", name, mean)
	}
	return fmt.Sprintf("mangosim exec: warning: unknown setting %s", name)
}

// execIgnoredSuggest is the setting exec reads (execReads) that stands
// strictly nearer to name than every other, within execIgnoredDistance,
// ignoring letter case; "" when none is, or when two or more stand equally
// near (a guess between settings is no help: a seed range one edit from the
// lab probe's own name suggests the range, not the mode two edits away).
func execIgnoredSuggest(name string) string {
	best := execIgnoredDistance + 1
	found, n := "", 0
	for i := range envSettings {
		v := &envSettings[i]
		if v.exec != execReads {
			continue
		}
		if d := execEnvDistance(name, v.name); d < best {
			best, found, n = d, v.name, 1
		} else if d == best && best <= execIgnoredDistance {
			n++
		}
	}
	if n == 1 && best <= execIgnoredDistance {
		return found
	}
	return ""
}

// execEnvDistance is the edit distance of two MANGOSIM_ names, case-folded:
// the smallest number of single-letter insertions, deletions and
// substitutions that turns a into b. It stops after execIgnoredDistance and
// returns execIgnoredDistance+1 past it, so a near-miss test stays cheap.
func execEnvDistance(a, b string) int {
	a, b = strings.ToUpper(a), strings.ToUpper(b)
	// One row of the Levenshtein table at a time; the budget never lets a
	// suffix gap exceed execIgnoredDistance, so only that much of either
	// string's tail can matter.
	const fail = execIgnoredDistance + 1
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > execIgnoredDistance {
		return fail
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		best := cur[0]
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			best = min(best, cur[j])
		}
		if best > execIgnoredDistance {
			return fail
		}
		prev = cur
	}
	return min(prev[len(b)], fail)
}

// warnIgnoredEnv prints the ignored-setting lines (execIgnoredEnv) for the
// process's environment, each on its own line. It is called by the two exec
// paths that run tests, the checked path and the worker's, once each, before
// anything else is written, so the lines stand ahead of every run output and
// never inside it. e carries the environment; a nil edge, or one with no
// environment (an embedded runner), prints nothing.
func warnIgnoredEnv(e *execEdge, stderr io.Writer) {
	if e == nil {
		return
	}
	environ := []string(nil)
	if e.environ != nil {
		environ = e.environ()
	}
	for _, line := range execIgnoredEnv(environ) {
		fmt.Fprintln(stderr, line)
	}
}
