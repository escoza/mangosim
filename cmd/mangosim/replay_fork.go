package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// P5: fork as a search and replay tool.
//
//	mangosim replay -from T -at 2s                   resume T from a mid-run state
//	mangosim replay -from T -at 2s -branch 1:50 -out DIR   fork seeds 1..50 from it
//	mangosim replay DIR/fork-<base>-<at>-<seed>.trace      replay one fork
//
// A snapshot is not a file. The run of the trace's seed up to -at is
// deterministic, so (trace header, -at) identifies the snapshot, and taking it
// again is the price of one prefix run per process. Several resumed runs or
// forks reuse the in-memory snapshot. Everything here wires host.TakeSnapshot
// and Snapshot.Fork; it adds no simulation state, so no trace changes.
//
// Forks are not seeds. A fork's prefix is another seed's run, and the guest
// runtime's RNG state (map iteration order, select, math/rand) is shared
// across forks, so forks are less diverse than fresh seeds. A fork trace
// carries Header.Fork, and every consumer that counts seeds skips it.

type replayFromFlags struct {
	from   string        // -from: the raft trace to resume or fork
	at     time.Duration // -at: the resume/fork point in virtual time
	branch string        // -branch A:B: fork seed range; "" = a plain resume, not forks
	out    string        // -out DIR: where the fork traces are written (-branch only)
	rate   bool          // -rate: also time the forks and print the fork rate (-branch only)
	sched  bool          // -sched: run the resume with the scheduler's run lines traced
	stop   time.Duration // -stop: virtual time to stop a resume at; 0 = run to the end

	strictHost bool // -strict-host: refuse a different host or Go toolchain
}

// loadFrom reads the raft trace of -from and everything a resume needs.
func loadFrom(rf replayFromFlags, wasmPath, cacheDir string, stderr io.Writer) (want host.Header, wantBody, wasm []byte, ho *headerOpts, rc int) {
	raw, err := os.ReadFile(rf.from)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return want, nil, nil, nil, 2
	}
	want, wantBody, err = parseTraceChecked(raw, host.TraceForRerun)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return want, nil, nil, nil, 2
	}
	if strings.HasPrefix(want.Target, "sim:") || strings.HasPrefix(want.Target, "exec:") {
		fmt.Fprintf(stderr, "mangosim replay -from: %s is a %s trace; -from resumes raft traces only (sim: and exec: traces are replayed by their own commands, and have no snapshot yet)\n", rf.from, want.Target)
		return want, nil, nil, nil, 2
	}
	var change string
	var comp *host.Compiler
	if ho, err = optionsFromHeader(want, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return want, nil, nil, nil, 2
	}
	wasm, change, comp, rc = prepareRaft(rf.from, want, ho.o.Model(), wasmPath, cacheDir, rf.strictHost, stderr)
	if rc != 0 {
		return want, nil, nil, nil, rc
	}
	if want.Fork != nil || ho.branch >= 0 {
		fmt.Fprintf(stderr, "mangosim replay -from: %s is a fork trace; use the fork's own header: mangosim replay %s\n", rf.from, shellQuotePath(rf.from))
		return want, nil, nil, nil, 2
	}
	if !ho.o.Fast {
		fmt.Fprintln(stderr, "mangosim replay -from: snapshots need the fast instantiation path; the trace was made with -fast=false")
		return want, nil, nil, nil, 2
	}
	ho.hostChange = change
	ho.o.Compiler = comp
	return want, wantBody, wasm, ho, 0
}

// replayFrom is `mangosim replay -from T -at D [...]`.
func replayFrom(rf replayFromFlags, wasmPath, cacheDir string, stdout, stderr io.Writer) int {
	if rf.at < 0 {
		fmt.Fprintln(stderr, "mangosim replay: -at must not be negative")
		return 2
	}
	if rf.branch != "" {
		return replayBranch(rf, wasmPath, cacheDir, stdout, stderr)
	}
	if rf.out != "" || rf.rate {
		fmt.Fprintln(stderr, "mangosim replay: -out and -rate go with -branch")
		return 2
	}
	if rf.stop > 0 && rf.stop <= rf.at {
		fmt.Fprintf(stderr, "mangosim replay: -stop %v is not after -at %v: the comparison covers only the trace before -stop, so nothing after the resume point would be compared\n", rf.stop, rf.at)
		return 2
	}
	want, wantBody, wasm, ho, rc := loadFrom(rf, wasmPath, cacheDir, stderr)
	if rc != 0 {
		return rc
	}
	o := ho.o
	if baseStop := o.StopAt; rf.stop > 0 && baseStop > 0 && rf.stop > baseStop {
		fmt.Fprintf(stderr, "mangosim replay: -stop %v is past the end of %s (it stops at %v); -stop only cuts a resume short\n", rf.stop, rf.from, baseStop)
		return 2
	}
	o.Branch, o.BaseSeed = &host.Branch{At: rf.at, Keep: true}, ho.seed
	snap, err := scenario.Snapshot(wasm, *o)
	if errors.Is(err, host.ErrNoBranchPoint) {
		fmt.Fprintf(stdout, "nothing left to resume: the run of %s ends before a branch point at or after %v\n", rf.from, rf.at)
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var adjust func(*host.Config)
	if rf.sched || rf.stop > 0 {
		adjust = func(c *host.Config) {
			if rf.sched {
				c.TraceSched = true
			}
			if rf.stop > 0 {
				c.StopAt = rf.stop
			}
		}
	}
	out, err := scenario.RunForkWith(snap, 0, *o, adjust)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	got, wantT := out.Result.Trace, wantBody
	note := ""
	if rf.sched {
		got, wantT = dropRunLines(got), dropRunLines(wantT)
		note += " (compared without the scheduler 'run' lines)"
	}
	if rf.stop > 0 {
		got, wantT = traceBefore(got, rf.stop), traceBefore(wantT, rf.stop)
		note += fmt.Sprintf(" (compared only up to virtual time %v: the resumed run was stopped there)", rf.stop)
	}
	if nothingCompared(got, wantT, snap.At) {
		fmt.Fprintf(stderr, "mangosim replay: nothing was compared: neither %s nor the resumed run has an event after the resume point %v%s\n", rf.from, snap.At, note)
		return 2
	}
	same := fmt.Sprintf("resumed at %v (asked %v); trace matches %s%s", snap.At, rf.at, rf.from, note)
	return reportReplay(out, ho.seed, rf.from, want.TraceSHA256, got, wantT, same, ho.hostChange, stdout)
}

// dropRunLines removes the scheduler's "<time> <node> run" lines that -sched
// adds, so a -sched resume can be compared to a trace made without it.
func dropRunLines(b []byte) []byte {
	var out bytes.Buffer
	for len(b) > 0 {
		line, rest, _ := bytes.Cut(b, []byte("\n"))
		hadNL := len(b) > len(line)
		b = rest
		if f := bytes.Fields(line); len(f) == 3 && string(f[2]) == "run" {
			continue
		}
		out.Write(line)
		if hadNL {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// traceBefore keeps the trace lines stamped strictly before t.
func traceBefore(b []byte, t time.Duration) []byte {
	var out bytes.Buffer
	for len(b) > 0 {
		line, rest, _ := bytes.Cut(b, []byte("\n"))
		hadNL := len(b) > len(line)
		b = rest
		sp := bytes.IndexByte(line, ' ')
		if sp < 0 {
			continue
		}
		if ts, ok := parseTraceTime(line[:sp]); ok && ts >= t {
			continue
		}
		out.Write(line)
		if hadNL {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// nothingCompared reports whether neither the resumed trace got nor the
// recorded trace want has an event after the resume point at. Both must lack
// one: an event after at on one side only is a divergence (DIFFERS), not an
// empty comparison.
func nothingCompared(got, want []byte, at time.Duration) bool {
	return !eventAfter(got, at) && !eventAfter(want, at)
}

// eventAfter reports whether b has a line stamped after t: an event the
// resumed run produced, not the prefix the snapshot restored.
func eventAfter(b []byte, t time.Duration) bool {
	for l := range bytes.Lines(b) {
		if sp := bytes.IndexByte(l, ' '); sp >= 0 {
			if ts, ok := parseTraceTime(l[:sp]); ok && ts > t {
				return true
			}
		}
	}
	return false
}

// parseTraceTime parses the "S.NNNNNNNNN" virtual-time stamp of a trace line.
func parseTraceTime(b []byte) (time.Duration, bool) {
	sec, frac, ok := bytes.Cut(b, []byte("."))
	if !ok || len(frac) != 9 {
		return 0, false
	}
	var s, f int64
	for _, c := range sec {
		if c < '0' || c > '9' {
			return 0, false
		}
		s = s*10 + int64(c-'0')
	}
	for _, c := range frac {
		if c < '0' || c > '9' {
			return 0, false
		}
		f = f*10 + int64(c-'0')
	}
	return time.Duration(s)*time.Second + time.Duration(f), true
}

// forkFileName is the fork trace's file name in -out DIR.
func forkFileName(base uint64, at time.Duration, seed uint64) string {
	return fmt.Sprintf("fork-%d-%v-%d.trace", base, at, seed)
}

// replayBranch is `mangosim replay -from T -at D -branch A:B -out DIR`: it forks
// each seed of A:B from the snapshot, checks it, and writes it as a fork trace.
// Exit 0 when no fork violates, 1 when some do (they are listed), 2 on error.
func replayBranch(rf replayFromFlags, wasmPath, cacheDir string, stdout, stderr io.Writer) int {
	sr, err := shard.ParseSeedRange(rf.branch)
	if err != nil || sr.Last < sr.First {
		fmt.Fprintln(stderr, "mangosim replay: bad -branch (want A:B):", rf.branch)
		return 2
	}
	a, b := sr.First, sr.Last
	if rf.out == "" {
		fmt.Fprintln(stderr, "mangosim replay: -branch needs -out DIR for the fork traces")
		return 2
	}
	if rf.sched || rf.stop > 0 {
		fmt.Fprintln(stderr, "mangosim replay: -sched and -stop apply to a plain resume, not to -branch")
		return 2
	}
	_, _, wasm, ho, rc := loadFrom(rf, wasmPath, cacheDir, stderr)
	if rc != 0 {
		return rc
	}
	if ho.o.Plan != nil {
		fmt.Fprintln(stderr, "mangosim replay: -branch re-seeds the fault plan, so a trace made from a fault plan (-plan) cannot be forked")
		return 2
	}
	if err := os.MkdirAll(rf.out, 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	o, base := ho.o, ho.seed
	o.Branch, o.BaseSeed = &host.Branch{At: rf.at}, base
	if rf.rate {
		// compile once before timing, as raftsim -sweep does
		if err := host.Warm(wasm, true, o.Compiler); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	snap, err := scenario.Snapshot(wasm, *o)
	if errors.Is(err, host.ErrNoBranchPoint) {
		fmt.Fprintf(stdout, "nothing left to branch: the run of %s ends before a branch point at or after %v\n", rf.from, rf.at)
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// sim.Args omits -sched, but the forks run with the base trace's
	// setting, so the header must say so or `mangosim replay` of the fork
	// re-runs without the scheduler lines and reports DIFFERS.
	optArgs := sim.Args(*o)
	if o.TraceSched {
		optArgs = append(optArgs, "-sched")
	}
	var viol, bad int
	var forkWall time.Duration
	// s == b ends the loop from inside: `s <= b; s++` never ends at b = MaxUint64.
	for s := a; ; s++ {
		t0 := time.Now()
		out, err := scenario.RunFork(snap, s, *o)
		forkWall += time.Since(t0)
		if err != nil {
			fmt.Fprintf(stderr, "fork seed %d: %v\n", s, err)
			return 2
		}
		args := append(append([]string{"-seed", fmt.Sprint(s)}, optArgs...), "-branch", rf.at.String(), "-base", fmt.Sprint(base))
		h := host.NewForkHeader(wasm, base, rf.at, s, args, o.Model())
		h.Target = ho.target
		name := forkFileName(base, rf.at, s)
		h.Replay = "mangosim replay " + shellQuotePath(filepath.Join(rf.out, name))
		if err := os.WriteFile(filepath.Join(rf.out, name), h.Marshal(out.Result.Trace), 0o644); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		v := len(out.Report.Violations)
		fmt.Fprintf(stdout, "fork seed=%d trace_sha256=%s violations=%d %s\n", s, out.Result.TraceHash, v, out.Report.Summary())
		if v > 0 {
			viol += v
			bad++
		}
		if s == b {
			break
		}
	}
	n := int(b - a + 1)
	fmt.Fprintf(stdout, "%d forks of seed %d at %v: %d violations in %d forks (forks are not seeds)\n", n, base, rf.at, viol, bad)
	if rf.rate {
		printForkRate(stdout, wasm, snap, *o, a, b, forkWall)
	}
	if bad > 0 {
		return 1
	}
	return 0
}

// printForkRate prints the timing line for -rate: the snapshot cost, the
// fork rate, and (from a short second pass with the wall-time accounting on,
// so the rate itself is measured without it) how much of a fork is restore.
func printForkRate(w io.Writer, wasm []byte, snap *host.Snapshot, o sim.RaftOptions, a, b uint64, forkWall time.Duration) {
	n := int(b - a + 1)
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	per := forkWall / time.Duration(n)
	fmt.Fprintf(w, "snapshot %.0f ms (%d MiB), forks/s %.2f, wall per fork %.1f ms\n", ms(snap.Take), snap.Bytes>>20, float64(n)/forkWall.Seconds(), ms(per))
	k := min(n, 10)
	o.Prof = &host.Prof{}
	var wall time.Duration
	for s := a; s < a+uint64(k); s++ {
		t0 := time.Now()
		if _, err := scenario.RunFork(snap, s, o); err != nil {
			fmt.Fprintf(w, "split: fork seed %d: %v\n", s, err)
			return
		}
		wall += time.Since(t0)
	}
	var acc time.Duration
	for _, d := range o.Prof.D {
		acc += d
	}
	restore := o.Prof.D[host.CatRestore] / time.Duration(k)
	perP := wall / time.Duration(k)
	other := perP - acc/time.Duration(k) - o.Prof.Check/time.Duration(k) // the Sim copy before the run starts
	fmt.Fprintf(w, "split (%d forks, accounting on): wall per fork %.1f ms = restore %.1f ms (%.0f%%) + Sim copy %.1f ms (%.0f%%) + run, check %.1f ms\n",
		k, ms(perP), ms(restore), 100*float64(restore)/float64(perP), ms(other), 100*float64(other)/float64(perP), ms(perP-restore-other))
}

// replayForkTrace replays a fork trace (Header.Fork, or raftsim's -branch in
// the args): it takes the snapshot of (base seed, branch point), forks it with
// the recorded branch seed and compares the trace.
func replayForkTrace(file string, want host.Header, wantBody, wasm []byte, ho *headerOpts, stdout, stderr io.Writer) (int, *scenario.Outcome) {
	fail := func(a ...any) (int, *scenario.Outcome) { fmt.Fprintln(stderr, a...); return 2, nil }
	base, at, seed := ho.base, ho.branch, ho.seed
	if f := want.Fork; f != nil {
		d, err := time.ParseDuration(f.At)
		if err != nil {
			return fail("bad fork point in the trace header:", err)
		}
		if ho.branch >= 0 && (ho.branch != d || ho.base != f.Base || ho.seed != f.Seed) {
			return fail("the trace header's fork field and its args disagree:", f, "vs", ho.branch, ho.base, ho.seed)
		}
		base, at, seed = f.Base, d, f.Seed
	}
	o := ho.o
	if o.Plan != nil {
		return fail("a fork re-seeds the fault plan, so a trace made from a fault plan (-plan) cannot be a fork")
	}
	if !o.Fast {
		return fail("a fork needs the fast instantiation path; the trace was made with -fast=false")
	}
	o.Branch, o.BaseSeed = &host.Branch{At: at}, base
	snap, err := scenario.Snapshot(wasm, *o)
	if err != nil {
		return fail(err)
	}
	out, err := scenario.RunFork(snap, seed, *o)
	if err != nil {
		return fail(err)
	}
	same := fmt.Sprintf("trace identical to %s (fork of seed %d at %v, branch seed %d)", file, base, at, seed)
	return reportReplay(out, seed, file, want.TraceSHA256, out.Result.Trace, wantBody, same, ho.hostChange, stdout), out
}
