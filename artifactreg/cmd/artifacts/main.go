// Command artifacts prints the artifact share of every target: how many
// registry rows it has, of which causes, and for each sweep that found them,
// how many of the flagged seeds were artifacts.
package main

import (
	"fmt"
	"os"

	"go.escoza.com/mangosim/artifactreg"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	r, err := artifactreg.Load()
	if err != nil {
		return err
	}
	for _, tg := range artifactreg.Targets {
		s := r.Share(tg.Name)
		fmt.Printf("%s: %d artifact(s)\n", tg.Name, s.Entries)
		for _, c := range artifactreg.Causes {
			if n := s.ByCause[artifactreg.Cause(c.Name)]; n > 0 {
				fmt.Printf("  cause %s: %d\n", c.Name, n)
			}
		}
		for _, j := range s.Jobs {
			fmt.Printf("  job %s: %d of %d flagged seed(s) are artifacts (sweep of %d seeds)\n", j.Job, j.Entries, j.Flagged, j.Seeds)
		}
	}
	return nil
}
