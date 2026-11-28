// Command nutsdb is the guest for github.com/nutsdb/nutsdb: one
// server (node 0) that is the database at /data with SyncEnable on, behind a
// tiny HTTP API on simnet port 8080, and one never-faulted client (node 1) that
// drives it and reports what it saw as kit events. The flags are the ones the
// raftguest scenario passes every node (-id -n -read -role -getput -bug
// -client-stop -dump), so the unmodified `mangosim sweep` runs it with -servers 1.
//
// Every put writes two entries in one transaction: the key (value = the op id)
// and a journal entry "w/<op id>". The journal is what lets the checker see
// durability with two keys: an overwritten key hides a lost write, a journal
// entry never is overwritten. It also dedups retried puts: the client retries
// /put with the same op id until a 200, so a request whose response was lost
// (e.g. a kill between apply and ack) arrives again, and the server answers ok
// without writing when "w/<op id>" is already in the journal, after an fsync of
// every data file (syncData): the entry it found may be a killed commit's
// bytes that recovery read from the page cache, never fsynced. At the dump the
// server closes and reopens the database and emits one `effect` event per
// journal entry that survived, so the kit's ack-has-effect rule reads "acked,
// then missing after recovery".
//
// Seam: disk only. Nothing in nutsdb is patched.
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
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nutsdb/nutsdb"

	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/simnet"
)

const (
	httpPort  = 8080
	dataDir   = "/data"
	kvBucket  = "kv"
	jBucket   = "j"
	scope     = "nutsdb"
	opTimeout = 1500 * time.Millisecond
	clients   = 3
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
	bug := flag.String("bug", "", "planted bug: nosync (SyncEnable off: ack before fsync)")
	seg := flag.Int64("seg", 64<<10, "nutsdb SegmentSize in bytes (small: exercises rotation)")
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
	mu      sync.RWMutex             // handlers hold RLock, the dump holds Lock while it reopens
	db      *nutsdb.DB               // the database; replaced at the dump reopen, closed when !isOpen
	isOpen  bool                     // db is open; false after a successful Close and after a failed open, so a retried reopen skips the Close; a failed Close leaves it true
	dir     string                   // database directory: dataDir (a temp dir in unit tests)
	sync    bool                     // nutsdb SyncEnable; false only for -bug nosync
	seg     int64                    // nutsdb segment size in bytes
	dumped  bool                     // the dump at dumpAt has run
	dumpN   int                      // journal entries found by the dump
	dumpErr error                    // error from the dump reopen, nil if none
	fault   func(stage string) error // test seam: replaces a nil result of the real call with a non-nil error ("buckets" = ensureBuckets in open, "journal" = the journal db.View in reopenAndDump, "sync <file>" = one data file's fsync in syncData); nil = production, no fault
}

func (s *server) open() error {
	db, err := nutsdb.Open(nutsdb.DefaultOptions, nutsdb.WithDir(s.dir),
		nutsdb.WithSyncEnable(s.sync), nutsdb.WithSegmentSize(s.seg))
	if err != nil {
		return fmt.Errorf("open %s: %w", s.dir, err)
	}
	// isOpen goes true before ensureBuckets: a failure past the Open still
	// leaves a live db that a retried reopen must Close first.
	s.db, s.isOpen = db, true
	err = s.ensureBuckets()
	if err == nil && s.fault != nil {
		err = s.fault("buckets") // stands in for a real ensureBuckets failure
	}
	return err
}

func (s *server) ensureBuckets() error {
	return s.db.Update(func(tx *nutsdb.Tx) error {
		for _, b := range []string{kvBucket, jBucket} {
			if !tx.ExistBucket(nutsdb.DataStructureBTree, b) {
				if err := tx.NewBucket(nutsdb.DataStructureBTree, b); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func runServer(syncOn bool, seg int64) error {
	s := &server{sync: syncOn, seg: seg, dir: dataDir}
	if err := s.open(); err != nil {
		return err
	}
	l, err := simnet.Net{}.Listen(httpPort)
	if err != nil {
		return err
	}
	fmt.Println("SERVER up sync", syncOn, "seg", seg)
	return http.Serve(l, s.mux())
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
	dup := false // the op id is already journaled: a retry
	err := s.db.Update(func(tx *nutsdb.Tx) error {
		// Dedup: the client retries /put with the same op id until a 200, so a
		// request that was already applied but lost its response arrives again.
		// The journal entry w/<id> is written in the same tx as the put, so its
		// presence means the op is already applied: write nothing (a tx with no
		// pending writes commits as a no-op); the handler syncs, then answers ok.
		_, err := tx.Get(jBucket, []byte("w/"+val))
		switch {
		case err == nil:
			dup = true
			return nil
		case errors.Is(err, nutsdb.ErrKeyNotFound), errors.Is(err, nutsdb.ErrNotFoundBucket):
			// not journaled yet: first application of this op id
		default:
			return err
		}
		if err := tx.Put(kvBucket, []byte(key), []byte(val), 0); err != nil {
			return err
		}
		return tx.Put(jBucket, []byte("w/"+val), []byte(val), 0)
	})
	if err == nil && dup {
		fmt.Println("SERVER dedup", val)
		if s.sync {
			if err = s.syncData(); err == nil {
				fmt.Println("SERVER dedup", val, "synced") // the host test checks it precedes the kv.ok
			}
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	io.WriteString(w, "ok")
}

// syncData fsyncs every nutsdb data file in s.dir, so that a dedup hit acks
// only durable state. Visible is not durable: after a SIGKILL mid-commit the
// page cache keeps the killed tx's bytes, the restarted server's recovery reads
// them back, and a later power loss drops them. A re-run tx would not do: a
// commit fsyncs only the active segment, and when the next commit's first entry
// does not fit, writeData has nothing to write (no sync) and rotateActiveFile
// moves on without syncing the old one (tx.go), so the killed bytes can sit in
// any segment. fsync is per inode, so a new fd syncs nutsdb's dirty pages. No
// directory fsync: that is what nutsdb's own commit promises, no more.
// Skipped under -bug nosync, whose commits do not fsync either.
func (s *server) syncData() error {
	es, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("dedup sync: %w", err)
	}
	for _, e := range es {
		if e.IsDir() || !strings.HasSuffix(e.Name(), nutsdb.DataSuffix) {
			continue
		}
		f, err := os.OpenFile(filepath.Join(s.dir, e.Name()), os.O_RDWR, 0)
		if err != nil {
			return fmt.Errorf("dedup sync: %w", err)
		}
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && s.fault != nil {
			err = s.fault("sync " + e.Name()) // stands in for a real fsync failure
		}
		if err != nil {
			return fmt.Errorf("dedup sync %s: %w", e.Name(), err)
		}
	}
	return nil
}

func (s *server) get(w http.ResponseWriter, q *http.Request) {
	key := q.URL.Query().Get("key")
	s.mu.RLock()
	defer s.mu.RUnlock()
	var val []byte
	err := s.db.View(func(tx *nutsdb.Tx) error {
		v, err := tx.Get(kvBucket, []byte(key))
		val = v
		return err
	})
	switch {
	case err == nil:
		io.WriteString(w, string(val))
	case errors.Is(err, nutsdb.ErrKeyNotFound), errors.Is(err, nutsdb.ErrNotFoundBucket):
		http.NotFound(w, q)
	default:
		fail(w, err)
	}
}

// dumpH closes and reopens the database, reads the journal and emits an effect
// event for every entry in it (once per run; a repeated request replays the
// first answer). A failed reopen is retried by the next request, and its
// error goes to the trace as one "DUMPERR <err>" line (the checkers ignore it).
func (s *server) dumpH(w http.ResponseWriter, q *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dumped {
		s.dumpN, s.dumpErr = s.reopenAndDump()
		s.dumped = s.dumpErr == nil
		if s.dumpErr != nil {
			fmt.Println("DUMPERR", s.dumpErr)
		}
	}
	if s.dumpErr != nil {
		fail(w, s.dumpErr)
		return
	}
	fmt.Fprintf(w, "journal=%d", s.dumpN)
}

func (s *server) reopenAndDump() (int, error) {
	if s.isOpen {
		if err := s.db.Close(); err != nil {
			return 0, fmt.Errorf("close: %w", err)
		}
		s.isOpen = false
	}
	if err := s.open(); err != nil {
		return 0, err
	}
	var ids []string
	err := s.db.View(func(tx *nutsdb.Tx) error {
		ks, err := tx.GetKeys(jBucket)
		if err != nil {
			if errors.Is(err, nutsdb.ErrBucketEmpty) {
				return nil
			}
			return err
		}
		for _, k := range ks {
			ids = append(ids, strings.TrimPrefix(string(k), "w/"))
		}
		return nil
	})
	if err == nil && s.fault != nil {
		err = s.fault("journal") // stands in for a real db.View failure
	}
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
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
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
// stop time. A put keeps its op id and is retried after an error or a timeout
// until it is acknowledged or the stop time passes (then kv.info).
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
	for time.Since(t0) < stop {
		_, code, err := call(hc, "/put", map[string]string{"key": key, "val": id})
		if err == nil && code == 200 {
			mangosim.Event("kv.ok", "id", id)
			r.mu.Lock()
			r.acks = append(r.acks, id)
			r.mu.Unlock()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	mangosim.Event("kv.info", "id", id)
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
