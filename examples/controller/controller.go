// Package controller is gallery example (d): a Kubernetes-style controller
// that creates pods until its watch cache shows Replicas of them, against an
// API server whose watch lags. The server prints VIOLATION if it ever holds
// more than Replicas pods.
//
// PLANTED BUG (Controller.Fixed == false): reconcile trusts the cache, so two
// concurrent reconciles both create. The fix serialises reconciles and counts
// "expectations" (creates the cache has not shown yet) as existing.
//
// Not modelled: the scenario injects no faults, so a create that times out but
// was applied is never recorded as pending and the next reconcile over-creates;
// real controllers record the expectation before the call, not after.
package controller

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	Port     = 8080 // the API server is node 0, "n0:8080"
	Replicas = 3    // desired pods
)

// Net is the only seam between the service and its environment.
type Net interface {
	Listen(port int) (net.Listener, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// APIServer stores pods. A new pod becomes visible to /watch after a random
// lag of up to 150 ms (the watch cache is behind the store).
type APIServer struct {
	mu   sync.Mutex           // guards pods
	pods map[string]time.Time // pod name -> when /watch starts to show it
}

// Serve listens on Port until the process ends.
func (s *APIServer) Serve(nw Net) error {
	ln, err := nw.Listen(Port)
	if err != nil {
		return err
	}
	s.pods = map[string]time.Time{}
	mux := http.NewServeMux()
	mux.HandleFunc("/create", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond) // the write
		s.mu.Lock()
		defer s.mu.Unlock()
		s.pods[r.URL.Query().Get("name")] = time.Now().Add(time.Duration(rand.Int64N(int64(150 * time.Millisecond))))
		fmt.Printf("CREATED %s\n", r.URL.Query().Get("name"))
		if len(s.pods) > Replicas {
			fmt.Printf("VIOLATION controller: %d pods exist, want at most %d\n", len(s.pods), Replicas)
		}
	})
	mux.HandleFunc("/watch", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for name, visible := range s.pods {
			if !time.Now().Before(visible) {
				fmt.Fprintln(w, name)
			}
		}
	})
	return (&http.Server{Handler: mux}).Serve(ln)
}

// Controller drives the number of pods to Replicas.
type Controller struct {
	Fixed bool         // one reconcile at a time, with expectations (the fix)
	hc    *http.Client // HTTP client for the API server

	rmu     sync.Mutex      // serialises reconcile when Fixed
	mu      sync.Mutex      // guards cache and pending
	cache   map[string]bool // pods the watch has shown
	pending map[string]bool // pods created here, not yet in cache (the expectations)
	seq     int             // next pod name suffix, guarded by mu
}

// NewController returns a controller that reaches the API server through nw;
// fixed selects the serialised, expectation-counting reconcile.
func NewController(nw Net, fixed bool) *Controller {
	tr := &http.Transport{DialContext: nw.Dial, DisableKeepAlives: true}
	return &Controller{Fixed: fixed, hc: &http.Client{Transport: tr, Timeout: time.Second},
		cache: map[string]bool{}, pending: map[string]bool{}}
}

func (c *Controller) call(path string) (string, error) {
	resp, err := c.hc.Post("http://n0:"+fmt.Sprint(Port)+path, "text/plain", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

// reconcile creates the pods that the controller believes are missing.
func (c *Controller) reconcile() {
	if c.Fixed {
		c.rmu.Lock()
		defer c.rmu.Unlock()
	}
	c.mu.Lock()
	have := len(c.cache)
	if c.Fixed {
		have += len(c.pending)
	}
	c.mu.Unlock()
	for ; have < Replicas; have++ {
		c.mu.Lock()
		c.seq++
		name := fmt.Sprintf("web-%d", c.seq*1000+rand.IntN(1000)) // generateName
		c.mu.Unlock()
		if _, err := c.call("/create?name=" + name); err != nil {
			return // the next reconcile retries
		}
		c.mu.Lock()
		if !c.cache[name] {
			c.pending[name] = true
		}
		c.mu.Unlock()
	}
}

// Run polls the watch every 50 ms (reconciling when the cache changed) and
// reconciles every 200 ms regardless (the resync). It does not return.
func (c *Controller) Run() {
	go func() {
		for range time.Tick(200 * time.Millisecond) {
			go c.reconcile()
		}
	}()
	for ; ; time.Sleep(50 * time.Millisecond) {
		out, err := c.call("/watch")
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		c.mu.Lock()
		for _, name := range strings.Fields(out) {
			seen[name] = true
			delete(c.pending, name)
		}
		changed := len(seen) != len(c.cache)
		c.cache = seen
		c.mu.Unlock()
		if changed {
			go c.reconcile()
		}
	}
}
