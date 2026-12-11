// reachlock_clientgolang_test.go is the guest test of the client_golang
// v1.21.0 add (v1.21.1's process_collector_not_supported.go for wasip1):
// TestRetagUnderHost copies it into a probe module over the package's API.
// The process collector is upstream's own for a platform that collects no
// process metrics: registering it is silent, Gather returns no process metric
// and no error, and with ReportErrors the registration carries upstream's
// own answer as the descriptor's error.

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

func TestReachClientGolang(t *testing.T) {
	quiet := prometheus.NewRegistry()
	if err := quiet.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{Namespace: "reach"})); err != nil {
		t.Fatalf("Register: %v", err)
	}
	mfs, err := quiet.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range mfs {
		t.Errorf("Gather reported %s on a node that collects no process metrics", mf.GetName())
	}
	fmt.Printf("REACH CG families=%d\n", len(mfs))

	loud := prometheus.NewRegistry()
	err = loud.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{Namespace: "reach", ReportErrors: true}))
	if err == nil || !strings.Contains(err.Error(), "process metrics not supported on this platform") {
		t.Fatalf("Register with ReportErrors: %v, want the descriptor to carry upstream's not-supported answer", err)
	}
	fmt.Printf("REACH CG report=%q\n", err)
}
