// Package workload is the raft guests' client node: sequential client processes
// issuing puts and reads against the HTTP API (/put, /get, /dump) and printing
// the history as "H ..." lines for the checker. Shared by the hashicorp/raft
// and etcd/raft guests.
package workload

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const httpPort = 8080

type Net interface {
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// Options configures the workload (field meanings follow the guests' flags).
type Options struct {
	N           int           // number of raft servers
	Clients     int           // concurrent clients
	Keys        int           // key space size
	ReadMode    string        // read path: "log", "barrier" or "mix"
	ClientStart time.Duration // when clients start (since process start)
	ClientStop  time.Duration // when clients stop issuing (since process start)
	DumpAt      time.Duration // when servers are asked to dump their logs (since process start)
	OpTimeout   time.Duration // per-request timeout
	Out         io.Writer     // where the client writes its operation lines
	// GetPut sends /put as a GET (the pre-X1 behaviour). net/http
	// transparently retries a GET after a reset on a reused connection, so a
	// put that committed can be retried at a new leader, come back
	// "notleader", and be recorded as failed: a false linearizability
	// violation under connection resets (-drop, -partdrop, kills). The
	// default is POST, which net/http never retries.
	GetPut bool
}

// Run drives the workload. Each client goroutine is a sequential
// process; after an indeterminate op ("info") it continues as a fresh
// process id, as in Jepsen. All history lines go to stdout in one Write so
// they are atomic in the host trace.
func Run(o Options, nw Net) error {
	start := time.Now()
	hc := &http.Client{
		Transport: &http.Transport{DialContext: nw.Dial, MaxIdleConnsPerHost: 2},
		Timeout:   o.OpTimeout,
	}
	var (
		mu     sync.Mutex
		opID   int
		hint   atomic.Int64
		nextPr atomic.Int64
	)
	hint.Store(-1)
	nextPr.Store(int64(o.Clients))
	emit := func(f string, a ...any) {
		mu.Lock()
		fmt.Fprintf(o.Out, f+"\n", a...)
		mu.Unlock()
	}
	newOp := func() int {
		mu.Lock()
		defer mu.Unlock()
		opID++
		return opID
	}
	target := func() int {
		if h := hint.Load(); h >= 0 {
			return int(h)
		}
		return rand.IntN(o.N)
	}
	// call returns status, body, err
	call := func(node int, path string, q url.Values) (int, string, error) {
		u := fmt.Sprintf("http://n%d:%d%s?%s", node, httpPort, path, q.Encode())
		var resp *http.Response
		var err error
		if path == "/put" && !o.GetPut {
			resp, err = hc.Post(u, "text/plain", nil)
		} else {
			resp, err = hc.Get(u)
		}
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), err
	}
	redirect := func(body string) {
		// "notleader nX" or "notleader "
		f := strings.Fields(body)
		if len(f) == 2 && strings.HasPrefix(f[1], "n") {
			if id, err := strconv.Atoi(f[1][1:]); err == nil {
				hint.Store(int64(id))
				return
			}
		}
		hint.Store(-1)
	}
	time.Sleep(o.ClientStart)
	var wg sync.WaitGroup
	for c := 0; c < o.Clients; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			proc := c
			seq := 0
			for time.Since(start) < o.ClientStop {
				time.Sleep(time.Duration(rand.IntN(30)) * time.Millisecond)
				k := fmt.Sprintf("k%d", rand.IntN(o.Keys))
				node := target()
				id := newOp()
				if rand.IntN(2) == 0 {
					seq++
					v := fmt.Sprintf("%d.%d", c, seq)
					emit("H inv %d %d put %s %s n%d", id, proc, k, v, node)
					st, body, err := call(node, "/put", url.Values{"k": {k}, "v": {v}})
					switch {
					case err == nil && st == 200:
						emit("H ok %d %s", id, strings.TrimPrefix(body, "ok "))
					case err == nil && st == http.StatusMisdirectedRequest:
						emit("H fail %d %s", id, body)
						redirect(body)
					default:
						emit("H info %d %d %v %s", id, st, err, body)
						proc = int(nextPr.Add(1)) - 1
						hint.Store(-1)
					}
					continue
				}
				mode := o.ReadMode
				if mode == "mix" {
					mode = []string{"log", "barrier"}[rand.IntN(2)]
				}
				emit("H inv %d %d get %s %s n%d", id, proc, k, mode, node)
				st, body, err := call(node, "/get", url.Values{"k": {k}, "mode": {mode}})
				switch {
				case err == nil && st == 200:
					emit("H ok %d %s", id, strings.TrimPrefix(body, "ok "))
				case err == nil && st == http.StatusMisdirectedRequest:
					emit("H fail %d %s", id, body)
					redirect(body)
				default:
					// A failed read has no effect; the checker drops it.
					emit("H fail %d read %d %v", id, st, err)
					hint.Store(-1)
				}
			}
		}(c)
	}
	wg.Wait()
	emit("CLIENT DONE ops=%d", opID)
	if d := o.DumpAt - time.Since(start); d > 0 {
		time.Sleep(d)
	}
	for i := 0; i < o.N; i++ {
		st, _, err := call(i, "/dump", nil)
		emit("DUMPREQ n%d %d %v", i, st, err)
	}
	emit("CLIENT EXIT")
	select {}
}
