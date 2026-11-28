package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"go.escoza.com/mangosim/knownbug"
)

// knownbugCmd is `mangosim knownbug [-masks TARGET | -json]`: it prints the
// known-bug registry (knownbug/bugs.json) for people (no flag), for
// shell (-masks, one mask name per line) and for Python (-json). Exit 0 on
// success, 2 on a bad flag, an unknown target or a registry that fails to
// load; it never prints a partial answer.
func knownbugCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("knownbug", flag.ContinueOnError)
	fs.SetOutput(stderr)
	masks := fs.String("masks", "", "print the mask names of the known rows of this target, one per line")
	asJSON := fs.Bool("json", false, "print the registry as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || (*asJSON && *masks != "") {
		fmt.Fprintln(stderr, "usage: mangosim knownbug [-masks TARGET | -json]")
		return 2
	}
	reg, err := knownbug.Load()
	if err != nil {
		fmt.Fprintln(stderr, "mangosim knownbug:", err)
		return 2
	}
	switch {
	case *asJSON:
		b, err := json.MarshalIndent(reg, "", "  ")
		if err != nil {
			fmt.Fprintln(stderr, "mangosim knownbug:", err)
			return 2
		}
		fmt.Fprintf(stdout, "%s\n", b)
	case *masks != "":
		if !knownbug.IsTarget(*masks) {
			fmt.Fprintf(stderr, "mangosim knownbug: unknown target %q\n", *masks)
			return 2
		}
		for _, m := range reg.Masks(*masks) {
			fmt.Fprintln(stdout, m)
		}
	default:
		for _, b := range reg {
			fmt.Fprintf(stdout, "%-12s %-5s %-14s %q  repro: seed %d %v\n", b.ID, b.Target, b.Status, b.Sig.Class, b.Repro.Seed, b.Repro.Args)
		}
	}
	return 0
}
