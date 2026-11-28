package raftcmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// raftsim's flags start from sim.Defaults(): its -h lists every table flag
// with the default sim's help golden pins (sim/testdata/help.txt, generated
// from Register over Defaults), in the same order, between raftsim's own
// flags. A raftsim that registered the table over a zero RaftOptions would
// print -faults 0, -servers 0, no -torn default and so on.
func TestHelpShowsTableDefaults(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "sim", "testdata", "help.txt"))
	if err != nil {
		t.Fatal(err)
	}
	bin := goBuild(t, t.TempDir(), "mangosim", "./cmd/mangosim", false)
	out, err := exec.Command(bin, "raftsim", "-h").CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	got := strings.Split(string(out), "\n")
	i := 0
	for _, w := range strings.Split(strings.TrimRight(string(want), "\n"), "\n") {
		for i < len(got) && got[i] != w {
			i++
		}
		if i == len(got) {
			t.Fatalf("raftsim -h lacks (or misorders) the help golden's line %q; output:\n%s", w, out)
		}
		i++
	}
}
