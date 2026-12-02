package raftcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"
)

// rewriteHeader writes a copy of the trace file src to dst with its header
// JSON changed by edit (the body, and so trace_sha256, unchanged).
func rewriteHeader(t *testing.T, src, dst string, edit func(map[string]any)) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "# mangosim-trace-header "
	line, body, _ := bytes.Cut(b, []byte("\n"))
	var h map[string]any
	if err := json.Unmarshal(bytes.TrimPrefix(line, []byte(prefix)), &h); err != nil {
		t.Fatal(err)
	}
	edit(h)
	j, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, append(append([]byte(prefix), append(j, '\n')...), body...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dropModelFlags removes -fs and -fsyncerr (and their values) from args.
func dropModelFlags(args []any) []any {
	var out []any
	for i := 0; i < len(args); i++ {
		if s, _ := args[i].(string); s == "-fs" || s == "-fsyncerr" {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// raftsim -replay through the binary and the real raft guest, on a faulted
// run that is sensitive to the disk model (the PR0 pre-flip recipe): the
// replay seeds the model from the header before the recorded args (absent =
// strict), a model flag in the recorded args wins over the header (and a
// header that then disagrees is refused), and a -fs/-fsyncerr given on the
// replay's own command line is refused unless it names the model the replay
// runs.
func TestRaftsimReplayDiskModel(t *testing.T) {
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
	// A run that acknowledged no op exits 2, inconclusive (checker
	// NoAckedOp), not refused: a replay of it is still judged by identity.
	replayed := func(rc int, out string) bool {
		return rc <= 1 || rc == 2 && strings.Contains(out, "INCONCLUSIVE: "+checker.NoAckedOp)
	}
	rec := []string{"-seed", "2", "-stop", "12s", "-faults", "10", "-eio", "0.25", "-restart-on-exit", "-mix", "powerall=3,kill=3"}
	linux, plan := filepath.Join(dir, "linux.txt"), filepath.Join(dir, "plan.json")
	if rc, out := run(append(slices.Clone(rec), "-fs", "ext4", "-fsyncerr", "linux", "-trace", linux, "-faultsout", plan)...); !replayed(rc, out) {
		t.Fatalf("recording under ext4+linux: rc %d\n%s", rc, out)
	}
	// The strict model is the non-default one (WP4: the default is
	// ext4+linux), so it is named on the command line.
	strict := filepath.Join(dir, "strict.txt")
	if rc, out := run(append(slices.Clone(rec), "-fs", "posix", "-fsyncerr", "posix", "-trace", strict)...); !replayed(rc, out) {
		t.Fatalf("recording under strict: rc %d\n%s", rc, out)
	}
	a, _ := os.ReadFile(linux)
	b, _ := os.ReadFile(strict)
	if _, la, _ := bytes.Cut(a, []byte("\n")); bytes.Equal(la, func() []byte { _, lb, _ := bytes.Cut(b, []byte("\n")); return lb }()) {
		t.Fatal("the run is not sensitive to the disk model: the test cannot tell the models apart")
	}
	if !strings.Contains(string(a[:bytes.IndexByte(a, '\n')]), `"disk":"ext4+linux"`) {
		t.Fatalf("the ext4+linux trace's header does not record its model:\n%s", a[:bytes.IndexByte(a, '\n')])
	}
	if !strings.Contains(string(b[:bytes.IndexByte(b, '\n')]), `"disk":"posix+posix"`) {
		t.Fatalf("the strict trace's header does not record its model:\n%s", b[:bytes.IndexByte(b, '\n')])
	}
	identical := func(f string) string { return "trace identical to " + f }

	// The header alone carries the model: the recorded args lose their
	// flags. Both directions: the strict case is the one a replay that skips
	// the header seed fails (it would run the ext4+linux default); the
	// ext4+linux case is the one a replay that seeds strict regardless fails.
	hdrOnly := filepath.Join(dir, "hdronly.txt")
	rewriteHeader(t, linux, hdrOnly, func(h map[string]any) { h["args"] = dropModelFlags(h["args"].([]any)) })
	if rc, out := run("-replay", hdrOnly); !replayed(rc, out) || !strings.Contains(out, identical(hdrOnly)) {
		t.Fatalf("header ext4+linux, args without model flags: rc %d, want the trace identical (the header seeds the model)\n%s", rc, out)
	}
	hdrStrict := filepath.Join(dir, "hdrstrict.txt")
	rewriteHeader(t, strict, hdrStrict, func(h map[string]any) { h["args"] = dropModelFlags(h["args"].([]any)) })
	if rc, out := run("-replay", hdrStrict); !replayed(rc, out) || !strings.Contains(out, identical(hdrStrict)) {
		t.Fatalf("header posix+posix, args without model flags: rc %d, want the trace identical (the header seeds the strict model, not the default)\n%s", rc, out)
	}
	// An old trace: no disk field, no flags: strict, not the default.
	old := filepath.Join(dir, "old.txt")
	rewriteHeader(t, strict, old, func(h map[string]any) {
		delete(h, "disk")
		h["args"] = dropModelFlags(h["args"].([]any))
	})
	if rc, out := run("-replay", old); !replayed(rc, out) || !strings.Contains(out, identical(old)) {
		t.Fatalf("absent model, no flags: rc %d, want the trace identical (absent = strict)\n%s", rc, out)
	}
	// An old trace whose args select the model (as an old -swarm trace's
	// drawn -fsyncerr may): absent is not compared, the args apply.
	oldFlags := filepath.Join(dir, "oldflags.txt")
	rewriteHeader(t, linux, oldFlags, func(h map[string]any) { delete(h, "disk") })
	if rc, out := run("-replay", oldFlags); !replayed(rc, out) || !strings.Contains(out, identical(oldFlags)) {
		t.Fatalf("absent model, args -fs ext4 -fsyncerr linux: rc %d, want the trace identical (not refused)\n%s", rc, out)
	}
	// Recorded args win over the header; the header then disagrees with the
	// model the replay runs, and the replay is refused.
	clash := filepath.Join(dir, "clash.txt")
	rewriteHeader(t, linux, clash, func(h map[string]any) { h["disk"] = "posix+posix" })
	if rc, out := run("-replay", clash); rc != 2 || !strings.Contains(out, "disk: trace has posix+posix, this run has ext4+linux") {
		t.Fatalf("header posix+posix, args ext4+linux: rc %d, want 2 with the disk line (the args win)\n%s", rc, out)
	}
	// The replay's own command line: a model flag that differs is refused,
	// one that agrees changes nothing.
	for _, extra := range [][]string{{"-fs", "posix"}, {"-fsyncerr", "posix"}, {"-fs=xfs"}} {
		if rc, out := run(append([]string{"-replay", hdrOnly}, extra...)...); rc != 2 || !strings.Contains(out, "a replay runs the recorded model") {
			t.Fatalf("command line %v against the recorded ext4+linux: rc %d, want 2\n%s", extra, rc, out)
		}
	}
	// Against a recorded strict model, the default's flags are refused too.
	for _, extra := range [][]string{{"-fs", "ext4"}, {"-fsyncerr", "linux"}} {
		if rc, out := run(append([]string{"-replay", hdrStrict}, extra...)...); rc != 2 || !strings.Contains(out, "a replay runs the recorded model") {
			t.Fatalf("command line %v against the recorded posix+posix: rc %d, want 2\n%s", extra, rc, out)
		}
	}
	if rc, out := run("-replay", hdrStrict, "-fs", "posix", "-fsyncerr", "posix"); !replayed(rc, out) || !strings.Contains(out, identical(hdrStrict)) {
		t.Fatalf("command line -fs posix -fsyncerr posix agreeing with the recorded strict model: rc %d, want the trace identical\n%s", rc, out)
	}
	for _, extra := range [][]string{{"-fs", "ext4"}, {"-fsyncerr=linux", "-fs", "ext4"}} {
		if rc, out := run(append([]string{"-replay", hdrOnly}, extra...)...); !replayed(rc, out) || !strings.Contains(out, identical(hdrOnly)) {
			t.Fatalf("command line %v agreeing with the recorded model: rc %d, want the trace identical\n%s", extra, rc, out)
		}
	}

	// raftsim -plan: the plan's args select the model (-fs ext4 -fsyncerr
	// linux) and the trace's own args do not. An old trace of it (no disk
	// field) replays under the plan's model: the header's strict seed goes
	// in before the plan's args, never after them.
	t.Run("plan", func(t *testing.T) {
		pt := filepath.Join(dir, "plan.txt")
		if rc, out := run("-plan", plan, "-trace", pt); !replayed(rc, out) {
			t.Fatalf("raftsim -plan: rc %d\n%s", rc, out)
		}
		pb, _ := os.ReadFile(pt)
		_, pbody, _ := bytes.Cut(pb, []byte("\n"))
		if _, lbody, _ := bytes.Cut(a, []byte("\n")); !bytes.Equal(pbody, lbody) {
			t.Fatal("raftsim -plan does not reproduce the ext4+linux recording: the plan case would not test the model")
		}
		oldPlan := filepath.Join(dir, "oldplan.txt")
		rewriteHeader(t, pt, oldPlan, func(h map[string]any) {
			for _, a := range h["args"].([]any) {
				if s, _ := a.(string); strings.HasPrefix(s, "-fs") {
					t.Fatalf("the -plan trace's own args hold %q: the model must come from the plan's args only", s)
				}
			}
			if h["plan"] == nil {
				t.Fatal("the -plan trace's header embeds no plan")
			}
			delete(h, "disk")
		})
		if rc, out := run("-replay", oldPlan); !replayed(rc, out) || !strings.Contains(out, identical(oldPlan)) {
			t.Fatalf("old -plan trace (no disk field, plan args -fs ext4 -fsyncerr linux): rc %d, want the trace identical (the plan's args win over the absent = strict seed)\n%s", rc, out)
		}
	})

	// raftsim -swarm: the header records the drawn model (the run's
	// out.Options), not the options before the draw, and the trace replays.
	t.Run("swarm", func(t *testing.T) {
		raw, err := os.ReadFile(wasm)
		if err != nil {
			t.Fatal(err)
		}
		o := sim.Defaults()
		o.Swarm, o.SwarmModes = true, []string{host.SwarmModeFsyncErr}
		var seed uint64
		for s := uint64(1); s <= 100 && seed == 0; s++ {
			if ro, _, err := scenario.Resolve(s, o, scenario.GuestOf(raw)); err != nil {
				t.Fatal(err)
			} else if ro.FsyncErr != disk.FsyncErrPosix {
				seed = s
			}
		}
		if seed == 0 {
			t.Fatal("no seed in 1..100 draws a non-posix -fsyncerr")
		}
		st := filepath.Join(dir, "swarm.txt")
		if rc, out := run("-swarm", "-swarm-modes", "fsyncerr", "-seed", fmt.Sprint(seed), "-stop", "6s", "-trace", st); !replayed(rc, out) {
			t.Fatalf("raftsim -swarm -seed %d: rc %d\n%s", seed, rc, out)
		}
		sb, _ := os.ReadFile(st)
		h, _, err := host.ReadTraceFile(sb, host.TraceForView)
		if err != nil {
			t.Fatal(err)
		}
		if m, err := h.DiskModel(); err != nil || h.Disk == "" || m.FsyncErr == disk.FsyncErrPosix || !slices.Contains(h.Args, "-fsyncerr") {
			t.Fatalf("raftsim -swarm -seed %d: header disk %q, args %q; want the drawn non-posix -fsyncerr in both", seed, h.Disk, h.Args)
		}
		if rc, out := run("-replay", st); !replayed(rc, out) || !strings.Contains(out, identical(st)) {
			t.Fatalf("replay of the -swarm trace: rc %d, want the trace identical\n%s", rc, out)
		}
	})
}
