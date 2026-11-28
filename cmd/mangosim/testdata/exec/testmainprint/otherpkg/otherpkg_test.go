// Package otherpkg: TestMain prints TestFS and TestReader, the names of
// top-level functions the binary links from other packages
// (testing/fstest.TestFS, testing/iotest.TestReader). They are no tests of
// this package, so only TestA runs.
package otherpkg

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
)

func TestMain(m *testing.M) {
	fmt.Println("TestFS")
	fmt.Println("TestReader")
	os.Exit(m.Run())
}

func TestA(t *testing.T) {
	if err := fstest.TestFS(fstest.MapFS{"a": {Data: []byte("x")}}, "a"); err != nil {
		t.Fatal(err)
	}
	if err := iotest.TestReader(strings.NewReader("x"), []byte("x")); err != nil {
		t.Fatal(err)
	}
}
