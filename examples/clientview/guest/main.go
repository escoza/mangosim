// Command guest is one node of the clientview example, the measurement
// behind the "What a client call sees" table in docs/concepts.md: node 0 is
// an HTTP server whose /slow handler sleeps -hold before answering, node 1
// makes exactly one POST and prints what the call returned and how long it
// took. There is no planted bug; the faults come from the scenario.
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.escoza.com/mangosim/simnet"
)

func main() {
	id := flag.Int("id", 0, "node id; 0 is the server")
	hold := flag.Duration("hold", time.Second, "how long the server holds a request before answering")
	timeout := flag.Duration("timeout", 0, "the client's http.Client.Timeout; 0 means no timeout")
	flag.Parse()

	nw := simnet.Net{}
	if *id == 0 {
		ln, err := nw.Listen(8080)
		if err != nil {
			fmt.Println("listen:", err)
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(*hold) // the answer leaves the server only after the fault has started
			fmt.Fprintln(w, "ok")
		})
		(&http.Server{Handler: mux}).Serve(ln)
		return
	}
	// The client waits out the boot, then sends one request at 500 ms of
	// virtual time; the faults start at 600 ms, with the call in flight.
	time.Sleep(500 * time.Millisecond)
	c := &http.Client{
		Timeout:   *timeout,
		Transport: &http.Transport{DialContext: nw.Dial, DisableKeepAlives: true},
	}
	fmt.Println("SEND")
	start := time.Now()
	resp, err := c.Post("http://n0:8080/slow", "text/plain", strings.NewReader("hello"))
	dt := time.Since(start)
	if err != nil {
		fmt.Printf("RESULT err=%v dt=%s\n", err, dt)
		return
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	fmt.Printf("RESULT ok=%s dt=%s\n", strings.TrimSpace(string(b)), dt)
}
