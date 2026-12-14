// Package finals extracts each node's last FINAL line from a mangosim trace
// and reports whether the nodes diverged. Package sim and cmd/mangosim share
// it so both read convergence the same way.
package finals

import (
	"strings"

	"go.escoza.com/mangosim/trace"
)

// hasLeadingZero reports whether a non-empty ASCII decimal digit run has a
// leading zero ("01" and "00" are true; "0" and "10" are false).
func hasLeadingZero(s string) bool {
	return len(s) > 1 && s[0] == '0'
}

// Of extracts the last FINAL line of each node and checks convergence.
//
// A line counts as a node's only when it contains "| FINAL " and its second
// whitespace-separated field is a canonical node name "n<id>.<inc>": accepted
// by trace.ParseWho (non-negative ASCII decimal digits fitting in int32, no
// sign, no trailing bytes, no extra dots, no "/p<pid>" child suffix) with no
// leading zeros in id or inc ("0" is allowed; "01" and "00" are not), matching
// host/node.go's fmt.Sprintf("n%d.%d", id, inc). Any other line holding
// "| FINAL " (a child process "n0.0/p4", a non-node host line "sim", or a
// malformed name) is skipped so it cannot write or overwrite any node's entry.
//
// The run diverged unless nodes >= 1, every node 0..nodes-1 printed a FINAL
// line, no line names a node outside that range, and all payloads match node
// 0's. Invalid counts (nodes < 1), missing nodes, and out-of-range nodes are
// reported as divergence rather than an error: Of has no error result, and
// callers treat divergence as the fail-closed verdict.
func Of(tr []byte, nodes int) (map[int]string, bool) {
	out := map[int]string{}
	for _, line := range strings.Split(string(tr), "\n") {
		i := strings.Index(line, "| FINAL ")
		if i < 0 {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		id, _, ok := trace.ParseWho(f[1])
		if !ok {
			continue // not a node field (child process "n0.0/p4", host "sim", malformed who)
		}
		ns, is, _ := strings.Cut(f[1][1:], ".")
		if hasLeadingZero(ns) || hasLeadingZero(is) {
			continue // non-canonical node field (e.g. "n01.0", "n0.00"); host/node.go prints %d.%d
		}
		out[id] = line[i+len("| FINAL "):]
	}
	if nodes < 1 {
		return out, true // a valid run has at least one node
	}
	for id := range out {
		if id >= nodes {
			return out, true // no node in 0..nodes-1 printed this key
		}
	}
	for id := 0; id < nodes; id++ {
		if _, ok := out[id]; !ok {
			return out, true // a node printed no FINAL line
		}
	}
	for id := 1; id < nodes; id++ {
		if out[id] != out[0] {
			return out, true
		}
	}
	return out, false
}
