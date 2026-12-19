package main

// envTier is how far a MANGOSIM_* setting is promised (docs/compatibility.md,
// "Stable commands and settings in 0.x").
type envTier string

const (
	envStable       envTier = "stable"       // in the 0.x promise: the name and its value form stay
	envExperimental envTier = "experimental" // may change or be removed in any 0.x release
	envInternal     envTier = "internal"     // the tool sets or uses it for itself; never a user setting
)

// execUse is what mangosim exec does with a MANGOSIM_* name: the one word the
// ignored-setting warning (execIgnoredEnv) acts on, so envSettings stays the
// one table that says which settings each command reads. Every row names one;
// TestEnvVars refuses a row that does not.
type execUse string

const (
	execReads   execUse = "reads"   // mangosim exec parses it or forwards it to the guest; never warned about
	execWarns   execUse = "warns"   // a setting of another command (mangosim, sweep, replay, sim.Run); warned about as unused
	execUnknown execUse = "unknown" // no command takes it from a user (the lab probe's names); warned about as unknown
	execQuiet   execUse = "quiet"   // mangosim may have put it in this environment itself (mangosim env's exports, a variable set for a child process); never warned about
)

// envSetting is one MANGOSIM_* name that the non-test Go code of the module holds
// in a string literal.
type envSetting struct {
	name    string  // the full name, MANGOSIM_ and upper-case words
	tier    envTier // the promise on it; never empty
	doc     string  // one line: what it sets or carries; never empty
	exec    execUse // what mangosim exec does with it (execUse); never empty
	instead string  // what to use instead under mangosim exec, after "has no effect"; "" = no hint
}

// envSettings is every MANGOSIM_* name in a string literal of the module's non-test
// Go code, sorted by name. TestEnvVars scans the code against it in both
// directions, and TestEnvVarsDocumented ties it to mangosim exec -h and the
// docs, so a new setting cannot ship unlisted or undocumented.
var envSettings = []envSetting{
	{"MANGOSIM_ALLOW_UDP", envExperimental, "sim.Run: run a guest whose own code calls UDP APIs", execWarns, ""},
	{"MANGOSIM_BUILD_VERBOSE", envExperimental, "sim.Run: print the guest build's go command and output", execWarns, ""},
	{"MANGOSIM_CACHE", envExperimental, "exec and sim.Run: the wazero compile cache dir (off for none)", execReads, ""},
	{"MANGOSIM_CACHE_MAX", envExperimental, "exec: the compile cache size cap in bytes per wazero version", execReads, ""},
	{"MANGOSIM_CLOCK_CHARGE", envExperimental, "exec: mean virtual time charged per clock read", execReads, ""},
	{"MANGOSIM_CLOCK_EPOCH", envExperimental, "exec: realtime clock start, RFC3339", execReads, ""},
	{"MANGOSIM_CLOCK_PHASE", envExperimental, "exec: realtime clock start, none or seed", execReads, ""},
	{"MANGOSIM_CLOCK_STEP", envExperimental, "exec: fixed virtual time added per clock read, 0 = off (default 1ns)", execReads, ""},
	{"MANGOSIM_DATA", envInternal, "viewer: the HTML placeholder the trace data replaces; not an environment variable", execQuiet, ""},
	{"MANGOSIM_DEMO_BUG", envExperimental, "exec: passed to the test binary when set, the examples' planted-bug switch", execReads, ""},
	{"MANGOSIM_ENV_GOFLAGS", envInternal, "env: the GOFLAGS mangosim env exported, for the re-evaluation check", execQuiet, ""},
	{"MANGOSIM_ENV_GOMOD", envInternal, "env: the go.mod of the module the -modfile is for, for mangosim exec's module check", execQuiet, ""},
	{"MANGOSIM_ENV_GOROOT", envInternal, "env: the shadow GOROOT mangosim env exported, for the re-evaluation undo", execQuiet, ""},
	{"MANGOSIM_ENV_USER_GOFLAGS", envInternal, "env: the user's own GOFLAGS that mangosim env kept", execQuiet, ""},
	{"MANGOSIM_ENV_USER_GOFLAGS_FILE", envInternal, "env: 1 when the user's GOFLAGS came from the go env file", execQuiet, ""},
	{"MANGOSIM_ENV_USER_GOROOT", envInternal, "env: the user's GOROOT before mangosim env's shadow GOROOT", execQuiet, ""},
	{"MANGOSIM_ENV_USER_GOTOOLCHAIN", envInternal, "env: the user's GOTOOLCHAIN before mangosim env's GOTOOLCHAIN=local", execQuiet, ""},
	{"MANGOSIM_ENV_USER_GOWORK", envInternal, "env: the user's GOWORK before mangosim env's GOWORK=off", execQuiet, ""},
	{"MANGOSIM_EXEC_WORKER", envInternal, "exec: the control pipe (a FIFO) the supervisor gives the worker it starts; set by the supervisor, never by a user", execQuiet, ""},
	{"MANGOSIM_FASTPATH", envExperimental, "sim.Run: route sha256 and crc32 to the host in the guest build", execWarns, ""},
	{"MANGOSIM_FAULTS", envStable, "exec: the per-op fault profile, one of the execProfiles keys or none", execReads, ""},
	{"MANGOSIM_FAULTS_MIN", envExperimental, "exec: at least one fault in every test with a faultable op", execReads, ""},
	{"MANGOSIM_FAULT_RATE", envExperimental, "exec: multiplier on every probability of the fault profile", execReads, ""},
	{"MANGOSIM_FAULT_SURFACED_OK", envStable, "exec: fault-surfaced tests (a fault-fail whose own check reported the injected error) do not fail the package", execReads, ""},
	{"MANGOSIM_FD", envInternal, "lab native probe: the lockstep host's file descriptor", execUnknown, ""},
	{"MANGOSIM_FLAKY_OK", envStable, "exec: flaky tests do not fail the package", execReads, ""},
	{execFSEnv, envExperimental, "exec: the filesystem profile of the test's disk, posix, ext4 or xfs", execReads, ""},
	{"MANGOSIM_INCONCLUSIVE_OK", envStable, "exec: inconclusive tests do not fail the package", execReads, ""},
	{"MANGOSIM_J", envStable, "exec and sim.Run: parallel runs", execReads, ""},
	{"MANGOSIM_KEEP_DISK", envExperimental, "exec and sim.Run with MANGOSIM_REPLAY: write the replayed seed's surviving files to this directory (replay -keep-disk)", execReads, ""},
	{"MANGOSIM_KEEP_DISK_MAX_MB", envExperimental, "exec and sim.Run with MANGOSIM_REPLAY: with MANGOSIM_KEEP_DISK, the most MiB the tree may take (default 1024)", execReads, ""},
	{"MANGOSIM_KNOBS", envExperimental, "exec: passed to the test binary when set; package knob draws library tunables from the seed", execReads, ""},
	{"MANGOSIM_NATIVE", envExperimental, "exec: run each stable-fail test's native go test N times (default off: print the command alone)", execReads, ""},
	{"MANGOSIM_NETCLOSE", envExperimental, "exec: socket close model, posix or linux", execReads, ""},
	{"MANGOSIM_OP_LAT", envExperimental, "exec: mean virtual time of one metadata disk call (default 2us)", execReads, ""},
	{"MANGOSIM_OUT", envStable, "exec and sim.Run: the report root", execReads, ""},
	{"MANGOSIM_PAIRS_REQUIRE", envExperimental, "exec: fail the package when a test declares a pair that no seed reached", execReads, ""},
	{"MANGOSIM_PLAN", envStable, "exec: replay an exact fault plan file; sim.Run (experimental): run a shrunk plan of the scenario", execReads, ""},
	{"MANGOSIM_PLAN_STATUS", envInternal, "sim.Run: the file a MANGOSIM_PLAN run writes its outcome to, for mangosim shrink", execQuiet, ""},
	{"MANGOSIM_READ_LAT", envExperimental, "exec: mean virtual time of one disk read", execReads, ""},
	{"MANGOSIM_REPLAY", envStable, "exec and sim.Run: replay one recorded trace", execReads, ""},
	{"MANGOSIM_REPLAY_STATUS", envInternal, "sim.Run: the file a replayed run writes its outcome to, for mangosim replay", execQuiet, ""},
	{"MANGOSIM_SCHED", envExperimental, "exec: goroutine order of a binary built with the sched set, random, fifo or pct:D", execReads, ""},
	{"MANGOSIM_SEED", envInternal, "lab native probe: the seed the lockstep host passes", execUnknown, ""},
	{"MANGOSIM_SEEDS", envStable, "exec and sim.Run: the seed range a:b", execReads, ""},
	{"MANGOSIM_SHRINK", envInternal, "sim.Run: the shrink request file mangosim shrink writes, for its run inside the test", execQuiet, ""},
	{"MANGOSIM_SPIN_YIELD", envExperimental, "exec: virtual time a test blocks after 1024 host calls without a real block", execReads, ""},
	{"MANGOSIM_STRICT_HOST", envExperimental, "replay: refuse a trace of a different host build or toolchain", execWarns, ""},
	{"MANGOSIM_TIMEOUT", envStable, "exec: wall-clock limit per (test, seed)", execReads, ""},
	{"MANGOSIM_TIMEOUT_PREEMPT", envExperimental, "exec: enforce MANGOSIM_TIMEOUT through the compiled loop checks in one process, without the worker", execReads, ""},
	{"MANGOSIM_UNSUPPORTED_OK", envStable, "exec: unsupported tests do not fail the package", execReads, ""},
	{"MANGOSIM_VIRTUAL_LIMIT", envExperimental, "exec: virtual-time limit per run", execReads, ""},
	{"MANGOSIM_WATCHDOG", envExperimental, "exec: wall time one scheduler step may hold its thread", execReads, ""},
	{"MANGOSIM_WHOLE", envExperimental, "exec: run the whole binary per seed instead of each test", execReads, ""},
	{"MANGOSIM_WRITE_LAT", envExperimental, "exec: mean virtual time of one disk write (default 8us)", execReads, ""},
	{"MANGOSIM_YIELD", envExperimental, "the -yield percent for a guest built with the yield set", execWarns, `build the guest with the sched standard-library set and set MANGOSIM_SCHED instead; see "Schedule exploration" in docs/concepts.md`},
}
