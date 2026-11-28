// Package stop holds the badger adapter's tests of runs that stop early
// (before the dump, before the first ack, mid-workload), which the checker
// must never report as OK.
package stop

import (
	"testing"

	"badgeradapter/internal/harness"
)

func TestMain(m *testing.M) { harness.Main(m) }
