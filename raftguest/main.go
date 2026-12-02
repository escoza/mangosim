// Command raftguest runs one hashicorp/raft server (a KV FSM over the
// in-repo file store and a NetworkTransport on simnet) or the client node
// that drives the workload and records a history.
//
//	-role server -id 0 -n 3      server n0 of 3 (raft on :7000, HTTP API on :8080)
//	-role client -id 3 -n 3      clients; prints the history as "H ..." lines
//
// Output lines the host-side checker reads (all on stdout, timestamped by
// the host trace):
//
//	LEADER <term>                          this node won the election for <term>
//	APPLY <index> <term> <fnv>             FSM applied a command
//	DUMP ... / LOG <idx> <term> <type> <fnv>   end-of-run log dump
//	H inv|ok|fail|info ...                 client history
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

type Net interface {
	Listen(port int) (net.Listener, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// The raft and store settings are fixed: refactor step 18 removed their
// flags (-hb, -snap, -trailing, -op-timeout, -compact), which no host argv
// builder, -args caller or script set.
const (
	hbTimeout     = 400 * time.Millisecond  // heartbeat and election timeout
	snapThreshold = 64                      // log entries between raft snapshots
	trailingLogs  = 16                      // log entries kept after a snapshot
	opTimeout     = 1500 * time.Millisecond // client op timeout and the server's Apply and Barrier timeout
	compactAt     = 16 << 10                // store compaction threshold, bytes of WAL
)

type opts struct {
	id          int           // node id; servers 0..n-1, the client is n
	n           int           // number of raft servers
	dir         string        // data directory
	bugs        string        // planted bugs, comma separated (nosync, nostablesync, nodirsync, leaseread); "" = none
	readMode    string        // read path: "log", "barrier" or "mix"
	clients     int           // concurrent clients
	keys        int           // key space size
	clientStart time.Duration // when clients start (since process start)
	clientStop  time.Duration // when clients stop issuing (since process start)
	dumpAt      time.Duration // when servers dump their logs (since process start)
	precheck    bool          // true = check r.State()==Leader before Apply in /put
	getPut      bool          // true = client sends /put as a GET (pre-X1 behaviour)
	yieldLog    float64       // probability of runtime.Gosched after each raft log line; 0 = off
	storeFault  string        // -storefault mode (storefault.go); "" = off
	out         io.Writer     // where the guest writes its trace lines (stdout)
}

func main() {
	var o opts
	role := flag.String("role", "server", "server | client")
	flag.IntVar(&o.id, "id", 0, "node id (servers 0..n-1, client n)")
	flag.IntVar(&o.n, "n", 3, "number of raft servers")
	flag.StringVar(&o.dir, "dir", "/data", "data directory")
	flag.StringVar(&o.bugs, "bug", "", "planted bugs, comma separated: nosync,nostablesync,nodirsync,leaseread")
	flag.StringVar(&o.readMode, "read", "mix", "read path: log | barrier | mix")
	flag.IntVar(&o.clients, "clients", 3, "concurrent clients")
	flag.IntVar(&o.keys, "keys", 2, "key space")
	flag.DurationVar(&o.clientStart, "client-start", 2*time.Second, "when clients start")
	flag.DurationVar(&o.clientStop, "client-stop", 16*time.Second, "when clients stop issuing")
	flag.DurationVar(&o.dumpAt, "dump", 19*time.Second, "when servers dump their logs")
	flag.BoolVar(&o.getPut, "getput", false, "client sends /put as a GET, as it did before the default became POST (net/http retries a GET after a connection reset, which can record a committed write as failed)")
	flag.BoolVar(&o.precheck, "precheck", false, "check r.State()==Leader before Apply in /put")
	flag.Float64Var(&o.yieldLog, "yieldlog", 0, "probability of runtime.Gosched after each raft log line (yield injection)")
	flag.StringVar(&o.storeFault, "storefault", "", "fail the first StoreLogs after each suffix DeleteRange with EIO: once (later writes succeed) | failstop (every later write fails until restart) | observe (same wrapper and trace lines, no failure: the A/B control); empty = off")
	flag.Parse()
	o.out = os.Stdout
	if err := checkStoreFault(o.storeFault); err != nil {
		fmt.Println("FATAL", err)
		os.Exit(2)
	}
	var err error
	if *role == "client" {
		err = runClient(o, mkNet(o.id))
	} else {
		err = runServer(o, mkNet(o.id))
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

func fnv(b []byte) uint32 {
	h := uint32(2166136261)
	for _, c := range b {
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}
