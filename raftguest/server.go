package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/raft"

	"go.escoza.com/mangosim/raftguest/store"
)

const raftPort, httpPort = 7000, 8080

func addrOf(id int) string { return fmt.Sprintf("n%d:%d", id, raftPort) }

// ---- FSM ----

type fsm struct {
	mu  sync.Mutex        // guards kv
	kv  map[string]string // replicated key-value state
	out io.Writer         // where APPLY lines are written
}

func encode(op byte, k, v string) []byte { return []byte(string(op) + "\x00" + k + "\x00" + v) }

type result struct {
	val   string // value read; "" = absent or a put
	found bool   // true if the key exists
}

func (f *fsm) Apply(l *raft.Log) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	fmt.Fprintf(f.out, "APPLY %d %d %08x\n", l.Index, l.Term, fnv(l.Data))
	p := strings.SplitN(string(l.Data), "\x00", 3)
	if len(p) != 3 {
		return errors.New("bad command")
	}
	switch p[0] {
	case "P":
		f.kv[p[1]] = p[2]
		return result{}
	case "G":
		v, ok := f.kv[p[1]]
		return result{v, ok}
	}
	return errors.New("bad op")
}

func (f *fsm) get(k string) result {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[k]
	return result{v, ok}
}

type snap struct {
	kv map[string]string // copy of the fsm's key-value state
}

func (f *fsm) Snapshot() (raft.FSMSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := make(map[string]string, len(f.kv))
	for k, v := range f.kv {
		m[k] = v
	}
	return &snap{m}, nil
}

func (s *snap) Persist(sink raft.SnapshotSink) error {
	b, _ := json.Marshal(s.kv)
	if _, err := sink.Write(b); err != nil {
		sink.Cancel()
		return err
	}
	return sink.Close()
}
func (s *snap) Release() {}

func (f *fsm) Restore(rc io.ReadCloser) error {
	defer rc.Close()
	var m map[string]string
	if err := json.NewDecoder(rc).Decode(&m); err != nil {
		return err
	}
	f.mu.Lock()
	f.kv = m
	f.mu.Unlock()
	fmt.Fprintf(f.out, "RESTORE %s\n", stateString(m))
	return nil
}

func stateString(m map[string]string) string {
	b, _ := json.Marshal(m) // sorted keys
	return string(b)
}

// ---- logging: forward raft's log, and mark won elections ----

var reWon = regexp.MustCompile(`election won: term=(\d+)`)

type logw struct {
	mu    sync.Mutex // serialises writes to out
	out   io.Writer  // destination of the raft log lines
	yield float64    // chance of runtime.Gosched after each raft log line
}

func (w *logw) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range bytes.Split(bytes.TrimRight(p, "\n"), []byte("\n")) {
		fmt.Fprintf(w.out, "raft: %s\n", bytes.TrimSpace(line))
		if m := reWon.FindSubmatch(line); m != nil {
			fmt.Fprintf(w.out, "LEADER %s\n", m[1])
		}
	}
	if w.yield > 0 && rand.Float64() < w.yield {
		// Seeded yield injection at raft's log call sites: the only way to
		// let another goroutine run inside a non-blocking stretch of the
		// main loop on single-threaded wasip1. The runtime's randomness
		// comes from the host, so the choice replays.
		w.mu.Unlock()
		runtime.Gosched()
		w.mu.Lock()
	}
	return len(p), nil
}

// ---- transport ----

type stream struct {
	net.Listener
	nw   Net    // network seam used to dial peers
	self string // this node's address (host:port)
}

type addr string

func (a addr) Network() string { return "tcp" }
func (a addr) String() string  { return string(a) }

func (s *stream) Addr() net.Addr { return addr(s.self) }
func (s *stream) Dial(a raft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.nw.Dial(ctx, "tcp", string(a))
}

// ---- server ----

func hasBug(o opts, b string) bool {
	for _, x := range strings.Split(o.bugs, ",") {
		if x == b {
			return true
		}
	}
	return false
}

// raftStore is what the server needs of a store: raft's log and stable
// stores, and every stored entry for the end-of-run dump. openStore
// (store_default.go, store_x2.go) returns one.
type raftStore interface {
	raft.LogStore
	raft.StableStore
	Entries() []*raft.Log
}

// openFileStore opens the in-repo file store, the store of the default build
// and of the mangosim_x2 build's -store file, and returns it with its STORE
// summary. Each stored entry prints an APPEND line.
func openFileStore(o opts) (raftStore, string, error) {
	st, err := store.Open(filepath.Join(o.dir, "raft"), fileStoreOptions(o))
	if err != nil {
		return nil, "", err
	}
	return st, st.Recovered, nil
}

// fileStoreOptions are the file store's options for o: each planted store
// bug sets its own flag, compaction runs at compactAt, and store events and
// APPEND lines go to o.out.
func fileStoreOptions(o opts) store.Options {
	out := o.out
	return store.Options{
		NoSync: hasBug(o, "nosync"), NoSyncStable: hasBug(o, "nostablesync"), NoDirSync: hasBug(o, "nodirsync"),
		CompactAt: compactAt,
		Logf:      func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) },
		OnAppend:  func(l *raft.Log) { appendLine(out, l) },
	}
}

// appendLine prints the APPEND line of one stored entry.
func appendLine(out io.Writer, l *raft.Log) {
	fmt.Fprintf(out, "APPEND %d %d %d %08x\n", l.Index, l.Term, l.Type, fnv(l.Data))
}

func runServer(o opts, nw Net) error {
	out := o.out
	lw := &logw{out: out, yield: o.yieldLog}
	logger := hclog.New(&hclog.LoggerOptions{Name: "raft", Level: hclog.Info, Output: lw, DisableTime: true})

	st, recovered, err := openStore(o, logger)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "STORE %s\n", recovered)
	snaps, err := raft.NewFileSnapshotStoreWithLogger(filepath.Join(o.dir, "snap"), 2, logger)
	if err != nil {
		return err
	}
	lis, err := nw.Listen(raftPort)
	if err != nil {
		return err
	}
	trans := raft.NewNetworkTransportWithConfig(&raft.NetworkTransportConfig{
		Stream: &stream{Listener: lis, nw: nw, self: addrOf(o.id)}, MaxPool: 2, Timeout: 500 * time.Millisecond, Logger: logger,
	})

	conf := raft.DefaultConfig()
	conf.LocalID = raft.ServerID(fmt.Sprintf("n%d", o.id))
	conf.HeartbeatTimeout = hbTimeout
	conf.ElectionTimeout = hbTimeout
	conf.LeaderLeaseTimeout = hbTimeout / 2
	conf.CommitTimeout = 20 * time.Millisecond
	conf.SnapshotThreshold = snapThreshold
	conf.SnapshotInterval = time.Second
	conf.TrailingLogs = trailingLogs
	conf.Logger = logger

	has, err := raft.HasExistingState(st, st, snaps)
	if err != nil {
		return err
	}
	if !has {
		var c raft.Configuration
		for i := 0; i < o.n; i++ {
			c.Servers = append(c.Servers, raft.Server{ID: raft.ServerID(fmt.Sprintf("n%d", i)), Address: raft.ServerAddress(addrOf(i))})
		}
		if err := raft.BootstrapCluster(conf, st, st, snaps, trans, c); err != nil {
			return err
		}
		fmt.Fprintln(out, "BOOTSTRAP")
	}
	f := &fsm{kv: map[string]string{}, out: out}
	logs, stable := withStoreFault(o.storeFault, st, st, out)
	r, err := raft.NewRaft(conf, f, logs, stable, snaps, trans)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	notLeader := func(w http.ResponseWriter) {
		_, id := r.LeaderWithID()
		w.WriteHeader(http.StatusMisdirectedRequest)
		fmt.Fprintf(w, "notleader %s", id)
	}
	mux.HandleFunc("/put", func(w http.ResponseWriter, q *http.Request) {
		// Like most apps, call Apply directly and rely on ErrNotLeader;
		// -precheck adds an r.State() check first.
		if o.precheck && r.State() != raft.Leader {
			notLeader(w)
			return
		}
		fu := r.Apply(encode('P', q.FormValue("k"), q.FormValue("v")), opTimeout)
		if err := fu.Error(); err != nil {
			if err == raft.ErrNotLeader {
				notLeader(w)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, "unknown %v", err)
			return
		}
		fmt.Fprintf(w, "ok %d", fu.Index())
	})
	mux.HandleFunc("/get", func(w http.ResponseWriter, q *http.Request) {
		if r.State() != raft.Leader {
			notLeader(w)
			return
		}
		k := q.FormValue("k")
		var res result
		var idx uint64
		switch {
		case q.FormValue("mode") == "log":
			fu := r.Apply(encode('G', k, ""), opTimeout)
			if err := fu.Error(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintf(w, "unknown %v", err)
				return
			}
			res, _ = fu.Response().(result)
			idx = fu.Index()
		case hasBug(o, "leaseread"):
			// BUG: serve from local state without confirming leadership.
			res = f.get(k)
		default:
			if err := r.VerifyLeader().Error(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintf(w, "unknown %v", err)
				return
			}
			if err := r.Barrier(opTimeout).Error(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintf(w, "unknown %v", err)
				return
			}
			res = f.get(k)
		}
		v := "-"
		if res.found {
			v = res.val
		}
		fmt.Fprintf(w, "ok %d %s", idx, v)
	})
	mux.HandleFunc("/dump", func(w http.ResponseWriter, q *http.Request) {
		s := r.Stats()
		ents := st.Entries()
		first, last := uint64(0), uint64(0)
		if len(ents) > 0 {
			first, last = ents[0].Index, ents[len(ents)-1].Index
		}
		fmt.Fprintf(out, "DUMP first=%d last=%d commit=%s applied=%s snap=%s term=%s state=%s\n",
			first, last, s["commit_index"], s["applied_index"], s["last_snapshot_index"], s["term"], r.State())
		for _, l := range ents {
			fmt.Fprintf(out, "LOG %d %d %d %08x\n", l.Index, l.Term, l.Type, fnv(l.Data))
		}
		fmt.Fprintf(out, "FSM %s\n", stateString(f.get2()))
		fmt.Fprint(w, "ok")
	})
	hl, err := nw.Listen(httpPort)
	if err != nil {
		return err
	}
	return http.Serve(hl, mux)
}

func (f *fsm) get2() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := make(map[string]string, len(f.kv))
	for k, v := range f.kv {
		m[k] = v
	}
	return m
}
