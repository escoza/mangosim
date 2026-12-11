//go:build !wasip1

package knob

// knobSeed is the knob seed natively, where no host seeds the runtime's
// randomness: fixed at 1, as the crash kit's workload seed is, so a native
// run and the -race step repeat the same values.
func knobSeed() uint64 { return 1 }
