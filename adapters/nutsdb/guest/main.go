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
	"syscall"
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
	// The last retry sleep of the loop runs to the deadline, and one final try
	// at the deadline (dumpFinalTry) covers the gap: a server that comes up
	// there is dumped, not dump-failed untried.
	dumpWindow = 900 * time.Millisecond
	// dumpLimit caps the deadline when the clients overrun their stop (the
	// window then starts at the overrun, badger's shape), so that deadline plus
	// the final try's dumpFinalTry stays inside the run's 20 s stop. With the
	// default -dump 19 s the deadline is 19.9 s either way. The cap only binds
	// a window the overrun moved: it never applies below dumpAt+dumpWindow,
	// because the phase cannot begin before -dump, so a -dump past the cap
	// (explicit -args, or sim's liveness args -dump end+1s) must keep its full
	// window instead of being capped to a deadline that is already spent.
	// The effective cap is max(dumpLimit, dumpAt+dumpWindow).
	dumpLimit = 19900 * time.Millisecond
	// dumpFinalTry bounds the one final /dump try at the deadline, after the
	// retry loop's last sleep has run to it. A dump that answers takes ~15 ms;
	// a try that has not answered within dumpFinalTry counts as failed, so the
	// outcome, one way or the other, is in the trace by
	// deadline+dumpFinalTry <= the run's stop.
	dumpFinalTry = 100 * time.Millisecond
	// openAttempts and openRetryDelay bound the stand-in for a supervisor
	// restart: a start that fails on an injected EIO is tried again, 4 tries
	// 500 ms apart (1.5 s), well inside the time the workload has left. Only an
	// EIO is retried: any other open error is nutsdb's finding and stays a
	// FATAL on the first try.
	openAttempts   = 4
	openRetryDelay = 500 * time.Millisecond
)

var keys = []string{"k0", "k1"}

func main() {
	id := flag.Int("id", 0, "node id (server 0, client 1)")
	n := flag.Int("n", 1, "number of servers (must be 1)")
	role := flag.String("role", "server", "server | client")
	flag.String("read", "mix", "unused, passed by the scenario")
	flag.Bool("getput", false, "unused, passed by the scenario")
	bug := flag.String("bug", "", "planted bug: nosync (SyncEnable off: ack before fsync) | failreopen (non-EIO open failure once data exists)")
	seg := flag.Int64("seg", 64<<10, "nutsdb SegmentSize in bytes (small: exercises rotation)")
	start := flag.Duration("client-start", 2*time.Second, "when the clients start")
	stop := flag.Duration("client-stop", 16*time.Second, "when the clients stop issuing")
	dump := flag.Duration("dump", 19*time.Second, "when the client asks the server to reopen and dump")
	flag.Parse()
	if *n != 1 || (*role == "client") != (*id == *n) || (*bug != "" && *bug != "nosync" && *bug != "failreopen") {
		// The sweep must be run with -servers 1; anything else is a usage error
		// that would make the run vacuous, so it is loud (guestFatalRules).
		fmt.Println("FATAL usage: want -servers 1, node 0 = server, node 1 = client, -bug nosync|failreopen|empty:", os.Args[1:])
		os.Exit(2)
	}
	var err error
	if *role == "client" {
		err = runClient(*start, *stop, *dump, httpPort)
	} else {
		err = runServer(*bug, *seg)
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
	fault   func(stage string) error // test seam: replaces a nil result of the real call with a non-nil error ("buckets" = ensureBuckets in open, "close" = db.Close after a buckets EIO in open, "journal" = the journal db.View in reopenAndDump, "sync <file>" = one data file's fsync in syncData); nil = production, no fault
}

// isEIO reports whether err is the injected disk error. nutsdb wraps some of
// its errors with %v, which hides the errno from errors.Is, so the errno text
// counts too ("I/O error" on stock wasip1, "input/output error" on Linux).
func isEIO(err error) bool {
	return err != nil && (errors.Is(err, syscall.EIO) ||
		strings.Contains(err.Error(), "I/O error") ||
		strings.Contains(err.Error(), "input/output error"))
}

// retryEIO runs f up to openAttempts times, waiting openRetryDelay between
// tries, for as long as it fails with an EIO. Any other error, or the last
// EIO, is returned as it is.
func retryEIO(what string, f func() error) error {
	return retryWith(what, f, time.Sleep)
}

// noRetryError wraps an error that retryWith must return immediately without
// retrying, even if the underlying error is an EIO.
type noRetryError struct {
	err error // underlying error returned to the caller; non-nil
}

func (e noRetryError) Error() string { return e.err.Error() }
func (e noRetryError) Unwrap() error { return e.err }

// retryWith is retryEIO with the wait injected, so a unit test does not sleep.
func retryWith(what string, f func() error, sleep func(time.Duration)) error {
	var err error
	for try := 0; try < openAttempts; try++ {
		if try > 0 {
			fmt.Println("RETRY", what, "try", try, "after", err)
			sleep(openRetryDelay)
		}
		var nr noRetryError
		if err = f(); !isEIO(err) || errors.As(err, &nr) {
			return err
		}
	}
	return err
}

// open opens the database at s.dir for server startup, retrying an injected
// EIO as a supervisor would (see retryEIO). The /dump reopen calls openOnce
// directly so the client's 250 ms retry loop within dumpWindow handles
// transient EIOs without holding s.mu.Lock() across 500 ms sleeps.
func (s *server) open() error {
	return retryEIO("open", s.openOnce)
}

func (s *server) openOnce() error {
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
	if isEIO(err) {
		// Close before a retry reopens the directory; if Close fails, s.isOpen
		// stays true and we return the close error without retrying Open on a
		// live db. A non-EIO failure is not retried and leaves s.db open for
		// the next /dump.
		cerr := db.Close()
		if cerr == nil && s.fault != nil {
			cerr = s.fault("close") // stands in for a real Close failure
		}
		if cerr != nil {
			return noRetryError{fmt.Errorf("open %s: close after buckets EIO: %w", s.dir, cerr)}
		}
		s.isOpen = false
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", s.dir, err)
	}
	return nil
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

// restartFailedPrefix starts the id of the harness ack that names a start that
// failed on an injected disk error (checker.RestartFailedPrefix; the guest
// cannot import the checker).
const restartFailedPrefix = "restart-failed-"

// nameRestartFailure is called with the error that makes the server exit at
// start, after open() used up its tries. The harness ack "restart-failed-open"
// lets the kit tell a store that was never read back from a lost write; the
// check package believes it only where the trace has the FATAL and exit 1 at
// this instant and the host EIO within restartDiskWindow before it on this
// node and incarnation (which never printed SERVER up). Any other error is not
// named, so it stays a plain FATAL and the client's "dump-failed" stays a
// violation.
func nameRestartFailure(err error) {
	if isEIO(err) {
		mangosim.Event("ack", "scope", "harness", "id", restartFailedPrefix+"open")
	}
}

func runServer(bug string, seg int64) error {
	syncOn := bug != "nosync"
	s := &server{sync: syncOn, seg: seg, dir: dataDir}
	if bug == "failreopen" {
		// Synthetic non-EIO open failure through the existing fault seam: once
		// the journal already holds an entry (reopen after puts were acked),
		// fail the open with a non-EIO error so it is never retried or excused.
		s.fault = func(stage string) error {
			if stage != "buckets" {
				return nil
			}
			hasEntry := false
			_ = s.db.View(func(tx *nutsdb.Tx) error {
				ks, err := tx.GetKeys(jBucket)
				hasEntry = err == nil && len(ks) > 0
				return nil
			})
			if hasEntry {
				return errors.New("planted failreopen: synthetic non-EIO open error")
			}
			return nil
		}
	}
	if err := s.open(); err != nil {
		nameRestartFailure(err)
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
// first answer). A failed reopen is retried by the client's 250 ms dump loop
// within dumpWindow (reopenAndDump calls openOnce without sleeping under
// s.mu.Lock()), and its error goes to the trace as one "DUMPERR <err>" line.
func (s *server) dumpH(w http.ResponseWriter, q *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dumped {
		s.dumpN, s.dumpErr = s.reopenAndDump(q.Context())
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

func (s *server) reopenAndDump(ctx context.Context) (int, error) {
	if s.isOpen {
		if err := s.db.Close(); err != nil {
			return 0, fmt.Errorf("close: %w", err)
		}
		s.isOpen = false
	}
	if err := s.openOnce(); err != nil {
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
	if err := ctx.Err(); err != nil {
		return 0, err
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
	port int        // simnet port the client addresses the server on (n0:<port>); httpPort in production, a held free port in the native dump-loop test
}

func runClient(start, stop, dumpAt time.Duration, port int) error {
	t0 := time.Now()
	hc := &http.Client{
		Transport: &http.Transport{DialContext: simnet.Net{}.Dial, MaxIdleConnsPerHost: 2},
		Timeout:   opTimeout,
	}
	rec := &recorder{port: port}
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
	deadline := min(max(dumpAt, time.Since(t0))+dumpWindow, max(dumpLimit, dumpAt+dumpWindow))
	dumpOK, tries := false, 0
	for !dumpOK && time.Since(t0) < deadline {
		body, code, err := callWithin(hc, port, "/dump", nil, min(opTimeout, deadline-time.Since(t0)))
		if err == nil && code == 200 {
			dumpOK = true
			fmt.Println("CLIENT dump", body)
			break
		}
		fmt.Println("CLIENT dump retry", tries, code, err)
		tries++
		time.Sleep(max(0, min(250*time.Millisecond, deadline-time.Since(t0))))
	}
	if !dumpOK && tries > 0 {
		// One final try at the deadline. The loop's last sleep runs to the
		// deadline and leaves without a try, so a server that comes up in that
		// gap was reported dump-failed untried (measured on seed 1: tries to
		// 19.876 s, deadline 19.9 s, a server up at 19.89 s stayed dump-failed).
		// tries > 0 means the loop's every action ended by the deadline, so
		// this try starts at or before it and its outcome, one way or the
		// other, is in the trace by deadline+dumpFinalTry <= the run's stop.
		// With tries == 0 the window was already over when the dump phase began
		// (the clients overrun their stop past dumpLimit): the window is spent,
		// no try re-opens it.
		body, code, err := callWithin(hc, port, "/dump", nil, min(opTimeout, dumpFinalTry))
		if err == nil && code == 200 {
			dumpOK = true
			fmt.Println("CLIENT dump", body)
		} else {
			fmt.Println("CLIENT dump retry", tries, code, err)
		}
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
	// Only when the dump returned: with no dump, "dump-failed" already names the
	// run, and the kit excuses it where the server never started (restart-failed).
	if acked == 0 && dumpOK {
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

func call(hc *http.Client, port int, path string, q map[string]string) (string, int, error) {
	return callWithin(hc, port, path, q, opTimeout)
}

// callWithin is call with a per-request timeout of at most d.
func callWithin(hc *http.Client, port int, path string, q map[string]string, d time.Duration) (string, int, error) {
	u := "http://n0:" + fmt.Sprint(port) + path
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
		_, code, err := call(hc, r.port, "/put", map[string]string{"key": key, "val": id})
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
	body, code, err := call(hc, r.port, "/get", map[string]string{"key": key})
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
