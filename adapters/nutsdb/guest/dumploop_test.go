package main

// Unit test of the client's dump retry loop (native, compressed clock): when
// the clients overrun their stop, the dump window starts at the overrun, not
// at -dump, so the loop really tries there.

import (
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestDumpLoopTriesAfterOverrun runs runClient with -client-stop past -dump
// plus most of the window: the dump phase then begins at the overrun
// (~stop), and the deadline is measured from there (max(dumpAt, time.Since)),
// badger's shape. With -dump 100ms, dumpWindow 900ms and stop 1050ms the
// phase begins at ~1.05s and the loop tries from there until ~1.95s. A
// deadline measured from -dump alone would be 1.0s, before the phase began,
// and the loop would leave the window untried (dump-failed, no try at all).
// The client's simnet dial maps n0:<port> to 127.0.0.1:<port> natively (ID 0
// adds no offset), so the test holds a free port (127.0.0.1:0, so two runs of
// this package at once never collide) with a handler that always fails the
// /dump (500), and every try fails fast without depending on what else the
// box runs.
func TestDumpLoopTriesAfterOverrun(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a free port: %v", err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "held port: every dump try fails", http.StatusInternalServerError)
	})}
	go srv.Serve(l) //nolint:errcheck // the test reads the client's stdout, not the server's
	defer srv.Close()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	err = runClient(0, 1050*time.Millisecond, 100*time.Millisecond, port)
	os.Stdout = old
	w.Close()
	outBytes, _ := io.ReadAll(r)
	r.Close()
	out := string(outBytes)
	if err != nil {
		t.Fatalf("runClient: %v", err)
	}
	if !strings.Contains(out, "CLIENT dump retry 0 ") {
		t.Fatalf("no dump try after the overrun: the deadline was measured from -dump, not from the phase's start; stdout:\n%s", out)
	}
	if !strings.Contains(out, "CLIENT dump FAILED") || !strings.Contains(out, "id=dump-failed") {
		t.Fatalf("the overrun run did not end in the named dump-failed outcome; stdout:\n%s", out)
	}
	if strings.Contains(out, "FATAL") {
		t.Fatalf("runClient fatal: stdout:\n%s", out)
	}
}
