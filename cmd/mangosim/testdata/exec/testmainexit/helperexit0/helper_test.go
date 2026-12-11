package helperexit0

import (
	"os"
	"testing"
)

var sink = TestHelper(1) + HelperFn(1) + NonTestTable[0].F(1)

func TestMain(m *testing.M) {
	os.Exit(0)
}
