package main

import (
	"fmt"
	"io"
)

// benchResults holds what a bench run measured. A zero value means "not
// measured" (the scenario was not selected with -only).
type benchResults struct {
	// J: parallelism the run used (-jobs, count); <=1 skips the at-j line.
	J                  int
	S1Raft, S1KV       float64 // seeds/s per core at j=1
	ParRaft, ParKV     float64 // seeds/s per core at j=J
	Net, Map, JSON, Sh float64 // slowdown versus native (x)
}

// verdict is "NOT MEASURED" for an unmeasured value, else MET or NOT MET.
// atLeast: the bar is a minimum (throughput); otherwise a maximum (slowdown).
func verdict(v, bar float64, atLeast bool) string {
	switch {
	case v == 0:
		return "NOT MEASURED"
	case atLeast && v >= bar, !atLeast && v <= bar:
		return "MET"
	}
	return "NOT MET"
}

func val(v float64, format string) string {
	if v == 0 {
		return "not measured"
	}
	return fmt.Sprintf(format, v)
}

// printVerdicts writes the floor and stretch goal lines. Every bar gets an explicit value and
// MET / NOT MET / NOT MEASURED.
func printVerdicts(w io.Writer, r benchResults) {
	// The labels are padded to one width, so the bars line up. Floor and stretch goal throughput are per-core bars at j=1 (master plan section 2).
	fmt.Fprintf(w, "floor        raft >=0.5 seeds/s/core at j=1: %s  %s\n", val(r.S1Raft, "%.2f"), verdict(r.S1Raft, 0.5, true))
	fmt.Fprintf(w, "floor        kv >=15 seeds/s/core at j=1: %s  %s\n", val(r.S1KV, "%.2f"), verdict(r.S1KV, 15, true))
	fmt.Fprintf(w, "stretch goal raft >=1.0 seeds/s/core at j=1: %s  %s\n", val(r.S1Raft, "%.2f"), verdict(r.S1Raft, 1.0, true))
	fmt.Fprintf(w, "stretch goal kv >=25 seeds/s/core at j=1: %s  %s\n", val(r.S1KV, "%.2f"), verdict(r.S1KV, 25, true))
	fmt.Fprintf(w, "stretch goal net-bound slowdown <=3x: %s  %s\n", val(r.Net, "%.1fx"), verdict(r.Net, 3, false))
	fmt.Fprintf(w, "stretch goal cpu map slowdown <=3x: %s  %s\n", val(r.Map, "%.1fx"), verdict(r.Map, 3, false))
	fmt.Fprintf(w, "stretch goal cpu json slowdown <=6x: %s  %s\n", val(r.JSON, "%.1fx"), verdict(r.JSON, 6, false))
	fmt.Fprintf(w, "stretch goal cpu sha256 slowdown <=3x: %s  %s\n", val(r.Sh, "%.1fx"), verdict(r.Sh, 3, false))
	if r.J > 1 && (r.ParRaft > 0 || r.ParKV > 0) {
		scale := func(par, one float64) string {
			if par == 0 || one == 0 {
				return "not measured"
			}
			return fmt.Sprintf("%.0f%% of j=1", 100*par/one)
		}
		fmt.Fprintf(w, "at j=%d per core: raft %s (%s), kv %s (%s)\n", r.J,
			val(r.ParRaft, "%.2f"), scale(r.ParRaft, r.S1Raft), val(r.ParKV, "%.2f"), scale(r.ParKV, r.S1KV))
	}
}
