// Command guest is the memberlist sweep harness: every server node runs an
// unmodified hashicorp/memberlist v0.7.0 on the transport copied from
// lab/probes/memberlist (gossip over simnet UDP, push/pull over simnet
// TCP). It takes the flags raftguest/scenario passes every node (-id, -n,
// -role, -bug, ...), so `mangosim sweep` and the adapter tests run it with the
// scenario's seeded faults.
//
// Node ids 0..n-1 are memberlist servers named node<id> at 10.0.0.<id+1>:7946;
// node n is the scenario's client node, which idles (memberlist has no
// client). The workload is membership itself:
//
//   - join: at start every server joins every other server's address; a
//     reconnect loop re-joins, every -reconnect, each peer that is not in its
//     member list (what serf's reconnect and consul's retry_join do in a real
//     deployment: memberlist alone never re-admits a node it declared dead);
//   - leave: server -leaver leaves gracefully -leave-at after its boot, marks
//     /data/left (fsynced), shuts memberlist down and stays out for good, also
//     after a host restart;
//   - events: memberlist's event delegate and its INFO/WARN/ERR log lines.
//
// Lines, for the checker (../check):
//
//	CONFIG <name=value>...        the timing knobs the checker's windows derive from
//	JOIN peers=<n> ok=<n> err=<e> a Join call and its outcome (an error is unknown, not failed)
//	EVENT <join|update> <name>    the event delegate (memberlist set the node alive)
//	EVENT leave <name> state=<left|dead> inc=<k>  the event delegate: a graceful
//	                              leave (the node's own dead message) or a failure
//	                              (another's), at memberlist incarnation k
//	ERR layout: <why>             a callback read a state memberlist never sets
//	                              there (see nodeStateMirror); the guest exits 3
//	ML <level> <text>             a memberlist log line ([INFO] [WARN] [ERR])
//	MEMBERS <names>               every -every: the members memberlist reports (alive and suspect)
//	LEAVE start | LEAVE ok err=<e> | LEFT   the scripted graceful leave
//	STAYOUT                       a restarted leaver that stays out
//	CLIENT idle                   the scenario's client node
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/hashicorp/memberlist"
)

// bug is a planted defect selected with -bug (R3: parsed once, here).
type bug int

const (
	bugNone bug = iota
	// bugNoSuspect turns SWIM's suspicion off: no suspicion period
	// (SuspicionMult 0), no indirect probes and no TCP fallback ping, so one
	// lost UDP ping or ack declares a reachable node dead.
	bugNoSuspect
)

// parseBug maps the -bug value to a bug; "" is none and changes nothing.
func parseBug(s string) (bug, error) {
	switch s {
	case "":
		return bugNone, nil
	case "nosuspect":
		return bugNoSuspect, nil
	}
	return bugNone, fmt.Errorf("unknown -bug %q (known: nosuspect)", s)
}

// opts are the parsed flags.
type opts struct {
	id        int           // node id; servers are 0..n-1
	n         int           // number of memberlist servers
	client    bool          // -role client: the scenario's client node, idles
	bug       bug           // planted defect; bugNone = unmodified
	port      int           // gossip port (UDP and TCP)
	every     time.Duration // MEMBERS line period
	reconnect time.Duration // re-join period for peers not in the member list
	leaver    int           // server that leaves gracefully; -1 = none
	leaveAt   time.Duration // the leaver's boot-relative leave time
}

func parse(args []string) (opts, error) {
	var o opts
	fs := flag.NewFlagSet("memberlist", flag.ContinueOnError)
	fs.IntVar(&o.id, "id", 0, "node id")
	fs.IntVar(&o.n, "n", 5, "number of memberlist servers (ids 0..n-1)")
	role := fs.String("role", "server", "server or client (the scenario's client node idles)")
	b := fs.String("bug", "", "planted defect: nosuspect")
	fs.IntVar(&o.port, "port", 7946, "gossip port (UDP and TCP)")
	fs.DurationVar(&o.every, "every", 500*time.Millisecond, "MEMBERS line period")
	fs.DurationVar(&o.reconnect, "reconnect", 2*time.Second, "re-join period for peers not in the member list")
	fs.IntVar(&o.leaver, "leaver", -2, "server that leaves gracefully (-1 = none; default the last server)")
	fs.DurationVar(&o.leaveAt, "leave-at", 8*time.Second, "the leaver's leave time after its boot")
	// raftguest/scenario passes these to every node; memberlist has no use for them.
	fs.String("read", "", "ignored (scenario flag)")
	fs.Bool("getput", false, "ignored (scenario flag)")
	fs.String("client-stop", "", "ignored (scenario -liveness flag)")
	fs.String("dump", "", "ignored (scenario -liveness flag)")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	var err error
	if o.bug, err = parseBug(*b); err != nil {
		return o, err
	}
	switch *role {
	case "server":
	case "client":
		o.client = true
	default:
		return o, fmt.Errorf("unknown -role %q (server or client)", *role)
	}
	if o.n < 1 || o.n > 250 {
		return o, fmt.Errorf("-n %d: want 1..250", o.n)
	}
	if o.leaver == -2 {
		o.leaver = o.n - 1
	}
	if o.leaver < -1 || o.leaver >= o.n {
		return o, fmt.Errorf("-leaver %d: want -1 or a server id 0..%d", o.leaver, o.n-1)
	}
	if o.every <= 0 || o.reconnect <= 0 {
		return o, errors.New("-every and -reconnect must be positive")
	}
	return o, nil
}

// leftMarker is the leaver's "I left" file; a restarted leaver stays out.
const leftMarker = "/data/left"

// events is memberlist's event delegate: one EVENT line per callback.
type events struct{}

// nodeStateMirror mirrors memberlist v0.7.0's unexported nodeState
// (state.go:79-84). The Node every event callback gets is its first field,
// so the *Node passed to the event delegate points at the whole nodeState.
// deadNode sets the wrapper's own State (state.go:1296-1301), which shadows
// the embedded Node.State, then calls NotifyLeave(&state.Node)
// (state.go:1305); Node.State stays the zero value (StateAlive). Reading the
// wrapper's State through this mirror tells a failure (StateDead, a third
// node's dead message) from a graceful leave (StateLeft, the node's own).
// Read-only; the library is unmodified. TestLeaveState (../main_test.go)
// guards the layout by behaviour, and stateWord refuses impossible values.
type nodeStateMirror struct {
	memberlist.Node
	Incarnation uint32                   // nodeState.Incarnation: memberlist's incarnation number (a count, not a time), set to the dead message's before NotifyLeave; 0 = never set (memberlist's first is 1)
	State       memberlist.NodeStateType // nodeState.State: the state memberlist set; zero = StateAlive
	StateChange time.Time                // nodeState.StateChange: wall time of the last state change; zero = never (unused here)
}

// wrapper is the nodeState whose first field is n, read through the mirror.
func wrapper(n *memberlist.Node) *nodeStateMirror {
	return (*nodeStateMirror)(unsafe.Pointer(n))
}

// stateWord is the state of a callback's node, checked against what
// memberlist v0.7.0 sets before it: StateAlive before NotifyJoin and
// NotifyUpdate for a remote node (state.go:1133-1150), StateLeft or
// StateDead before NotifyLeave (state.go:1296-1305). For the local node the
// refute branch (state.go:1089-1112) skips the state update, so a NotifyJoin
// of a node whose own state was dead or left (state.go:1144) would read that
// state; this adapter never takes that branch (a left node only sees alives
// at its own incarnation and meta), and if it did, the guest stops on ERR
// layout although the layout is right. Anything else means the mirror no
// longer matches the library: an error, on which evLine stops the guest (ERR
// layout, exit 3) instead of printing a guess.
func stateWord(kind string, st memberlist.NodeStateType) (string, error) {
	switch {
	case kind == "leave" && st == memberlist.StateLeft:
		return "left", nil
	case kind == "leave" && st == memberlist.StateDead:
		return "dead", nil
	case kind != "leave" && st == memberlist.StateAlive:
		return "alive", nil
	}
	return "", fmt.Errorf("EVENT %s reads nodeState.State=%d, which memberlist v0.7.0 never sets before this callback: the nodeState mirror does not match the library", kind, int(st))
}

// evLine prints one callback. A leave carries the wrapper's state (left: a
// graceful leave, dead: a failure) and incarnation (the dead message's,
// state.go:1292); a join or update only checks the state.
func evLine(kind string, n *memberlist.Node) {
	ns := wrapper(n)
	w, err := stateWord(kind, ns.State)
	if err != nil {
		fmt.Printf("ERR layout: %s: %v\n", n.Name, err)
		os.Exit(3)
	}
	if kind == "leave" {
		fmt.Printf("EVENT leave %s state=%s inc=%d\n", n.Name, w, ns.Incarnation)
		return
	}
	fmt.Printf("EVENT %s %s\n", kind, n.Name)
}

func (events) NotifyJoin(n *memberlist.Node)   { evLine("join", n) }
func (events) NotifyLeave(n *memberlist.Node)  { evLine("leave", n) }
func (events) NotifyUpdate(n *memberlist.Node) { evLine("update", n) }

// logLines turns memberlist's log output into "ML <level> <text>" lines,
// dropping [DEBUG] (stream and push/pull chatter the checker does not read).
type logLines struct {
	buf []byte // bytes after the last newline, not yet printed
}

func (l *logLines) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := string(l.buf[:i])
		l.buf = l.buf[i+1:]
		for _, lvl := range []string{"[INFO]", "[WARN]", "[ERR]"} {
			if j := strings.Index(line, lvl); j >= 0 {
				fmt.Printf("ML %s %s\n", strings.Trim(lvl, "[]"), strings.TrimSpace(strings.TrimPrefix(line[j+len(lvl):], " memberlist:")))
			}
		}
	}
}

// config is memberlist's LAN config for node o.id, with the planted bug.
func config(o opts, t memberlist.Transport) *memberlist.Config {
	c := memberlist.DefaultLANConfig()
	c.Name = fmt.Sprintf("node%d", o.id)
	c.Transport = t
	c.BindPort, c.AdvertisePort = o.port, o.port
	c.LogOutput = io.Writer(&logLines{})
	c.Events = events{}
	if o.bug == bugNoSuspect {
		c.SuspicionMult, c.SuspicionMaxTimeoutMult = 0, 1
		c.IndirectChecks, c.DisableTcpPings = 0, true
	}
	return c
}

func peers(o opts, skip map[string]bool) []string {
	var out []string
	for j := 0; j < o.n; j++ {
		if j != o.id && !skip[fmt.Sprintf("node%d", j)] {
			out = append(out, fmt.Sprintf("10.0.0.%d:%d", j+1, o.port))
		}
	}
	return out
}

func names(m *memberlist.Memberlist) (string, map[string]bool) {
	var ns []string
	set := map[string]bool{}
	for _, n := range m.Members() {
		ns = append(ns, n.Name)
		set[n.Name] = true
	}
	sort.Strings(ns)
	return strings.Join(ns, ","), set
}

func join(m *memberlist.Memberlist, addrs []string) {
	if len(addrs) == 0 {
		return
	}
	n, err := m.Join(addrs)
	e := "-"
	if err != nil {
		e = strings.ReplaceAll(err.Error(), "\n", " ")
	}
	fmt.Printf("JOIN peers=%d ok=%d err=%s\n", len(addrs), n, e)
}

// leave is the scripted graceful leave: the durable marker first, then
// "LEAVE start" (so from that line on a restart stays out), then Leave,
// Shutdown and LEFT.
func leave(m *memberlist.Memberlist) error {
	if err := mark(); err != nil {
		return err
	}
	fmt.Println("LEAVE start")
	err := m.Leave(2 * time.Second)
	e := "-"
	if err != nil {
		e = err.Error()
	}
	fmt.Printf("LEAVE ok err=%s\n", e)
	if err := m.Shutdown(); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	fmt.Println("LEFT")
	return nil
}

// mark writes and fsyncs the left marker and its directory.
func mark() error {
	if err := os.MkdirAll("/data", 0o755); err != nil {
		return fmt.Errorf("left marker: %w", err)
	}
	f, err := os.Create(leftMarker)
	if err != nil {
		return fmt.Errorf("left marker: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("left marker sync: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("left marker close: %w", err)
	}
	for _, dir := range []string{"/data", "/"} {
		d, err := os.Open(dir)
		if err != nil {
			return fmt.Errorf("left marker dir %s: %w", dir, err)
		}
		err = d.Sync()
		d.Close()
		if err != nil {
			return fmt.Errorf("left marker dir sync %s: %w", dir, err)
		}
	}
	return nil
}

func idle(what string) {
	fmt.Println(what)
	for {
		time.Sleep(time.Hour)
	}
}

func server(o opts) error {
	if _, err := os.Stat(leftMarker); err == nil {
		idle("STAYOUT")
	}
	t, err := newTransport(o.port)
	if err != nil {
		return fmt.Errorf("transport: %w", err)
	}
	c := config(o, t)
	m, err := memberlist.Create(c)
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	fmt.Printf("CONFIG n=%d probe_interval=%v probe_timeout=%v suspicion_mult=%d suspicion_max_mult=%d indirect=%d push_pull=%v reconnect=%v leaver=%d leave_at=%v bug=%d\n",
		o.n, c.ProbeInterval, c.ProbeTimeout, c.SuspicionMult, c.SuspicionMaxTimeoutMult, c.IndirectChecks, c.PushPullInterval, o.reconnect, o.leaver, o.leaveAt, o.bug)
	fmt.Printf("ADVERTISE %s\n", m.LocalNode().Address())
	start := time.Now()
	time.Sleep(time.Duration(o.id) * 100 * time.Millisecond)
	join(m, peers(o, nil))
	nextJoin := time.Now().Add(o.reconnect)
	for {
		time.Sleep(o.every)
		list, set := names(m)
		fmt.Printf("MEMBERS %s\n", list)
		if o.id == o.leaver && time.Since(start) >= o.leaveAt {
			if err := leave(m); err != nil {
				return err
			}
			idle("STAYOUT")
		}
		if !time.Now().Before(nextJoin) {
			join(m, peers(o, set))
			nextJoin = time.Now().Add(o.reconnect)
		}
	}
}

func main() {
	o, err := parse(os.Args[1:])
	if err != nil {
		fmt.Println("ERR flags:", err)
		os.Exit(2)
	}
	if o.client {
		idle("CLIENT idle")
	}
	if err := server(o); err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}
