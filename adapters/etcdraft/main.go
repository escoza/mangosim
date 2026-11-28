// Command etcdraft is a raftexample-style go.etcd.io/raft/v3 guest: raft.Node
// over a JSON-stream TCP transport on simnet, MemoryStorage mirrored into
// the in-repo file store, and an FSM that is a hash chain of blocks. It prints
// the raftguest trace lines plus CHAIN <index> <head>, so the same checker and
// client apply; with -tags=with_tla it also prints "TLA <json>" events.
// Raft id = node id + 1; HTTP API on :8080, raft on :7000.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	fnv32a "hash/fnv"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	hraft "github.com/hashicorp/raft"
	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"go.escoza.com/mangosim/raftguest/store"
	"go.escoza.com/mangosim/raftguest/workload"
	"go.escoza.com/mangosim/simnet"
)

const (
	raftPort, httpPort = 7000, 8080
	tick               = 40 * time.Millisecond // election timeout: 10-20 ticks
	opTimeout          = 1500 * time.Millisecond
	snapEvery          = 64 // applied entries between snapshots
	trailing           = 16 // entries kept in memory after a snapshot
)

func main() {
	id := flag.Int("id", 0, "node id (servers 0..n-1, client n)")
	n := flag.Int("n", 3, "number of raft servers")
	role := flag.String("role", "server", "server | client")
	read := flag.String("read", "mix", "read path: log | barrier (ReadIndex) | mix")
	bug := flag.String("bug", "", "planted bug: nosync (ack before fsync)")
	hardened := flag.Bool("hardened", false, "PreVote and CheckQuorum, as etcd server runs it")
	// The workload flags scenario.Config passes (-liveness: -client-stop,
	// -dump; -getput), with the raft guest's meaning. A guest that lacks
	// one exits 2 at boot and the run is vacuous (checker.Report.Vacuous).
	clientStop := flag.Duration("client-stop", 16*time.Second, "client: when clients stop issuing")
	dumpAt := flag.Duration("dump", 19*time.Second, "client: when the servers' logs are dumped")
	getPut := flag.Bool("getput", true, "client: send /put as a GET (net/http retries a GET after a connection reset)")
	flag.Parse()
	var err error
	if *role == "client" {
		err = workload.Run(workload.Options{N: *n, Clients: 3, Keys: 2, ReadMode: *read, ClientStart: 2 * time.Second,
			ClientStop: *clientStop, DumpAt: *dumpAt, OpTimeout: opTimeout, Out: os.Stdout, GetPut: *getPut}, simnet.Net{})
	} else {
		err = runServer(*id, *n, *bug, *hardened)
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

func fnv(b []byte) uint32 { h := fnv32a.New32a(); h.Write(b); return h.Sum32() }

// res is the outcome of one proposal or ReadIndex request, sent to its waiter.
type res struct {
	idx   uint64 // log index the command applied at, or the ReadIndex result; 0 = unset
	val   string // value read by a get; "" = none
	found bool   // key was present in the KV map
}

// fsm is the replicated state: a KV map plus the chain head,
// head' = sha256(head || command), advanced once per applied command.
type fsm struct {
	KV     map[string]string // key -> value; nil = not yet initialised
	Head   [32]byte          // chain head sha256; zero = no command applied
	Height uint64            // commands applied; 0 = none
}

// server is one raft replica: the raft node, its storage and the applied state.
type server struct {
	id   uint64                      // raft node id (1-based)
	n    raft.Node                   // the raft state machine
	ms   *raft.MemoryStorage         // in-memory log raft reads; mirrors st
	st   *store.Store                // durable log, hard state and snapshot
	conf pb.ConfState                // cluster membership at the last applied conf change
	peer map[uint64]chan *pb.Message // outbound queue per peer id; own id absent

	mu      sync.Mutex          // guards the fields below (HTTP handlers read them)
	fsm     fsm                 // replicated state machine
	applied uint64              // last applied log index; 0 = none
	commit  uint64              // commit index from the last HardState; 0 = none
	snapIdx uint64              // log index of the last snapshot; 0 = none
	term    uint64              // current raft term from the last HardState; 0 = none
	wait    map[string]chan res // in-flight proposals and ReadIndex requests
}

type tracer struct{}

// TraceEvent receives the with_tla instrumentation (a plain build never calls it).
func (tracer) TraceEvent(e *raft.TracingEvent) { b, _ := json.Marshal(e); fmt.Printf("TLA %s\n", b) }

func (s *server) must(err error) {
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

// notify wakes the request waiting on key, if any.
func (s *server) notify(key string, r res) {
	select {
	case s.wait[key] <- r:
	default:
	}
}

func (s *server) apply(e *pb.Entry) {
	idx := e.GetIndex()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applied = idx
	switch {
	case e.GetType() == pb.EntryConfChange:
		var cc pb.ConfChange
		s.must(proto.Unmarshal(e.Data, &cc))
		s.conf = *s.n.ApplyConfChange(&cc)
	case len(e.Data) > 0: // the leader's empty entry carries no command
		fmt.Printf("APPLY %d %d %08x\n", idx, e.GetTerm(), fnv(e.Data))
		p := strings.SplitN(string(e.Data), "\x00", 3)
		r := res{idx: idx}
		if p[0] == "P" {
			s.fsm.KV[p[1]] = p[2]
		} else {
			r.val, r.found = s.fsm.KV[p[1]]
		}
		s.fsm.Head = sha256.Sum256(append(s.fsm.Head[:], e.Data...))
		s.fsm.Height++
		fmt.Printf("CHAIN %d %x\n", idx, s.fsm.Head[:8])
		s.notify(string(e.Data), r)
	}
}

// persist writes the Ready's snapshot, entries and hard state to the file
// store (and MemoryStorage) before any message is sent.
func (s *server) persist(rd raft.Ready) {
	if !raft.IsEmptySnap(rd.Snapshot) {
		b, _ := proto.Marshal(rd.Snapshot)
		s.must(s.st.Set([]byte("snap"), b))
		// Raft discards the whole old log, including entries beyond the snapshot
		// index, so none of it may be reloaded behind the snapshot on restart.
		if last, _ := s.st.LastIndex(); last > 0 {
			s.must(s.st.DeleteRange(1, last))
		}
		s.ms.ApplySnapshot(rd.Snapshot)
	}
	if len(rd.Entries) > 0 {
		if last, _ := s.st.LastIndex(); last >= rd.Entries[0].GetIndex() { // overwrite a conflicting suffix
			s.must(s.st.DeleteRange(rd.Entries[0].GetIndex(), last))
		}
		var ls []*hraft.Log
		for _, e := range rd.Entries {
			ls = append(ls, &hraft.Log{Index: e.GetIndex(), Term: e.GetTerm(), Type: hraft.LogType(e.GetType()), Data: e.Data})
		}
		s.must(s.st.StoreLogs(ls))
		s.must(s.ms.Append(rd.Entries))
	}
	if !raft.IsEmptyHardState(rd.HardState) {
		b, _ := proto.Marshal(rd.HardState)
		s.must(s.st.Set([]byte("hs"), b))
		s.ms.SetHardState(rd.HardState)
		s.mu.Lock()
		s.term, s.commit = rd.HardState.GetTerm(), rd.HardState.GetCommit()
		s.mu.Unlock()
	}
}

// loadSnapshot makes sn the FSM state.
func (s *server) loadSnapshot(sn *pb.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.must(json.Unmarshal(sn.Data, &s.fsm))
	s.conf, s.snapIdx, s.applied = *sn.GetMetadata().GetConfState(), sn.GetMetadata().GetIndex(), sn.GetMetadata().GetIndex()
}

// recoverState rebuilds MemoryStorage and the FSM from the file store and
// reports whether there was prior state (RestartNode) or not (StartNode).
func (s *server) recoverState() bool {
	hsB, err := s.st.Get([]byte("hs"))
	if err != nil {
		return false
	}
	var hs pb.HardState
	s.must(proto.Unmarshal(hsB, &hs))
	if b, err := s.st.Get([]byte("snap")); err == nil {
		var sn pb.Snapshot
		s.must(proto.Unmarshal(b, &sn))
		s.must(s.ms.ApplySnapshot(&sn))
		s.loadSnapshot(&sn)
	}
	var es []*pb.Entry
	for _, l := range s.st.Entries() {
		if idx, term := l.Index, l.Term; idx > s.snapIdx {
			es = append(es, &pb.Entry{Index: &idx, Term: &term, Type: pb.EntryType(l.Type).Enum(), Data: l.Data})
		}
	}
	s.must(s.ms.Append(es))
	// Entries are persisted before the hard state, so after a crash the state can
	// lag the log: clamp commit into the log, and lift the term to the last entry's.
	last, _ := s.ms.LastIndex()
	lt, _ := s.ms.Term(last)
	hs.Commit = new(min(max(hs.GetCommit(), s.snapIdx), last))
	if lt > hs.GetTerm() {
		hs.Term, hs.Vote = &lt, new(uint64)
	}
	s.ms.SetHardState(&hs)
	s.term, s.commit = hs.GetTerm(), hs.GetCommit()
	fmt.Printf("RECOVER snap=%d last=%d term=%d commit=%d\n", s.snapIdx, last, s.term, s.commit)
	return true
}

func (s *server) maybeSnapshot() {
	s.mu.Lock()
	idx, data := s.applied, []byte(nil)
	if idx-s.snapIdx >= snapEvery {
		data, _ = json.Marshal(&s.fsm)
	}
	s.mu.Unlock()
	if data == nil {
		return
	}
	sn, err := s.ms.CreateSnapshot(idx, &s.conf, data)
	s.must(err)
	b, _ := proto.Marshal(sn)
	s.must(s.st.Set([]byte("snap"), b)) // durable before the log prefix goes
	s.snapIdx = idx
	if idx > trailing {
		s.ms.Compact(idx - trailing)
		s.must(s.st.DeleteRange(1, idx-trailing))
	}
}

// sender streams messages (JSON-encoded) to one peer over a persistent
// connection, like rafthttp's stream, redialing after errors.
func (s *server) sender(nw simnet.Net, to uint64, ch chan *pb.Message) {
	var c net.Conn
	var enc *json.Encoder
	for m := range ch {
		if c == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			if c, _ = nw.Dial(ctx, "tcp", fmt.Sprintf("n%d:%d", to-1, raftPort)); c != nil {
				enc = json.NewEncoder(c)
			}
			cancel()
		}
		err := errors.New("unreachable")
		if c != nil {
			c.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
			if err = enc.Encode(m); err != nil {
				c.Close()
				c = nil
			}
		}
		if err != nil {
			s.n.ReportUnreachable(to)
		}
		if m.GetType() == pb.MsgSnap {
			s.n.ReportSnapshot(to, map[bool]raft.SnapshotStatus{true: raft.SnapshotFinish, false: raft.SnapshotFailure}[err == nil])
		}
	}
}

func (s *server) serveRaft(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for dec := json.NewDecoder(c); ; {
				var m pb.Message
				if dec.Decode(&m) != nil {
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				s.n.Step(ctx, &m)
				cancel()
			}
		}()
	}
}

func runServer(id, n int, bug string, hardened bool) error {
	nw := simnet.Net{}
	st, err := store.Open("/data/etcd", store.Options{NoSync: bug == "nosync", NoSyncStable: bug == "nosync", CompactAt: 16 << 10,
		OnAppend: func(l *hraft.Log) { fmt.Printf("APPEND %d %d %d %08x\n", l.Index, l.Term, l.Type, fnv(l.Data)) }})
	if err != nil {
		return err
	}
	s := &server{id: uint64(id) + 1, st: st, ms: raft.NewMemoryStorage(), peer: map[uint64]chan *pb.Message{},
		fsm: fsm{KV: map[string]string{}}, wait: map[string]chan res{}}
	restart := s.recoverState()
	c := &raft.Config{ID: s.id, ElectionTick: 10, HeartbeatTick: 1, Storage: s.ms, MaxSizePerMsg: 1 << 20, MaxInflightMsgs: 256,
		PreVote: hardened, CheckQuorum: hardened, TraceLogger: tracer{}, Applied: s.snapIdx,
		Logger: &raft.DefaultLogger{Logger: log.New(io.Discard, "", 0)}}
	var ps []raft.Peer
	for i := 1; i <= n; i++ {
		ps = append(ps, raft.Peer{ID: uint64(i)})
		if uint64(i) != s.id {
			s.peer[uint64(i)] = make(chan *pb.Message, 64)
			go s.sender(nw, uint64(i), s.peer[uint64(i)])
		}
	}
	if restart {
		s.n = raft.RestartNode(c)
	} else {
		s.n = raft.StartNode(c, ps)
	}
	rl, err := nw.Listen(raftPort)
	if err != nil {
		return err
	}
	hl, err := nw.Listen(httpPort)
	if err != nil {
		return err
	}
	go s.serveRaft(rl)
	go http.Serve(hl, s.mux())
	for t := time.NewTicker(tick); ; {
		select {
		case <-t.C:
			s.n.Tick()
		case rd := <-s.n.Ready():
			s.persist(rd)
			if rd.SoftState != nil && rd.RaftState == raft.StateLeader {
				fmt.Printf("LEADER %d\n", s.term)
			}
			for _, m := range rd.Messages {
				select {
				case s.peer[m.GetTo()] <- m:
				default: // queue full: drop, as the network would
				}
			}
			if !raft.IsEmptySnap(rd.Snapshot) {
				s.loadSnapshot(rd.Snapshot)
			}
			for _, e := range rd.CommittedEntries {
				s.apply(e)
			}
			s.mu.Lock()
			for _, r := range rd.ReadStates {
				s.notify(string(r.RequestCtx), res{idx: r.Index})
			}
			s.mu.Unlock()
			s.maybeSnapshot()
			s.n.Advance()
		}
	}
}

// exec runs one client request. A write (read=false) proposes cmd and waits
// until it is applied here; a read (cmd is the key) is served locally after a
// ReadIndex round and once the FSM has caught up with the confirmed index.
func (s *server) exec(w http.ResponseWriter, cmd string, read bool) {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	key, start := cmd, func() error { return s.n.Propose(ctx, []byte(cmd)) }
	if read {
		key = fmt.Sprintf("r%016x", rand.Uint64())
		start = func() error { return s.n.ReadIndex(ctx, []byte(key)) }
	}
	ch := make(chan res, 1)
	s.mu.Lock()
	s.wait[key] = ch
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.wait, key); s.mu.Unlock() }()
	var r res
	err := start()
	if err == nil {
		select {
		case r = <-ch:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	for ri := r.idx; err == nil && read; err = ctx.Err() {
		s.mu.Lock()
		ok := s.applied >= ri
		r.idx, r.val, r.found = 0, s.fsm.KV[cmd], s.fsm.KV[cmd] != ""
		s.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	switch {
	case err == raft.ErrProposalDropped: // definitely not appended
		w.WriteHeader(http.StatusMisdirectedRequest)
		fmt.Fprint(w, "notleader")
	case err != nil:
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "unknown ", err)
	case !r.found:
		fmt.Fprintf(w, "ok %d -", r.idx)
	default:
		fmt.Fprintf(w, "ok %d %s", r.idx, r.val)
	}
}

func (s *server) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/put", func(w http.ResponseWriter, q *http.Request) {
		s.exec(w, "P\x00"+q.FormValue("k")+"\x00"+q.FormValue("v"), false)
	})
	mux.HandleFunc("/get", func(w http.ResponseWriter, q *http.Request) {
		if k := q.FormValue("k"); q.FormValue("mode") == "log" { // linearizable through the log
			s.exec(w, fmt.Sprintf("G\x00%s\x00%016x", k, rand.Uint64()), false)
		} else {
			s.exec(w, k, true)
		}
	})
	mux.HandleFunc("/dump", func(w http.ResponseWriter, q *http.Request) {
		ents, first, last := s.st.Entries(), uint64(0), uint64(0)
		if len(ents) > 0 {
			first, last = ents[0].Index, ents[len(ents)-1].Index
		}
		s.mu.Lock()
		fmt.Printf("DUMP first=%d last=%d commit=%d applied=%d snap=%d term=%d\n", first, last, s.commit, s.applied, s.snapIdx, s.term)
		for _, l := range ents {
			fmt.Printf("LOG %d %d %d %08x\n", l.Index, l.Term, l.Type, fnv(l.Data))
		}
		fmt.Printf("FSM height=%d head=%x\n", s.fsm.Height, s.fsm.Head[:8])
		s.mu.Unlock()
		fmt.Fprint(w, "ok")
	})
	return mux
}
