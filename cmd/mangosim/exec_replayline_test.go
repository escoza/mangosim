package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// The plan replay lines (mangosim exec's report, mangosim shrink -exec) carry
// the knobs the trace header records (P5) through replayEnvPrefix, and the
// time zone database the run mounted through replayZoneinfo, the one helper
// that both printers call. exec_replayline_paste_test.go runs the printed
// lines and exec_replayline_zoneinfo_test.go the database rule; this file
// covers the knob helper, that every key of a recorded header is carried or
// needs no carrying, and that no printer can skip either helper.

// knobVal is a value as a header records it for knob i of execReplayKnobs:
// no two alike, so a value printed under another knob's name fails. A
// duration for the duration knobs; the clock epoch takes an RFC3339 time, so
// its value is one (in host's window), and no other knob's value parses as
// one.
func knobVal(i int) string {
	if execReplayKnobs[i].key == "clock_epoch" {
		return fmt.Sprintf("20%02d-01-01T00:00:00Z", i+1)
	}
	return strconv.Itoa(i+1) + "ms"
}

// TestExecReplayLineEnvPrefix: replayEnvPrefix sets MANGOSIM_WHOLE=1 for a
// whole-binary header, then every knob the header's exec section records,
// then the filesystem profile, and nothing else, one assignment per knob in
// execReplayKnobs order whatever the map's order, each value shell-quoted.
// Every header here records no disk model, so its profile is the posix one
// its replay runs (TestExecReplayLineFS covers the recorded ones).
func TestExecReplayLineEnvPrefix(t *testing.T) {
	const fs = " MANGOSIM_FS=posix"
	// A header without a knob whose default is on (execReplayDefaultOn:
	// clock_step, write_lat, op_lat) was recorded with that knob off (the
	// writer records the key only when it is on), so the line turns each off
	// explicitly, in its own table position: a pasted command would run this
	// release's defaults otherwise. stepOff is the step's 0s alone, latOff the
	// two latencies' (they stand together here: every header below records
	// neither, and no row between them prints), knobOff all three.
	const stepOff = " MANGOSIM_CLOCK_STEP=0s"
	const latOff = " MANGOSIM_WRITE_LAT=0s MANGOSIM_OP_LAT=0s"
	const knobOff = stepOff + latOff
	// The keys a header holds that are not knobs never reach the line, nor
	// the fault tune the plan file carries.
	base := map[string]string{"wasm": "/t.wasm", "dir": "/t", "test": "T", "compat": "none", "zoneinfo_src": "/z",
		"faults": "disk", "fault_rate": "2", "faults_min": "1", "net_close": "linux", "sched": "fifo"}
	// Each synthesized 0s stands in its knob's own table position: knobs
	// before it keep it after them, knobs after it keep it before them, and
	// its own row's recorded value (never the default here) prints in place.
	for i, k := range execReplayKnobs {
		e := maps.Clone(base)
		e[k.key] = knobVal(i)
		want := ""
		for j, k2 := range execReplayKnobs {
			if j == i {
				want += " " + k2.env + "=" + knobVal(i)
			} else if _, on := execReplayDefaultOn[k2.key]; on {
				want += " " + k2.env + "=0s" // recorded off: spelled, not skipped
			}
		}
		want += fs
		if got := replayEnvPrefix(host.Header{Exec: e}, nil); got != want {
			t.Errorf("%s=%s: prefix %q, want %q", k.key, knobVal(i), got, want)
		}
	}
	// The whole binary is the test recorded as "", not a missing test key.
	for _, c := range []struct {
		exec map[string]string
		want string
	}{
		{map[string]string{"test": ""}, " MANGOSIM_WHOLE=1" + knobOff + fs},
		{map[string]string{"test": "T"}, knobOff + fs},
		{map[string]string{"test": " "}, knobOff + fs},
		{map[string]string{"wasm": "/t.wasm"}, knobOff + fs},
		{nil, knobOff + fs},
		{map[string]string{"test": "", "clock_charge": "1µs", "timeout": "1m0s"}, " MANGOSIM_WHOLE=1 MANGOSIM_TIMEOUT=1m0s MANGOSIM_CLOCK_CHARGE=1us" + knobOff + fs},
		{map[string]string{"test": "T", "clock_charge": "1µs"}, " MANGOSIM_CLOCK_CHARGE=1us" + knobOff + fs},
	} {
		if got := replayEnvPrefix(host.Header{Exec: c.exec}, nil); got != c.want {
			t.Errorf("exec %v: prefix %q, want %q", c.exec, got, c.want)
		}
	}
	if got := replayEnvPrefix(host.Header{Exec: base}, nil); got != knobOff+fs {
		t.Errorf("a header recording no knob (exec %v): prefix %q, want %q", base, got, knobOff+fs)
	}
	// A knob recorded with an empty value is left out: execOptions reads an
	// empty MANGOSIM_ variable as an unset one.
	if got := replayEnvPrefix(host.Header{Exec: map[string]string{"clock_phase": "", "clock_charge": ""}}, nil); got != knobOff+fs {
		t.Errorf("empty values: prefix %q, want %q", got, knobOff+fs)
	}
	// The default-on knobs' two faces, without a run (TestExecClockStepReplayLine
	// covers the step end-to-end and -short skips): the default, which a pasted
	// command runs anyway, is left out; another value is named. A header with
	// none of the three spelled keeps only the latencies' 0s.
	if got := replayEnvPrefix(host.Header{Exec: map[string]string{"clock_step": execClockStepDefault.String()}}, nil); got != latOff+fs {
		t.Errorf("clock_step=%s (the default): prefix %q, want %q", execClockStepDefault, got, latOff+fs)
	}
	if got := replayEnvPrefix(host.Header{Exec: map[string]string{"clock_step": "10ns"}}, nil); got != " MANGOSIM_CLOCK_STEP=10ns"+latOff+fs {
		t.Errorf("clock_step=10ns: prefix %q, want %q", got, " MANGOSIM_CLOCK_STEP=10ns"+latOff+fs)
	}
	// Every knob: the table's order, every time. The table is not in
	// sorted-key order, or this could not tell its order from a walk of the
	// map.
	all, want, envOf := maps.Clone(base), "", map[string]string{}
	for i, k := range execReplayKnobs {
		all[k.key], want, envOf[k.key] = knobVal(i), want+" "+k.env+"="+knobVal(i), k.env
	}
	want += fs
	sorted := ""
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if envOf[k] != "" {
			sorted += " " + envOf[k] + "=" + all[k]
		}
	}
	if sorted == want {
		t.Fatalf("execReplayKnobs is in sorted-key order: %q", want)
	}
	for i := 0; i < 20; i++ {
		if got := replayEnvPrefix(host.Header{Exec: all}, nil); got != want {
			t.Fatalf("run %d with every knob recorded: %q, want the table's order %q", i, got, want)
		}
	}
	// The value is data from a file: shell-quoted, and never a byte a
	// terminal acts on (RR4). A duration's µs (as time.Duration.String
	// writes it) is printed as us, every time it occurs, and nothing else
	// changes.
	for _, c := range []struct{ val, want string }{
		{"1µs", stepOff + " MANGOSIM_CLOCK_PHASE=1us" + latOff + fs},
		{"1.5µs", stepOff + " MANGOSIM_CLOCK_PHASE=1.5us" + latOff + fs},
		{"1µsµs", stepOff + " MANGOSIM_CLOCK_PHASE=1usus" + latOff + fs},
		{"1µ", stepOff + " MANGOSIM_CLOCK_PHASE='1µ'" + latOff + fs},
		{"1ms", stepOff + " MANGOSIM_CLOCK_PHASE=1ms" + latOff + fs},
		{"pct:50", stepOff + " MANGOSIM_CLOCK_PHASE=pct:50" + latOff + fs},
		{"two words", stepOff + " MANGOSIM_CLOCK_PHASE='two words'" + latOff + fs},
		{"it's", stepOff + ` MANGOSIM_CLOCK_PHASE='it'\''s'` + latOff + fs},
		{"$HOME", stepOff + ` MANGOSIM_CLOCK_PHASE='$HOME'` + latOff + fs},
		{"\x1b[2J", stepOff + ` MANGOSIM_CLOCK_PHASE=$'\x1b[2J'` + latOff + fs},
	} {
		got := replayEnvPrefix(host.Header{Exec: map[string]string{"clock_phase": c.val}}, nil)
		if got != c.want {
			t.Errorf("clock_phase=%q: prefix %q, want %q", c.val, got, c.want)
		}
		if bad := termClean(got); bad != "" {
			t.Errorf("clock_phase=%q: %s in prefix %q", c.val, bad, got)
		}
	}
	// What a header really records parses back to the recorded value.
	if got, want := replayEnvPrefix(host.Header{Exec: map[string]string{"clock_charge": time.Microsecond.String()}}, nil), " MANGOSIM_CLOCK_CHARGE=1us"+knobOff+fs; got != want {
		t.Errorf("clock_charge=%s: prefix %q, want %q", time.Microsecond, got, want)
	}
}

// The kinds of execHeaderKeys: how a replay line carries a header key.
const (
	keyPrinted = "printed" // the line's own words (cd, wasm, args) or replayEnvPrefix's
	keyPlan    = "plan"    // the plan file MANGOSIM_PLAN names carries it; why names the reader
	keyMeta    = "meta"    // the run does not read it again; why says why
)

// execHeaderKeys is every key a mangosim exec trace header holds
// (writeExecTrace) but the knobs of execReplayKnobs, which replayEnvPrefix
// prints: top-level keys by JSON name, the exec section's as exec.<key>. cond,
// for a key the all-knob recording of TestExecReplayLineHeaderKeys does not
// write, says when writeExecTrace writes it.
var execHeaderKeys = map[string]struct{ kind, why, cond string }{
	"version":              {keyMeta, "the header format version (Marshal)", "only above version 1 (headerVersion)"},
	"guest_sha256":         {keyMeta, "the sha of the wasm copy the line runs (exec.wasm)", ""},
	"host":                 {keyMeta, "the recording mangosim build", ""},
	"go":                   {keyMeta, "the recording toolchain", ""},
	"seed":                 {keyPlan, "the plan's seed is the one seed the line runs (setFaults)", ""},
	"args":                 {keyPrinted, "the line's guest args (shellJoin(guestArgs)), -test.run of a named test among them", ""},
	"trace_sha256":         {keyMeta, "the sha of the trace body", ""},
	"streams":              {keyMeta, "the random-stream layout (host.StreamLayout), which the line's mangosim draws with again; a rerun of another layout's trace is refused (CheckStreams)", ""},
	"target":               {keyMeta, "exec: and the display name of exec.test, which the line carries", ""},
	"replay":               {keyMeta, "the mangosim replay command, another way back to this trace", ""},
	"plan":                 {keyPlan, "the plan file itself (writePlanFile)", ""},
	"env":                  {keyMeta, "the guest environment mangosim exec builds itself (ZONEINFO from exec.zoneinfo_guest); the line's run builds it again, and replayEnvPrefix prints its execGuestEnv variables", "only when it is not empty"},
	"sched":                {keyMeta, "the build's sched set, which guest_sha256 pins; the mode is exec.sched", "only for a binary built with the sched set"},
	"disk":                 {keyPrinted, "the run's disk model (execModel): its failed-fsync model is the fault profile's, which the plan's args carry (setFaults); its filesystem profile is what MANGOSIM_FS names, which replayEnvPrefix prints under every profile (and the plan's args carry, fsArgs)", ""},
	"exec.wasm":            {keyPrinted, "the line's wasm argument", ""},
	"exec.dir":             {keyPrinted, "the line's cd", ""},
	"exec.test":            {keyPrinted, `replayEnvPrefix's MANGOSIM_WHOLE=1 for the whole binary (""); a named test is the line's -test.run (args)`, ""},
	"exec.mount_sha256":    {keyMeta, "the sha of the package tree the line's cd mounts again", ""},
	"exec.zoneinfo_src":    {keyPrinted, "the time zone database the run mounted: the line sets ZONEINFO to it whenever the run mounted one (replayZoneinfo, both printers)", ""},
	"exec.zoneinfo_guest":  {keyMeta, "the guest path of the zoneinfo, which mangosim exec picks again", ""},
	"exec.zoneinfo_sha256": {keyMeta, "the sha of the zoneinfo bytes", ""},
	"exec.faults":          {keyPlan, "the plan's args, MANGOSIM_FAULTS (opPlan, setFaults)", ""},
	"exec.fault_rate":      {keyPlan, "the plan's args (tune.args, setFaults)", ""},
	"exec.faults_min":      {keyPlan, "the plan's args (tune.args, setFaults)", ""},
	"exec.net_close":       {keyPlan, "the plan's args (tune.args, setFaults)", ""},
	"exec.sched":           {keyPlan, "the plan's args (schedArgs, setSched)", ""},
	"exec.compat":          {keyMeta, "what the binary was built with; the line runs the same wasm copy", ""},
	"exec.compat_stale":    {keyMeta, "what the binary was built with; the line runs the same wasm copy", "only for a binary built with stale compat"},
	"exec.pkg":             {keyMeta, "where the package is in another checkout", "only for a -trimpath build (rep.GuestDir)"},
	"exec.pkg_rel":         {keyMeta, "where the package is in another checkout", "only for a -trimpath build (rep.GuestDir)"},
	"exec.mount":           {keyMeta, "whether the mount was the module root (execMountModule): the line's cd mounts the module around its package again (resolveExecMountZone)", "only when the module root was mounted (no key = the package snapshot)"},
	"exec.guest_dir":       {keyMeta, "where the package is in another checkout", "only for a -trimpath build (rep.GuestDir)"},
}

// execKnob reports whether setting e is a knob of mangosim exec (envSettings
// names the command of each in its doc).
func execKnob(e envSetting) bool {
	return strings.HasPrefix(e.doc, "exec:") || strings.HasPrefix(e.doc, "exec and sim.Run:")
}

// sameKnob reports whether env, the value a recording set, and rec, the value
// its header recorded, are the same setting: equal durations, or equal text.
func sameKnob(env, rec string) bool {
	a, errA := time.ParseDuration(env)
	b, errB := time.ParseDuration(rec)
	if errA == nil && errB == nil {
		return a == b
	}
	return env == rec
}

// TestExecReplayLineHeaderKeys (P5, structural): one recording with every
// knob of mangosim exec set, not to its default, and the header it writes.
// Every key of that header is printed by replayEnvPrefix (execReplayKnobs, or
// exec.test as MANGOSIM_WHOLE=1), or is in execHeaderKeys, never both or
// neither; so a new header key, or one a writer renames, fails here until it
// is carried or named as needing no carrying. Each knob of execReplayKnobs is
// tied to its variable by the run: the value set is the value recorded, and
// the printed line sets it again.
func TestExecReplayLineHeaderKeys(t *testing.T) {
	wasm := buildStdWasm(t, faultsDir, "sched")
	env := map[string]string{"MANGOSIM_WHOLE": "1", "MANGOSIM_FAULTS": "net", "MANGOSIM_FAULT_RATE": "2", "MANGOSIM_FAULTS_MIN": "1",
		"MANGOSIM_NETCLOSE": "linux", "MANGOSIM_SCHED": "fifo", "MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2",
		"MANGOSIM_TIMEOUT": "5m", "MANGOSIM_VIRTUAL_LIMIT": "30m", "MANGOSIM_WATCHDOG": "1m",
		"MANGOSIM_CLOCK_CHARGE": "1us", "MANGOSIM_CLOCK_STEP": "2ns", "MANGOSIM_CLOCK_PHASE": "seed", "MANGOSIM_CLOCK_EPOCH": "2026-12-01T00:00:00Z", "MANGOSIM_READ_LAT": "2us", "MANGOSIM_WRITE_LAT": "3us",
		"MANGOSIM_OP_LAT": "4us", "MANGOSIM_SPIN_YIELD": "5us", execFSEnv: "ext4",
		"MANGOSIM_FLAKY_OK": "1", "MANGOSIM_INCONCLUSIVE_OK": "1", "MANGOSIM_UNSUPPORTED_OK": "1", "MANGOSIM_FAULT_SURFACED_OK": "1",
		// The compile cache knobs, not at their defaults: a dir of this
		// test's own and a cap under the default. They choose where the
		// compiled code of the same wasm is kept and which old entries the
		// trim deletes, so they record no header key; if a writer ever
		// records one, the loop below must classify it.
		"MANGOSIM_CACHE": t.TempDir(), "MANGOSIM_CACHE_MAX": "1048576",
		// The worker's way out: the runs are checked in one process (as
		// execMain's always are); it records no header key.
		execPreemptEnv: "1",
		// The examples' demo switch and package knob's (execGuestEnv): they reach
		// the guest, so the header's env records them, and the line repeats them.
		"MANGOSIM_DEMO_BUG": "1", "MANGOSIM_KNOBS": "draw",
		// The verdict setting: it reaches no guest, so it records no header
		// key; set it so every exec knob of envSettings is covered.
		"MANGOSIM_PAIRS_REQUIRE": "1",
		// The native sweep: it acts after the runs, on the report only, so
		// it records no header key; set it so every exec knob is covered.
		"MANGOSIM_NATIVE": "5"}
	for _, e := range envSettings {
		// MANGOSIM_EXEC_WORKER is internal (the supervisor's FIFO): set by
		// hand it ends the run with exit 2 before any run, so no recording has it.
		if execKnob(e) && env[e.name] == "" && e.name != "MANGOSIM_PLAN" && e.name != "MANGOSIM_REPLAY" && e.name != "MANGOSIM_OUT" && e.name != execWorkerEnv {
			t.Errorf("%s (%s): an exec knob this recording does not set; set it, so the key it records is classified", e.name, e.doc)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(env)) { // and nothing else: each name it sets is an exec knob by its doc
		if i := slices.IndexFunc(envSettings, func(e envSetting) bool { return e.name == k }); i < 0 || !execKnob(envSettings[i]) {
			t.Errorf("%s: set by this recording, but envSettings does not document it as an exec knob", k)
		}
	}
	_, out, rep := runExec(t, faultsDir, wasm, env)
	tt := testByName(rep, displayName(""))
	if tt == nil {
		t.Fatalf("no whole-binary test in the report\n%s", out)
	}
	rec := firstSeed(tt, clsFaultFail)
	if rec == nil || rec.PlanReplay == "" {
		t.Fatalf("no failing whole-binary seed with a plan replay line\n%s", out)
	}
	b, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(b, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := h.Exec["test"]; !ok || v != "" {
		t.Fatalf("exec.test %q (recorded %v), want the whole binary, \"\"", v, ok)
	}
	j, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(j, &top); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for k := range top {
		keys[k] = k != "exec"
	}
	for k := range h.Exec {
		keys["exec."+k] = true
	}
	printed := map[string]bool{}
	for _, k := range execReplayKnobs {
		printed["exec."+k.key] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		_, named := execHeaderKeys[k]
		switch {
		case !keys[k]:
		case named && printed[k]:
			t.Errorf("header key %s: in execReplayKnobs and in execHeaderKeys; one kind only", k)
		case !named && !printed[k]:
			t.Errorf("header key %s: in no kind. Print it (execReplayKnobs), or add it to execHeaderKeys: carried by the plan, or not read by the run, and why", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(execHeaderKeys)) {
		c := execHeaderKeys[k]
		if c.kind != keyPrinted && c.kind != keyPlan && c.kind != keyMeta || c.why == "" {
			t.Errorf("execHeaderKeys[%s]: kind %q, why %q; want printed, plan or meta, and a reason", k, c.kind, c.why)
		}
		if !keys[k] && c.cond == "" {
			t.Errorf("execHeaderKeys[%s]: not in the all-knob recording's header and no cond says when it is written", k)
		}
	}
	head, _, ok := strings.Cut(rec.PlanReplay, " mangosim exec ")
	if !ok || !strings.Contains(head, " MANGOSIM_WHOLE=1") {
		t.Errorf("a whole-binary line without MANGOSIM_WHOLE=1:\n%s", rec.PlanReplay)
	}
	if !slices.Contains(h.Env, "MANGOSIM_DEMO_BUG=1") || !strings.Contains(head+" ", " MANGOSIM_DEMO_BUG=1 ") {
		t.Errorf("MANGOSIM_DEMO_BUG=1: recorded env %q; the line must repeat it:\n%s", h.Env, rec.PlanReplay)
	}
	if !strings.Contains(head+" ", " "+execFSEnv+"=ext4 ") || !strings.HasPrefix(h.Disk, "ext4+") {
		t.Errorf("%s=ext4: header disk %q; the line must repeat it:\n%s", execFSEnv, h.Disk, rec.PlanReplay)
	}
	if !slices.Contains(h.Env, "MANGOSIM_KNOBS=draw") {
		t.Errorf("MANGOSIM_KNOBS=draw: recorded env %q", h.Env)
	}
	// The plan file carries the pins (here "off": this fixture resolves no
	// knob), so the line names them through MANGOSIM_PLAN and does not repeat
	// the recorded value, which would contradict the plan (replayEnvPrefix).
	pb, err := os.ReadFile(rec.FaultPlan)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := host.ParsePlan(pb)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := planKnobsArg(p); !ok {
		t.Errorf("the plan %s carries no MANGOSIM_KNOBS pins, so the line must repeat the recorded value:\n%s", rec.FaultPlan, rec.PlanReplay)
	} else if strings.Contains(head+" ", " MANGOSIM_KNOBS=") {
		t.Errorf("MANGOSIM_KNOBS=draw: the plan carries pins, so the line must not repeat it:\n%s", rec.PlanReplay)
	}
	for _, k := range execReplayKnobs {
		v, ok := h.Exec[k.key]
		switch {
		case !ok:
			t.Errorf("%s: execReplayKnobs prints exec.%s, which the all-knob recording did not write", k.env, k.key)
		case !sameKnob(env[k.env], v):
			t.Errorf("exec.%s=%s, but the recording set %s=%q: the row ties the key to another variable", k.key, v, k.env, env[k.env])
		case !strings.Contains(head+" ", " "+k.env+"="+shellQuote(strings.ReplaceAll(v, "µs", "us"))+" "):
			t.Errorf("exec.%s=%s: the line does not set %s to it:\n%s", k.key, v, k.env, rec.PlanReplay)
		}
	}
}

// replayLinePrinters is every function that prints a plan replay line, by
// file: each formats `MANGOSIM_PLAN=... mangosim exec`, each sets the
// header's knobs through replayEnvPrefix, and each names the time zone
// database the run mounted through replayZoneinfo (TestExecReplayLinePrinters).
var replayLinePrinters = map[string]string{
	"shrinkExecCmd":  "exec_shrink.go",
	"writeExecTrace": "exec_report.go",
}

// replayLineFuncs lists the functions of src that format a plan replay line
// (one string literal with `MANGOSIM_PLAN=`, another with the ` mangosim
// exec` command), those that call replayEnvPrefix (two arguments: the header
// and the plan the line names), and those that call replayZoneinfo (one
// argument: the database the run mounted).
func replayLineFuncs(t *testing.T, name, src string) (prints, calls, zones []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			return true
		}
		hasPlan, hasExec := false, false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if s, err := strconv.Unquote(n.Value); err == nil {
					hasPlan = hasPlan || strings.Contains(s, "MANGOSIM_PLAN=")
					hasExec = hasExec || strings.Contains(s, " mangosim exec %s") || strings.HasSuffix(s, " mangosim exec ")
				}
			case *ast.CallExpr:
				// The call passes the header the printer names (an
				// identifier), not one built in place with part of it.
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "replayEnvPrefix" && len(n.Args) == 2 {
					if _, ok := n.Args[0].(*ast.Ident); ok {
						calls = append(calls, fn.Name.Name)
					}
				}
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "replayZoneinfo" && len(n.Args) == 1 {
					zones = append(zones, fn.Name.Name)
				}
			}
			return true
		})
		if hasPlan && hasExec {
			prints = append(prints, fn.Name.Name)
		}
		return true
	})
	return prints, calls, zones
}

// TestExecReplayLinePrinters: a plan replay line is printed only by the
// functions in replayLinePrinters, and each of them sets the header's knobs
// through replayEnvPrefix and names the time zone database through
// replayZoneinfo. A new printer, or one that drops a call, fails here (the
// pattern of TestBundleFileNamesOnlyInTable).
func TestExecReplayLinePrinters(t *testing.T) {
	ents, err := os.ReadDir(testWd)
	if err != nil {
		t.Fatal(err)
	}
	printed := map[string]string{} // function -> file
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || !nonTestGo(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(testWd, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		prints, calls, zones := replayLineFuncs(t, e.Name(), string(b))
		for _, fn := range prints {
			printed[fn] = e.Name()
			if replayLinePrinters[fn] != e.Name() {
				t.Errorf("%s: %s prints a plan replay line and is not in replayLinePrinters: it sets the header's knobs through replayEnvPrefix, then it is listed", e.Name(), fn)
			}
			if !slices.Contains(calls, fn) {
				t.Errorf("%s: %s prints a plan replay line without replayEnvPrefix: the knobs the header records do not reach it", e.Name(), fn)
			}
			if !slices.Contains(zones, fn) {
				t.Errorf("%s: %s prints a plan replay line without replayZoneinfo: the time zone database the run mounted does not reach it", e.Name(), fn)
			}
		}
	}
	for fn, f := range replayLinePrinters {
		if printed[fn] != f {
			t.Errorf("%s prints no plan replay line in %s (found in %q): drop it from replayLinePrinters, or it moved", fn, f, printed[fn])
		}
	}
	// The scan itself, on planted source: a line built by a format and one by
	// concatenation, a printer without the calls, an error message that names
	// MANGOSIM_PLAN, a caller that prints no line, a printer that passes a
	// header built in place (part of its own), and one that calls
	// replayZoneinfo with two arguments (a copy of the old rule beside it).
	const planted = `package main

func a(h host.Header) string {
	return fmt.Sprintf("cd %s && MANGOSIM_PLAN=%s%s mangosim exec %s %s", d, p, replayEnvPrefix(h, p), w, args)
}

func b(h host.Header) string {
	return fmt.Sprintf("mangosim shrink: replay: cd %s && MANGOSIM_PLAN=%s mangosim exec %s %s", d, p, w, args)
}

func c(p string) string {
	return "MANGOSIM_PLAN=" + p + " mangosim exec "
}

func d(p string) error {
	return fmt.Errorf("MANGOSIM_PLAN=%s: %w", p, err)
}

func e(h host.Header) string {
	return replayEnvPrefix(h, p) + " mangosim replay"
}

func f(h host.Header) string {
	return fmt.Sprintf("cd %s && MANGOSIM_PLAN=%s%s mangosim exec %s %s", d, p, replayEnvPrefix(host.Header{Exec: h.Exec}, p), w, args)
}

func g(h host.Header, z string) string {
	return fmt.Sprintf("cd %s && MANGOSIM_PLAN=%s%s%s mangosim exec %s %s", d, p, replayEnvPrefix(h, p), replayZoneinfo(z, os.Getenv), w, args)
}

func i(z string) string {
	return fmt.Sprintf("cd %s && MANGOSIM_PLAN=%s%s mangosim exec %s %s", d, p, replayZoneinfo(z), w, args)
}
`
	prints, calls, zones := replayLineFuncs(t, "planted.go", planted)
	if got, want := slices.Sorted(slices.Values(prints)), []string{"a", "b", "c", "f", "g", "i"}; !slices.Equal(got, want) {
		t.Errorf("planted source: printers %v, want %v", got, want)
	}
	if got, want := slices.Sorted(slices.Values(calls)), []string{"a", "e", "g"}; !slices.Equal(got, want) {
		t.Errorf("planted source: callers of replayEnvPrefix %v, want %v", got, want)
	}
	if got, want := zones, []string{"i"}; !slices.Equal(got, want) {
		t.Errorf("planted source: callers of replayZoneinfo %v, want %v", got, want)
	}
}
