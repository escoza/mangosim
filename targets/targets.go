// Package targets holds the registry of the systems mangosim can run: one
// sim.Target per target package (targets/<name>/target.go) plus the raft
// runner's family entries, looked up by name for the -target flag and the
// commands. See SPEC.md.
package targets

import (
	"fmt"
	"strings"

	"go.escoza.com/mangosim/sim"
	"go.escoza.com/mangosim/targets/memberlist"
	"go.escoza.com/mangosim/targets/nsq"
	"go.escoza.com/mangosim/targets/pebble"
	"go.escoza.com/mangosim/targets/raft"
)

// All is the registry of targets, in name order: one entry per
// targets/<name> package, and the raft runner's family entries
// (targets/raft.Families) under their own names. A new target is one line
// here plus its package (a family: plus its line in Families); the table
// tests (targets_test.go) fail on a package or a family missing from it.
// Nothing draws from this table, so its order is not a trace contract;
// Names() prints it.
var All = []sim.Target{raft.Badger, memberlist.Target, nsq.Target, pebble.Target, raft.Target, raft.Rosedb}

// Lookup returns the target named name. The empty name is an error here:
// the default is a flag default (raft), not a registry fact.
func Lookup(name string) (sim.Target, error) {
	for _, t := range All {
		if t.Name == name {
			return t, nil
		}
	}
	return sim.Target{}, fmt.Errorf("unknown target %q (known: %s)", name, strings.Join(Names(), ", "))
}

// Names lists the registry names in table order, for the usage text.
func Names() []string {
	names := make([]string, len(All))
	for i, t := range All {
		names[i] = t.Name
	}
	return names
}
