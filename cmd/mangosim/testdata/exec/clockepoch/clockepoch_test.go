// Package clockepoch is the mangosim exec fixture for MANGOSIM_CLOCK_EPOCH
// (TestExecClockEpochCert, TestExecClockEpochHeader): TestCertNotBefore
// verifies a self-signed certificate whose validity starts on 2026-07-16,
// which is not yet valid at the simulated clock's default start of
// 2026-01-01T00:00:00Z and valid from 2026-12-01; TestEpochTrace always
// fails, so the run records a trace, prints the wall clock and a file's mtime
// (Unix ns), and sleeps for a time that depends on the wall-clock second, so
// two epochs that differ modulo 7 give different traces: a replay at another
// epoch would not be the identical trace (a wall time printed alone does not
// move a trace). Built for wasip1 only.
package clockepoch

import (
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

//go:embed cert.pem
var certPEM string

// TestCertNotBefore verifies the certificate against a root pool holding it,
// as a TLS client would, at the current time.
func TestCertNotBefore(t *testing.T) {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		t.Fatal("no PEM block in cert.pem")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(c)
	now := time.Now()
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots}); err != nil {
		t.Fatalf("verify at %s: %v", now.UTC().Format(time.RFC3339), err)
	}
}

// TestEpochTrace always fails, so the run records a trace: the wall clock and
// the mtime of a file it wrote, in Unix ns, then a sleep derived from the
// wall-clock second.
func TestEpochTrace(t *testing.T) {
	now := time.Now()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	consistent := fi.ModTime().Unix() == now.Unix()
	time.Sleep(10*time.Millisecond + time.Duration(now.Unix()%7)*time.Millisecond)
	t.Fatalf("consistent=%v now=%d mtime=%d", consistent, now.UnixNano(), fi.ModTime().UnixNano())
}
