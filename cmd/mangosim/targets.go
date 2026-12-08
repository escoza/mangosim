package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"go.escoza.com/mangosim/targets"
)

// targetJSON is one -json registry entry: name, family, and extra fields
// additive.
type targetJSON struct {
	Name string `json:"name"` // the registry entry's name
	// Family is the entry's sim.Target.Family: the registry name of the
	// target whose scenario, flags, checks and runner the entry shares (a
	// kit guest the raft runner registers under its own name). "" = none;
	// the key is then omitted, so a reader written before the field stands.
	Family string `json:"family,omitempty"`
}

// targetsCmd is `mangosim targets [-json]`: it prints the target registry
// (targets/targets.go) for shell (one name per line, `for`-able) and
// for Python (-json: one {"name": ..., "family": ...} object per target,
// family only on a raft runner's family entry, which its records read
// under: the sweep scripts judge a family's records with its runner's
// checker). Exit 0 on success and on -h, 2 on a bad flag or an extra
// argument.
func targetsCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("targets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the registry as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: mangosim targets [-json]")
		return 2
	}
	if *asJSON {
		reg := make([]targetJSON, len(targets.All))
		for i, t := range targets.All {
			reg[i] = targetJSON{Name: t.Name, Family: t.Family}
		}
		b, err := json.MarshalIndent(reg, "", "  ")
		if err != nil {
			fmt.Fprintln(stderr, "mangosim targets:", err)
			return 2
		}
		fmt.Fprintf(stdout, "%s\n", b)
	} else {
		for _, n := range targets.Names() {
			fmt.Fprintln(stdout, n)
		}
	}
	return 0
}
