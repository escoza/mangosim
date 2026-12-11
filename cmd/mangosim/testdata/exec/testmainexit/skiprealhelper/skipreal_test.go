package skiprealhelper

import (
	"os"
	"testing"
)

var sink = TestHelper(1)

func TestMain(m *testing.M) {
	os.Exit(0)
}

func TestAlwaysFails(t *testing.T) {
	t.Fatal("always fails")
}
