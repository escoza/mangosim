package main

// envTier is how far a MANGOSIM_* setting is promised (docs/compatibility.md,
// "Stable commands and settings in 0.x").
type envTier string

const (
	envStable       envTier = "stable"       // in the 0.x promise: the name and its value form stay
	envExperimental envTier = "experimental" // may change or be removed in any 0.x release
	envInternal     envTier = "internal"     // the tool sets or uses it for itself; never a user setting
)

// envSetting is one MANGOSIM_* name that the non-test Go code of the module holds
// in a string literal.
type envSetting struct {
	name string  // the full name, MANGOSIM_ and upper-case words
	tier envTier // the promise on it; never empty
	doc  string  // one line: what it sets or carries; never empty
}

// envSettings is every MANGOSIM_* name in a string literal of the module's non-test
// Go code, sorted by name. TestEnvVars scans the code against it in both
// directions, and TestEnvVarsDocumented ties it to mangosim exec -h and the
// docs, so a new setting cannot ship unlisted or undocumented.
var envSettings = []envSetting{
	{"MANGOSIM_ALLOW_UDP", envExperimental, "sim.Run: run a guest whose own code calls UDP APIs"},
	{"MANGOSIM_BUILD_VERBOSE", envExperimental, "sim.Run: print the guest build's go command and output"},
	{"MANGOSIM_CACHE", envExperimental, "exec and sim.Run: the wazero compile cache dir (off for none)"},
	{"MANGOSIM_CACHE_MAX", envExperimental, "exec: the compile cache size cap in bytes per wazero version"},
	{"MANGOSIM_CLOCK_CHARGE", envExperimental, "exec: mean virtual time charged per clock read"},
	{"MANGOSIM_CLOCK_EPOCH", envExperimental, "exec: realtime clock start, RFC3339"},
	{"MANGOSIM_CLOCK_PHASE", envExperimental, "exec: realtime clock start, none or seed"},
	{"MANGOSIM_DATA", envInternal, "viewer: the HTML placeholder the trace data replaces; not an environment variable"},
	{"MANGOSIM_DEMO_BUG", envExperimental, "exec: passed to the test binary when set, the examples' planted-bug switch"},
	{"MANGOSIM_ENV_GOFLAGS", envInternal, "env: the GOFLAGS mangosim env exported, for the re-evaluation check"},
	{"MANGOSIM_ENV_GOMOD", envInternal, "env: the go.mod of the module the -modfile is for, for mangosim exec's module check"},
	{"MANGOSIM_ENV_GOROOT", envInternal, "env: the shadow GOROOT mangosim env exported, for the re-evaluation undo"},
	{"MANGOSIM_ENV_USER_GOFLAGS", envInternal, "env: the user's own GOFLAGS that mangosim env kept"},
	{"MANGOSIM_ENV_USER_GOFLAGS_FILE", envInternal, "env: 1 when the user's GOFLAGS came from the go env file"},
	{"MANGOSIM_ENV_USER_GOROOT", envInternal, "env: the user's GOROOT before mangosim env's shadow GOROOT"},
	{"MANGOSIM_ENV_USER_GOTOOLCHAIN", envInternal, "env: the user's GOTOOLCHAIN before mangosim env's GOTOOLCHAIN=local"},
	{"MANGOSIM_ENV_USER_GOWORK", envInternal, "env: the user's GOWORK before mangosim env's GOWORK=off"},
	{"MANGOSIM_EXEC_WORKER", envInternal, "exec: the control pipe (a FIFO) the supervisor gives the worker it starts; set by the supervisor, never by a user"},
	{"MANGOSIM_FASTPATH", envExperimental, "sim.Run: route sha256 and crc32 to the host in the guest build"},
	{"MANGOSIM_FAULTS", envStable, "exec: the per-op fault profile, one of the execProfiles keys or none"},
	{"MANGOSIM_FAULTS_MIN", envExperimental, "exec: at least one fault in every test with a faultable op"},
	{"MANGOSIM_FAULT_RATE", envExperimental, "exec: multiplier on every probability of the fault profile"},
	{"MANGOSIM_FAULT_SURFACED_OK", envStable, "exec: fault-surfaced tests (a fault-fail whose own check reported the injected error) do not fail the package"},
	{"MANGOSIM_FD", envInternal, "lab native probe: the lockstep host's file descriptor"},
	{"MANGOSIM_FLAKY_OK", envStable, "exec: flaky tests do not fail the package"},
	{execFSEnv, envExperimental, "exec: the filesystem profile of the test's disk, posix, ext4 or xfs"},
	{"MANGOSIM_INCONCLUSIVE_OK", envStable, "exec: inconclusive tests do not fail the package"},
	{"MANGOSIM_J", envStable, "exec and sim.Run: parallel runs"},
	{"MANGOSIM_KEEP_DISK", envExperimental, "exec and sim.Run with MANGOSIM_REPLAY: write the replayed seed's surviving files to this directory (replay -keep-disk)"},
	{"MANGOSIM_KEEP_DISK_MAX_MB", envExperimental, "exec and sim.Run with MANGOSIM_REPLAY: with MANGOSIM_KEEP_DISK, the most MiB the tree may take (default 1024)"},
	{"MANGOSIM_KNOBS", envExperimental, "exec: passed to the test binary when set; package knob draws library tunables from the seed"},
	{"MANGOSIM_NETCLOSE", envExperimental, "exec: socket close model, posix or linux"},
	{"MANGOSIM_OP_LAT", envExperimental, "exec: mean virtual time of one metadata disk call"},
	{"MANGOSIM_OUT", envStable, "exec and sim.Run: the report root"},
	{"MANGOSIM_PAIRS_REQUIRE", envExperimental, "exec: fail the package when a test declares a pair that no seed reached"},
	{"MANGOSIM_PLAN", envStable, "exec: replay an exact fault plan file; sim.Run (experimental): run a shrunk plan of the scenario"},
	{"MANGOSIM_PLAN_STATUS", envInternal, "sim.Run: the file a MANGOSIM_PLAN run writes its outcome to, for mangosim shrink"},
	{"MANGOSIM_READ_LAT", envExperimental, "exec: mean virtual time of one disk read"},
	{"MANGOSIM_REPLAY", envStable, "exec and sim.Run: replay one recorded trace"},
	{"MANGOSIM_REPLAY_STATUS", envInternal, "sim.Run: the file a replayed run writes its outcome to, for mangosim replay"},
	{"MANGOSIM_SCHED", envExperimental, "exec: goroutine order of a binary built with the sched set, random, fifo or pct:D"},
	{"MANGOSIM_SEED", envInternal, "lab native probe: the seed the lockstep host passes"},
	{"MANGOSIM_SEEDS", envStable, "exec and sim.Run: the seed range a:b"},
	{"MANGOSIM_SHRINK", envInternal, "sim.Run: the shrink request file mangosim shrink writes, for its run inside the test"},
	{"MANGOSIM_SPIN_YIELD", envExperimental, "exec: virtual time a test blocks after 1024 host calls without a real block"},
	{"MANGOSIM_STRICT_HOST", envExperimental, "replay: refuse a trace of a different host build or toolchain"},
	{"MANGOSIM_TIMEOUT", envStable, "exec: wall-clock limit per (test, seed)"},
	{"MANGOSIM_TIMEOUT_PREEMPT", envExperimental, "exec: enforce MANGOSIM_TIMEOUT through the compiled loop checks in one process, without the worker"},
	{"MANGOSIM_UNSUPPORTED_OK", envStable, "exec: unsupported tests do not fail the package"},
	{"MANGOSIM_VIRTUAL_LIMIT", envExperimental, "exec: virtual-time limit per run"},
	{"MANGOSIM_WATCHDOG", envExperimental, "exec: wall time one scheduler step may hold its thread"},
	{"MANGOSIM_WHOLE", envExperimental, "exec: run the whole binary per seed instead of each test"},
	{"MANGOSIM_WRITE_LAT", envExperimental, "exec: mean virtual time of one disk write"},
	{"MANGOSIM_YIELD", envExperimental, "the -yield percent for a guest built with the yield set"},
}
