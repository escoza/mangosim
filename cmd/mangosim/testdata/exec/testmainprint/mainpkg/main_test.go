// Package main: the package under test is a command, and TestMain prints a
// Test word.
package main

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("TestGhost")
	os.Exit(m.Run())
}

func TestA(t *testing.T) {}
