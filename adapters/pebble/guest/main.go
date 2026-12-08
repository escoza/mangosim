// Command pebble is the mangosim guest for github.com/cockroachdb/pebble/v2
// v2.1.7: one server (node 0) that is the database at /data behind a tiny HTTP
// API on simnet port 8080, and one never-faulted client (node 1) that drives it
// and reports what it saw as kit events. The flags are the ones the raftguest
// scenario passes every node (-id -n -read -role -getput -bug -client-stop
// -dump), so the unmodified `mangosim sweep` runs it with -servers 1.
//
// Every write is one pebble batch of one or two sub-ops (a set or a delete of a
// user key), committed with pebble.Sync (-bug nosync: pebble.NoSync). Each
// sub-op also writes a journal entry "w/<op id>" in the same batch. The journal
// is what lets the checker see durability: an overwritten or deleted key hides a
// lost write, a journal entry never is overwritten. At the dump the server
// closes and reopens the database and emits one `effect` event per journal
// entry that survived, so the kit's ack-has-effect rule reads "acked, then
// missing after recovery". A two-op batch whose journal entries survived only
// in part is torn: the dump names it (harness ack "batch-torn-<id>", never
// matched).
//
// Pressure: a 256 KiB memtable with ~1 KiB journal values flushes (and so
// rotates the WAL) every ~200 writes, L0CompactionThreshold 2 compacts, and the
// client asks for a Flush and a manual Compact now and then. The WAL is
// recycled (pebble's default).
//
// Fail-stop: pebble ends the process on a failed commit (Logger.Fatalf, "the
// commit pipeline will be horked") and panics on a failed WAL rotation; that is
// its design. When the cause is an injected disk error (EIO or ENOSPC) the
// guest prints "FAILSTOP io=<eio|enospc>" and, on the restart (open) path
// only, emits the harness ack "restart-failed-<cause>" before it exits, as the
// bbolt guest does for a startup EIO (PR #376); a later successful dump
// closes it. A fatal commit or a WAL-rotation panic of a running store is not a
// failed restart and sends no ack. Any other fatal or panic is not named and
// stays a violation.
//
// The guest's vfs.FS wraps vfs.Default only to print a failed op on a WAL
// file ("PEBBLE walerr"), so the checker can tie a rotateWAL panic to its
// fault; it adds no syscall and passes every call through.
//
// Seam: the file system (vfs.Default on the mangosim disk through the compat
// entries) and the clock. Nothing in pebble is patched by this adapter.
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

	"github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"

	"go.escoza.com/mangosim/mangosim"
	"go.escoza.com/mangosim/simnet"

	"pebbleadapter"
)

const (
	httpPort  = 8080
	dataDir   = "/data"
	scope     = "pebble"
	opTimeout = 1500 * time.Millisecond
	clients   = 3
	// padLen is the size of a journal value: with the 256 KiB memtable it
	// makes a flush (and a WAL rotation) every ~200 writes.
	padLen = 1000
	// dumpWindow bounds the dump phase: the client decides "dumped" or "failed"
	// at most dumpWindow after -dump, so the outcome is in the trace before the
	// run's stop. It is sized to cover one supervisor restart of the store
	// during the dump's reopen (pebbleadapter.DumpWindow: the restart delay,
	// the retry backoff, one retransmit and the reopen; -dump is
	// pebbleadapter.DumpAt, so the window ends before the default stop).
	dumpWindow = pebbleadapter.DumpWindow
	// restartFailedPrefix starts the id of the harness ack that names a
	// fail-stop on an injected disk error (checker.RestartFailedPrefix in PR
	// #376; the guest cannot import the checker).
	restartFailedPrefix = "restart-failed-"
	journal             = "w/"
)

var (
	keys   = []string{"k0", "k1", "k2"}
	causes = []string{"eio", "enospc"}
)

func main() {
	id := flag.Int("id", 0, "node id (server 0, client 1)")
	n := flag.Int("n", 1, "number of servers (must be 1)")
	role := flag.String("role", "server", "server | client")
	flag.String("read", "mix", "unused, passed by the scenario")
	flag.Bool("getput", false, "unused, passed by the scenario")
	bug := flag.String("bug", "", "planted bug: nosync (pebble.NoSync: ack before the WAL fsync)")
	start := flag.Duration("client-start", 2*time.Second, "when the clients start")
	stop := flag.Duration("client-stop", 16*time.Second, "when the clients stop issuing")
	dump := flag.Duration("dump", pebbleadapter.DumpAt, "when the client asks the server to reopen and dump")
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
		err = runServer(*bug == "nosync")
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

// ---- fail-stop naming ----

// ioCause is "eio" or "enospc" if one of vs is (or wraps) that injected disk
// error, else "".
func ioCause(vs ...any) string {
	for _, v := range vs {
		err, ok := v.(error)
		if !ok {
			continue
		}
		switch {
		case errors.Is(err, syscall.EIO):
			return "eio"
		case errors.Is(err, syscall.ENOSPC):
			return "enospc"
		}
	}
	return ""
}

// failStop prints the cause of a process exit and, for an injected disk error
// on the restart (open) path, names it to the kit before the caller exits. The
// ack is the #376 "restart-failed" marker: a start that failed on an injected
// disk error, so the store was never read back. A fatal commit or a WAL
// rotation panic is a running store's fail-stop, not a failed restart (seed
// 2478's EIO was on a WAL write of a live DB), so those paths print the
// FAILSTOP line only; the checker backs them through the exit, not the ack.
func failStop(where, cause, msg string) {
	if cause == "" {
		fmt.Println("PEBBLE", where, "(not an injected disk error):", msg)
		return
	}
	fmt.Println("FAILSTOP io="+cause, where+":", msg)
	if where == "open" {
		mangosim.Event("ack", "scope", "harness", "id", restartFailedPrefix+cause)
	}
}

// logger is pebble's Logger: Fatalf is pebble's deliberate exit (a failed
// commit or MANIFEST write); it is named when the cause is injected.
type logger struct{}

func (logger) Infof(string, ...any) {}
func (logger) Errorf(format string, args ...any) {
	fmt.Println("PEBBLE ERROR", fmt.Sprintf(format, args...))
}
func (logger) Fatalf(format string, args ...any) {
	failStop("fatal", ioCause(args...), fmt.Sprintf(format, args...))
	os.Exit(1)
}

// recoverPanic ends the process on a pebble panic in a handler (a failed WAL
// rotation panics in the committing goroutine). Without it net/http would
// recover it and serve on with a broken DB.
func recoverPanic() {
	if p := recover(); p != nil {
		failStop("panic", ioCause(p), fmt.Sprint(p))
		os.Exit(2)
	}
}

// ---- server ----

type server struct {
	mu      sync.RWMutex         // handlers hold RLock, the dump holds Lock while it reopens
	db      *pebble.DB           // the open database; nil after a failed dump close
	wo      *pebble.WriteOptions // pebble.Sync; pebble.NoSync only for -bug nosync
	dumped  bool                 // the dump at dumpAt has run
	dumpN   int                  // journal entries found by the dump
	dumpErr error                // error from the last dump attempt, nil if none
}

func options() *pebble.Options {
	return &pebble.Options{
		FS:                    walFS{vfs.Default}, // not WithFSDefaults: no disk-health wrapper (its stall detector is not modelled)
		MemTableSize:          256 << 10,
		L0CompactionThreshold: 2,
		// No SyncTo: on ext4 it is sync_file_range, not a durability point
		// and not an fsync a fault can land on; the overlay makes it a full
		// fsync (README-pebble-fidelity.md, SyncTo row). A 1 GiB interval is
		// never reached, so only the sstable's finishing Sync remains.
		BytesPerSync: 1 << 30,
		Logger:       logger{},
		EventListener: &pebble.EventListener{
			FlushEnd: func(i pebble.FlushInfo) {
				if i.Err == nil {
					fmt.Println("PEBBLE flush ok")
				}
			},
			CompactionEnd: func(i pebble.CompactionInfo) {
				if i.Err == nil {
					fmt.Println("PEBBLE compaction ok")
				}
			},
			WALCreated: func(i pebble.WALCreateInfo) {
				// i.Err is the create's own failure (the reuse rename, the
				// open, the stat or the directory sync), which rotateWAL
				// panics on (db.go:2835).
				walErr("create", i.Path, i.Err)
				fmt.Println("PEBBLE wal created recycled", i.RecycledFileNum != 0)
			},
			BackgroundError: func(err error) { fmt.Println("PEBBLE background error:", err) },
		},
	}
}

// walErr prints a failed operation on a WAL file, "PEBBLE walerr <op> <path>:
// <error>": the site the checker ties a rotateWAL panic to (the panic value is
// often printed as a bare pointer, so the errno text is lost there).
func walErr(op, path string, err error) {
	if err != nil {
		fmt.Println("PEBBLE walerr", op, path+":", err)
	}
}

// walFS passes everything to vfs.Default and wraps the WAL files (*.log) it
// creates, so a failed write, sync or close on one is printed (walErr). It adds
// no syscall; a create failure is printed by the WALCreated listener.
type walFS struct{ vfs.FS }

func (fs walFS) Create(name string, c vfs.DiskWriteCategory) (vfs.File, error) {
	f, err := fs.FS.Create(name, c)
	return walWrap(name, f, err)
}

func (fs walFS) ReuseForWrite(old, name string, c vfs.DiskWriteCategory) (vfs.File, error) {
	f, err := fs.FS.ReuseForWrite(old, name, c)
	return walWrap(name, f, err)
}

func walWrap(name string, f vfs.File, err error) (vfs.File, error) {
	if err != nil || !strings.HasSuffix(name, ".log") {
		return f, err
	}
	return walFile{f, name}, nil
}

// walFile is a WAL file whose write-side failures are printed.
type walFile struct {
	vfs.File
	name string // the WAL file's path, as pebble named it
}

func (f walFile) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	walErr("write", f.name, err)
	return n, err
}

func (f walFile) WriteAt(p []byte, off int64) (int, error) {
	n, err := f.File.WriteAt(p, off)
	walErr("write", f.name, err)
	return n, err
}

func (f walFile) Preallocate(off, n int64) error {
	err := f.File.Preallocate(off, n)
	walErr("preallocate", f.name, err)
	return err
}

func (f walFile) Sync() error {
	err := f.File.Sync()
	walErr("sync", f.name, err)
	return err
}

func (f walFile) SyncData() error {
	err := f.File.SyncData()
	walErr("sync", f.name, err)
	return err
}

func (f walFile) SyncTo(n int64) (bool, error) {
	full, err := f.File.SyncTo(n)
	walErr("sync", f.name, err)
	return full, err
}

func (f walFile) Close() error {
	err := f.File.Close()
	walErr("close", f.name, err)
	return err
}

// open opens the database. The begin and done lines let the checker tell a
// panic inside pebble.Open from one after it.
func (s *server) open() error {
	fmt.Println("SERVER open begin")
	db, err := pebble.Open(dataDir, options())
	if err != nil {
		return fmt.Errorf("open %s: %w", dataDir, err)
	}
	fmt.Println("SERVER open done")
	s.db = db
	return nil
}

func runServer(noSync bool) error {
	s := &server{wo: pebble.Sync}
	if noSync {
		s.wo = pebble.NoSync
	}
	// The errno texts the checker matches in a runtime panic line.
	fmt.Printf("SERVER errtext eio=%q enospc=%q\n", syscall.EIO.Error(), syscall.ENOSPC.Error())
	if err := s.open(); err != nil {
		failStop("open", ioCause(err), err.Error())
		return err
	}
	l, err := simnet.Net{}.Listen(httpPort)
	if err != nil {
		return err
	}
	fmt.Println("SERVER up nosync", noSync)
	return http.Serve(l, s.mux())
}

func (s *server) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/write", s.write)
	mux.HandleFunc("/get", s.get)
	mux.HandleFunc("/flush", s.flush)
	mux.HandleFunc("/dump", s.dumpH)
	return mux
}

func fail(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// write commits one batch. Each "op" parameter is "set,<key>,<id>" or
// "del,<key>,<id>"; a set writes the value <id>. Every sub-op adds the journal
// entry w/<id> to the same batch.
func (s *server) write(w http.ResponseWriter, q *http.Request) {
	defer recoverPanic()
	ops := q.URL.Query()["op"]
	if len(ops) == 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		fail(w, errors.New("db closed"))
		return
	}
	b := s.db.NewBatch()
	defer b.Close()
	for _, op := range ops {
		f := strings.Split(op, ",")
		if len(f) != 3 || (f[0] != "set" && f[0] != "del") {
			http.Error(w, "bad op "+op, http.StatusBadRequest)
			return
		}
		var err error
		if f[0] == "set" {
			err = b.Set([]byte(f[1]), []byte(f[2]), nil)
		} else {
			err = b.Delete([]byte(f[1]), nil)
		}
		if err == nil {
			err = b.Set([]byte(journal+f[2]), []byte(f[2]+strings.Repeat(".", padLen)), nil)
		}
		if err != nil {
			fail(w, err)
			return
		}
	}
	if err := b.Commit(s.wo); err != nil {
		fail(w, err)
		return
	}
	io.WriteString(w, "ok")
}

func (s *server) get(w http.ResponseWriter, q *http.Request) {
	defer recoverPanic()
	key := q.URL.Query().Get("key")
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		fail(w, errors.New("db closed"))
		return
	}
	v, c, err := s.db.Get([]byte(key))
	switch {
	case errors.Is(err, pebble.ErrNotFound):
		http.NotFound(w, q)
	case err != nil:
		fail(w, err)
	default:
		val := string(v)
		c.Close()
		io.WriteString(w, val)
	}
}

// flush is Flush (a memtable flush and a WAL rotation) or, with ?compact=1, a
// manual compaction of the whole key space.
func (s *server) flush(w http.ResponseWriter, q *http.Request) {
	defer recoverPanic()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		fail(w, errors.New("db closed"))
		return
	}
	var err error
	if q.URL.Query().Get("compact") != "" {
		err = s.db.Compact(context.Background(), []byte("a"), []byte("z"), false)
	} else {
		err = s.db.Flush()
	}
	if err != nil {
		fmt.Println("SERVER flush error:", err)
		fail(w, err)
		return
	}
	io.WriteString(w, "ok")
}

// dumpH closes and reopens the database, reads the journal and emits an effect
// event for every entry in it (once per run; a repeated request after a success
// replays the first answer, after a failure tries again).
func (s *server) dumpH(w http.ResponseWriter, q *http.Request) {
	defer recoverPanic()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dumped {
		s.dumpN, s.dumpErr = s.reopenAndDump()
		s.dumped = s.dumpErr == nil
		if s.dumpErr != nil {
			fmt.Println("SERVER dump error:", s.dumpErr)
			if c := ioCause(s.dumpErr); c != "" {
				// The client may retry; a later success closes this ack.
				mangosim.Event("ack", "scope", "harness", "id", restartFailedPrefix+c)
			}
		}
	}
	if s.dumpErr != nil {
		fail(w, s.dumpErr)
		return
	}
	fmt.Fprintf(w, "journal=%d", s.dumpN)
}

func (s *server) reopenAndDump() (int, error) {
	if s.db != nil {
		err := s.db.Close()
		s.db = nil
		if err != nil {
			return 0, fmt.Errorf("close: %w", err)
		}
	}
	if err := s.open(); err != nil {
		return 0, err
	}
	it, err := s.db.NewIter(&pebble.IterOptions{LowerBound: []byte(journal), UpperBound: []byte("w0")})
	if err != nil {
		return 0, err
	}
	var ids []string
	for ok := it.First(); ok; ok = it.Next() {
		ids = append(ids, strings.TrimPrefix(string(it.Key()), journal))
	}
	// A read error (an injected EIO) ends the scan early: nothing is emitted,
	// so a partial scan never reads as a lost write.
	if err := errors.Join(it.Error(), it.Close()); err != nil {
		return 0, fmt.Errorf("read journal: %w", err)
	}
	sort.Strings(ids)
	have := map[string]bool{}
	for _, id := range ids {
		have[id] = true
	}
	for _, id := range ids {
		mangosim.Event("effect", "scope", scope, "id", id)
		// A batch's sub-ops are <base>.0 and <base>.1: both or neither.
		if base, ok := strings.CutSuffix(id, ".0"); ok && !have[base+".1"] {
			batchTorn(base)
		}
		if base, ok := strings.CutSuffix(id, ".1"); ok && !have[base+".0"] {
			batchTorn(base)
		}
	}
	// The store was read back: any earlier fail-stop is decided.
	for _, c := range causes {
		mangosim.Event("effect", "scope", "harness", "id", restartFailedPrefix+c)
	}
	return len(ids), nil
}

func batchTorn(base string) {
	fmt.Println("BATCH TORN", base)
	mangosim.Event("ack", "scope", "harness", "id", "batch-torn-"+base)
}

// ---- client ----

type recorder struct {
	mu      sync.Mutex // guards the counters
	writes  int        // write op ids invoked (a batch counts its sub-ops)
	acks    []string   // write op ids acknowledged, in order; their kit ack events are held until the dump
	gets    int        // gets issued
	flushes int        // flush and compact requests answered ok
}

func runClient(start, stop, dumpAt time.Duration) error {
	t0 := time.Now()
	hc := &http.Client{
		Transport: &http.Transport{DialContext: simnet.Net{}.Dial, MaxIdleConnsPerHost: 2},
		Timeout:   opTimeout,
	}
	rec := &recorder{}
	// Open from the client's start until the dump has an outcome (bbolt's
	// harness, stop_test.go): a run that stops before it is never ok.
	mangosim.Event("ack", "scope", "harness", "id", "dump-undecided")
	time.Sleep(max(0, start-time.Since(t0)))
	var wg sync.WaitGroup
	for c := 0; c < clients; c++ {
		wg.Add(1)
		go func() { defer wg.Done(); rec.loop(hc, c, t0, stop) }()
	}
	wg.Wait()
	time.Sleep(max(0, dumpAt-time.Since(t0)))

	// Dump phase, as in the bbolt guest: each acked write is in the trace at
	// its ack (kv.ok); its kit "ack" event is held until the dump's outcome, so
	// a server that is down at the dump is one named outcome ("dump-failed"),
	// not one ack-without-effect per acked write.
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
		time.Sleep(max(0, min(pebbleadapter.RetryBackoff, deadline-time.Since(t0))))
	}
	rec.mu.Lock()
	writes, acked, flushes := rec.writes, len(rec.acks), rec.flushes
	held := append([]string(nil), rec.acks...)
	rec.mu.Unlock()
	if dumpOK {
		for _, id := range held {
			mangosim.Event("ack", "scope", scope, "id", id)
		}
	} else {
		fmt.Println("CLIENT dump FAILED puts", writes, "acked", acked)
		mangosim.Event("ack", "scope", "harness", "id", "dump-failed")
	}
	mangosim.Event("effect", "scope", "harness", "id", "dump-undecided")
	if acked == 0 {
		mangosim.Event("ack", "scope", "harness", "id", "no-acked-put")
	}
	// Final reads of every key, after the reopen: ordinary gets, so
	// KVLinearizable sees what recovery left.
	for i, k := range keys {
		rec.get(hc, fmt.Sprintf("f-%d", i), k)
	}
	rec.mu.Lock()
	gets := rec.gets
	rec.mu.Unlock()
	fmt.Println("CLIENT DONE puts", writes, "acked", acked, "gets", gets, "flushes", flushes)
	return nil
}

// callWithin is one request with a per-request timeout of at most d. Every
// mutating request (write, flush, dump) is a POST: net/http replays an
// idempotent GET after a connection reset, and a replayed write is applied
// twice (a false linearizability violation under a kill).
func callWithin(hc *http.Client, path string, q [][2]string, d time.Duration) (string, int, error) {
	u := "http://n0:" + fmt.Sprint(httpPort) + path
	if len(q) > 0 {
		var kv []string
		for _, p := range q {
			kv = append(kv, p[0]+"="+p[1])
		}
		u += "?" + strings.Join(kv, "&")
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	method := "POST"
	if path == "/get" {
		method = "GET"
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

// loop is one closed-loop client until the stop time: gets, single sets,
// deletes and two-key batches on three keys; client 0 also asks for a Flush
// every 40 ops and a Compact every 150. A write is tried once: an error or a
// timeout leaves it indeterminate (kv.info) and the loop moves on to a new op
// id.
func (r *recorder) loop(hc *http.Client, c int, t0 time.Time, stop time.Duration) {
	for seq := 0; time.Since(t0) < stop; seq++ {
		if c == 0 && seq > 0 && seq%40 == 0 {
			r.flush(hc, seq%150 == 0)
		}
		id := fmt.Sprintf("c%d-%d", c, seq)
		k := keys[rand.IntN(len(keys))]
		switch x := rand.IntN(20); {
		case x < 5:
			r.get(hc, "g"+id, k)
		case x < 7:
			r.write(hc, [][3]string{{"del", k, id}})
		case x < 11:
			k2 := keys[(rand.IntN(len(keys)-1)+1+indexOf(k))%len(keys)]
			r.write(hc, [][3]string{{"set", k, id + ".0"}, {"set", k2, id + ".1"}})
		default:
			r.write(hc, [][3]string{{"set", k, id}})
		}
	}
}

func indexOf(k string) int {
	for i, x := range keys {
		if x == k {
			return i
		}
	}
	return 0
}

func (r *recorder) flush(hc *http.Client, compact bool) {
	var q [][2]string
	if compact {
		q = [][2]string{{"compact", "1"}}
	}
	if _, code, err := callWithin(hc, "/flush", q, opTimeout); err == nil && code == 200 {
		r.mu.Lock()
		r.flushes++
		r.mu.Unlock()
	}
}

// write is one batch of sub-ops {kind, key, id}. Each sub-op is its own kit kv
// op (a delete is a put with no value: the kit reads a missing key as the
// empty value); they are invoked and completed together.
func (r *recorder) write(hc *http.Client, ops [][3]string) {
	var q [][2]string
	for _, o := range ops {
		r.mu.Lock()
		r.writes++
		r.mu.Unlock()
		if o[0] == "set" {
			mangosim.Event("kv.inv", "id", o[2], "op", "put", "key", o[1], "val", o[2])
		} else {
			mangosim.Event("kv.inv", "id", o[2], "op", "put", "key", o[1], "del", "1")
		}
		q = append(q, [2]string{"op", strings.Join(o[:], ",")})
	}
	_, code, err := callWithin(hc, "/write", q, opTimeout)
	if err == nil && code == 200 {
		for _, o := range ops {
			mangosim.Event("kv.ok", "id", o[2])
			r.mu.Lock()
			r.acks = append(r.acks, o[2])
			r.mu.Unlock()
		}
		return
	}
	// One attempt per op id, never a retry: the server may still apply a
	// timed-out or reset request later, and pebble applies a batch to the
	// memtable before a failed WAL sync is reported. The outcome is unknown
	// (kv.info); the next op has a new id.
	for _, o := range ops {
		mangosim.Event("kv.info", "id", o[2])
	}
	time.Sleep(100 * time.Millisecond)
}

func (r *recorder) get(hc *http.Client, id, key string) {
	r.mu.Lock()
	r.gets++
	r.mu.Unlock()
	mangosim.Event("kv.inv", "id", id, "op", "get", "key", key)
	body, code, err := callWithin(hc, "/get", [][2]string{{"key", key}}, opTimeout)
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
