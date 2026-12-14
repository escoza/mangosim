package finals

import (
	"reflect"
	"testing"
)

// TestOf is the parser's shape and boundary table (the union of the tables
// moved from sim/finals_test.go and cmd/mangosim/kv_test.go).
func TestOf(t *testing.T) {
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
		{"a missing node with empty payloads diverges", "0.0 n0.0  | FINAL \n", 2, map[int]string{0: ""}, true},
		{"node 0 missing with empty payload diverges", "0.0 n1.0  | FINAL \n", 2, map[int]string{1: ""}, true},
		{"empty payload", "0.0 n0.0  | FINAL \n", 1, map[int]string{0: ""}, false},
		{"empty trace diverges", "", 1, map[int]string{}, true},
		{"child process skipped", "0.0 n0.0  | FINAL x\n0.1 n0.0/p4  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"child only is no FINAL", "0.0 n0.0/p4  | FINAL y\n", 1, map[int]string{}, true},
		{"plain node without incarnation is skipped", "0.0 n0  | FINAL x\n", 1, map[int]string{}, true},
		{"a non-node line is not node 0", "0.0 sim   | FINAL x\n", 1, map[int]string{}, true},
		{"a non-node line does not overwrite node 0", "0.0 n0.0  | FINAL a\n0.1 sim   | FINAL b\n", 1, map[int]string{0: "a"}, false},
		{"trailing junk in who is skipped", "0.0 n0.0x  | FINAL x\n", 1, map[int]string{}, true},
		{"trailing junk in who does not overwrite node 0", "0.0 n0.0  | FINAL x\n0.1 n0.0x  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"trailing junk does not mask a real divergence", "0.0 n0.0  | FINAL x\n0.1 n1.0  | FINAL y\n0.2 n0.0x  | FINAL y\n", 2, map[int]string{0: "x", 1: "y"}, true},
		{"trailing word in who is skipped", "0.0 n1.0junk  | FINAL x\n", 1, map[int]string{}, true},
		{"leading zero in node id is skipped", "0.0 n0.0  | FINAL x\n0.1 n01.0  | FINAL x\n", 2, map[int]string{0: "x"}, true},
		{"leading zero in node 0 id does not overwrite node 0", "0.0 n0.0  | FINAL a\n0.1 n00.0  | FINAL b\n", 1, map[int]string{0: "a"}, false},
		{"leading zero in incarnation is skipped", "0.0 n0.00  | FINAL x\n", 1, map[int]string{}, true},
		{"plus sign in node id is skipped", "0.0 n0.0  | FINAL x\n0.1 n+1.0  | FINAL x\n", 2, map[int]string{0: "x"}, true},
		{"plus sign in node 0 does not overwrite node 0", "0.0 n0.0  | FINAL x\n0.1 n+0.0  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"negative node id is skipped", "0.0 n-1.0  | FINAL x\n", 1, map[int]string{}, true},
		{"negative node id beside node 0 is skipped", "0.0 n0.0  | FINAL x\n0.1 n-1.0  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"extra dot in who is skipped", "0.0 n0.1.2  | FINAL x\n", 1, map[int]string{}, true},
		{"extra dot in who does not overwrite node 0", "0.0 n0.0  | FINAL x\n0.1 n0.1.2  | FINAL y\n", 1, map[int]string{0: "x"}, false},
		{"node id past int32 is skipped", "0.0 n2147483648.0  | FINAL x\n", 1, map[int]string{}, true},
		{"multi-digit canonical incarnation", "0.0 n0.10  | FINAL x\n", 1, map[int]string{0: "x"}, false},
		{"multi-digit canonical node id out of range diverges", "0.0 n0.0  | FINAL x\n0.1 n10.12  | FINAL y\n", 1, map[int]string{0: "x", 10: "y"}, true},
		{"negative nodes with empty trace diverges", "", -1, map[int]string{}, true},
		{"negative nodes with FINAL line diverges", "0.0 n0.0  | FINAL x\n", -1, map[int]string{0: "x"}, true},
		{"zero nodes with empty trace diverges", "", 0, map[int]string{}, true},
		{"zero nodes with FINAL line diverges", "0.0 n0.0  | FINAL x\n", 0, map[int]string{0: "x"}, true},
		{"a key outside 0..nodes-1 diverges", "0.0 n1.0  | FINAL x\n", 1, map[int]string{1: "x"}, true},
		{"node 0 missing, out-of-range keys empty", "0.0 n1.0  | FINAL \n0.1 n2.0  | FINAL \n", 2, map[int]string{1: "", 2: ""}, true},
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
			got, div := Of([]byte(tc.trace), tc.nodes)
			if !reflect.DeepEqual(got, tc.want) || div != tc.div {
				t.Fatalf("Of(%q, %d) = %v, %v; want %v, %v", tc.trace, tc.nodes, got, div, tc.want, tc.div)
			}
		})
	}
}
