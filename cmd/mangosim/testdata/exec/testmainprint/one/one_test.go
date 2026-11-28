// Package one is the 11-26 hunt repro (C4): TestMain prints a Test word.
package one

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("TestSetupDone")
	os.Exit(m.Run())
}

func TestA(t *testing.T) {}
