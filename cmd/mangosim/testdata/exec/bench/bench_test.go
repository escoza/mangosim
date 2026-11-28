// Package bench is the fixture of TestExecBenchRefused (exec hunt
// 2026-11-26, E2): the test passes and the benchmark fails, so
// go test -run '^$' -bench . fails.
package bench

import "testing"

func TestOK(t *testing.T) {}

func BenchmarkBad(b *testing.B) { b.Fatal("bench broke") }
