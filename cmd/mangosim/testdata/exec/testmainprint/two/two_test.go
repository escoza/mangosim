// Package two: TestMain prints two Test words, one of them twice, and an
// Example word.
package two

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("TestSetupDone")
	fmt.Println("TestSetupDone")
	fmt.Println("TestBanner")
	fmt.Println("ExampleBanner")
	fmt.Println("Test-A")
	os.Exit(m.Run())
}

func TestA(t *testing.T) {}

// Test_A is a test one rune away from the word Test-A (the wasm name
// section wrote both as Test_A).
func Test_A(t *testing.T) {}
