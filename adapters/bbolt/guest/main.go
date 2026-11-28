// Command bbolt is the mangosim guest for go.etcd.io/bbolt: one server (node 0)
// that is the database at /data/my.db behind a tiny HTTP API on simnet port
// 8080, and one never-faulted client (node 1) that drives it and reports what
// it saw as kit events. The flags are the ones the raftguest scenario passes
// every node (-id -n -read -role -getput -bug -client-stop -dump), so the
// unmodified `mangosim sweep` runs it with -servers 1.
//
// Every put is one Update transaction that writes two entries: the key (value =
// the op id) in bucket kv and a journal entry "w/<op id>" in bucket j. The
// journal is what lets the checker see durability with two keys: an overwritten
// key hides a lost write, a journal entry never is overwritten. At the dump the
// server closes and reopens the database and emits one `effect` event per
// journal entry that survived, so the kit's ack-has-effect rule reads "acked,
// then missing after recovery".
//
// Every open (the process start after a kill or a power loss, and the dump
// reopen) is followed by a read transaction that runs bbolt's own Tx.Check; a
// failure is printed ("CHECK FAIL") and named to the kit as a harness ack that
// never gets an effect.
//
// Seam: the file system, the host mapping registry (compat overlay: read-only
// coherent mmap of the data file, flock) and the clock. Nothing in bbolt is
// patched by this adapter.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	bolt "go.etcd.io/bbolt"

	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/simnet"
)

const (
	httpPort  = 8080
	dataDir   = "/data"
	dbPath    = dataDir + "/my.db"
	kvBucket  = "kv"
	jBucket   = "j"
	scope     = "bbolt"
	opTimeout = 1500 * time.Millisecond
	clients   = 3
	// padLen is the size of a journal value: enough that the file grows through
	// several remaps in a run.
	padLen = 512
	// dumpWindow bounds the dump phase: the client decides "dumped" or "failed"
	// at most dumpWindow after -dump, so the outcome is in the trace before the
	// run's stop (20 s by default, -dump 19 s). A fault-free dump takes ~15 ms.
	dumpWindow = 900 * time.Millisecond
)

var keys = []string{"k0", "k1"}

func main() {
	id := flag.Int("id", 0, "node id (server 0, client 1)")
	n := flag.Int("n", 1, "number of servers (must be 1)")
	role := flag.String("role", "server", "server | client")
	flag.String("read", "mix", "unused, passed by the scenario")
	flag.Bool("getput", false, "unused, passed by the scenario")
	bug := flag.String("bug", "", "planted bug: nometasync (db.NoSync: ack before fsync) | droplast (recovery deletes the last journal entry on every open)")
	syncDir := flag.Bool("syncdir", false, "fsync /data and / after every open at process start (diagnostic A/B)")
	start := flag.Duration("client-start", 2*time.Second, "when the clients start")
	stop := flag.Duration("client-stop", 16*time.Second, "when the clients stop issuing")
	dump := flag.Duration("dump", 19*time.Second, "when the client asks the server to reopen and dump")
	flag.Parse()
	if *n != 1 || (*role == "client") != (*id == *n) || (*bug != "" && *bug != "nometasync" && *bug != "droplast") {
		// The sweep must be run with -servers 1; anything else is a usage error
		// that would make the run vacuous, so it is loud (guestFatalRules).
		fmt.Println("FATAL usage: want -servers 1, node 0 = server, node 1 = client, -bug nometasync|droplast|empty:", os.Args[1:])
		os.Exit(2)
	}
	var err error
	if *role == "client" {
		err = runClient(*start, *stop, *dump)
	} else {
		err = runServer(*bug == "nometasync", *bug == "droplast", *syncDir)
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

// ---- server ----

type server struct {
	mu       sync.RWMutex // handlers hold RLock, the dump holds Lock while it reopens
	db       *bolt.DB     // the open database; replaced at the dump reopen
	noSync   bool         // db.NoSync; true only for -bug nometasync
	dropLast bool         // -bug droplast: every open deletes the last journal entry
	dumped   bool         // the dump at dumpAt has run
	dumpN    int          // journal entries found by the dump
	dumpErr  error        // error from the dump reopen, nil if none
}

// open opens the database, makes sure both buckets exist and runs bbolt's own
// consistency check on what recovery left.
func (s *server) open() error {
	db, err := bolt.Open(dbPath, 0o600, &bolt.Options{Timeout: 2 * time.Second, NoSync: s.noSync})
	if err != nil {
		return fmt.Errorf("open %s: %w", dbPath, err)
	}
	s.db = db
	s.checkDB()
	return db.Update(func(tx *bolt.Tx) error {
		for _, b := range []string{kvBucket, jBucket} {
			if _, err := tx.CreateBucketIfNotExists([]byte(b)); err != nil {
				return err
			}
		}
		if s.dropLast { // planted bug: recovery loses the newest committed journal entry
			c := tx.Bucket([]byte(jBucket)).Cursor()
			if k, _ := c.Last(); k != nil {
				return c.Delete()
			}
		}
		return nil
	})
}

// checkDB runs Tx.Check in a read transaction and names every problem.
func (s *server) checkDB() {
	n := 0
	err := s.db.View(func(tx *bolt.Tx) error {
		for e := range tx.Check() {
			n++
			if n <= 3 {
				fmt.Println("CHECK FAIL", e)
			}
		}
		return nil
	})
	if err != nil {
		n++
		fmt.Println("CHECK FAIL view:", err)
	}
	if n > 0 {
		fmt.Println("CHECK FAIL total", n)
		mangosim.Event("ack", "scope", "harness", "id", fmt.Sprintf("check-failed-%d", time.Now().UnixNano()))
	}
}

// syncDirs fsyncs the database's directory and the root, so the directory
// entries for /data and my.db are durable. bbolt itself never fsyncs the
// directory when it creates the file (-syncdir A/B).
func syncDirs() error {
	for _, d := range []string{dataDir, "/"} {
		f, err := os.Open(d)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return fmt.Errorf("sync %s: %w", d, err)
		}
	}
	return nil
}

func runServer(noSync, dropLast, syncDir bool) error {
	s := &server{noSync: noSync, dropLast: dropLast}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	if err := s.open(); err != nil {
		nameRestartFailure(err)
		return err
	}
	if syncDir {
		if err := syncDirs(); err != nil {
			nameRestartFailure(err)
			return err
		}
	}
	l, err := simnet.Net{}.Listen(httpPort)
	if err != nil {
		return err
	}
	fmt.Println("SERVER up nosync", noSync)
	return http.Serve(l, s.mux())
}

// restartFailedPrefix starts the id of the harness ack that names a start
// that failed on an injected disk error (checker.RestartFailedPrefix; the
// guest cannot import the checker).
const restartFailedPrefix = "restart-failed-"

// nameRestartFailure is called with the error that makes the server exit at
// start. An EIO from the file system (the injected disk fault: a failed
// write, fsync or open) is a fail-stop that bbolt reports correctly, and it
// leaves the database unread: the client's dump then finds no server. The
// harness ack "restart-failed-<op>" (op = the *fs.PathError op: sync, write,
// open, ...) lets the kit tell that run apart from a lost write: it is
// inconclusive, not ack-without-effect. Any other error is not named, so it
// stays a plain FATAL and the client's "dump-failed" stays a violation.
//
// The start is not retried. A real disk error persists per sector, so a
// restart would likely meet it again; a retry would also succeed at the
// injector's per-op rate and so hide the outcome this ack reports.
func nameRestartFailure(err error) {
	if !errors.Is(err, syscall.EIO) {
		return
	}
	op := "unknown"
	var pe *fs.PathError
	if errors.As(err, &pe) && pe.Op != "" {
		op = pe.Op
	}
	mangosim.Event("ack", "scope", "harness", "id", restartFailedPrefix+op)
}

func (s *server) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/put", s.put)
	mux.HandleFunc("/get", s.get)
	mux.HandleFunc("/dump", s.dumpH)
	return mux
}

func fail(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func (s *server) put(w http.ResponseWriter, q *http.Request) {
	key, val := q.URL.Query().Get("key"), q.URL.Query().Get("val")
	if key == "" || val == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	pad := []byte(val + strings.Repeat(".", padLen))
	err := s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket([]byte(kvBucket)).Put([]byte(key), []byte(val)); err != nil {
			return err
		}
		return tx.Bucket([]byte(jBucket)).Put([]byte("w/"+val), pad)
	})
	if err != nil {
		fail(w, err)
		return
	}
	io.WriteString(w, "ok")
}

func (s *server) get(w http.ResponseWriter, q *http.Request) {
	key := q.URL.Query().Get("key")
	s.mu.RLock()
	defer s.mu.RUnlock()
	var val []byte
	found := false
	err := s.db.View(func(tx *bolt.Tx) error {
		if v := tx.Bucket([]byte(kvBucket)).Get([]byte(key)); v != nil {
			val, found = append([]byte(nil), v...), true
		}
		return nil
	})
	switch {
	case err != nil:
		fail(w, err)
	case found:
		io.WriteString(w, string(val))
	default:
		http.NotFound(w, q)
	}
}

// dumpH closes and reopens the database, reads the journal and emits an effect
// event for every entry in it (once per run; a repeated request replays the
// first answer).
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

func (s *server) reopenAndDump() (int, error) {
	if err := s.db.Close(); err != nil {
		return 0, fmt.Errorf("close: %w", err)
	}
	if err := s.open(); err != nil {
		return 0, err
	}
	var ids []string
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(jBucket)).ForEach(func(k, _ []byte) error {
			ids = append(ids, strings.TrimPrefix(string(k), "w/"))
			return nil
		})
	})
	if err != nil {
		return 0, fmt.Errorf("read journal: %w", err)
	}
	sort.Strings(ids)
	for _, id := range ids {
		mangosim.Event("effect", "scope", scope, "id", id)
	}
	return len(ids), nil
}

// ---- client ----

type recorder struct {
	mu   sync.Mutex // guards the counters
	puts int        // put op ids invoked
	acks []string   // put op ids acknowledged, in order; their kit ack events are held until the dump
	gets int        // gets issued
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
	// "dump-failed"), so a run that stops anywhere before that (before the first
	// put, mid-workload, during the dump or the release) is bad in the kit, never
	// ok with durability unobserved.
	mangosim.Event("ack", "scope", "harness", "id", "dump-undecided")
	time.Sleep(max(0, start-time.Since(t0)))
	var wg sync.WaitGroup
	for c := 0; c < clients; c++ {
		wg.Add(1)
		go func() { defer wg.Done(); rec.loop(hc, c, t0, stop) }()
	}
	wg.Wait()
	time.Sleep(max(0, dumpAt-time.Since(t0)))

	// Dump phase. Each acked put is in the trace at its ack (kv.ok, which the
	// check package counts); its kit "ack" event is held back until the dump's
	// outcome is known, so that a server that is down at the dump (it did not
	// reopen after a power loss, or is still restarting) is one named outcome and
	// not one ack-without-effect per acked put. The outcomes:
	//   - dumped: every held ack is emitted and the kit matches it to an effect,
	//     then "dump-undecided" is closed;
	//   - failed: one harness ack "dump-failed" that never gets an effect, then
	//     "dump-undecided" is closed;
	//   - undecided (the run stopped first, or the guest is late or crashed): the
	//     harness ack "dump-undecided" emitted at the client's start never gets
	//     its effect, so the run cannot pass without a result.
	deadline := dumpAt + dumpWindow
	dumpOK := false
	for try := 0; !dumpOK && time.Since(t0) < deadline; try++ {
		body, code, err := callWithin(hc, "/dump", nil, min(opTimeout, deadline-time.Since(t0)))
		if err == nil && code == 200 {
			dumpOK = true
			fmt.Println("CLIENT dump", body)
			break
		}
		fmt.Println("CLIENT dump retry", try, code, err)
		time.Sleep(max(0, min(250*time.Millisecond, deadline-time.Since(t0))))
	}
	rec.mu.Lock()
	puts, acked := rec.puts, len(rec.acks)
	held := append([]string(nil), rec.acks...)
	rec.mu.Unlock()
	if dumpOK {
		for _, id := range held {
			mangosim.Event("ack", "scope", scope, "id", id)
		}
	} else {
		fmt.Println("CLIENT dump FAILED puts", puts, "acked", acked)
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
	fmt.Println("CLIENT DONE puts", puts, "acked", acked, "gets", gets)
	return nil
}

func call(hc *http.Client, path string, q map[string]string) (string, int, error) {
	return callWithin(hc, path, q, opTimeout)
}

// callWithin is call with a per-request timeout of at most d.
func callWithin(hc *http.Client, path string, q map[string]string, d time.Duration) (string, int, error) {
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
	// A put is a POST: net/http replays an idempotent GET after a connection reset, and a
	// replayed put is applied twice (a false linearizability violation under a kill).
	method := "GET"
	if path == "/put" {
		method = "POST"
	}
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

// loop is one closed-loop client: put or get on one of two keys until the
// stop time. A put is tried once: an error or a timeout leaves it indeterminate
// (kv.info) and the loop moves on to a new op id.
func (r *recorder) loop(hc *http.Client, c int, t0 time.Time, stop time.Duration) {
	seq := 0
	for time.Since(t0) < stop {
		k := keys[rand.IntN(len(keys))]
		if rand.IntN(3) == 0 {
			r.get(hc, fmt.Sprintf("g%d-%d", c, seq), k)
			seq++
			continue
		}
		id := fmt.Sprintf("c%d-%d", c, seq)
		seq++
		r.put(hc, id, k, t0, stop)
	}
}

func (r *recorder) put(hc *http.Client, id, key string, t0 time.Time, stop time.Duration) {
	r.mu.Lock()
	r.puts++
	r.mu.Unlock()
	mangosim.Event("kv.inv", "id", id, "op", "put", "key", key, "val", id)
	_, code, err := call(hc, "/put", map[string]string{"key": key, "val": id})
	if err == nil && code == 200 {
		mangosim.Event("kv.ok", "id", id)
		r.mu.Lock()
		r.acks = append(r.acks, id)
		r.mu.Unlock()
		return
	}
	// One attempt per op id, never a retry: the server may still apply a timed-out
	// or reset request later, and a second application of the same value after
	// another client's write is not linearizable (a false violation). The put is
	// indeterminate (kv.info); the next op has a new id.
	mangosim.Event("kv.info", "id", id)
	time.Sleep(100 * time.Millisecond)
}

func (r *recorder) get(hc *http.Client, id, key string) {
	r.mu.Lock()
	r.gets++
	r.mu.Unlock()
	mangosim.Event("kv.inv", "id", id, "op", "get", "key", key)
	body, code, err := call(hc, "/get", map[string]string{"key": key})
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
