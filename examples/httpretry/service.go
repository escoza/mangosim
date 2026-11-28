// Package httpretry is gallery example (a): an HTTP payment service with an
// idempotency-key store, and a client that retries on timeout. It is ordinary
// net/http code. The only seam is Net (Listen and Dial), which the guest
// satisfies with simnet, so the same code runs natively too.
//
// The invariant: a charge (identified by its idempotency key) is applied at
// most once, however often the client retries, restarts or is partitioned.
//
// PLANTED BUG (Server.Fixed == false): the handler looks the key up, releases
// the lock, performs the charge, and only then records the response. A retry
// that arrives while the first attempt is still charging finds no record and
// charges again. Whether that happens depends on message delays: a slow
// segment makes the client time out and retry while the original request is
// still on the wire or in the handler. Fixed == true reserves the key under
// the lock before charging, and concurrent requests wait for that one charge.
package httpretry

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.escoza.com/mangosim/mangosim"
)

// Port is the server's port; the server is node 0 ("n0:8080").
const Port = 8080

// Net is the only seam between the service and its environment.
type Net interface {
	Listen(port int) (net.Listener, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
}

// Server charges accounts. Each charge is recorded as a mangosim.Event("effect",
// "id", key): the kit's at-most-once checker counts those.
type Server struct {
	Fixed bool // reserve the key before charging (the fix); false = the planted double-charge bug

	mu       sync.Mutex        // guards done and inflight
	done     map[string]string // idempotency key -> response
	inflight map[string]*call  // idempotency key -> charge in progress
}

type call struct {
	done chan struct{} // closed when resp is set
	resp string        // response of the finished charge; "" until done is closed
}

func NewServer(fixed bool) *Server {
	return &Server{Fixed: fixed, done: map[string]string{}, inflight: map[string]*call{}}
}

// Serve listens on Port and serves until the process ends.
func (s *Server) Serve(nw Net) error {
	ln, err := nw.Listen(Port)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/pay", s.pay)
	return (&http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}).Serve(ln)
}

// charge is the side effect: it takes a while (a database write).
func (s *Server) charge(key string, cents int) string {
	time.Sleep(30 * time.Millisecond)
	mangosim.Event("effect", "id", key)
	return fmt.Sprintf("charged %d for %s", cents, key)
}

func (s *Server) pay(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	cents, _ := strconv.Atoi(r.URL.Query().Get("cents"))
	if key == "" {
		http.Error(w, "missing Idempotency-Key", http.StatusBadRequest)
		return
	}
	if !s.Fixed {
		s.mu.Lock()
		resp, ok := s.done[key]
		s.mu.Unlock()
		if !ok {
			resp = s.charge(key, cents)
			s.mu.Lock()
			s.done[key] = resp
			s.mu.Unlock()
		}
		io.WriteString(w, resp)
		return
	}
	s.mu.Lock()
	if resp, ok := s.done[key]; ok {
		s.mu.Unlock()
		io.WriteString(w, resp)
		return
	}
	if c, ok := s.inflight[key]; ok { // another attempt is charging: wait for it
		s.mu.Unlock()
		<-c.done
		io.WriteString(w, c.resp)
		return
	}
	c := &call{done: make(chan struct{})}
	s.inflight[key] = c
	s.mu.Unlock()

	c.resp = s.charge(key, cents)

	s.mu.Lock()
	s.done[key] = c.resp
	delete(s.inflight, key)
	s.mu.Unlock()
	close(c.done)
	io.WriteString(w, c.resp)
}

// Client pays through the server with retries.
type Client struct {
	hc   *http.Client // client over the sim network; 100ms timeout per attempt
	addr string       // server address "n0:<Port>"
}

func NewClient(nw Net) *Client {
	return &Client{
		addr: fmt.Sprintf("n0:%d", Port),
		hc: &http.Client{
			Transport: &http.Transport{DialContext: nw.Dial, DisableKeepAlives: true, DisableCompression: true},
			Timeout:   100 * time.Millisecond, // per attempt
		},
	}
}

// Pay charges cents under the idempotency key, retrying with exponential
// backoff and jitter on any error. It reports the number of attempts used.
func (c *Client) Pay(key string, cents int) (attempts int, err error) {
	backoff := 25 * time.Millisecond
	for attempts = 1; attempts <= 8; attempts++ {
		req, _ := http.NewRequest("POST", fmt.Sprintf("http://%s/pay?cents=%d", c.addr, cents), nil)
		req.Header.Set("Idempotency-Key", key)
		resp, e := c.hc.Do(req)
		if e == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return attempts, nil
			}
			e = fmt.Errorf("status %d", resp.StatusCode)
		}
		err = e
		time.Sleep(backoff + time.Duration(rand.Int64N(int64(backoff))))
		backoff = min(backoff*2, 400*time.Millisecond)
	}
	return attempts - 1, err
}
