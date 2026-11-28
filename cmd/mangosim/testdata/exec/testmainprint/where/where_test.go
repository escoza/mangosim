// Package where: TestMain prints the comma-separated words of -word in the
// runs -where names: "list", a -test.list run other than ^$; "empty", only a
// -test.list=^$ run (exec makes none); "both", every -test.list run. TestA
// fails under -fail. In a -test.list run, -hang sleeps an hour and -exit7
// prints TestNotATest and exits 7. TestA's closure (TestA.func1) and the
// methods TestR.Run and TestR.TestM are functions the binary declares that
// are not tests.
package where

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

var (
	where = flag.String("where", "", "")
	word  = flag.String("word", "", "")
	fail  = flag.Bool("fail", false, "")
	hang  = flag.Bool("hang", false, "")
	exit7 = flag.Bool("exit7", false, "")
)

func TestMain(m *testing.M) {
	flag.Parse()
	list := flag.Lookup("test.list").Value.String()
	if list != "" && *hang {
		fmt.Println("TestHangLine")
		time.Sleep(time.Hour)
	}
	if list != "" && *exit7 {
		fmt.Println("TestNotATest")
		os.Exit(7)
	}
	if list != "" && *word != "" && (*where == "both" || *where == "list" && list != "^$" || *where == "empty" && list == "^$") {
		for _, w := range strings.Split(*word, ",") {
			fmt.Println(w)
		}
	}
	os.Exit(m.Run())
}

// TestR has value methods, so the binary declares where.TestR.Run and
// where.TestR.TestM (a method named like a test).
type TestR struct{ n *int }

func (r TestR) Run() { *r.n++ }

func (r TestR) TestM() { *r.n += 2 }

func TestA(t *testing.T) {
	n := 0
	t.Cleanup(func() { n++ })
	if *fail {
		t.Fatal("TestA fails under -fail")
	}
}

func TestB(t *testing.T) {
	var r interface {
		Run()
		TestM()
	} = TestR{new(int)}
	r.Run()
	r.TestM()
	if TestInl(os.Args[0]) == "" {
		t.Fatal("TestInl")
	}
}
