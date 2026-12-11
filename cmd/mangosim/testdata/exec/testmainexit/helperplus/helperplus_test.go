package helperplus

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("TestMain")
	os.Exit(m.Run())
}

func TestPass(t *testing.T) {
	if TestHelper(1) != 2 {
		t.Fatal("unexpected")
	}
}
