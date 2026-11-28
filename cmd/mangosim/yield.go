package main

import (
	"flag"
	"fmt"

	"go.escoza.com/mangosim/host"
)

// yieldEnv is the environment variable behind -yield (Q5, experimental):
// the percent chance that a guest built with the stdoverlay yield set
// yields at each yield point. An explicit -yield wins.
const yieldEnv = "MANGOSIM_YIELD"

// yieldUsage is the -yield help text of the mangosim run command.
const yieldUsage = "EXPERIMENTAL: percent chance, 0-100, that a guest built with the stdoverlay yield set calls runtime.Gosched at each channel op, select, sync.Mutex/RWMutex lock or unlock and time.Now (0 = off; env " + yieldEnv + ")"

// envYield sets *dst from MANGOSIM_YIELD when fs has no explicit -yield. It is
// applied by the commands that start runs (mangosim, mangosim sweep), never when a
// replay parses a trace's args, so the environment cannot change a replay.
func envYield(fs *flag.FlagSet, getenv func(string) string, dst *uint32) error {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == "yield" })
	v := getenv(yieldEnv)
	if set || v == "" {
		return nil
	}
	n, err := host.ParseYield(v)
	if err != nil {
		return fmt.Errorf("%s: %w", yieldEnv, err)
	}
	*dst = n
	return nil
}

// checkYield refuses a non-zero yield for a guest built without the yield
// set, where it would do nothing.
func checkYield(pct uint32, wasm []byte) error {
	if pct > 0 && !host.YieldSet(wasm) {
		return fmt.Errorf("-yield %d: the guest has no yield set (build it with mangosim build -std ...,yield), so the flag would do nothing", pct)
	}
	return nil
}
