package host

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
)

// FDiskPick is the plan kind of a disk pick (DiskPick.Event): Nodes[0]'s
// fault-eligible disk op number Op returns Path ("ok", "eio" or "enospc")
// instead of its drawn outcome. At is unused. Unlike the op kinds (IsOpFault)
// the op is counted on that node's disk from its creation, not after arming,
// so it is not an Arm plan event: a run applies it when it creates the disk.
// Under an Arm window (mangosim exec, MANGOSIM_PLAN) the pick wins over the plan's
// op faults for its op, and the forced fault (Arm.MinDisk) skips it.
const FDiskPick = "disk-pick"

// DiskPick replaces the outcome of one fault-eligible disk op: Node's disk
// op number Op (counted from 0 since the disk was created; the number
// Result.DiskFaults reports) returns Errno (disk.OK suppresses an injected
// error, disk.EIO or disk.ENOSPC forces one). See disk.FS.SetPicks for what
// the random streams do. Spelled "n<node>:<op>=ok|eio|enospc" (ParsePick).
type DiskPick struct {
	Node  int        // node id (its disk)
	Op    int        // the op's number on that disk, from 0
	Errno disk.Errno // disk.OK, disk.EIO or disk.ENOSPC
}

// pickNames are the outcome spellings of a pick, in -faultpick and in a
// disk-pick plan event's Path.
var pickNames = []struct {
	name string     // the spelling
	e    disk.Errno // the outcome it names
}{{"ok", disk.OK}, {"eio", disk.EIO}, {"enospc", disk.ENOSPC}}

func pickErrno(s string) (disk.Errno, bool) {
	for _, p := range pickNames {
		if p.name == s {
			return p.e, true
		}
	}
	return 0, false
}

func pickName(e disk.Errno) string {
	for _, p := range pickNames {
		if p.e == e {
			return p.name
		}
	}
	return fmt.Sprintf("errno%d", uint16(e))
}

// ParsePick parses "n2:4123=ok" (or =eio, =enospc).
func ParsePick(s string) (DiskPick, error) {
	bad := func(why string) (DiskPick, error) {
		return DiskPick{}, fmt.Errorf("disk pick %q: %s (want n<node>:<op>=ok|eio|enospc, e.g. n2:4123=ok)", s, why)
	}
	id, out, ok := strings.Cut(s, "=")
	if !ok {
		return bad("no =")
	}
	e, ok := pickErrno(out)
	if !ok {
		return bad("unknown outcome " + strconv.Quote(out))
	}
	nd, op, ok := strings.Cut(id, ":")
	if !ok || !strings.HasPrefix(nd, "n") {
		return bad("want n<node>:<op> before =")
	}
	n, err := strconv.Atoi(nd[1:])
	if err != nil || n < 0 {
		return bad("bad node")
	}
	k, err := strconv.Atoi(op)
	if err != nil || k < 0 {
		return bad("bad op number")
	}
	return DiskPick{Node: n, Op: k, Errno: e}, nil
}

// String is the ParsePick spelling.
func (p DiskPick) String() string { return fmt.Sprintf("n%d:%d=%s", p.Node, p.Op, pickName(p.Errno)) }

// Event is p as a plan event (kind FDiskPick).
func (p DiskPick) Event() FaultEvent {
	return FaultEvent{Kind: FDiskPick, Nodes: []int{p.Node}, Op: p.Op, Path: pickName(p.Errno)}
}

// pickOf is the pick of a disk-pick plan event (Validate has checked it).
func pickOf(e FaultEvent) DiskPick {
	x, _ := pickErrno(e.Path)
	return DiskPick{Node: e.Nodes[0], Op: e.Op, Errno: x}
}

// InjectedFault is one injected disk error of a run (Result.DiskFaults): a
// drawn, picked or planned EIO or ENOSPC that an op returned. Errors of a
// persistent fault state (disk/states.go) are not listed. Node and Op are
// the DiskPick that names it.
type InjectedFault struct {
	Node  int           // node id (its disk)
	Op    int           // the op's number on that disk (DiskPick.Op)
	Errno disk.Errno    // disk.EIO or disk.ENOSPC
	At    time.Duration // virtual time of the op
	What  string        // the op as its trace line names it, e.g. "open /data/x"
}

// Pick is the -faultpick spelling that suppresses f.
func (f InjectedFault) Pick() DiskPick { return DiskPick{Node: f.Node, Op: f.Op} }

// String is "n2:4123 EIO 0.8s open /data/x".
func (f InjectedFault) String() string {
	return fmt.Sprintf("n%d:%d %s %v %s", f.Node, f.Op, strings.ToUpper(pickName(f.Errno)), f.At, f.What)
}

// PickFlag is the -faultpick flag's parser (flag.FlagSet.Func): each use
// appends one ParsePick pick to *p; a second pick of the same op is an error.
func PickFlag(p *[]DiskPick) func(string) error {
	return func(s string) error {
		x, err := ParsePick(s)
		if err != nil {
			return err
		}
		for _, y := range *p {
			if y.Node == x.Node && y.Op == x.Op {
				return fmt.Errorf("disk pick %v: op n%d:%d is already picked (%v)", x, x.Node, x.Op, y)
			}
		}
		*p = append(*p, x)
		return nil
	}
}

// PickFlagUsage is the -faultpick flag's help text.
const PickFlagUsage = "replace one disk op's outcome, n<node>:<op>=ok|eio|enospc (repeatable): ok suppresses the injected error the run's \"disk fault\" listing names n<node>:<op> (ops count from the disk's creation), eio or enospc forces one; the draws stay as without it (forcing enospc on a write that drew none takes one more), and a pick wins over a fault plan's op faults"

// PickArgs are the -faultpick flags that reproduce picks, sorted by node
// and op (a canonical order for run ids).
func PickArgs(picks []DiskPick) []string {
	s := append([]DiskPick(nil), picks...)
	sort.Slice(s, func(i, j int) bool {
		if s[i].Node != s[j].Node {
			return s[i].Node < s[j].Node
		}
		return s[i].Op < s[j].Op
	})
	var a []string
	for _, p := range s {
		a = append(a, "-faultpick", p.String())
	}
	return a
}

// DiskFaultLines are the "disk fault" report lines of a run's injected disk
// errors (Result.DiskFaults), at most max of them and a count of the rest,
// each with the -faultpick that suppresses it.
func DiskFaultLines(faults []InjectedFault, max int) []string {
	var out []string
	for i, f := range faults {
		if i == max {
			out = append(out, fmt.Sprintf("disk faults: %d more", len(faults)-max))
			break
		}
		out = append(out, fmt.Sprintf("disk fault %v (suppress: -faultpick %v)", f, f.Pick()))
	}
	return out
}

// diskPicks is each node's picks (Config.DiskPicks plus the plan's
// disk-pick events), nil when there are none. It rejects a node outside
// the cluster, an outcome that is not ok/eio/enospc, and two picks of one op.
func (cfg Config) diskPicks() ([]map[int]disk.Errno, error) {
	all := append([]DiskPick(nil), cfg.DiskPicks...)
	if cfg.Plan != nil {
		for _, e := range cfg.Plan.Faults {
			if e.Kind == FDiskPick {
				all = append(all, pickOf(e))
			}
		}
	}
	if len(all) == 0 {
		return nil, nil
	}
	m := make([]map[int]disk.Errno, cfg.Nodes)
	for _, p := range all {
		if p.Node < 0 || p.Node >= cfg.Nodes {
			return nil, fmt.Errorf("disk pick %v: node %d is not in the cluster (0..%d)", p, p.Node, cfg.Nodes-1)
		}
		if p.Op < 0 {
			return nil, fmt.Errorf("disk pick %v: negative op number", p)
		}
		if p.Errno != disk.OK && p.Errno != disk.EIO && p.Errno != disk.ENOSPC {
			return nil, fmt.Errorf("disk pick %v: want ok, eio or enospc", p)
		}
		if m[p.Node] == nil {
			m[p.Node] = map[int]disk.Errno{}
		}
		if _, dup := m[p.Node][p.Op]; dup {
			return nil, fmt.Errorf("disk pick %v: op n%d:%d is picked twice", p, p.Node, p.Op)
		}
		m[p.Node][p.Op] = p.Errno
	}
	return m, nil
}

// recordFault lists n's injected disk error e (if the op that returned it
// was injected, not a fault state's) in Result.DiskFaults.
func (n *node) recordFault(what string, e disk.Errno) {
	if e != disk.EIO && e != disk.ENOSPC {
		return
	}
	if op, ok := n.fs.TakeLastOp(); ok {
		n.sim.diskFaults = append(n.sim.diskFaults, InjectedFault{Node: n.id, Op: op, Errno: e, At: time.Duration(n.sim.now), What: what})
	}
}
