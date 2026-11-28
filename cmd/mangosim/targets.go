package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"go.escoza.com/mangosim/targets"
)

// targetJSON is one -json registry entry: name today, extra fields additive.
type targetJSON struct {
	Name string `json:"name"` // the registry entry's name
}

// targetsCmd is `mangosim targets [-json]`: it prints the target registry
// (targets/targets.go) for shell (one name per line, `for`-able) and
// for Python (-json: one {"name": ...} object per target). Exit 0 on
// success and on -h, 2 on a bad flag or an extra argument.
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
			reg[i] = targetJSON{Name: t.Name}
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
