package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets"
)

// defaultTargetName is the -target default and the target of the command
// paths that have no registry dispatch of their own yet: mangosim replay and
// mangosim shrink/guide run the default target's scenario (their refusals say
// so), the nightly's case and seed runners bound and read runs through the
// raft package, and bench is raft-only by definition. The registry must hold
// it (targets.TestTargetsRegistered pins targets/raft to All), so resolving
// it never fails; every caller still refuses on the error instead of falling
// back to a hand-written raft copy.
const defaultTargetName = "raft"

// targetFlag registers -target (default raft) on fs and returns the lookup to
// run after fs.Parse (R3: the stringly flag value becomes a sim.Target once,
// at the edge). The usage text lists targets.Names(), so a registry change
// shows in the -h golden (targets/SPEC.md, Invariants).
func targetFlag(fs *flag.FlagSet) func() (sim.Target, error) {
	name := fs.String("target", defaultTargetName, "target to run: "+strings.Join(targets.Names(), ", "))
	return func() (sim.Target, error) { return targets.Lookup(*name) }
}

// targetPre is the target args name with -target, read by a throwaway parse
// of args (output discarded) whose flags register builds on the default
// target's defaults, so that the named target's flags can be registered
// before the real parse: a flag's value is never read as a flag, nor a bool
// flag as taking one. Every registry target registers the same flag names
// (TestTargetsRegisterTheSameFlags), so the real parse with the named
// target's flags reads args the same way, and the command still checks that
// the parsed -target names the same target (fail closed). A parse error stops
// this parse where it stops the real one, so the -target read so far is
// returned and the real parse reports the error.
func targetPre(cmd string, args []string, register func(fs *flag.FlagSet, def sim.Target) func() (sim.Target, error)) (sim.Target, error) {
	def, err := targets.Lookup(defaultTargetName)
	if err != nil {
		return sim.Target{}, err
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	lookup := register(fs, def)
	_ = fs.Parse(args) // the real parse reports the error
	return lookup()
}

// noLeftoverArgs refuses the words a parse treated as arguments: Go's flag
// parser stops at the first non-flag word, so everything from there on is an
// argument, not a flag — a -target behind one (`-torn true -target pebble`,
// `-- -target memberlist`, `x -target nsq`) was never read, and the command
// would run the default target's scenario on a guest meant for a registry
// target (every run vacuous, no error). The refusal names the leftover
// words, so what was ignored is visible. Every command that parses args
// before running a target's scenario calls this right after its parse.
func noLeftoverArgs(cmd string, fs *flag.FlagSet) error {
	if fs.NArg() == 0 {
		return nil
	}
	return fmt.Errorf("%s: unexpected argument(s) after the flags: %s", cmd, strings.Join(fs.Args(), " "))
}

// defaultOnlyTarget refuses a known target other than the default, in the
// form of replayTarget: what names where the target came from (the -target
// flag, a plan). The command's run path below is the default target's
// scenario (its checks judge the trace), so a known target with no path of
// its own is refused naming the target and the command, never judged with
// another target's checker.
func defaultOnlyTarget(cmd, what string, rt sim.Target) error {
	if rt.Name == defaultTargetName {
		return nil
	}
	return fmt.Errorf("%s %q is known but has no mangosim %s yet: mangosim %s runs the %s scenario (an empty target or %q)", what, rt.Name, cmd, cmd, defaultTargetName, defaultTargetName)
}
