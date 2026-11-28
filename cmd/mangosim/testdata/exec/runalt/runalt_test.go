// Package runalt is the fixture of TestExecRunAltSubtestRefused (exec hunt
// 2026-11-26, E1): TestA fails and TestC has a passing subtest x, so
// go test fails with -run "TestC/x|TestA" and with -run "TestNone/x|TestA".
package runalt

import "testing"

func TestA(t *testing.T) { t.Fatal("TestA is broken") }

func TestC(t *testing.T) {
	t.Run("x", func(t *testing.T) {})
}
