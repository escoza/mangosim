package host

import (
	"math/rand/v2"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// argLoss is one PowerLoss call of argSink: the arguments as the sink got
// them, nothing read from the tree.
type argLoss struct {
	node   int       // the node id the sink got
	name   string    // the node's trace name the sink got
	virtNS int64     // the virtual ns the sink got
	tree   disk.Tree // the tree the sink got: disk.Tree of the *disk.FS the tap was handed
}

// argEnd is one End call of argSink: the arguments as the sink got them.
type argEnd struct {
	names  []string    // the names the sink got, in the order they were handed
	virtNS int64       // the virtual ns the sink got
	trees  []disk.Tree // the trees the sink got, in the order they were handed; nil = none
}

// argSink is the recording DiskSink of TestSinkTapPassesThrough, its own type
// (disktap_test.go's recSink serves that file's runs): it keeps every call's
// arguments unchanged, so the test compares each with the value the adapter
// was handed, identity of the tree included.
type argSink struct {
	losses []argLoss // the PowerLoss calls, in call order
	ends   []argEnd  // the End calls, in call order
}

func (s *argSink) PowerLoss(node int, name string, virtNS int64, t disk.Tree) {
	s.losses = append(s.losses, argLoss{node: node, name: name, virtNS: virtNS, tree: t})
}

func (s *argSink) End(names []string, virtNS int64, ts []disk.Tree) {
	s.ends = append(s.ends, argEnd{names: names, virtNS: virtNS, trees: ts})
}

// TestSinkTapPassesThrough: TapFor's adapter hands every argument on to its
// sink unchanged and in place, and drops what the sink has no method for.
//
// PowerLoss: one call, with the node id, trace name and virtual time the tap
// was given, and the tree is the very *disk.FS the tap was handed (a zeroed
// time or a zeroed node id does not pass). End: one call, names in order, the
// tap's time, and tree i is disks[i] itself (a zeroed time, or a walk that
// hands every slot the first disk, does not pass); with no names and no disks
// the sink still gets the one call at the tap's time. OutLine: the sink gets
// no call. TapFor(nil) is a nil DiskTap.
//
// No run, no clock: the adapter is a pure forwarder, so the test calls its
// methods directly with odd, distinct values a swapped or zeroed argument
// cannot pass by accident.
func TestSinkTapPassesThrough(t *testing.T) {
	t.Run("power loss passthrough", func(t *testing.T) {
		sink := &argSink{}
		d := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 2)))
		TapFor(sink).PowerLoss(3, "n3.2", 1234567891, d)
		if len(sink.losses) != 1 {
			t.Fatalf("%d PowerLoss calls, want 1", len(sink.losses))
		}
		got := sink.losses[0]
		if got.node != 3 {
			t.Errorf("the sink got node %d, want 3", got.node)
		}
		if got.name != "n3.2" {
			t.Errorf("the sink got name %q, want %q", got.name, "n3.2")
		}
		if got.virtNS != 1234567891 {
			t.Errorf("the sink got virtual time %d, want 1234567891", got.virtNS)
		}
		if got.tree != disk.Tree(d) {
			t.Errorf("the sink got a tree other than the *disk.FS the tap was handed")
		}
	})
	t.Run("end passthrough", func(t *testing.T) {
		sink := &argSink{}
		d0 := disk.New(disk.Mode{}, rand.New(rand.NewPCG(1, 2)))
		d1 := disk.New(disk.Mode{}, rand.New(rand.NewPCG(3, 4)))
		if d0 == d1 {
			t.Fatalf("the two disks are one pointer, the row cannot tell the order")
		}
		TapFor(sink).End([]string{"n0.0", "n1.4"}, 9876543210, []*disk.FS{d0, d1})
		if len(sink.ends) != 1 {
			t.Fatalf("%d End calls, want 1", len(sink.ends))
		}
		e := sink.ends[0]
		if len(e.names) != 2 || e.names[0] != "n0.0" || e.names[1] != "n1.4" {
			t.Errorf("the sink got names %q, want [n0.0 n1.4] in order", e.names)
		}
		if e.virtNS != 9876543210 {
			t.Errorf("the sink got virtual time %d, want 9876543210", e.virtNS)
		}
		if len(e.trees) != 2 {
			t.Fatalf("the sink got %d trees, want 2", len(e.trees))
		}
		if e.trees[0] != disk.Tree(d0) || e.trees[1] != disk.Tree(d1) {
			t.Errorf("the sink's trees are not disks[0], disks[1] in order")
		}
	})
	t.Run("end with no names and no disks", func(t *testing.T) {
		sink := &argSink{}
		TapFor(sink).End(nil, 5, nil)
		if len(sink.ends) != 1 {
			t.Fatalf("%d End calls, want 1", len(sink.ends))
		}
		e := sink.ends[0]
		if len(e.names) != 0 {
			t.Errorf("the sink got names %q, want none", e.names)
		}
		if e.virtNS != 5 {
			t.Errorf("the sink got virtual time %d, want 5", e.virtNS)
		}
		if len(e.trees) != 0 {
			t.Errorf("the sink got %d trees, want none", len(e.trees))
		}
	})
	t.Run("outline reaches no sink call", func(t *testing.T) {
		sink := &argSink{}
		TapFor(sink).OutLine(2, "n2.0", 7, []byte("LINE one"), nil)
		if len(sink.losses) != 0 || len(sink.ends) != 0 {
			t.Errorf("an OutLine gave the sink %d PowerLoss and %d End calls, want 0 and 0", len(sink.losses), len(sink.ends))
		}
	})
	t.Run("nil sink", func(t *testing.T) {
		if tap := TapFor(nil); tap != nil {
			t.Fatalf("TapFor(nil) = %v, want a nil DiskTap", tap)
		}
	})
}
