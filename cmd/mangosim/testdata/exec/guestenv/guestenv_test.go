// Fixture for TestExecGuestEnv (cmd/mangosim/exec_env_test.go): a test that
// prints its whole environment, one "guestenv K=V" line per variable, in the
// order the guest got them, and fails unless os.UserHomeDir and
// os.UserCacheDir answer with a directory it can make and write in.
package guestenv

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestEnv reports the environment the host handed the guest.
func TestEnv(t *testing.T) {
	for _, kv := range os.Environ() {
		fmt.Println("guestenv " + kv)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, cache} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "probe"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
