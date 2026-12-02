package raftcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goldenUsage returns the usage line the flag help prints under the flag's
// own line: in Go's PrintDefaults output the line after "  -<flag> <type>".
func goldenUsage(t *testing.T, help, flag string) string {
	t.Helper()
	lines := strings.Split(help, "\n")
	for i, l := range lines {
		name := strings.TrimSpace(l)
		if (name == "-"+flag || strings.HasPrefix(name, "-"+flag+" ")) && i+1 < len(lines) {
			return strings.TrimSpace(lines[i+1])
		}
	}
	t.Fatalf("the help text has no -%s line:\n%s", flag, help)
	return ""
}

func readDoc(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The -enospc help says what the injector covers, and the pages that repeat
// it agree (review 1683 on #682: the help said "(writes, creates)", narrower
// than the injector). The sim help golden's -enospc usage is the source:
// docs/cli.md carries it verbatim on every -enospc bullet, and the
// c.Disk.ENOSPCProb row of docs/writing-tests.md names the call set in the
// same words (backticks aside). The set is where a drawn ENOSPC lands: the
// ops the -fs profile lets a full disk fail (disk/fault.go faultDrawn's
// space; disk/data.go WriteAt and Allocate, disk/name.go open, Mkdir, Rename).
func TestENOSPCDocsWording(t *testing.T) {
	set := []string{"a write or fallocate that needs a new block", "a mkdir", "a create or rename as the -fs profile lets a full disk fail them"}
	usage := goldenUsage(t, readDoc(t, "..", "..", "sim", "testdata", "help.txt"), "enospc")
	for _, s := range set {
		if !strings.Contains(usage, s) {
			t.Errorf("the -enospc usage must name %q, got %q", s, usage)
		}
	}
	if !strings.HasPrefix(usage, "per-op probability of an injected disk ENOSPC (") || !strings.HasSuffix(usage, ")") {
		t.Errorf("the -enospc usage must be the per-op probability, then the call set in one parenthetical, got %q", usage)
	}

	cli := readDoc(t, "..", "..", "docs", "cli.md")
	n := 0
	for _, l := range strings.Split(cli, "\n") {
		if got, ok := strings.CutPrefix(l, "- `-enospc float`: "); ok {
			n++
			if got != usage {
				t.Errorf("docs/cli.md: a -enospc bullet does not carry the help's usage verbatim:\n got %q\nwant %q", got, usage)
			}
		}
	}
	if n == 0 {
		t.Errorf("docs/cli.md has no `-enospc float` bullet")
	}

	row := ""
	for _, l := range strings.Split(readDoc(t, "..", "..", "docs", "writing-tests.md"), "\n") {
		if strings.HasPrefix(l, "| `c.Disk.ENOSPCProb` |") {
			row = strings.ReplaceAll(l, "`", "")
			break
		}
	}
	if row == "" {
		t.Fatal("docs/writing-tests.md has no c.Disk.ENOSPCProb row")
	}
	for _, s := range set {
		if !strings.Contains(row, s) {
			t.Errorf("docs/writing-tests.md: the c.Disk.ENOSPCProb row must name the set in the help's words %q, got %q", s, row)
		}
	}
}

// The Clock step row of the fault table in docs/concepts.md is one sentence
// (review 1683 on #682: one cell of about 400 bytes); its jump sizes and
// their effect are in the paragraph under the table. None of the facts the
// long cell held may be lost.
func TestClockStepRowShortFactsKept(t *testing.T) {
	lines := strings.Split(readDoc(t, "..", "..", "docs", "concepts.md"), "\n")
	i := -1
	for k, l := range lines {
		if strings.HasPrefix(l, "| Clock step |") {
			i = k
			break
		}
	}
	if i < 0 {
		t.Fatal("docs/concepts.md has no `| Clock step |` row")
	}
	cell, _ := strings.CutPrefix(lines[i], "| Clock step |")
	if !strings.HasSuffix(cell, " |") {
		t.Fatalf("the Clock step row must be a two-column row, got %q", lines[i])
	}
	cell = strings.TrimSuffix(cell, " |")
	if strings.Contains(cell, ". ") || !strings.HasSuffix(cell, ".") {
		t.Errorf("the Clock step cell must be one sentence, got %q", cell)
	}
	j := i + 1
	for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
		j++
	}
	if j >= len(lines) || strings.HasPrefix(lines[j], "|") {
		t.Fatalf("no paragraph under the fault table after the Clock step row (line %d)", i+1)
	}
	kept := cell + " " + lines[j] // what the row says, in the cell or in the paragraph under the table
	for _, fact := range []string{
		"monotonic clock jumps forward",
		"real-time clock jumps either way",
		"in one event",
		"A random fault draws the monotonic jump in [100 ms, 5 s)",
		"the real-time jump in [-1 h, +1 h)",
		"an explicit `host.ClockStep` takes any `Mono` >= 0",
		"A node blocked on a clock deadline (`time.Sleep`, a pending timer) wakes earlier by the monotonic jump",
		"the real-time jump moves no deadline",
	} {
		if !strings.Contains(kept, fact) {
			t.Errorf("the Clock step row and the paragraph under the table must keep the fact %q, got %q", fact, kept)
		}
	}
}
