package diag

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A go build killed through Options.Ctx prints nothing. Diagnose used to read
// that empty output as a clean build (an Ok report) when mangosim build was
// interrupted; it must return the context's error instead. A go shim lists
// one clean package and blocks in go build until the context kills it.
func TestDiagnoseCancelledDuringBuild(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "ready")
	shim := filepath.Join(dir, "go")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"list) printf '{\"ImportPath\":\"example.com/a\",\"Dir\":\"%s\",\"GoFiles\":[\"a.go\"],\"Module\":{\"Main\":true}}\\n' \"$MANGOSIM_TEST_SRC\" ;;\n" +
		"build) : > \"$MANGOSIM_TEST_READY\"; exec sleep 120 ;;\n" +
		"esac\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(ready); err == nil {
				break
			}
		}
		cancel()
	}()
	rep, err := Diagnose(Options{Go: shim, Ctx: ctx, Env: []string{"MANGOSIM_TEST_SRC=" + src, "MANGOSIM_TEST_READY=" + ready}}, []string{"./..."})
	if _, serr := os.Stat(ready); serr != nil {
		t.Fatalf("the shim's go build never ran: %v", serr)
	}
	if err != context.Canceled {
		t.Fatalf("Diagnose after cancel: report %+v, err %v; want no report and context.Canceled", rep, err)
	}
	if rep != nil {
		t.Errorf("Diagnose after cancel returned a report: %+v", rep)
	}
}
