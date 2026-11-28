// Package outreplay is the fixture of exec_outreplay_test.go (bug hunt
// 2026-11-03: BH3, BH4, BH10, BH11).
package outreplay

import (
	"math/rand/v2"
	"testing"
)

func TestSkip(t *testing.T) { t.Skip("needs a database") }

// TestCoin fails on about half the seeds (random_get is seeded).
func TestCoin(t *testing.T) {
	if rand.IntN(2) == 1 {
		t.Fatal("tails")
	}
}
