package subtests

import "testing"

// TestParent wraps its checks as subtests, the way grpc-go's
// grpctest.RunSubTests does. Bad fails; Good and Other pass.
func TestParent(t *testing.T) {
	t.Run("Good", func(t *testing.T) {})
	t.Run("Other", func(t *testing.T) {})
	t.Run("Bad", func(t *testing.T) { t.Error("bad subtest ran") })
}

func TestOther(t *testing.T) {}
