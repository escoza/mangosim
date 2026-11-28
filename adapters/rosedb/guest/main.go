// Command rosedb is the guest for github.com/rosedblabs/rosedb/v2:
// one server (node 0) that is the database at /data with Sync on, behind a tiny
// HTTP API on simnet port 8080, and one never-faulted client (node 1) that
// drives it and reports what it saw as kit events. The flags are the ones the
// raftguest scenario passes every node (-id -n -read -role -getput -bug
// -client-stop -dump), so the unmodified `mangosim sweep` runs it with -servers 1.
//
// Three kinds of write, each one rosedb batch committed with BatchOptions.Sync
// (and Options.Sync) on:
//
//   - put: the register key k0|k1 = op id, the journal entry "w/<id>" and the
//     marker "x/<id>", all in one batch;
//   - delete: Delete("x/<target>") and the tombstone note "d/<op>" = target in
//     one batch, for a target the same client had put and had acknowledged;
//   - batch atomicity: a put batch is [k, w/id, x/id], a delete batch is
//     [x/target, d/op], so a torn batch shows as "w/id without x/id and no
//     delete of it", or "d/op with x/target still there".
//
// The journal is what lets the checker see durability with several keys: an
// overwritten register key hides a lost write, a journal entry never is
// overwritten. At the dump the server closes and reopens the database and emits
// one `effect` event per journal entry that survived (scope rosedb for puts,
// rosedb-del for delete notes), so the kit's ack-has-effect rule reads "acked,
// then missing after recovery". A torn batch found at the dump is one unmatched
// harness ack named "torn-<id>".
//
// Seam: disk only. Nothing in rosedb is patched.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rosedblabs/rosedb/v2"

	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/simnet"
)

const (
	httpPort   = 8080
	dataDir    = "/data"
	scopePut   = "rosedb"
	scopeDel   = "rosedb-del"
	opTimeout  = 1500 * time.Millisecond
	clients    = 3
	dumpWindow = 900 * time.Millisecond // as in adapters/nutsdb: the dump has an outcome before the run's stop
)

var keys = []string{"k0", "k1"}

func main() {
	id := flag.Int("id", 0, "node id (server 0, client 1)")
	n := flag.Int("n", 1, "number of servers (must be 1)")
	role := flag.String("role", "server", "server | client")
	flag.String("read", "mix", "unused, passed by the scenario")
	flag.Bool("getput", false, "unused, passed by the scenario")
	bug := flag.String("bug", "", "planted bug: nosync (Sync off: ack before fsync)")
	seg := flag.Int64("seg", 64<<10, "rosedb SegmentSize in bytes (small: exercises rotation)")
	start := flag.Duration("client-start", 2*time.Second, "when the clients start")
	stop := flag.Duration("client-stop", 16*time.Second, "when the clients stop issuing")
	dump := flag.Duration("dump", 19*time.Second, "when the client asks the server to reopen and dump")
	flag.Parse()
	if *n != 1 || (*role == "client") != (*id == *n) || (*bug != "" && *bug != "nosync") {
		// The sweep must be run with -servers 1; anything else is a usage error
		// that would make the run vacuous, so it is loud (guestFatalRules).
		fmt.Println("FATAL usage: want -servers 1, node 0 = server, node 1 = client, -bug nosync|empty:", os.Args[1:])
		os.Exit(2)
	}
	var err error
	if *role == "client" {
		err = runClient(*start, *stop, *dump)
	} else {
		err = runServer(*bug != "nosync", *seg)
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

// ---- server ----

type server struct {
	mu      sync.RWMutex // handlers hold RLock, the dump holds Lock while it reopens
	db      *rosedb.DB   // the open database; replaced at the dump reopen
	sync    bool         // rosedb Options.Sync and BatchOptions.Sync; false only for -bug nosync
	seg     int64        // rosedb segment size in bytes
	dumped  bool         // the dump has run
	dumpN   int          // journal entries found by the dump
	dumpErr error        // error from the dump reopen, nil if none
}

func (s *server) open() error {
	opts := rosedb.DefaultOptions
	opts.DirPath, opts.SegmentSize, opts.Sync = dataDir, s.seg, s.sync
	db, err := rosedb.Open(opts)
	if err != nil {
		return fmt.Errorf("open %s: %w", dataDir, err)
	}
	s.db = db
	return nil
}

func runServer(syncOn bool, seg int64) error {
	s := &server{sync: syncOn, seg: seg}
	if err := s.open(); err != nil {
		if id := restartFailedID(err); id != "" {
			mangosim.Event("ack", "scope", "harness", "id", id)
		}
		return err
	}
	// The store rules of the generic judge (checker/store.go) key on this line:
	// a restarted server that exits 1 or 2 with no disk error injected is a
	// "store recovery" violation.
	fmt.Println("STORE kind=rosedb")
	l, err := simnet.Net{}.Listen(httpPort)
	if err != nil {
		return err
	}
	fmt.Println("SERVER up sync", syncOn, "seg", seg)
	return http.Serve(l, s.mux())
}

// restartFailedOpen is the id of the harness ack that names a server start
// whose rosedb.Open failed on an injected disk error (checker.RestartFailedPrefix
// + "open"; the guest cannot import the checker). It names the step that
// failed, Open, not the syscall: on the start path only Open can fail on the
// disk, and the error's op varies (a read of a segment while the index is
// rebuilt, an open of a segment file).
const restartFailedOpen = "restart-failed-open"

// restartFailedID is the harness ack id for the error that makes the server
// exit at start, "" for none. An EIO in the error's chain is the simulator's
// injected disk fault (the host returns syscall.EIO in an *fs.PathError, which
// rosedb and rosedblabs/wal return as is on the Open path, and s.open wraps
// with %w): a fail-stop that leaves the store unread, so the kit reads the
// missing dump as inconclusive (as adapters/bbolt, the same ack). The match is
// on the errno, not on the text: an Open error with no EIO in its chain stays
// unnamed, a FATAL that the store rule or the client's "dump-failed" judges.
// An EIO that a library flattened with %v is not matched either (fail closed:
// it stays a violation).
//
// The start is not retried: a real disk error persists per sector, and a retry
// would succeed at the injector's per-op rate and hide the outcome.
func restartFailedID(err error) string {
	if errors.Is(err, syscall.EIO) {
		return restartFailedOpen
	}
	return ""
}

func (s *server) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/put", s.put)
	mux.HandleFunc("/del", s.del)
	mux.HandleFunc("/get", s.get)
	mux.HandleFunc("/dump", s.dumpH)
	return mux
}

func fail(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// commit runs one write batch: every put in kvs and every delete in dels, one
// atomic rosedb batch, synced when the server is.
func (s *server) commit(puts [][2]string, dels []string) error {
	b := s.db.NewBatch(rosedb.BatchOptions{Sync: s.sync})
	for _, kv := range puts {
		if err := b.Put([]byte(kv[0]), []byte(kv[1])); err != nil {
			_ = b.Rollback()
			return err
		}
	}
	for _, k := range dels {
		if err := b.Delete([]byte(k)); err != nil {
			_ = b.Rollback()
			return err
		}
	}
	return b.Commit()
}

func (s *server) put(w http.ResponseWriter, q *http.Request) {
	key, val := q.URL.Query().Get("key"), q.URL.Query().Get("val")
	if q.Method != http.MethodPost || key == "" || val == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.commit([][2]string{{key, val}, {"w/" + val, val}, {"x/" + val, val}}, nil); err != nil {
		fail(w, err)
		return
	}
	io.WriteString(w, "ok")
}

func (s *server) del(w http.ResponseWriter, q *http.Request) {
	op, target := q.URL.Query().Get("op"), q.URL.Query().Get("target")
	if q.Method != http.MethodPost || op == "" || target == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.commit([][2]string{{"d/" + op, target}}, []string{"x/" + target}); err != nil {
		fail(w, err)
		return
	}
	io.WriteString(w, "ok")
}

func (s *server) get(w http.ResponseWriter, q *http.Request) {
	key := q.URL.Query().Get("key")
	s.mu.RLock()
	defer s.mu.RUnlock()
	val, err := s.db.Get([]byte(key))
	switch {
	case err == nil:
		io.WriteString(w, string(val))
	case errors.Is(err, rosedb.ErrKeyNotFound):
		http.NotFound(w, q)
	default:
		fail(w, err)
	}
}

// dumpH closes and reopens the database, reads it back and emits the effects
// (once per run; a repeated request replays the first answer).
func (s *server) dumpH(w http.ResponseWriter, q *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dumped {
		s.dumpN, s.dumpErr = s.reopenAndDump()
		s.dumped = s.dumpErr == nil
	}
	if s.dumpErr != nil {
		fail(w, s.dumpErr)
		return
	}
	fmt.Fprintf(w, "journal=%d", s.dumpN)
}

// dumpAnswered is whether a /dump response means the reopen and the scan
// succeeded: a 200 and no transport error. A 500 (the reopen failed while the
// server was up) is not an answer, so the held acks stay held and the run
// names "dump-failed".
func dumpAnswered(code int, err error) bool { return err == nil && code == 200 }

// scanEv is one event the dump emits for the journal it found, in order, with
// the line the server prints before it (empty for none).
type scanEv struct {
	Kind, Scope, ID string // mangosim.Event(Kind, "scope", Scope, "id", ID)
	Msg             string // printed before the event, "" = none
}

// scanJournal reads the sorted keys found after the reopen and the delete notes
// (op -> target of every "d/<op>" key). It returns the events to emit and the
// number of journal entries: an effect for every "w/<id>" (scope rosedb) and
// "d/<op>" (scope rosedb-del), and a harness ack "torn-<id>" for a torn batch.
// The put batch [k, w/id, x/id] is atomic, so a journal entry without its
// marker and with no delete note naming it is torn; the delete batch
// [x/target, d/op] is atomic, so a delete note whose target marker is still
// there is torn.
func scanJournal(all []string, notes map[string]string) (evs []scanEv, n int) {
	has := map[string]bool{}
	for _, k := range all {
		has[k] = true
	}
	deleted := map[string]bool{} // targets some delete note names
	for _, t := range notes {
		deleted[t] = true
	}
	for _, k := range all {
		switch {
		case strings.HasPrefix(k, "w/"):
			id := k[2:]
			evs = append(evs, scanEv{Kind: "effect", Scope: scopePut, ID: id})
			n++
			if !has["x/"+id] && !deleted[id] {
				evs = append(evs, scanEv{Kind: "ack", Scope: "harness", ID: "torn-" + id,
					Msg: "TORN put batch " + id + " has w/ but no x/ and no delete note"})
			}
		case strings.HasPrefix(k, "d/"):
			op := k[2:]
			evs = append(evs, scanEv{Kind: "effect", Scope: scopeDel, ID: op})
			n++
			if has["x/"+notes[op]] {
				evs = append(evs, scanEv{Kind: "ack", Scope: "harness", ID: "torn-" + op,
					Msg: "TORN delete batch " + op + " has its note but x/" + notes[op] + " is still there"})
			}
		}
	}
	return evs, n
}

func (s *server) reopenAndDump() (int, error) {
	if err := s.db.Close(); err != nil {
		return 0, fmt.Errorf("close: %w", err)
	}
	if err := s.open(); err != nil {
		return 0, err
	}
	var all []string // every key found, "key" only (the values we need are the ids in the key)
	targets := map[string]string{}
	s.db.Ascend(func(k, v []byte) (bool, error) {
		all = append(all, string(k))
		if strings.HasPrefix(string(k), "d/") {
			targets[string(k[2:])] = string(v)
		}
		return true, nil
	})
	sort.Strings(all)
	evs, n := scanJournal(all, targets)
	for _, e := range evs {
		if e.Msg != "" {
			fmt.Println(e.Msg)
		}
		mangosim.Event(e.Kind, "scope", e.Scope, "id", e.ID)
	}
	return n, nil
}

// ---- client ----

// held is an ack kept back until the dump has an outcome.
type held struct {
	scope string // the kit scope of the ack ("rosedb" or "rosedb-del"); never empty
	id    string // the op id the ack names; unique per op
}

type recorder struct {
	mu   sync.Mutex // guards the counters
	puts int        // put op ids invoked
	dels int        // delete op ids invoked
	acks []held     // op ids acknowledged, in order; their kit ack events are held until the dump
	gets int        // gets issued
}

func (r *recorder) ackedPuts() int {
	n := 0
	for _, h := range r.acks {
		if h.scope == scopePut {
			n++
		}
	}
	return n
}

func runClient(start, stop, dumpAt time.Duration) error {
	t0 := time.Now()
	hc := &http.Client{
		Transport: &http.Transport{DialContext: simnet.Net{}.Dial, MaxIdleConnsPerHost: 2},
		Timeout:   opTimeout,
	}
	rec := &recorder{}
	// The run is undecided from the first moment: this harness ack only gets its
	// effect once the dump has an outcome (all held acks released, or the named
	// "dump-failed"), so a run that stops anywhere before that is bad in the kit,
	// never ok with durability unobserved (as adapters/nutsdb).
	mangosim.Event("ack", "scope", "harness", "id", "dump-undecided")
	time.Sleep(max(0, start-time.Since(t0)))
	var wg sync.WaitGroup
	for c := 0; c < clients; c++ {
		wg.Add(1)
		go func() { defer wg.Done(); rec.loop(hc, c, t0, stop) }()
	}
	wg.Wait()
	time.Sleep(max(0, dumpAt-time.Since(t0)))

	deadline := dumpAt + dumpWindow
	dumpOK := false
	for try := 0; !dumpOK && time.Since(t0) < deadline; try++ {
		body, code, err := callWithin(hc, "GET", "/dump", nil, min(opTimeout, deadline-time.Since(t0)))
		if dumpAnswered(code, err) {
			dumpOK = true
			fmt.Println("CLIENT dump", body)
			break
		}
		fmt.Println("CLIENT dump retry", try, code, err)
		time.Sleep(max(0, min(250*time.Millisecond, deadline-time.Since(t0))))
	}
	rec.mu.Lock()
	puts, dels, acked := rec.puts, rec.dels, rec.ackedPuts()
	heldAcks := append([]held(nil), rec.acks...)
	rec.mu.Unlock()
	if dumpOK {
		for _, h := range heldAcks {
			mangosim.Event("ack", "scope", h.scope, "id", h.id)
		}
	} else {
		fmt.Println("CLIENT dump FAILED puts", puts, "dels", dels, "acked", acked)
		mangosim.Event("ack", "scope", "harness", "id", "dump-failed")
	}
	// Only here, after every held ack is out or the failure is named.
	mangosim.Event("effect", "scope", "harness", "id", "dump-undecided")
	if acked == 0 {
		mangosim.Event("ack", "scope", "harness", "id", "no-acked-put")
	}
	// Final reads of both keys, after the reopen: recorded as ordinary gets, so
	// KVLinearizable sees what recovery left.
	for i, k := range keys {
		rec.get(hc, fmt.Sprintf("f-%d", i), k)
	}
	rec.mu.Lock()
	gets := rec.gets
	rec.mu.Unlock()
	fmt.Println("CLIENT DONE puts", puts, "dels", dels, "acked", acked, "gets", gets)
	return nil
}

// callWithin is one request with a timeout of at most d. Writes are POST and
// are never retried under one op id (an unanswered write is kv.info).
func callWithin(hc *http.Client, method, path string, q map[string]string, d time.Duration) (string, int, error) {
	u := "http://n0:" + fmt.Sprint(httpPort) + path
	if len(q) > 0 {
		var kv []string
		for k, v := range q {
			kv = append(kv, k+"="+v)
		}
		sort.Strings(kv)
		u += "?" + strings.Join(kv, "&")
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return "", 0, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), resp.StatusCode, err
}

// loop is one closed-loop client until the stop time: a get, a put on one of
// two keys, or (when it has an acknowledged put of its own not yet deleted) a
// delete of that put.
func (r *recorder) loop(hc *http.Client, c int, t0 time.Time, stop time.Duration) {
	seq := 0
	var mine []string // this client's acknowledged puts not yet targeted by a delete
	for time.Since(t0) < stop {
		switch x := rand.IntN(10); {
		case x < 3:
			r.get(hc, fmt.Sprintf("g%d-%d", c, seq), keys[rand.IntN(len(keys))])
		case x < 5 && len(mine) > 0:
			t := mine[0]
			mine = mine[1:]
			r.del(hc, fmt.Sprintf("d%d-%d", c, seq), t)
		default:
			id := fmt.Sprintf("c%d-%d", c, seq)
			if r.put(hc, id, keys[rand.IntN(len(keys))]) {
				mine = append(mine, id)
			}
		}
		seq++
	}
}

func (r *recorder) put(hc *http.Client, id, key string) bool {
	r.mu.Lock()
	r.puts++
	r.mu.Unlock()
	mangosim.Event("kv.inv", "id", id, "op", "put", "key", key, "val", id)
	_, code, err := callWithin(hc, "POST", "/put", map[string]string{"key": key, "val": id}, opTimeout)
	if err == nil && code == 200 {
		mangosim.Event("kv.ok", "id", id)
		r.mu.Lock()
		r.acks = append(r.acks, held{scopePut, id})
		r.mu.Unlock()
		return true
	}
	mangosim.Event("kv.info", "id", id)
	time.Sleep(100 * time.Millisecond)
	return false
}

// del is not a register operation, so it has no kv events: its ack is held
// like a put's, and its effect is the delete note found at the dump.
func (r *recorder) del(hc *http.Client, op, target string) {
	r.mu.Lock()
	r.dels++
	r.mu.Unlock()
	_, code, err := callWithin(hc, "POST", "/del", map[string]string{"op": op, "target": target}, opTimeout)
	if err == nil && code == 200 {
		r.mu.Lock()
		r.acks = append(r.acks, held{scopeDel, op})
		r.mu.Unlock()
		return
	}
	time.Sleep(100 * time.Millisecond)
}

func (r *recorder) get(hc *http.Client, id, key string) {
	r.mu.Lock()
	r.gets++
	r.mu.Unlock()
	mangosim.Event("kv.inv", "id", id, "op", "get", "key", key)
	body, code, err := callWithin(hc, "GET", "/get", map[string]string{"key": key}, opTimeout)
	switch {
	case err != nil:
		mangosim.Event("kv.info", "id", id)
	case code == 200:
		mangosim.Event("kv.ok", "id", id, "val", body)
	case code == 404:
		mangosim.Event("kv.ok", "id", id)
	default:
		mangosim.Event("kv.fail", "id", id)
	}
}
