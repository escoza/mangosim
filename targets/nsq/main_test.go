package nsq

// The nsq target's tests. The verdict tests judge the recorded fixtures
// (testdata/*.trace.gz, real runs of the guest); the end-to-end tests build
// the guest once (adapters/nsq/build.sh) and run seeds through Target.Seed and
// shard.Run, the way `mangosim sweep -target nsq` runs them.

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// wasm is the nsq guest, built once by TestMain.
var wasm []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nsq")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "nsq.wasm")
	cmd := exec.Command("bash", "../../adapters/nsq/build.sh", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building nsq guest: %v\n%s", err, b)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	if wasm, err = os.ReadFile(out); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fixture is a recorded trace of the guest (testdata/<name>.trace.gz).
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name+".trace.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
