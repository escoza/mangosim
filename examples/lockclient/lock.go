// Package lockclient is gallery example (c): a lock service with leases, and
// clients that write to a protected resource under the lock. Ordinary
// net/http code; the only seam is Net.
//
// The invariant, checked on the server: it never accepts a write from a
// client that does not hold a live lease (it prints VIOLATION).
//
// PLANTED BUG (Server.Fenced == false): /work does not look at the lease. A
// write can arrive long after its grant: the net drops a segment now and
// then (Net.DropProb 1%) and TCP retransmits it only after its 200 ms RTO,
// and a partition holds traffic until it heals — both outlive the 150 ms TTL
// (13 of 40 seeds violate; on 8 of them no partition touches the write's
// path, the retransmit alone is late). The write then lands after the lease
// expired or passed to another client. A client-side deadline cannot fix
// that: the bytes are already in flight. Fenced == true is the fix: every
// grant carries a larger fencing token and /work rejects a stale token or an
// expired lease.
package lockclient

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"sync"
	"time"

	"go.escoza.com/mangosim/mangosim"
)

const (
	Port = 8080                   // the lock server is node 0, "n0:8080"
	TTL  = 150 * time.Millisecond // lease length
	Lock = "db-leader"            // lease name in the events
)

// Net is the only seam between the service and its environment.
type Net interface {
	Listen(port int) (net.Listener, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// Server grants the lock for TTL at a time to one holder.
type Server struct {
	Fenced  bool       // reject /work with a stale token or an expired lease (the fix)
	mu      sync.Mutex // guards the fields below
	holder  string     // client id holding the lease, "" if free
	expires time.Time  // when the current lease lapses
	token   uint64     // fencing token of the current grant; grows by one per grant
}

// Serve listens on Port until the process ends.
func (s *Server) Serve(nw Net) error {
	ln, err := nw.Listen(Port)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/acquire", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.holder != "" && time.Now().Before(s.expires) {
			http.Error(w, "held", http.StatusConflict)
			return
		}
		s.token++
		s.holder, s.expires = r.URL.Query().Get("holder"), time.Now().Add(TTL)
		mangosim.Event("lease.acquire", "lease", Lock, "holder", s.holder, "ttl", TTL, "token", s.token)
		fmt.Fprint(w, s.token)
	})
	mux.HandleFunc("/release", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.holder == r.URL.Query().Get("holder") && fmt.Sprint(s.token) == r.URL.Query().Get("token") {
			s.holder = ""
			mangosim.Event("lease.release", "lease", Lock, "holder", r.URL.Query().Get("holder"))
		}
	})
	mux.HandleFunc("/work", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10*time.Millisecond + time.Duration(rand.Int64N(int64(30*time.Millisecond)))) // the write itself
		q := r.URL.Query()
		s.mu.Lock() // commit: the lease is checked at the moment the write lands
		defer s.mu.Unlock()
		live := s.holder == q.Get("holder") && time.Now().Before(s.expires)
		if s.Fenced && (fmt.Sprint(s.token) != q.Get("token") || !live) {
			http.Error(w, "stale token or expired lease", http.StatusConflict)
			return
		}
		if !live { // the invariant, checked for both builds on every accepted write
			fmt.Printf("VIOLATION lock: accepted /work from %s (token %s) outside its lease (holder %q, token %d)\n", q.Get("holder"), q.Get("token"), s.holder, s.token)
		}
		mangosim.Event("fence.accept", "res", Lock, "token", q.Get("token"))
	})
	return (&http.Server{Handler: mux}).Serve(ln)
}

// Client takes the lock, works under it, and gives it back. It always sends
// its fencing token with the write; it is the server that enforces it.
type Client struct {
	ID string       // client name, used as the lease holder
	hc *http.Client // HTTP client for the lock server
}

// NewClient returns a client with the given id that dials the lock server
// through nw.
func NewClient(nw Net, id string) *Client {
	tr := &http.Transport{DialContext: nw.Dial, DisableKeepAlives: true}
	return &Client{ID: id, hc: &http.Client{Transport: tr}}
}

// post calls path on the lock server and returns the body of a 200 answer.
func (c *Client) post(ctx context.Context, path, token string) (string, error) {
	url := fmt.Sprintf("http://n0:%d%s?holder=%s&token=%s", Port, path, c.ID, token)
	req, _ := http.NewRequestWithContext(ctx, "POST", url, nil)
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: status %d", path, resp.StatusCode)
	}
	return string(b), nil
}

// Critical acquires the lock (polling until it succeeds) and has one write
// accepted under it. A write the server rejects (the lease lapsed) is retried
// under a fresh lease.
func (c *Client) Critical() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		token, err := c.post(ctx, "/acquire", "")
		cancel()
		if err != nil {
			time.Sleep(20*time.Millisecond + time.Duration(rand.Int64N(int64(20*time.Millisecond))))
			continue
		}
		// No client-side deadline: whatever the client believes, the server
		// decides whether the write is inside the lease.
		_, err = c.post(context.Background(), "/work", token)
		c.post(context.Background(), "/release", token)
		if err == nil {
			return
		}
	}
}
