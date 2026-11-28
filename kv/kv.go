// Package kv is a tiny 3-node replicated key/value store over net/http.
//
// Node 0 is the leader. Every node runs a client workload that PUTs random
// keys to the leader. The leader assigns a version and replicates each write
// to the followers asynchronously, one goroutine (and HTTP request) per write
// per follower, retrying on error. Followers that (re)start fetch a snapshot
// from the leader.
//
// PLANTED BUG (Fixed=false): followers apply /replicate and /snapshot
// unconditionally, in arrival order, ignoring the version. Two writes to the
// same key that race on different HTTP connections can arrive reordered, and
// the follower keeps the stale value forever. Whether that happens depends on
// message delays and goroutine interleavings. With Fixed=true followers keep
// the highest version, and replicas converge.
//
// The code is ordinary Go: goroutines, sync.Mutex, time.Sleep, timers,
// net/http client+server, math/rand/v2. The only non-standard piece is the
// Net interface (Listen/Dial) that the caller supplies.
package kv

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Net is the only seam between the app and its environment.
type Net interface {
	Listen(port int) (net.Listener, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

type Config struct {
	ID     int                              // node index; 0 = the primary that takes puts and serves the snapshot
	N      int                              // number of nodes; 0 = 3
	Fixed  bool                             // true = followers keep the higher version (bug fixed); false = last arrival wins (planted bug)
	Puts   int                              // client puts per node
	Keys   int                              // key space size
	Gap    time.Duration                    // max think time between puts
	DumpAt time.Duration                    // when to print FINAL state (since start)
	Mode   string                           // "kv" (default), "bench", "cpu"
	Bench  int                              // requests for bench mode
	Logf   func(format string, args ...any) // log sink; nil = discard
	// Rand, if non-nil, replaces the global math/rand/v2 source (used by the
	// in-process synctest harness, where 3 nodes share one process).
	Rand *rand.Rand
	// ExitAfterDump makes Run shut down and return after printing FINAL.
	ExitAfterDump bool
}

type entry struct {
	V   string `json:"v"`   // stored value
	Ver int64  `json:"ver"` // version assigned by the primary; increases per put
}

type node struct {
	cfg    Config           // configuration, with defaults filled in
	nw     Net              // network seam used to listen and dial
	mu     sync.Mutex       // guards store and ver
	store  map[string]entry // key-value state
	ver    int64            // last version assigned (primary only); 0 = no put yet
	client *http.Client     // HTTP client for peer and client requests
	srv    *http.Server     // HTTP server; nil until listening
	rmu    sync.Mutex       // guards cfg.Rand
}

const Port = 8080

func addr(id int) string { return fmt.Sprintf("n%d:%d", id, Port) }

func (n *node) intn(k int) int {
	if n.cfg.Rand != nil {
		n.rmu.Lock()
		defer n.rmu.Unlock()
		return n.cfg.Rand.IntN(k)
	}
	return rand.IntN(k)
}

func Run(ctx context.Context, cfg Config, nw Net) error {
	if cfg.N == 0 {
		cfg.N = 3
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	n := &node{cfg: cfg, nw: nw, store: map[string]entry{}}
	n.client = &http.Client{
		Transport: &http.Transport{
			DialContext:         nw.Dial,
			MaxIdleConnsPerHost: 2,
			DisableCompression:  true,
		},
		Timeout: 2 * time.Second,
	}
	if cfg.Mode == "gc" { // allocate 128 MiB of garbage, report how many GCs ran
		if cfg.ID != 0 {
			return nil
		}
		var keep [][]byte
		for i := 0; i < 2048; i++ {
			keep = append(keep[:0], make([]byte, 64<<10))
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		cfg.Logf("GC runs=%d keep=%d", ms.NumGC, len(keep))
		time.Sleep(time.Hour) // stay alive, so the host can read this guest's memory size at the end
		return nil
	}
	if cfg.Mode == "cpu" {
		if cfg.ID != 0 {
			return nil
		}
		return n.cpu()
	}
	ln, err := nw.Listen(Port)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/put", n.handlePut)
	mux.HandleFunc("/get", n.handleGet)
	mux.HandleFunc("/replicate", n.handleReplicate)
	mux.HandleFunc("/snapshot", n.handleSnapshot)
	n.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go n.srv.Serve(ln)
	cfg.Logf("up fixed=%v", cfg.Fixed)

	start := time.Now()
	if cfg.Mode == "bench" {
		if cfg.ID == 1 {
			n.bench()
		}
	} else {
		if cfg.ID != 0 {
			n.fetchSnapshot(ctx)
		}
		go n.workload(ctx)
	}

	if cfg.Mode == "bench" && cfg.ID != 1 {
		<-ctx.Done()
	} else if cfg.Mode != "bench" {
		select {
		case <-time.After(cfg.DumpAt - time.Since(start)):
		case <-ctx.Done():
		}
		cfg.Logf("FINAL %s", n.dump())
	}
	if cfg.ExitAfterDump {
		sctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		n.srv.Shutdown(sctx)
		n.client.CloseIdleConnections()
		return nil
	}
	<-ctx.Done()
	return nil
}

func (n *node) dump() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	keys := make([]string, 0, len(n.store))
	for k := range n.store {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s@%d ", k, n.store[k].V, n.store[k].Ver)
	}
	return strings.TrimSpace(b.String())
}

// ---- leader ----

func (n *node) handlePut(w http.ResponseWriter, r *http.Request) {
	k, v := r.URL.Query().Get("k"), r.URL.Query().Get("v")
	n.mu.Lock()
	n.ver++
	e := entry{V: v, Ver: n.ver}
	n.store[k] = e
	n.mu.Unlock()
	for p := 1; p < n.cfg.N; p++ {
		go n.replicate(p, k, e)
	}
	fmt.Fprintf(w, "%d", e.Ver)
}

func (n *node) replicate(peer int, k string, e entry) {
	u := fmt.Sprintf("http://%s/replicate?k=%s&v=%s&ver=%d", addr(peer), url.QueryEscape(k), url.QueryEscape(e.V), e.Ver)
	for attempt := 1; attempt <= 60; attempt++ {
		resp, err := n.client.Post(u, "text/plain", nil)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		n.cfg.Logf("replicate %s@%d to n%d attempt %d: %v", k, e.Ver, peer, attempt, short(err))
		time.Sleep(time.Duration(attempt) * 50 * time.Millisecond)
	}
}

func (n *node) handleGet(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	e := n.store[r.URL.Query().Get("k")]
	n.mu.Unlock()
	fmt.Fprintf(w, "%s@%d", e.V, e.Ver)
}

func (n *node) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	b, _ := json.Marshal(n.store)
	n.mu.Unlock()
	w.Write(b)
}

// ---- follower ----

func (n *node) apply(k string, e entry) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cfg.Fixed {
		if cur, ok := n.store[k]; ok && cur.Ver >= e.Ver {
			return
		}
	}
	n.store[k] = e // BUG when !Fixed: last arrival wins, not last version
}

func (n *node) handleReplicate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ver, _ := strconv.ParseInt(q.Get("ver"), 10, 64)
	n.apply(q.Get("k"), entry{V: q.Get("v"), Ver: ver})
	w.WriteHeader(200)
}

func (n *node) fetchSnapshot(ctx context.Context) {
	for attempt := 1; ; attempt++ {
		resp, err := n.client.Get("http://" + addr(0) + "/snapshot")
		if err == nil {
			var m map[string]entry
			err = json.NewDecoder(resp.Body).Decode(&m)
			resp.Body.Close()
			if err == nil {
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					n.apply(k, m[k])
				}
				n.cfg.Logf("snapshot loaded %d keys", len(m))
				return
			}
		}
		n.cfg.Logf("snapshot attempt %d: %v", attempt, short(err))
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return
		}
	}
}

// ---- client workload ----

func (n *node) workload(ctx context.Context) {
	for i := 0; i < n.cfg.Puts; i++ {
		select {
		case <-time.After(time.Duration(n.intn(int(n.cfg.Gap/time.Millisecond)+1)) * time.Millisecond):
		case <-ctx.Done():
			return
		}
		k := fmt.Sprintf("k%d", n.intn(n.cfg.Keys))
		v := fmt.Sprintf("n%d.%d", n.cfg.ID, i)
		resp, err := n.client.Post("http://"+addr(0)+"/put?k="+k+"&v="+v, "text/plain", nil)
		if err != nil {
			n.cfg.Logf("put %s=%s failed: %v", k, v, short(err))
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		n.cfg.Logf("put %s=%s -> ver %s", k, v, b)
	}
}

// ---- benchmarks ----

func (n *node) bench() {
	time.Sleep(200 * time.Millisecond) // let n0 start listening
	t0 := time.Now()
	for i := 0; i < n.cfg.Bench; i++ {
		resp, err := n.client.Get("http://" + addr(0) + "/get?k=k0")
		if err != nil {
			n.cfg.Logf("bench err %v", err)
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	n.cfg.Logf("BENCH %d requests in %v (guest clock)", n.cfg.Bench, time.Since(t0))
}

func (n *node) cpu() error {
	buf := make([]byte, 1<<20)
	for i := range buf {
		buf[i] = byte(i)
	}
	t0 := time.Now()
	var sum [32]byte
	for i := 0; i < 200; i++ {
		sum = sha256.Sum256(append(buf[:len(buf)-32], sum[:]...))
	}
	t1 := time.Now()
	m := map[int]int{}
	for i := 0; i < 2_000_000; i++ {
		m[i%50000] += i
	}
	t2 := time.Now()
	var js []byte
	for i := 0; i < 50000; i++ {
		js, _ = json.Marshal(map[string]any{"i": i, "k": fmt.Sprint(i), "v": []int{i, i + 1, i + 2}})
	}
	t3 := time.Now()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	n.cfg.Logf("CPU sha=%x map=%d json=%d sha256=%v map=%v json=%v gc=%d (guest clock)", sum[:4], len(m), len(js), t1.Sub(t0), t2.Sub(t1), t3.Sub(t2), ms.NumGC)
	return nil
}

func short(err error) string {
	if err == nil {
		return "<nil>"
	}
	s := err.Error()
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
