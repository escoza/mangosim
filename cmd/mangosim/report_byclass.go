package main

// mangosim report -by-class (report.go's second mode): read the report a
// mangosim exec run wrote (report.json, or the exec out directory holding
// it) and print that run's failures by class and reason, one block per class
// of every test that is not a stable pass, the class with the most seeds
// first. It reads, prints and writes nothing else: no replay, no bundle, no
// report file.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// reportJSONPath is the report.json path the -by-class argument names: arg
// itself when it is a file, else report.json inside it. A directory that
// holds none is an error naming it, so a MANGOSIM_OUT root (whose report
// directories are per package) is refused, not guessed.
func reportJSONPath(arg string) (string, error) {
	fi, err := os.Stat(arg)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return arg, nil
	}
	p := filepath.Join(arg, "report.json")
	if fi, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("%s holds no report.json; give the report file, or the exec out directory of one package (<MANGOSIM_OUT>/<package import path>)", arg)
	} else if fi.IsDir() {
		return "", fmt.Errorf("%s is a directory", p)
	}
	return p, nil
}

// readExecReport reads the exec report at path. A file that is not valid
// JSON, or one without a package name (not what mangosim exec writes), is an
// error: the summary fails closed on a foreign file instead of printing an
// empty one (seedExitClass's rule for an unknown seed, one level up).
func readExecReport(path string) (*execReport, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rep execReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return nil, fmt.Errorf("%s is not a mangosim exec report: %w", path, err)
	}
	if rep.Package == "" {
		return nil, fmt.Errorf("%s has no package field: not a mangosim exec report", path)
	}
	return &rep, nil
}

// byClassBlock is one printed block: every seed of one class that a test's
// run has, pass never among them, and the replay command of the first of
// them that recorded one.
type byClassBlock struct {
	test   string   // the test's display name ("(whole binary)" for a whole-binary run)
	class  string   // the seed class the block's seeds share
	reason string   // the first seed's reason, as the roll-up's first() takes one; "" when the class records none
	n      int      // how many seeds of the test this class has
	total  int      // how many seeds the test ran
	seeds  []uint64 // the block's seeds, ascending
	replay string   // the replay command of the first seed of the class that recorded one; "" when none did (no trace was written)
}

// reportByClass is report's -by-class mode: reportFlags validated the
// arguments (reportRun dispatches on byClass), so this only reads and
// prints. It returns 0 when the report was read and printed, 2 otherwise.
func reportByClass(a *reportArgs, stdout, stderr io.Writer) int {
	path, err := reportJSONPath(a.rest[0])
	if err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	rep, err := readExecReport(path)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim report: %v\n", err)
		return 2
	}
	printByClass(stdout, rep)
	return 0
}

// printByClass writes the summary: one head line naming the package, the
// run's exit and how many tests are not a stable pass, then one block per
// class of those tests, largest class first (ties by test, then class name).
// A stable pass prints nothing, and a run that ran no test names why instead
// of the count. The report holds no output lines (execRecord keeps none), so
// a block cannot show its seed's failing line; it shows what the report
// holds: the class, the reason, the seeds and a replay command.
func printByClass(w io.Writer, rep *execReport) {
	if rep.Unsupported != "" {
		fmt.Fprintf(w, "mangosim report: %s: no test ran: %s, exit %d\n", rep.Package, rep.Unsupported, rep.Exit)
		return
	}
	var blocks []byClassBlock
	notPass := 0
	for _, t := range rep.Tests {
		if t.Rollup == rollStablePass {
			continue
		}
		notPass++
		blocks = append(blocks, byClassBlocks(&t)...)
	}
	if len(rep.Tests) == 0 {
		fmt.Fprintf(w, "mangosim report: %s: no tests in the report, exit %d\n", rep.Package, rep.Exit)
		return
	}
	fmt.Fprintf(w, "mangosim report: %s: %d of %d tests not stable-pass, exit %d\n", rep.Package, notPass, len(rep.Tests), rep.Exit)
	// Largest first, so the class to look at first is at the top; the
	// tie-breaks keep the order a function of the report alone.
	sort.Slice(blocks, func(i, j int) bool {
		if blocks[i].n != blocks[j].n {
			return blocks[i].n > blocks[j].n
		}
		if blocks[i].test != blocks[j].test {
			return blocks[i].test < blocks[j].test
		}
		return blocks[i].class < blocks[j].class
	})
	for _, b := range blocks {
		fmt.Fprintf(w, "mangosim report:   %s %s: %d of %d seeds", b.class, b.test, b.n, b.total)
		if b.reason != "" {
			fmt.Fprintf(w, ": %s", b.reason)
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "mangosim report:     seeds: %s\n", seedList(b.seeds))
		if b.replay == "" {
			fmt.Fprintln(w, "mangosim report:     replay: none (the class's runs wrote no trace)")
			continue
		}
		fmt.Fprintf(w, "mangosim report:     replay: %s\n", b.replay)
	}
}

// byClassBlocks is one block per seed class of test t that is not a pass,
// in the order the seeds name them first. A class this build does not know
// is a block like any other: seedExitClass counts an unknown seed
// inconclusive, so dropping it would hide what the run recorded.
func byClassBlocks(t *execTest) []byClassBlock {
	var out []byClassBlock
	var classes []string
	for _, r := range t.Seeds {
		if r.Class == clsPass || slices.Contains(classes, r.Class) {
			continue
		}
		classes = append(classes, r.Class)
		b := byClassBlock{test: t.Name, class: r.Class, total: len(t.Seeds)}
		// The records in the class's own order, by seed: the reason and the
		// replay are the lowest seed's (the seed the block's list starts
		// with, and the first of the class that recorded a replay),
		// whatever order the report's records came in.
		var rs []execRecord
		for _, r := range t.Seeds {
			if r.Class == b.class {
				rs = append(rs, r)
			}
		}
		sort.Slice(rs, func(i, j int) bool { return rs[i].Seed < rs[j].Seed })
		for i, r := range rs {
			b.seeds = append(b.seeds, r.Seed)
			b.n++
			if i == 0 {
				b.reason = r.Reason
			}
			if b.replay == "" && r.Replay != "" {
				b.replay = r.Replay
			}
		}
		out = append(out, b)
	}
	return out
}
