package testonly

import (
	"syscall"
	"testing"
)

func TestLock(t *testing.T) { _ = syscall.Flock(0, syscall.LOCK_EX) }
