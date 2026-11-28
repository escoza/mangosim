// Package dup: TestMain prints TestA, the name of a real test.
package dup

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("TestA")
	os.Exit(m.Run())
}

func TestA(t *testing.T) {}

func TestB(t *testing.T) {}
