package main

import (
	"bytes"
	"testing"
)

// TestRun checks the command natively: with no power loss it acknowledges
// every key of the transactions and of the post transaction and loses none.
func TestRun(t *testing.T) {
	var out bytes.Buffer
	if rc := run(&out); rc != 0 {
		t.Errorf("run = %d, want 0; output:\n%s", rc, out.String())
	}
	if want := "ok: 49 acknowledged keys recovered\n"; out.String() != want {
		t.Errorf("run printed %q, want %q", out.String(), want)
	}
}
