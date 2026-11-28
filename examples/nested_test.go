// Package examples_test runs the tests of the gallery example that lives in a
// nested module (grpcpool), so that the module's own test run covers it.
package examples_test

import (
	"os"
	"os/exec"
	"testing"
)

// Gallery example (b), grpcpool, is a nested module (it depends on
// google.golang.org/grpc, which the mangosim module does not), so
// `go test ./...` in mangosim never reaches it. This test runs its tests so the
// mangosim CI job covers it. It needs the grpc modules in the module cache or a
// reachable GOPROXY, like every other build in this module.
func TestGRPCPoolExample(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and sweeps the nested grpcpool module (about 25 s)")
	}
	// vet and shuffle here because the module is outside `go vet ./...`
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "-shuffle=on", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = "grpcpool"
		cmd.Env = append(os.Environ(), "GOWORK=off") // the nested module is not in any workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v in examples/grpcpool: %v\n%s", args, err, out)
		}
	}
}
