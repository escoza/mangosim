package regkinds

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

var (
	exit0 = flag.Bool("exit0", false, "exit 0 before m.Run")
	sink  = TestHelper(1) + HelperFn(1)
)

func init() {
	// Keep Example_noOutput reachable in pclntab even though cmd/go does not
	// register output-less examples in testing.InternalExample.
	if sink < 0 {
		Example_noOutput()
	}
}

func TestMain(m *testing.M) {
	flag.Parse()
	if *exit0 {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestInternal(t *testing.T) {
	if sink != 5 {
		t.Fatalf("sink=%d", sink)
	}
}

func FuzzTarget(f *testing.F) {
	f.Add("seed")
	f.Fuzz(func(t *testing.T, s string) {})
}

func Example_withOutput() {
	fmt.Println("hi")
	// Output: hi
}

//go:noinline
func Example_noOutput() {
	fmt.Println("no output comment")
}

func BenchmarkSkip(b *testing.B) {
	for b.Loop() {
	}
}
