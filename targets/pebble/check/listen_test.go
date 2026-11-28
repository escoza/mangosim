package check

// The unit rows of linexcuse.go's serve window and recovered writes (the
// end-to-end rows are serve_test.go's).

import (
	"fmt"
	"slices"
	"testing"
)

// recoveredBefore's conjuncts as a product: true only for a put, durable,
// pending or kv.info, invoked before the incarnation's first line.
func TestRecoveredBeforeProduct(t *testing.T) {
	p := &powerLoss{first: 100, listen: 150, end: 200, at: 200}
	for _, put := range []bool{true, false} {
		for _, durable := range []bool{true, false} {
			for _, status := range []string{"", "info", "ok", "fail"} {
				for _, call := range []int64{99, 100, 101} {
					o := &kvOp{put: put, status: status, call: call}
					want := put && durable && (status == "" || status == "info") && call < 100
					if got := recoveredBefore(o, durable, p); got != want {
						t.Errorf("put=%v durable=%v status=%q call=%d: got %v, want %v", put, durable, status, call, got, want)
					}
				}
			}
		}
	}
}

// isListenLine accepts the host's listen line and the guest's SERVER up,
// and nothing that only looks like either.
func TestIsListenLine(t *testing.T) {
	for _, c := range []struct {
		rest string
		want bool
	}{
		{"listen n0:8080 fd=20", true},
		{"listen n0:8080 fd=20\r", true},
		{"listen n0:8080 fd=20 ", true},
		{"listen n0:8080 fd=20 # comment", true},
		{"", false},
		{"listen", false},
		{"listening n0:8080 fd=20", false},
		{"relisten n0:8080 fd=20", false},
		{"| listen n0:8080 fd=20", false},
		{"LISTEN n0:8080 fd=20", false},
		{" listen n0:8080 fd=20", false},
		{"| SERVER up nosync false", true},
		{"| SERVER up nosync true\r", true},
		{"| SERVER up nosync false # comment", true},
		{"| SERVER up", false},
		{"| SERVER", false},
		{"| SERVE up nosync false", false},
		{"| SERVERS up nosync false", false},
		{"| SERVER upnosync false", false},
		{"| SERVER up nosync", false},
		{"| SERVER up nosynctrue", false},
		// Words the arms do not check: the host arm pins only "listen ", the
		// guest arm only up to "nosync " (it never checks the bool), so a
		// prefix or extension of a later word is still the marker.
		{"listen n0 fd=20", true},
		{"listen n0:8080x fd=20", true},
		{"listen n0:8080 fd", true},
		{"listen n0:8080 fdx=20", true},
		{"listen n0:8080 fd=", true},
		{"listen n0:8080 fd=20x", true},
		{"| SERVER up nosync tru", true},
		{"| SERVER up nosync truee", true},
		{"| SERVER errtext eio=x", false},
		{"SERVER up nosync false", false},
		{"| EV kv.inv id=listen op=get key=k0", false},
	} {
		if got := isListenLine(c.rest); got != c.want {
			t.Errorf("isListenLine(%q) = %v, want %v", c.rest, got, c.want)
		}
	}
}

// powerLosses reads each incarnation's first listen line, and none for one
// that never listened.
func TestPowerLossesListen(t *testing.T) {
	tr := []byte("1.000000000 n0.0  spawn\n2.000000000 n0.0  listen n0:8080 fd=20\n3.000000000 n0.0  listen n0:8081 fd=21\n" +
		"4.000000000 n0.0  KILL (power loss)\n5.000000000 n0.1  spawn\n6.000000000 n0.1  KILL (power loss)\n7.000000000 n0.2  spawn\n")
	got, _ := powerLosses(tr, 1)
	want := []string{"n0.0 listen=2000000000", fmt.Sprintf("n0.1 listen=%d", int64(1<<63-1))}
	var s []string
	for _, p := range got {
		s = append(s, fmt.Sprintf("%s listen=%d", p.who, p.listen))
	}
	if !slices.Equal(s, want) {
		t.Fatalf("got %v, want %v", s, want)
	}
}
