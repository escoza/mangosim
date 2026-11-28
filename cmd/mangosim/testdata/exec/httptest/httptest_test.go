package httptestfix

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestStockHTTPTest is an ordinary httptest test: no mangosim import. Built
// with the stdlib net overlay (eval "$(mangosim env)") its server and client
// talk through the simulated network.
func TestStockHTTPTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer srv.Close()
	if !strings.HasPrefix(srv.URL, "http://127.0.0.1:") {
		t.Fatalf("URL %q", srv.URL)
	}
	for i := 0; i < 20; i++ {
		resp, err := http.Get(srv.URL + "/x")
		if err != nil {
			t.Fatalf("get %d: %v", i, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "hello /x" {
			t.Fatalf("body %q", b)
		}
	}
}
