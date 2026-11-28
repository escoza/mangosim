// Package none: TestMain prints nothing; ext_test.go is an external test package.
package none

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

func TestA(t *testing.T) {}

func TestB(t *testing.T) {}
