package raftcmd

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
)

// -plan applies the plan's args, then the command line on top, with the
// command line parsed once. Through the binary and the real raft guest:
//   - -plan plus -faultpick on the command line is accepted and the pick fires
//     (the old code parsed the command line twice and refused it as "already
//     picked");
//   - the same op picked in the plan's args and on the command line is still
//     an error (a pick is never silently replaced);
//   - a scalar flag on the command line wins over the plan's args;
//   - the trace of the picked plan run replays identically (-replay applies
//     the plan and the trace's args once each too).
func TestPlanFaultpickOnCommandLine(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasm := goBuild(t, dir, "raft.wasm", "./raftguest", true)
	run := func(args ...string) (int, string) {
		b, err := exec.Command(bin, append([]string{"raftsim", "-wasm", wasm}, args...)...).CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(b)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(b)
	}
	plan := filepath.Join(dir, "faults.json")
	const fired = "disk fault n1:5 EIO"
	if rc, out := run("-seed", "1", "-faults", "0", "-eio", "0.002", "-stop", "6s", "-faultsout", plan); rc != 0 || strings.Contains(out, fired) {
		t.Fatalf("writing the plan: rc=%d, want 0 and no %q\n%s", rc, fired, out)
	}
	if rc, out := run("-plan", plan); rc != 0 || strings.Contains(out, fired) {
		t.Fatalf("plan alone: rc=%d, want 0 and no %q\n%s", rc, fired, out)
	}
	trace := filepath.Join(dir, "t.txt")
	rc, out := run("-plan", plan, "-faultpick", "n1:5=eio", "-trace", trace)
	if rc != 0 || !strings.Contains(out, fired) || strings.Contains(out, "already picked") {
		t.Fatalf("-plan with -faultpick: rc=%d, want 0 and %q\n%s", rc, fired, out)
	}
	if rc, out := run("-replay", trace); rc != 0 || !strings.Contains(out, "replay: trace identical") {
		t.Fatalf("replay of the picked plan run: rc=%d, want identical\n%s", rc, out)
	}
	// The command line wins for a scalar flag: -stop 1s ends the run before
	// the client starts (ops=0, vacuous, exit 2); the plan's own -stop is 6s.
	if rc, out := run("-plan", plan, "-stop", "1s"); rc != 2 || !strings.Contains(out, "vacuous") {
		t.Fatalf("-plan with -stop 1s: rc=%d, want the vacuous exit 2\n%s", rc, out)
	}
	// The same op picked twice (plan args and command line) is an error.
	picked := filepath.Join(dir, "picked.json")
	if rc, out := run("-seed", "1", "-faults", "0", "-stop", "6s", "-faultpick", "n1:5=eio", "-faultsout", picked); rc != 0 || !strings.Contains(out, fired) {
		t.Fatalf("writing the picked plan: rc=%d\n%s", rc, out)
	}
	if rc, out := run("-plan", picked); rc != 0 || !strings.Contains(out, fired) {
		t.Fatalf("plan with its own pick: rc=%d, want 0 and %q\n%s", rc, fired, out)
	}
	if rc, out := run("-plan", picked, "-faultpick", "n1:5=ok"); rc == 0 || !strings.Contains(out, "already picked") {
		t.Fatalf("same op in plan and command line: rc=%d, want an error naming \"already picked\"\n%s", rc, out)
	}
	// Both picks fire and no op is acknowledged: inconclusive (exit 2,
	// checker NoAckedOp), not a refusal of the second pick.
	if rc, out := run("-plan", picked, "-faultpick", "n2:9=eio"); rc != 2 || !strings.Contains(out, fired) || !strings.Contains(out, "INCONCLUSIVE: "+checker.NoAckedOp) {
		t.Fatalf("plan pick plus another on the command line: rc=%d, want both picks run, exit 2 with INCONCLUSIVE: %s\n%s", rc, checker.NoAckedOp, out)
	}
}
