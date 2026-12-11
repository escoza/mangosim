package sim

import (
	"fmt"
	"strings"
)

// finals extracts the last FINAL line of each node and checks convergence.
func finals(trace []byte, nodes int) (map[int]string, bool) {
	out := map[int]string{}
	for _, line := range strings.Split(string(trace), "\n") {
		i := strings.Index(line, "| FINAL ")
		if i < 0 {
			continue
		}
		var id, inc int
		f := strings.Fields(line)
		if len(f) < 2 || strings.Contains(f[1], "/") {
			continue // a child process ("n0.0/p4", proc.go) is not its node
		}
		fmt.Sscanf(f[1], "n%d.%d", &id, &inc)
		out[id] = line[i+len("| FINAL "):]
	}
	if len(out) != nodes {
		return out, true
	}
	for i := 1; i < nodes; i++ {
		if out[i] != out[0] {
			return out, true
		}
	}
	return out, false
}
