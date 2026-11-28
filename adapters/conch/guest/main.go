// Command guest is the M0 etcd feasibility guest of the conch harness
// (the plan document, M0): nodes 0..members-1 run an
// unmodified go.etcd.io/etcd/server/v3 v3.6.12 embed member on
// http://nX:2380 (peer) and http://nX:2379 (client) with a static initial
// cluster; node members runs a go.etcd.io/etcd/client/v3 probe that does
// put, get, lease grant, keepalive, and then lets the lease expire. Every
// node of a scenario runs this one wasm (the host runs one binary per run),
// so the role comes from -id.
//
// Built with `mangosim build -o` (the default -std fastpath,net,exec,syscall
// sets and the compat overlays): net.Listen and net.Dial reach simnet, whose
// resolver knows n0..nN and not localhost, which is why every URL names the
// node.
//
// Lines the host-side checks read (one per event, "<prefix> k=v ..."):
//
//	ETCD ready id=<member id hex> name=nX        ReadyNotify fired
//	ETCD leader name=nX leader=<member id hex>   the member's view of the leader changed
//	ETCD stopped name=nX err=<reason>            StopNotify or Err fired
//	CLIENT put|get|grant|keepalive|ttl ...       one per probe step
//	CLIENT done ok=<bool>                        the probe finished
//	VIOLATION <msg>                              the probe saw a wrong answer
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
	"go.uber.org/zap"
)

// opts is the parsed command line (R3: parsed once in main).
type opts struct {
	id       int           // node id; < members is an etcd member, == members the client
	members  int           // etcd cluster size (1 or 3 in M0)
	logLevel string        // etcd's zap level: debug, info, warn, error
	quota    int64         // etcd backend quota, bytes; bbolt maps 1.1x this
	ttl      int64         // lease TTL in seconds
	keep     time.Duration // how long the client keeps the lease alive
	start    time.Duration // client start delay, virtual time (lets the cluster elect)
}

func main() {
	o, err := parse(os.Args[1:], os.Stderr)
	if err != nil {
		os.Exit(2)
	}
	if err := run(o, os.Stdout); err != nil {
		fmt.Fprintln(os.Stdout, "VIOLATION", err)
		os.Exit(1)
	}
}

func parse(args []string, stderr io.Writer) (opts, error) {
	fs := flag.NewFlagSet("guest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o opts
	fs.IntVar(&o.id, "id", 0, "node id")
	fs.IntVar(&o.members, "members", 3, "etcd members (nodes 0..members-1); node members is the client")
	fs.StringVar(&o.logLevel, "loglevel", "warn", "etcd log level")
	fs.Int64Var(&o.quota, "quota", 32<<20, "etcd backend quota, bytes (bbolt maps 1.1x this up front)")
	fs.Int64Var(&o.ttl, "ttl", 5, "client lease TTL, seconds")
	fs.DurationVar(&o.keep, "keep", 8*time.Second, "client keepalive duration")
	fs.DurationVar(&o.start, "start", 3*time.Second, "client start delay")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if o.members < 1 || o.id < 0 || o.id > o.members {
		fmt.Fprintf(stderr, "guest: -id %d out of range for -members %d\n", o.id, o.members)
		return o, fmt.Errorf("bad -id")
	}
	return o, nil
}

func run(o opts, out io.Writer) error {
	if err := writeHosts(o.members + 1); err != nil {
		return err
	}
	if o.id < o.members {
		return member(o, out)
	}
	return probe(o, out)
}

// writeHosts writes the node's /etc/hosts: n0..n(nodes-1) at the host's
// 10.0.0.(id+1). The host routes a dial to "nX:port" itself, but Go's
// net.Dial resolves the name first (on wasip1: /etc/hosts, then DNS, which
// the simulation has not), and a mangosim run gives the guest an empty FS.
func writeHosts(nodes int) error {
	var b strings.Builder
	b.WriteString("127.0.0.1 localhost\n")
	for i := 0; i < nodes; i++ {
		fmt.Fprintf(&b, "10.0.0.%d n%d\n", i+1, i)
	}
	if err := os.MkdirAll("/etc", 0o755); err != nil {
		return err
	}
	return os.WriteFile("/etc/hosts", []byte(b.String()), 0o644)
}

// nodeURL is the URL other nodes reach node id at (through /etc/hosts).
func nodeURL(id, port int) url.URL {
	return url.URL{Scheme: "http", Host: fmt.Sprintf("n%d:%d", id, port)}
}

// listenURL is the URL node id binds: etcd's listeners take an IP, not a
// name, and the host gives node id the address 10.0.0.(id+1)
// (host/loopback.go).
func listenURL(id, port int) url.URL {
	return url.URL{Scheme: "http", Host: fmt.Sprintf("10.0.0.%d:%d", id+1, port)}
}

// member runs one etcd member until the host stops the run.
func member(o opts, out io.Writer) error {
	name := fmt.Sprintf("n%d", o.id)
	var peers []string
	for i := 0; i < o.members; i++ {
		u := nodeURL(i, 2380)
		peers = append(peers, fmt.Sprintf("n%d=%s", i, u.String()))
	}
	cfg := embed.NewConfig()
	cfg.Name = name
	cfg.Dir = "/data/etcd"
	cfg.ListenPeerUrls = []url.URL{listenURL(o.id, 2380)}
	cfg.AdvertisePeerUrls = []url.URL{nodeURL(o.id, 2380)}
	cfg.ListenClientUrls = []url.URL{listenURL(o.id, 2379)}
	cfg.AdvertiseClientUrls = []url.URL{nodeURL(o.id, 2379)}
	cfg.InitialCluster = strings.Join(peers, ",")
	cfg.InitialClusterToken = "mangosim-conch"
	cfg.ClusterState = embed.ClusterStateFlagNew
	// bbolt maps quota*1.1 up front (storage/backend.go). etcd's default
	// mmap is 10 GiB, more than wasm's linear memory, and under wasip1 a
	// mapping is an ordinary allocation (compat bbolt overlay), so the
	// quota sets each member's memory.
	cfg.QuotaBackendBytes = o.quota
	cfg.LogLevel = o.logLevel
	cfg.LogOutputs = []string{"stderr"}
	e, err := embed.StartEtcd(cfg)
	if err != nil {
		return fmt.Errorf("etcd %s: start: %v", name, err)
	}
	defer e.Close()
	select {
	case <-e.Server.ReadyNotify():
		fmt.Fprintf(out, "ETCD ready id=%x name=%s\n", uint64(e.Server.MemberID()), name)
	case err := <-e.Err():
		fmt.Fprintf(out, "ETCD stopped name=%s err=%v\n", name, err)
		return nil
	case <-e.Server.StopNotify():
		fmt.Fprintf(out, "ETCD stopped name=%s err=stop-before-ready\n", name)
		return nil
	}
	var leader uint64
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-e.Err():
			fmt.Fprintf(out, "ETCD stopped name=%s err=%v\n", name, err)
			return nil
		case <-e.Server.StopNotify():
			fmt.Fprintf(out, "ETCD stopped name=%s err=stop\n", name)
			return nil
		case <-tick.C:
			if l := uint64(e.Server.Leader()); l != leader {
				leader = l
				fmt.Fprintf(out, "ETCD leader name=%s leader=%x\n", name, l)
			}
		}
	}
}

// probe is the client: put/get, then a lease kept alive for o.keep, then
// left to expire. Every wrong answer is an error (printed as VIOLATION).
func probe(o opts, out io.Writer) error {
	time.Sleep(o.start)
	var eps []string
	for i := 0; i < o.members; i++ {
		eps = append(eps, nodeURL(i, 2379).Host)
	}
	cli, err := clientv3.New(clientv3.Config{Endpoints: eps, DialTimeout: 5 * time.Second, Logger: zap.NewNop()})
	if err != nil {
		return fmt.Errorf("client: new: %v", err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pr, err := cli.Put(ctx, "/conch/probe", "v1")
	if err != nil {
		return fmt.Errorf("client: put: %v", err)
	}
	fmt.Fprintf(out, "CLIENT put rev=%d\n", pr.Header.Revision)
	gr, err := cli.Get(ctx, "/conch/probe")
	if err != nil {
		return fmt.Errorf("client: get: %v", err)
	}
	if len(gr.Kvs) != 1 || string(gr.Kvs[0].Value) != "v1" {
		return fmt.Errorf("client: get /conch/probe = %v, want v1", gr.Kvs)
	}
	fmt.Fprintf(out, "CLIENT get value=%s mod=%d\n", gr.Kvs[0].Value, gr.Kvs[0].ModRevision)

	lg, err := cli.Grant(ctx, o.ttl)
	if err != nil {
		return fmt.Errorf("client: grant: %v", err)
	}
	fmt.Fprintf(out, "CLIENT grant lease=%x ttl=%d\n", int64(lg.ID), lg.TTL)
	if _, err := cli.Put(ctx, "/conch/leased", "held", clientv3.WithLease(lg.ID)); err != nil {
		return fmt.Errorf("client: put leased: %v", err)
	}

	kctx, kcancel := context.WithCancel(context.Background())
	ch, err := cli.KeepAlive(kctx, lg.ID)
	if err != nil {
		kcancel()
		return fmt.Errorf("client: keepalive: %v", err)
	}
	acks := 0
	deadline := time.After(o.keep)
keep:
	for {
		select {
		case r, ok := <-ch:
			if !ok {
				kcancel()
				return fmt.Errorf("client: keepalive channel closed after %d acks", acks)
			}
			acks++
			fmt.Fprintf(out, "CLIENT keepalive ack=%d ttl=%d\n", acks, r.TTL)
		case <-deadline:
			break keep
		}
	}
	kcancel()
	if acks == 0 {
		return fmt.Errorf("client: no keepalive ack in %v", o.keep)
	}

	// Let the lease expire: the leased key must go with it.
	time.Sleep(time.Duration(o.ttl+2) * time.Second)
	ectx, ecancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer ecancel()
	tr, err := cli.TimeToLive(ectx, lg.ID)
	if err != nil {
		return fmt.Errorf("client: ttl: %v", err)
	}
	fmt.Fprintf(out, "CLIENT ttl lease=%x ttl=%d\n", int64(lg.ID), tr.TTL)
	if tr.TTL != -1 {
		return fmt.Errorf("client: lease %x still alive (ttl %d) %v after the last keepalive", int64(lg.ID), tr.TTL, time.Duration(o.ttl+2)*time.Second)
	}
	gr, err = cli.Get(ectx, "/conch/leased")
	if err != nil {
		return fmt.Errorf("client: get leased: %v", err)
	}
	if len(gr.Kvs) != 0 {
		return fmt.Errorf("client: /conch/leased survived its lease")
	}
	fmt.Fprintln(out, "CLIENT done ok=true")
	return nil
}
