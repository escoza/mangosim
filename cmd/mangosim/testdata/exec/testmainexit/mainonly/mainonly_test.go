// Package mainonly declares TestMain and no tests.
package mainonly

import (
	"flag"
	"os"
	"testing"
)

var exit0 = flag.Bool("exit0", false, "exit 0 before m.Run")

func TestMain(m *testing.M) {
	flag.Parse()
	if *exit0 {
		os.Exit(0)
	}
	os.Exit(m.Run())
}
