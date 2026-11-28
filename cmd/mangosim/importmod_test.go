package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// foreignImportWasm is a valid module with one function import,
// nosuchmod.f: a guest built against a shim whose host module this build
// does not provide.
func foreignImportWasm() []byte {
	m := []byte("\x00asm\x01\x00\x00\x00")
	m = append(m, 1, 4, 1, 0x60, 0, 0) // type section: one func () -> ()
	imp := []byte{1, 9}
	imp = append(imp, "nosuchmod"...)
	imp = append(imp, 1, 'f', 0, 0) // name "f", kind func, type 0
	m = append(m, 2, byte(len(imp)))
	return append(m, imp...)
}

// TestRunRefusesForeignImportModule: mangosim run on a guest importing a host
// module this build does not provide exits 2 before the run starts, naming
// the guest's module and the one this build provides and saying to rebuild
// the guest.
func TestRunRefusesForeignImportModule(t *testing.T) {
	if p := os.Getenv("MANGOSIM_TEST_FOREIGN_WASM"); p != "" {
		os.Args = []string{os.Args[0], "-wasm", p}
		main()
		return
	}
	wasm := filepath.Join(t.TempDir(), "foreign.wasm")
	if err := os.WriteFile(wasm, foreignImportWasm(), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunRefusesForeignImportModule$", "-test.count=1")
	cmd.Env = append(os.Environ(), "MANGOSIM_TEST_FOREIGN_WASM="+wasm)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("want exit 2, got %v\n%s", err, buf.String())
	}
	for _, want := range []string{`host module "nosuchmod"`, `it provides "` + host.ImportModule + `"`, "rebuild the guest"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, buf.String())
		}
	}
}
