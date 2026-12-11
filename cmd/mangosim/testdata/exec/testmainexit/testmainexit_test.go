// Package testmainexit is the Bug 5 regression fixture: TestMain can exit 0
// or 1 before m.Run(), call m.Run() normally, or exit 0 selectively during
// listing or test runs. The default mode ("exit0") matches phc5_test.go.
package testmainexit

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

var mode = flag.String("mode", "exit0", "TestMain behaviour")

func TestMain(m *testing.M) {
	flag.Parse()
	listing := flag.Lookup("test.list").Value.String() != ""
	switch *mode {
	case "exit0":
		os.Exit(0)
	case "exit1":
		fmt.Println("testmainexit: failing before m.Run")
		os.Exit(1)
	case "run":
		os.Exit(m.Run())
	case "listexit0":
		if listing {
			os.Exit(0)
		}
		os.Exit(m.Run())
	case "runexit0":
		if listing {
			os.Exit(m.Run())
		}
		os.Exit(0)
	case "printmain":
		fmt.Println("TestMain")
		os.Exit(0)
	case "printpass":
		fmt.Println("PASS")
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown -mode=%q\n", *mode)
		os.Exit(2)
	}
}

func TestAlwaysFails(t *testing.T) { t.Fatal("this test always fails") }

func TestPass(t *testing.T) {}
