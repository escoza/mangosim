// Command badger is the guest for github.com/dgraph-io/badger/v4: one server
// (node 0) that is the database at /data behind a tiny HTTP API on simnet port
// 8080, and one never-faulted client (node 1) that drives it and reports what it
// saw as kit events. The flags are the ones the raftguest scenario passes every
// node (-id -n -read -role -getput -bug -client-stop -dump), so the unmodified
// `mangosim sweep` runs it with -servers 1.
//
// Every put writes two entries in one transaction: the key (value = the op id)
// and a journal entry "w/<op id>". The journal is what lets the checker see
// durability with two keys: an overwritten key hides a lost write, a journal
// entry never is overwritten. At the dump the server closes and reopens the
// database and emits one `effect` event per journal entry that survived, so the
// kit's ack-has-effect rule reads "acked, then missing after recovery".
//
// Seam: disk only. Nothing in badger is patched; the build goes through
// `mangosim build`, which applies the ristretto/v2 compat entry (its z package
// mmaps on the host's mapping registry, host/MMAP.md).
//
// wasip1 quirks, in the guest and not in badger's account:
//   - badger opens KEYREGISTRY with O_DSYNC and never fsyncs it (O_DSYNC is 0
//     on wasip1). open() stands in, fsyncing every data-dir file once after
//     each open; an EIO on the KEYREGISTRY one fails that open attempt, as
//     the O_DSYNC write's EIO fails badger.Open on Linux.
//   - badger skips its directory lock on wasip1.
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

	badger "github.com/dgraph-io/badger/v4"

	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/simnet"
)

const (
	httpPort  = 8080
	dataDir   = "/data"
	scope     = "badger"
	opTimeout = 1500 * time.Millisecond
	clients   = 3
	// dumpWindow bounds the dump phase: the client decides "dumped" or "failed"
	// at most dumpWindow after the dump starts (-dump, or later when the clients
	// overrun their stop), and never later than dumpLimit, so the outcome is in
	// the trace before the run's stop (20 s by default). 3 s: the dump closes the
	// database, and a Close that meets an EIO on its memtable flush retries the
	// flush every second (badger db.go:1159-1164), so it needs the first try, one
	// 1 s wait and the reopen, about 1.2 s, with room for a second EIO.
	dumpWindow = 3 * time.Second
	dumpLimit  = 19500 * time.Millisecond
	// openAttempts and openRetryDelay bound the stand-in for a supervisor
	// restart: a start that fails on an injected EIO is tried again, 4 tries
	// 500 ms apart (1.5 s), well inside the time the workload has left. Only an
	// EIO is retried: any other open error is badger's finding and stays a
	// FATAL on the first try.
	openAttempts   = 4
	openRetryDelay = 500 * time.Millisecond
	// diskFullWindow is the longest disk-full fault the mix can plan: the
	// bound of dur(500ms, 4s) in the host's genFaults (host/plan.go, case
	// FDiskFull; TestDiskFullWindowMatchesHost keeps the two equal). A start
	// that fails with ENOSPC is tried again for that long, as a supervisor
	// would, plus one try so the last one lands after the window: with a 500 ms
	// delay that is 10 tries, 4.5 s. An ENOSPC retry budget is counted apart
	// from the EIO one.
	diskFullWindow   = 4 * time.Second
	diskFullAttempts = int(diskFullWindow/openRetryDelay) + 2
)

var keys = []string{"k0", "k1"}

func main() {
	id := flag.Int("id", 0, "node id (server 0, client 1)")
	n := flag.Int("n", 1, "number of servers (must be 1)")
	role := flag.String("role", "server", "server | client")
	flag.String("read", "mix", "unused, passed by the scenario")
	flag.Bool("getput", false, "unused, passed by the scenario")
	bug := flag.String("bug", "", "planted bug: nosync (SyncWrites off: ack before fsync)")
	mem := flag.Int64("memtable", 1<<20, "badger MemTableSize in bytes (small: exercises memtable flush)")
	start := flag.Duration("client-start", 2*time.Second, "when the clients start")
	stop := flag.Duration("client-stop", 16*time.Second, "when the clients stop issuing")
	dump := flag.Duration("dump", 16*time.Second, "when the client asks the server to reopen and dump")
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
		err = runServer(*bug != "nosync", *mem)
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

// ---- server ----

type server struct {
	mu      sync.RWMutex // handlers hold RLock, the dump holds Lock while it reopens
	db      *badger.DB   // the open database; replaced at the dump reopen
	sync    bool         // badger SyncWrites; false only for -bug nosync
	mem     int64        // badger MemTableSize in bytes
	dir     string       // database directory: dataDir (a temp dir in unit tests)
	dumped  bool         // the dump at dumpAt has run
	dumpN   int          // journal entries found by the dump
	dumpErr error        // error from the dump reopen, nil if none

	// fsync is the stand-in's fsync of one file of the listing (openOnce);
	// nil is syncFile. Unit tests inject an EIO through it.
	fsync func(dir, name string) error
}

// isEIO reports whether err is the injected disk error. badger wraps some of
// its errors with %v, which hides the errno from errors.Is, so the errno text
// counts too.
func isEIO(err error) bool {
	return err != nil && (errors.Is(err, syscall.EIO) || strings.Contains(err.Error(), "input/output error"))
}

// isENOSPC reports whether err is the injected disk-full error (the same
// wrapping caveat as isEIO).
func isENOSPC(err error) bool {
	return err != nil && (errors.Is(err, syscall.ENOSPC) || strings.Contains(err.Error(), "no space left on device"))
}

// retryEIO runs f, waiting openRetryDelay between tries, for as long as it
// fails with an EIO (openAttempts tries) or with ENOSPC (diskFullAttempts
// tries, to outlast a disk-full window). The two budgets are separate. Any
// other error, or the last EIO or ENOSPC, is returned as it is.
func retryEIO(what string, f func() error) error {
	return retryWith(what, f, time.Sleep)
}

// retryWith is retryEIO with the wait injected, so a unit test does not sleep.
func retryWith(what string, f func() error, sleep func(time.Duration)) error {
	var err error
	eio, full := 0, 0
	for try := 0; ; try++ {
		if try > 0 {
			fmt.Println("RETRY", what, "try", try, "after", err)
			sleep(openRetryDelay)
		}
		err = f()
		switch {
		case isEIO(err):
			if eio++; eio >= openAttempts {
				return err
			}
		case isENOSPC(err):
			if full++; full >= diskFullAttempts {
				return err
			}
		default:
			return err
		}
	}
}

// open opens the database at s.dir, the way a supervisor restarts a server
// that failed to start on an injected EIO: see retryEIO. The value-log and
// cache sizes are small: a mapping is a make'd slice in the guest's 4 GiB of
// wasm memory. One attempt is openOnce; s.db is set only by an attempt that
// succeeds.
func (s *server) open() error {
	var final error
	err := retryEIO("open", func() error {
		var retry error
		retry, final = s.openOnce()
		return retry
	})
	if final != nil {
		return final
	}
	return err
}

// openOnce is one open attempt: badger.Open, then the stand-in (see the
// package comment), which fsyncs every file of the listing once. retry is an
// error the open retry meets: badger.Open's, or an EIO on the KEYREGISTRY
// fsync, which fails the attempt as the O_DSYNC write fails badger.Open on
// Linux (dropKeyRegistry). final ends the start with no new attempt, as it did
// before the KEYREGISTRY case existed: the listing's error, any other error of
// the KEYREGISTRY fsync, or an EIO on another file that its in-place retry
// could not get past. On either error the attempt's database is closed, so no
// later attempt or dump reopen runs badger.Open beside a live one (badger
// skips its directory lock on wasip1).
func (s *server) openOnce() (retry, final error) {
	db, err := badger.Open(badger.DefaultOptions(s.dir).WithSyncWrites(s.sync).WithLogger(nil).
		WithValueLogFileSize(16 << 20).WithMemTableSize(s.mem).WithValueThreshold(1 << 10).WithBlockCacheSize(8 << 20).WithIndexCacheSize(0))
	if err != nil {
		return fmt.Errorf("open %s: %w", s.dir, err), nil
	}
	defer func() {
		if retry != nil || final != nil {
			db.Close()
		} else {
			s.db = db
		}
	}()
	fsync := s.fsync
	if fsync == nil {
		fsync = syncFile
	}
	es, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		if e.Name() == keyRegistryFile {
			err := fsync(s.dir, e.Name())
			if isEIO(err) {
				return s.dropKeyRegistry(err), nil
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		// badger syncs its own writes and no put is acked before open
		// returns, so this in-place retry hides no loss of an acked put.
		if err := retryEIO("fsync "+e.Name(), func() error { return fsync(s.dir, e.Name()) }); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// keyRegistryFile is badger's encryption-key registry (y.KEYREGISTRY, not
// exported): the one file whose stand-in fsync must not be retried in place.
const keyRegistryFile = "KEYREGISTRY"

// dropKeyRegistry undoes the registry of an attempt whose KEYREGISTRY fsync
// failed with fsyncErr, and returns fsyncErr for the open retry. Under
// -fsyncerr linux a retried fsync reports success with the pages lost, and a
// registry left behind kills a later start with "Encryption key mismatch".
// The removal runs before openOnce closes the database, so a kill in that
// Close (its fsyncs take virtual time) finds the name already gone, and the
// data directory is fsynced after it, so the removal is durable before the
// retry's wait. Not closed: a power loss between badger's rename of the
// registry (with its directory sync) and the end of that fsync brings the
// name back with no bytes. At a restart the registry was already durable and
// the removal throws it away, harmless with no encryption key (badger writes
// a fresh one). The cleanup is best effort.
func (s *server) dropKeyRegistry(fsyncErr error) error {
	os.Remove(s.dir + "/" + keyRegistryFile)
	if f, err := os.Open(s.dir); err == nil {
		f.Sync()
		f.Close()
	}
	return fsyncErr
}

// syncFile is the stand-in's fsync of one file of the listing. A file listed by
// ReadDir and then removed by badger (a flushed .mem file) has nothing left to
// sync and is not a failure of the database: it is skipped.
func syncFile(dir, name string) error {
	f, err := os.OpenFile(dir+"/"+name, os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	err = f.Sync()
	f.Close()
	if err != nil {
		return fmt.Errorf("fsync %s: %w", name, err)
	}
	return nil
}

// namesRestartFailure: only an injected EIO or ENOSPC is named.
func namesRestartFailure(err error) bool { return isEIO(err) || isENOSPC(err) }

// restartFailedPrefix starts the id of the harness ack that names a start that
// failed on an injected disk error (checker.RestartFailedPrefix; the guest
// cannot import the checker).
const restartFailedPrefix = "restart-failed-"

// nameRestartFailure is called with the error that makes the server exit at
// start, after open() used up its tries. The harness ack "restart-failed-open"
// lets the kit tell a store that was never read back from a lost write; the
// check package believes it only where the trace has the EIO, the FATAL and the
// exit 1 on this node and incarnation at this instant. Any other error is not
// named, so it stays a plain FATAL and the client's "dump-failed" stays a
// violation.
func nameRestartFailure(err error) {
	if namesRestartFailure(err) {
		mangosim.Event("ack", "scope", "harness", "id", restartFailedPrefix+"open")
	}
}

func runServer(syncOn bool, mem int64) error {
	s := &server{sync: syncOn, mem: mem, dir: dataDir}
	if err := s.open(); err != nil {
		nameRestartFailure(err)
		return err
	}
	l, err := simnet.Net{}.Listen(httpPort)
	if err != nil {
		return err
	}
	fmt.Println("SERVER up sync", syncOn, "memtable", mem)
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
	if q.Method != http.MethodPost {
		http.Error(w, "put must be a POST", http.StatusMethodNotAllowed)
		return
	}
	key, val := q.URL.Query().Get("key"), q.URL.Query().Get("val")
	if key == "" || val == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	err := s.db.Update(func(tx *badger.Txn) error {
		if err := tx.Set([]byte("k/"+key), []byte(val)); err != nil {
			return err
		}
		return tx.Set([]byte("w/"+val), []byte(val))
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
	err := s.db.View(func(tx *badger.Txn) error {
		it, err := tx.Get([]byte("k/" + key))
		if err != nil {
			return err
		}
		val, err = it.ValueCopy(nil)
		return err
	})
	switch {
	case err == nil:
		io.WriteString(w, string(val))
	case errors.Is(err, badger.ErrKeyNotFound):
		http.NotFound(w, q)
	default:
		fail(w, err)
	}
}

// dumpH closes and reopens the database, reads the journal and emits an effect
// event for every entry in it (once per run; a repeated request replays the
// first answer). A failed reopen is retried by the next request, and its
// error goes to the trace as one "DUMPERR <err>" line (the checkers ignore it).
// The retry after a failed open reaches the open again: badger's Close of the
// already closed database returns nil (closeOnce).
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
	if err := s.db.Close(); err != nil {
		return 0, fmt.Errorf("close: %w", err)
	}
	if err := s.open(); err != nil {
		return 0, err
	}
	var ids []string
	err := s.db.View(func(tx *badger.Txn) error {
		o := badger.DefaultIteratorOptions
		o.PrefetchValues = false
		o.Prefix = []byte("w/")
		it := tx.NewIterator(o)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			ids = append(ids, strings.TrimPrefix(string(it.Item().Key()), "w/"))
		}
		return nil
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
	deadline := min(max(dumpAt, time.Since(t0))+dumpWindow, dumpLimit)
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
	// A put is a POST: net/http replays an idempotent GET on a reused connection that was reset (a kill or
	// power loss), so a GET put could be applied twice under one op id, a false linearizability violation.
	// The server refuses a put that is not a POST. dump and get are reads (dump replays its first answer).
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
// stop time. A put is sent once. An error or a timeout leaves its outcome
// unknown (badger applies a put to the memtable before it syncs the WAL, so a
// put that failed on a sync error is visible to readers): it ends as kv.info
// and is never resent under the same op id. The next put is a new op.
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
		if !r.put(hc, id, k) {
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// put sends one put and reports whether it was acknowledged. Anything else is
// an unknown outcome (kv.info); the caller moves on to a new op id.
func (r *recorder) put(hc *http.Client, id, key string) bool {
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
		return true
	}
	mangosim.Event("kv.info", "id", id)
	return false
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
