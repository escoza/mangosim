package main

import (
	"strings"
	"testing"
)

// checkSchedMode backs `mangosim -schedmode` and `mangosim bench -schedmode`: the
// default needs nothing from the guest, an invalid mode is named, and an
// explicit one is refused for a module without the sched set (here an empty,
// unparseable one, which SchedMode reports as having none).
func TestCheckSchedMode(t *testing.T) {
	for _, v := range []string{"", "random"} {
		if err := checkSchedMode(v, nil); err != nil {
			t.Errorf("-schedmode %q: %v, want none (the default)", v, err)
		}
	}
	for _, v := range []string{"lifo", "pct:17", "pct:04", "FIFO"} {
		if err := checkSchedMode(v, nil); err == nil || !strings.Contains(err.Error(), "-schedmode") {
			t.Errorf("-schedmode %q: err %v, want a -schedmode error", v, err)
		}
	}
	for _, v := range []string{"fifo", "pct:0", "pct:4"} {
		if err := checkSchedMode(v, nil); err == nil || !strings.Contains(err.Error(), "no sched set") {
			t.Errorf("-schedmode %q on a guest without the set: err %v, want 'no sched set'", v, err)
		}
	}
}
