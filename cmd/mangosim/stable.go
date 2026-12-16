package main

// experimentalFlag starts the usage text of a flag, or the -h text of a
// MANGOSIM_FAULTS profile, outside the promise.
const experimentalFlag = "experimental: "

// stableFlags are the flags of each stable command (command.stable) that
// docs/compatibility.md promises: flag name -> the value type word its -h
// line prints ("" for a bool). Every other flag of a stable command starts
// its usage text with "experimental: ". The promise is the name and the
// type, not the default or the wording. TestStableCLI reads the flags from
// the -h goldens, so a flag a helper registers is seen too.
var stableFlags = map[string]map[string]string{
	"test":    {"seeds": "string", "j": "int", "out": "string", "cache": "string", "run": "string", "timeout": "string", "v": ""},
	"exec":    {}, // options are MANGOSIM_* settings (envSettings); -test.* pass through
	"env":     {"std": "string", "dir": "string"},
	"replay":  {"wasm": "string", "cache": "string", "strict-host": ""},
	"view":    {"o": "string"},
	"build":   {"v": "", "o": "string", "std": "string", "tags": "string"},
	"version": {}, // takes no flags (-h prints its usage)
}

// stableExitCodes are the exit codes each stable command can return, as the
// "Exit codes" table of docs/compatibility.md lists them (TestStableExitCodes).
// test also passes on any other code of the go test it runs.
var stableExitCodes = map[string][]int{
	"test":    {0, 1, 2},
	"exec":    {0, 1, 2, 3},
	"env":     {0, 2},
	"replay":  {0, 1, 2, 3},
	"view":    {0, 1, 2},
	"build":   {0, 1, 2},
	"version": {0, 2},
}

// stableStdSets is the tier of every -std set name the parser accepts
// (stdSets: the stdoverlay sets and "none"): true for a set
// docs/compatibility.md promises, false for an experimental one.
// TestStableStdSets ties it to the page's sentence and to the parser.
var stableStdSets = map[string]bool{
	"fastpath": true,
	"net":      true,
	"exec":     true,
	"syscall":  true,
	"none":     true,
	"sched":    false,
	"yield":    false,
	"leak":     false,
	"cleanup":  false,
}
