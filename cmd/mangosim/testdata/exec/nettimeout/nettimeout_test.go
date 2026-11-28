package nettimeout

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestRequestWithinTimeout asserts a loopback request completes within a
// short client timeout (190ms: a dropped segment waits 200ms for its
// retransmit; ordinary latency is 1-10ms, 5% of segments +80ms). With no faults, or in a binary without the stdlib
// net overlay, it always passes; with the overlay and MANGOSIM_FAULTS=net (or
// default; MANGOSIM_FAULTS_MIN=1 makes every seed get one), a dropped segment (held for the 200ms RTO) or a reset makes
// some seeds fail.
func TestRequestWithinTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	c := &http.Client{Timeout: 190 * time.Millisecond}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}
