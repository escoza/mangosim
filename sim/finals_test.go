package sim

import (
	"reflect"
	"testing"
)

// TestFinals is the parser's shape and boundary table, the same one as
// host/finals_test.go and cmd/mangosim/kv_test.go.
func TestFinals(t *testing.T) {
	for _, tc := range []struct {
		name  string         // the row, named in a failure
		trace string         // the finished trace
		nodes int            // the run's node count
		want  map[int]string // the last FINAL line per node
		div   bool           // whether the nodes diverged
	}{
		{"last line wins", "0.0 n0.0  | FINAL a\n0.1 n0.0  | FINAL b\n", 1, map[int]string{0: "b"}, false},
		{"a restart's line wins", "0.0 n0.0  | FINAL a\n0.1 n0.1  | FINAL b\n", 1, map[int]string{0: "b"}, false},
		{"a node with no line diverges", "0.0 n0.0  | FINAL x\n", 2, map[int]string{0: "x"}, true},
		{"empty payload", "0.0 n0.0  | FINAL \n", 1, map[int]string{0: ""}, false},
		{"child process skipped", "0.0 n0.0  | FINAL x\n0.1 n0.0/p4  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"child only is no FINAL", "0.0 n0.0/p4  | FINAL y\n", 1, map[int]string{}, true},
		{"plain node without incarnation", "0.0 n0  | FINAL x\n", 1, map[int]string{0: "x"}, false},
		{"XFINAL without the pipe", "0.0 n0.0 XFINAL x\n", 1, map[int]string{}, true},
		{"nodes-1 FINALs diverge", "0.0 n0.0  | FINAL x\n", 2, map[int]string{0: "x"}, true},
		{"nodes FINALs converge", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n", 2, map[int]string{0: "x", 1: "x"}, false},
		{"nodes+1 FINALs diverge", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n0.2 n2.0  | FINAL x\n", 2, map[int]string{0: "x", 1: "x", 2: "x"}, true},
		{"all equal at three nodes", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n0.2 n2.0  | FINAL x\n", 3, map[int]string{0: "x", 1: "x", 2: "x"}, false},
		{"divergence at the last node", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL x\n0.2 n2.0  | FINAL y\n", 3, map[int]string{0: "x", 1: "x", 2: "y"}, true},
		{"divergence at node 1 only", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL y\n0.2 n2.0  | FINAL x\n", 3, map[int]string{0: "x", 1: "y", 2: "x"}, true},
		{"node 0 differs from the equal others", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL y\n0.2 n2.0  | FINAL y\n", 3, map[int]string{0: "x", 1: "y", 2: "y"}, true},
		{"carriage return stays in the payload", "0.0 n0.0  | FINAL x\r\n", 1, map[int]string{0: "x\r"}, false},
		{"one node", "0.0 n0.0  | FINAL x\n", 1, map[int]string{0: "x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, div := finals([]byte(tc.trace), tc.nodes)
			if !reflect.DeepEqual(got, tc.want) || div != tc.div {
				t.Fatalf("finals(%q, %d) = %v, %v; want %v, %v", tc.trace, tc.nodes, got, div, tc.want, tc.div)
			}
		})
	}
}
