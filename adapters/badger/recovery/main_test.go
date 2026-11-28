// Package recovery holds the badger adapter's tests of recovery scenarios,
// such as an I/O error or a full disk followed by power loss.
package recovery

import (
	"testing"
	"time"

	"go.escoza.com/mangosim/host"

	"badgeradapter/internal/harness"
)

func TestMain(m *testing.M) { harness.Main(m) }

// The deadline starts after the compile: on a Compiler that has compiled
// nothing, Deadline compiles the guest, and the run under that deadline
// compiles nothing more (a Fast run takes the warm runtime from the pool).
// The checks are on the compile counts, not on the run's speed, so the
// deadline is generous: at one minute the run itself (about 15 s virtual)
// ran out of wall time on a loaded box.
func TestDeadlineStartsAfterCompile(t *testing.T) {
	c, err := host.NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	o := harness.Opts(t, 0, "")
	o.Compiler = c
	ctx, cancel := harness.Deadline(t, 5*time.Minute, o)
	defer cancel()
	warm := c.Compiles()
	if warm == 0 {
		t.Fatal("Deadline compiled nothing: the deadline would start before the compile")
	}
	o.Ctx = ctx
	harness.Run(t, 1, o)
	if n := c.Compiles(); n != warm {
		t.Fatalf("the run under the deadline compiled %d more times", n-warm)
	}
}
