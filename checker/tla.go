package checker

import (
	"bytes"
	"strings"
)

// TLANDJSON returns the merged per-node etcd/raft with_tla events of a trace,
// one JSON object per line, in virtual-time order: the input of etcd/raft's
// TLA+ trace validation (tla/validate.sh). The host trace is
// already ordered across all nodes, so the guests' "TLA <json>" stdout lines
// only need to be pulled out.
func TLANDJSON(trace []byte) []byte {
	var out bytes.Buffer
	for _, l := range strings.Split(string(trace), "\n") {
		if i := strings.Index(l, " | TLA {"); i >= 0 {
			out.WriteString(l[i+len(" | TLA "):])
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}
