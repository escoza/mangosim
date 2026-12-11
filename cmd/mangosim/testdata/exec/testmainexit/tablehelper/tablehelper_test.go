package tablehelper

import (
	"flag"
	"os"
	"testing"
)

var (
	mode  = flag.String("mode", "run", "run or listexit0")
	boom  = flag.Bool("panic", false, "make TestAPanic panic")
	failB = flag.Bool("failb", false, "make TestBCheck fail")
)

func TestMain(m *testing.M) {
	flag.Parse()
	if *mode == "listexit0" && flag.Lookup("test.list").Value.String() != "" {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestAPanic(t *testing.T) {
	if FakeReg[0].F(1) != 2 || FakeReg[1].F(1) != 3 {
		t.Fatal("unexpected")
	}
	if *boom {
		panic("boom in TestAPanic")
	}
}

func TestBCheck(t *testing.T) {
	if *failB {
		t.Fatal("TestBCheck failed")
	}
}
