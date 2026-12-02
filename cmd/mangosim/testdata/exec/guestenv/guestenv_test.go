// Fixture for TestExecGuestEnv (cmd/mangosim/exec_env_test.go): a test that
// prints its whole environment, one "guestenv K=V" line per variable, in the
// order the guest got them.
package guestenv

import (
	"fmt"
	"os"
	"testing"
)

// TestEnv reports the environment the host handed the guest.
func TestEnv(t *testing.T) {
	for _, kv := range os.Environ() {
		fmt.Println("guestenv " + kv)
	}
}
