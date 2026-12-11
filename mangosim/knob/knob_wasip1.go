//go:build wasip1

package knob

import "math/rand/v2"

// knobSeed is the knob seed under mangosim exec: one draw from the guest's
// randomness, which the run's seed seeds (docs/concepts.md), so a replay or
// a plan re-run of the seed draws the same values. It costs no host call,
// and a guest that draws no knob never draws it.
func knobSeed() uint64 { return rand.Uint64() }
