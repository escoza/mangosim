package seedagain

import "testing"

// TestWork fails in a subtest whose name holds a space, the shape a replay
// refusal's seed-again line re-runs: the recorded run selects the subtest
// (-test.run=^TestWork/a b$) and the printed line names the parent only
// (-run '^TestWork$'), which go test runs with its subtests. A test message
// that names the subtest, so the recorded and the re-run failure can be told
// apart.
func TestWork(t *testing.T) {
	t.Run("a b", func(t *testing.T) { t.Error("seedagain fixture: a b failed") })
}
