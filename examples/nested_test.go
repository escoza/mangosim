// Package examples_test runs the tests of the examples that live in nested
// modules (grpcpool and the two crash-recovery examples under refind/), so
// that the mangosim module's own test run covers them.
package examples_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// runNested vets and tests the nested module in dir (below this directory)
// from its own directory. It needs the module's dependencies in the module
// cache or a reachable GOPROXY, like every other build in this module.
// vet and shuffle run here because the module is outside `go vet ./...`.
func runNested(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "-shuffle=on", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off") // the nested module is not in any workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v in examples/%s: %v\n%s", args, dir, err, out)
		}
	}
}

// Gallery example (b), grpcpool, is a nested module (it depends on
// google.golang.org/grpc, which the mangosim module does not), so
// `go test ./...` in mangosim never reaches it. This test runs its tests so the
// mangosim CI job covers it.
func TestGRPCPoolExample(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and sweeps the nested grpcpool module (about 25 s)")
	}
	runNested(t, "grpcpool")
}

// TestRefindExamples does the same for the two crash-recovery examples under
// refind/, nested modules because each depends on a third-party store the
// mangosim module does not. Natively there is no power loss, so both of
// diskqueue50's arms and either build of nutsdb707 pass here; the failing
// runs are the ones under mangosim exec (their READMEs).
func TestRefindExamples(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and tests the two nested refind modules")
	}
	for _, dir := range []string{"diskqueue50", "nutsdb707"} {
		t.Run(dir, func(t *testing.T) { runNested(t, filepath.Join("refind", dir)) })
	}
}
