package listexithelper

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestPass(t *testing.T) {
	if TestHelper(1) != 2 {
		t.Fatal("unexpected")
	}
}
