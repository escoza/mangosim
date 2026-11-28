package host

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseMix parses a -mix flag such as "partition=3,power=2,kill" into m.
// The kind names are the faultKinds rows' mix names, in the table's (draw)
// order: partition, oneway, leader, kill, power, powerall, pause, clock,
// slowdisk, diskfull, badrange, fsro, fsshutdown, slowio, crossfile — the table
// is the list.
// A kind with no "=n" gets weight 0, as the raftsim flag always did.
func ParseMix(spec string, m *FaultMix) error {
	for _, kv := range strings.Split(spec, ",") {
		k, v, hasV := strings.Cut(kv, "=")
		fk := mixRow(k)
		if fk == nil {
			return fmt.Errorf("unknown fault kind %q", k)
		}
		p := fk.weight(m)
		*p = 0
		if hasV {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return fmt.Errorf("bad weight %q for fault kind %q", v, k)
			}
			*p = n
		}
	}
	return nil
}

// Effective is the mix planRandom actually draws from: DefaultMix when m is
// the zero value.
func (m FaultMix) Effective() FaultMix {
	if m.total() == 0 {
		return DefaultMix
	}
	return m
}
